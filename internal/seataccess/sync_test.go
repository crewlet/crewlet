package seataccess_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

var at = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// company is one agent seat, sre, with its block at the robots, plus a human seat.
func company(block *config.RoleConnection) *config.Company {
	return &config.Company{
		Name: "Acme",
		Roles: []config.Role{
			{Name: "SRE", Handle: "sre", Integrations: atRobots(block)},
			{Name: "Founder", Handle: "founder", Kind: org.KindHuman},
		},
	}
}

type harness struct {
	v      *seataccesstest.Vendor
	ledger *seataccesstest.Ledger
	sink   *seataccesstest.Sink
	drifts []seataccess.DriftRestored
}

func newHarness() *harness {
	return &harness{
		v:      seataccesstest.NewVendor(robotsKind, "APP_KEY"),
		ledger: seataccesstest.NewLedger(),
		sink:   seataccesstest.NewSink(),
	}
}

func (h *harness) sync(t *testing.T, c *config.Company, asks map[string]seataccess.Ask) seataccess.SyncReport {
	t.Helper()
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Sink: h.sink,
		Pass: "pass-1", By: "reconcile loop", Asks: asks, Now: func() time.Time { return at },
		OnDrift: func(_ context.Context, d seataccess.DriftRestored) { h.drifts = append(h.drifts, d) },
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	return report
}

func (h *harness) record(t *testing.T) seataccess.Record {
	t.Helper()
	rec, ok := h.ledger.Record(robotsKind, "sre")
	if !ok {
		t.Fatal("the ledger holds no record for sre")
	}
	return rec
}

// ON CREATES THE ACCOUNT, SEALS ITS KEY UNDER THE ENGINE'S NAME, AND RECORDS
// IT; the human seat is never touched.
func TestSyncCreatesSealsAndRecords(t *testing.T) {
	t.Parallel()
	h := newHarness()
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want none", report.Findings)
	}
	if _, ok := h.sink.Held("ROBOTS_APP_KEY_SRE"); !ok {
		t.Fatal("nothing sealed under ROBOTS_APP_KEY_SRE")
	}
	rec := h.record(t)
	if rec.Account == nil || rec.Account.State != seataccess.AccountActive || rec.Account.CreatedByPass != "pass-1" {
		t.Fatalf("account = %+v, want an active account created by pass-1", rec.Account)
	}
	if rec.Credential == nil || rec.Credential.Variable != "ROBOTS_APP_KEY_SRE" || rec.Credential.By != "reconcile loop" {
		t.Fatalf("credential = %+v", rec.Credential)
	}
	lane := rec.Lanes[robots]
	if lane.Sync == nil || lane.Sync.Outcome != seataccess.OutcomeOK || lane.Applied == nil || lane.Applied.Level != "a" {
		t.Fatalf("lane = %+v", lane)
	}
	if _, ok := h.ledger.Record(robotsKind, "founder"); ok {
		t.Fatal("a human seat was recorded")
	}
	// A SECOND SYNC CHANGES NOTHING.
	before := len(h.v.Applied)
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(h.v.Applied) != before {
		t.Fatalf("a converged seat took steps: %v", h.v.Applied[before:])
	}
}

// OFF DISABLES AND KEEPS THE ACCOUNT, REVOKES ITS KEY AND CLEARS THE SEALED
// VALUE (D1).
func TestSyncOffDisablesKeepsAndClears(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	h.sync(t, company(&config.RoleConnection{Enabled: no(), Level: "a"}), nil)
	if h.v.Account("sre") == nil {
		t.Fatal("off deleted the account")
	}
	if _, ok := h.sink.Held("ROBOTS_APP_KEY_SRE"); ok {
		t.Fatal("off left the key sealed")
	}
	rec := h.record(t)
	if rec.Account.State != seataccess.AccountDisabled || rec.Credential != nil {
		t.Fatalf("record = %+v, want a disabled account with nothing sealed", rec)
	}
	// AND BACK ON needs no person: this engine disabled it.
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if rec := h.record(t); rec.Account.State != seataccess.AccountActive || rec.Credential == nil {
		t.Fatalf("back on: record = %+v", rec)
	}
}

// DRIFT IS RESTORED AND REPORTED (D2).
func TestSyncRestoresDriftAndReportsIt(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, c, nil)
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Level[robots] = "c" }); err != nil {
		t.Fatal(err)
	}
	h.sync(t, c, nil)
	if got := h.v.Account("sre").Level[robots]; got != "a" {
		t.Fatalf("level = %q, want the document's a restored", got)
	}
	if len(h.drifts) != 1 || h.drifts[0].Before.Level != "c" || h.drifts[0].After.Level != "a" {
		t.Fatalf("drifts = %+v, want one from c to a", h.drifts)
	}
}

// AN ACCOUNT DISABLED BY HAND IS NEVER TURNED BACK ON UNASKED (D3).
func TestSyncLeavesAHandDisabledAccountOff(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, c, nil)
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Enabled[robots] = false }); err != nil {
		t.Fatal(err)
	}
	report := h.sync(t, c, nil)
	if h.v.Account("sre").Enabled[robots] {
		t.Fatal("the sync turned a hand-disabled account back on")
	}
	// THE WAIT IS THE AGENT'S: its record carries it and its row says it,
	// so the finding is marked as the seat's own.
	if len(report.Findings) != 1 || report.Findings[0].Subject != "sre" || !report.Findings[0].Seat {
		t.Fatalf("findings = %+v, want one for sre, marked as its seat's", report.Findings)
	}
	if got := h.record(t).Lanes[robots].Sync.Outcome; got != seataccess.OutcomeWaiting {
		t.Fatalf("outcome = %q, want waiting on a person", got)
	}
	h.sync(t, c, map[string]seataccess.Ask{"sre": {Reenable: true}})
	if !h.v.Account("sre").Enabled[robots] {
		t.Fatal("Turn back on did not turn it back on")
	}
}

// REMOVE IS A SEPARATE ACTION, ONLY WHEN OFF: it removes the account, clears
// the key and drops the record.
func TestSyncRemovesOnlyWhenOff(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
		Ledger: h.ledger, Sink: h.sink, Asks: map[string]seataccess.Ask{"sre": {Remove: true}},
	})
	if !errors.Is(err, seataccess.ErrStillOn) {
		t.Fatalf("a remove while on = %v, want ErrStillOn", err)
	}
	off := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	h.sync(t, off, nil)
	h.sync(t, off, map[string]seataccess.Ask{"sre": {Remove: true}})
	if h.v.Account("sre") != nil {
		t.Fatal("remove left the account")
	}
	if _, ok := h.ledger.Record(robotsKind, "sre"); ok {
		t.Fatal("remove left the ledger record")
	}
}

// A SEAT THAT LEFT THE DOCUMENT IS OFF: the ledger reaches its account.
func TestSyncTurnsOffASeatThatLeftTheDocument(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	h.sync(t, &config.Company{Name: "Acme"}, nil)
	if acct := h.v.Account("sre"); acct == nil || acct.Enabled[robots] {
		t.Fatalf("account = %+v, want it kept and disabled", acct)
	}
	if rec := h.record(t); rec.Account.State != seataccess.AccountDisabled {
		t.Fatalf("record = %+v, want the departed seat's account recorded disabled", rec)
	}
}

// AN ACCOUNT DELETED AT THE VENDOR closes its record and is created afresh.
func TestSyncRecreatesAnAccountDeletedAtTheVendor(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, c, nil)
	first := h.record(t).Account.ID
	h.v.Delete("sre")
	h.sync(t, c, nil)
	rec := h.record(t)
	if rec.Account == nil || rec.Account.ID == first || rec.Account.State != seataccess.AccountActive {
		t.Fatalf("account = %+v, want a fresh one replacing %s", rec.Account, first)
	}
}

// A FAILED SEAL REVOKES WHAT WAS MINTED, for every vendor.
func TestSyncRevokesAMintItCannotSeal(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sink.FailRecord = map[string]error{"ROBOTS_APP_KEY_SRE": errors.New("store unavailable")}
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(h.v.Revoked) != 1 {
		t.Fatalf("revoked = %v, want the minted key revoked", h.v.Revoked)
	}
	if len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Detail, "store unavailable") {
		t.Fatalf("findings = %+v, want the failed seal reported", report.Findings)
	}
	if got := h.record(t).Lanes[robots].Sync.Outcome; got != seataccess.OutcomeFailed {
		t.Fatalf("outcome = %q, want failed", got)
	}
}

// A SINK SOMETHING ELSE NAMES IS NEVER SEALED INTO, the incident's class.
func TestSyncRefusesASinkTheCompanyNames(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	c.Integrations.Connections = map[string]config.Connection{"robots": {Settings: map[string]any{"key": "${ROBOTS_APP_KEY_SRE}"}}}
	report := h.sync(t, c, nil)
	if len(h.v.Applied) != 0 {
		t.Fatalf("applied %v, want nothing", h.v.Applied)
	}
	if len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Detail, "ROBOTS_APP_KEY_SRE") {
		t.Fatalf("findings = %+v, want the shared name reported", report.Findings)
	}
}

// A DRY RUN THAT FINDS A SINK SOMETHING ELSE NAMES REPORTS IT AND KEEPS THE LAST
// SYNC: the refusal is said on the integration, since the seat's record does
// not carry it, and the lane's result and its clock stay the writing sync's.
//
// Mutation: refuse the shared sink before the dry-run branch again and the
// lane reads refused at the dry run's instant.
func TestADryRunReportsASharedSinkAndKeepsTheLastSync(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: no(), Level: "a"}), nil)
	written := h.record(t).Lanes[robots].Sync
	if written == nil {
		t.Fatal("the writing sync recorded no result")
	}
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	c.Integrations.Connections = map[string]config.Connection{"robots": {Settings: map[string]any{"key": "${ROBOTS_APP_KEY_SRE}"}}}
	dry := at.Add(10 * time.Minute)
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return dry }, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger,
		Now: func() time.Time { return dry },
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	lane := h.record(t).Lanes[robots]
	if lane.Sync == nil || lane.Sync.Outcome != written.Outcome || !lane.Sync.At.Equal(written.At) ||
		!lane.ObservedAt.Equal(dry) {
		t.Fatalf("lane = %+v, want the writing sync's result kept and the check moved to %v", lane, dry)
	}
	if len(report.Findings) != 1 || report.Findings[0].Seat ||
		!strings.Contains(report.Findings[0].Detail, "ROBOTS_APP_KEY_SRE") {
		t.Fatalf("findings = %+v, want the shared name reported on the integration", report.Findings)
	}
	if len(h.v.Applied) != 0 {
		t.Fatalf("a dry run applied %v", h.v.Applied)
	}
}

// A WRITING SYNC RECORDS THE VENDOR'S NAMES FOR THE GRANT, as it read the
// vendor's offer, so a turn names the level with no vendor asked; a dry run
// keeps them, and a level the document moves is named as the next writing sync
// reads it.
//
// Mutation: drop the words from the lane's record and a turn is told the id, or have a dry
// run write them and a turn is told of a level that the vendor was not yet asked for.
func TestAWritingSyncRecordsTheVendorsNamesForTheGrant(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "c"}), nil)
	words := h.record(t).Lanes[robots].Words
	if words == nil || words.Level == nil || words.Level.ID != "c" || words.Level.Name != "C" ||
		words.Level.Administers {
		t.Fatalf("words = %+v, want the vendor's name for level c alone", words)
	}
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{Vendor: h.v,
		Fleet:  fleettime.New(func() time.Time { return at.Add(time.Minute) }, nil),
		Open:   seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "b"})},
		Ledger: h.ledger, Now: func() time.Time { return at.Add(time.Minute) }}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if kept := h.record(t).Lanes[robots].Words; kept == nil || kept.Level == nil || kept.Level.Name != "C" {
		t.Fatalf("a dry run left words %+v, want the writing sync's kept", kept)
	}
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "b"}), nil)
	if moved := h.record(t).Lanes[robots].Words; moved == nil || moved.Level == nil || moved.Level.Name != "B" {
		t.Fatalf("after the level moved, words = %+v, want level b's name", moved)
	}
}

// A SINK SOMETHING ELSE NAMES REFUSES ONLY THE STEPS THAT SEAL: turning the
// agent off takes access away and clears nothing another reader holds, so it
// goes ahead, and the shared name stays sealed for its other reader.
func TestASharedSinkStillLetsTheSeatBeTurnedOff(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	c := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	c.Integrations.Connections = map[string]config.Connection{"robots": {Settings: map[string]any{"key": "${ROBOTS_APP_KEY_SRE}"}}}
	h.sync(t, c, nil)
	if acct := h.v.Account("sre"); acct == nil || acct.Enabled[robots] {
		t.Fatalf("account = %+v, want it turned off", acct)
	}
	if slices.Contains(h.sink.Forgotten, "ROBOTS_APP_KEY_SRE") {
		t.Fatal("the off cleared a name the company block still reads")
	}
}

// AN ACCOUNT THE VENDOR SHOWS ON IS RECORDED ACTIVE (D3): turned back on by
// hand after this engine turned it off, a later off made by hand is a
// person's, left as it is, never credited to the engine and undone.
func TestAnAccountShownOnIsRecordedActive(t *testing.T) {
	t.Parallel()
	h := newHarness()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, on, nil)
	h.sync(t, company(&config.RoleConnection{Enabled: no(), Level: "a"}), nil)
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Enabled[robots] = true }); err != nil {
		t.Fatal(err)
	}
	h.sync(t, on, nil)
	if got := h.record(t).Account.State; got != seataccess.AccountActive {
		t.Fatalf("state = %q, want active once the vendor shows the account on", got)
	}
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Enabled[robots] = false }); err != nil {
		t.Fatal(err)
	}
	h.sync(t, on, nil)
	if acct := h.v.Account("sre"); acct.Enabled[robots] {
		t.Fatal("an off made by hand was undone as if this engine had made it")
	}
}

// A RECORD IS CLOSED ONLY ONCE ITS DEAD CREDENTIAL IS CLEARED: a clear that
// fails leaves the record held, so the next pass clears it again rather than
// leaving a dead value sealed for good.
func TestAGoneAccountIsClosedOnlyOnceItsCredentialIsCleared(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	h.v.Delete("sre")
	h.sink.FailForget = errors.New("store unavailable")
	h.sync(t, c, nil)
	if rec := h.record(t); !rec.Held() {
		t.Fatalf("record = %+v, want it still held after a failed clear", rec.Account)
	}
	h.sink.FailForget = nil
	h.sync(t, c, nil)
	if !slices.Contains(h.sink.Forgotten, "ROBOTS_APP_KEY_SRE") {
		t.Fatalf("forgotten = %v, want the dead key cleared on the next pass", h.sink.Forgotten)
	}
}

// A LEVEL THE VENDOR DOES NOT OFFER IS A FINDING, never a fallback.
func TestSyncReportsALevelTheVendorDoesNotOffer(t *testing.T) {
	t.Parallel()
	h := newHarness()
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "gone"}), nil)
	if len(h.v.Applied) != 0 {
		t.Fatalf("applied %v, want nothing", h.v.Applied)
	}
	if len(report.Findings) != 1 || report.Findings[0].Kind != integration.FindingUnknownTier {
		t.Fatalf("findings = %+v, want one unknown level", report.Findings)
	}
	if got := h.record(t).Lanes[robots].Sync; got == nil || got.Error == nil || !got.Error.Unasked {
		t.Errorf("sync = %+v, want a failure nobody at the app was asked about", got)
	}
}

// AN AGENT ON A LANE THAT REQUIRES A SCOPE, WITH NONE CHOSEN, IS REFUSED before
// the vendor is asked anything, and reported for a person to choose one.
func TestSyncRefusesAnEmptyScopeWhereTheLaneRequiresOne(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.ScopeRequired = map[seataccess.Lane]bool{robots: true}
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(h.v.Applied) != 0 {
		t.Fatalf("applied %v, want nothing", h.v.Applied)
	}
	if len(report.Findings) != 1 || report.Findings[0].Kind != integration.FindingUnknownTier ||
		!strings.Contains(report.Findings[0].Detail, "can reach nothing") {
		t.Fatalf("findings = %+v, want one saying the agent can reach nothing", report.Findings)
	}
	if got := h.record(t).Lanes[robots].Sync; got == nil || got.Error == nil || !got.Error.Unasked {
		t.Errorf("sync = %+v, want a failure nobody at the app was asked about", got)
	}
	off := newHarness()
	off.v.ScopeRequired = map[seataccess.Lane]bool{robots: true}
	if report := off.sync(t, company(&config.RoleConnection{Enabled: no()}), nil); len(report.Findings) != 0 {
		t.Errorf("an agent that is off was refused: %+v", report.Findings)
	}
}

// A VENDOR'S REFUSAL NAMES THE STEP, ITS REASON, THE REMEDY AND WHO ACTS.
func TestSyncReportsAVendorRefusal(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Refuse[seataccess.OpCreate] = &seataccess.Refusal{
		Said: "Forbidden: user_access_manage is required", Remedy: "Grant the key's user that permission",
		Actor: seataccess.ByYou, ActionURL: "https://robots.example.com/users",
	}
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	got := h.record(t).Lanes[robots].Sync
	if got.Outcome != seataccess.OutcomeFailed || got.Error == nil || got.Error.Step != seataccess.VerbCreate ||
		got.Error.Actor != seataccess.ByYou || got.Error.ActionURL == "" || got.Error.Unasked {
		t.Fatalf("sync = %+v", got)
	}
}

// look is a dry run a minute after the harness's writing syncs.
func (h *harness) look(t *testing.T, c *config.Company) []integration.Finding {
	t.Helper()
	later := at.Add(time.Minute)
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return later }, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Now: func() time.Time { return later },
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	return report.Findings
}

// A LOOK SAYS OF AN AGENT WHAT THE WRITING SYNC SAID, since each is recorded as the
// integration's state: one that found nothing would call it ready while the agent's row
// still names a step.
//
// Mutation: have a dry run report only what it came upon itself, and every case is empty.
func TestALookSaysWhatTheLastSyncLeft(t *testing.T) {
	t.Parallel()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	for name, tc := range map[string]struct {
		of   *config.Company
		set  func(t *testing.T, h *harness)
		kind integration.FindingKind
	}{
		"it waits for a person": {on, func(_ *testing.T, h *harness) {
			h.v.Wait[seataccess.OpCreate] = &seataccess.Waiting{Detail: "Fill in its key", ActionURL: "https://robots.example.com/keys"}
		}, integration.FindingApprovalRequired},
		"the vendor refused it": {on, func(_ *testing.T, h *harness) {
			h.v.Refuse[seataccess.OpCreate] = &seataccess.Refusal{Said: "No seats left", Remedy: "Buy one", Actor: seataccess.ByYou}
		}, integration.FindingIdentityFailed},
		"somebody turned it off there": {on, func(t *testing.T, h *harness) {
			h.sync(t, on, nil)
			if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Enabled[robots] = false }); err != nil {
				t.Fatal(err)
			}
		}, integration.FindingIdentityFailed},
		"its level is not offered": {company(&config.RoleConnection{Enabled: yes(), Level: "gone"}), func(*testing.T, *harness) {},
			integration.FindingUnknownTier},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			tc.set(t, h)
			said := h.sync(t, tc.of, nil).Findings
			if len(said) != 1 || said[0].Kind != tc.kind || !said[0].Seat {
				t.Fatalf("the writing sync says %+v, want one %s of the agent's own", said, tc.kind)
			}
			if got := h.look(t, tc.of); !reflect.DeepEqual(got, said) {
				t.Errorf("a look says  %+v\nthe sync said %+v", got, said)
			}
		})
	}
}

// WHAT SOMEBODY MENDED AT THE VENDOR is over once a look has seen it, on the agent's row as
// on the integration. Whoever presses Check now asks just that. When a sync last wrote
// stays as it was.
//
// Mutation: keep the last sync's failure whatever the look saw, and each stays refused.
func TestALookSeesWhatWasMendedAtTheVendor(t *testing.T) {
	t.Parallel()
	level := func(l string) *config.Company { return company(&config.RoleConnection{Enabled: yes(), Level: l}) }
	for name, tc := range map[string]struct {
		breaks func(t *testing.T, h *harness)
		mend   func(*seataccesstest.Account)
	}{
		"a level that was refused is set by hand": {func(t *testing.T, h *harness) {
			h.v.Refuse[seataccess.OpLevel] = &seataccess.Refusal{Said: "Only an owner may", Remedy: "Set it there", Actor: seataccess.ByYou}
			h.sync(t, level("b"), nil)
		}, func(a *seataccesstest.Account) { a.Level[robots] = "b" }},
		"an account that could not be read": {func(t *testing.T, h *harness) {
			h.sync(t, level("b"), nil)
			if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
				Fleet:  fleettime.New(func() time.Time { return at }, nil),
				Vendor: faultingVendor{Vendor: h.v, fault: "sre"}, Open: seataccess.OpenInput{Config: level("b")},
				Ledger: h.ledger, Sink: h.sink, Now: func() time.Time { return at },
			}); err != nil {
				t.Fatal(err)
			}
		}, func(*seataccesstest.Account) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			h.sync(t, level("a"), nil)
			tc.breaks(t, h)
			if got := h.record(t).Lanes[robots].Sync; got.Outcome != seataccess.OutcomeFailed {
				t.Fatalf("the writing sync ended as %+v, want a failure", got)
			}
			if err := h.v.Mutate("sre", tc.mend); err != nil {
				t.Fatal(err)
			}
			if got := h.look(t, level("b")); len(got) != 0 {
				t.Errorf("a look says %+v of what was mended", got)
			}
			if got := h.record(t).Lanes[robots].Sync; got.Outcome != seataccess.OutcomeOK || got.Error != nil || !got.At.Equal(at) {
				t.Errorf("the row has %+v, want nothing left of the failure and its instant kept", got)
			}
		})
	}
}

// AN AGENT THAT IS OFF is mended at the vendor as one that is on is: what was refused is
// over once nothing is left to do there. What stays is a credential that could not be
// taken back, whose sealed value no vendor shows, until a writing sync has cleared it.
//
// Mutation: ask that the lane is on, and the first two stay refused; count every failure as
// one the vendor shows, and the last two are called done with the key still sealed.
func TestALookSeesWhatWasMendedForAnAgentThatIsOff(t *testing.T) {
	t.Parallel()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	off := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	refusal := &seataccess.Refusal{Said: "Only an owner may", Remedy: "Do it there", Actor: seataccess.ByYou}
	for name, tc := range map[string]struct {
		breaks func(t *testing.T, h *harness)
		stays  bool
	}{
		"an account that was not turned off is deleted there": {func(t *testing.T, h *harness) {
			h.sync(t, on, nil)
			h.v.Refuse[seataccess.OpDisable] = refusal
			h.sync(t, off, nil)
			h.v.Delete("sre")
		}, false},
		"an account that was never made is not wanted now": {func(t *testing.T, h *harness) {
			h.v.Refuse[seataccess.OpCreate] = refusal
			h.sync(t, on, nil)
		}, false},
		"a key that was not taken back, its account deleted there": {func(t *testing.T, h *harness) {
			h.sync(t, on, nil)
			h.v.Refuse[seataccess.OpRevoke] = refusal
			h.sync(t, off, nil)
			h.v.Delete("sre")
		}, true},
		"a sealed key that was not cleared": {func(t *testing.T, h *harness) {
			h.sync(t, on, nil)
			h.v.Delete("sre")
			h.sink.FailForget = errors.New("store unavailable")
			h.sync(t, off, nil)
			h.sink.FailForget = nil
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			tc.breaks(t, h)
			if got := h.record(t).Lanes[robots].Sync; got.Outcome != seataccess.OutcomeFailed {
				t.Fatalf("the writing sync ended as %+v, want a failure", got)
			}
			if got := h.look(t, off); (len(got) != 0) != tc.stays {
				t.Errorf("a look says %+v, want something: %t", got, tc.stays)
			}
			if got := h.record(t).Lanes[robots].Sync.Outcome == seataccess.OutcomeFailed; got != tc.stays {
				t.Errorf("the row reads refused: %t, want %t", got, tc.stays)
			}
			h.sync(t, off, nil)
			if _, sealed := h.sink.Held("ROBOTS_APP_KEY_SRE"); sealed {
				t.Error("the sync after the look left the key sealed")
			}
			if got := h.look(t, off); len(got) != 0 {
				t.Errorf("a look says %+v once the key is cleared", got)
			}
		})
	}
}

// A LOOK CLOSES NO RECORD, since it clears no sealed value: the next writing sync still
// finds the dead key of an account that is gone, whether its agent is off or has left, and
// clears it and closes the record: that of an agent who has left goes altogether.
//
// Mutation: let a dry run close the record, and the key stays sealed for good.
func TestALookLeavesADeadKeyToTheNextSync(t *testing.T) {
	t.Parallel()
	left := company(nil)
	left.Roles = left.Roles[1:]
	for name, tc := range map[string]struct {
		company *config.Company
		kept    bool
	}{
		"the agent is off":               {company(&config.RoleConnection{Enabled: no(), Level: "a"}), true},
		"the agent has left the company": {left, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
			h.v.Delete("sre")
			h.look(t, tc.company)
			if rec := h.record(t); !rec.Held() || rec.Credential == nil {
				t.Errorf("a look left the record as %+v, want its account held and its key named", rec)
			}
			h.sync(t, tc.company, nil)
			if !slices.Contains(h.sink.Forgotten, "ROBOTS_APP_KEY_SRE") {
				t.Errorf("forgotten = %v, want the dead key cleared by the sync after the look", h.sink.Forgotten)
			}
			rec, kept := h.ledger.Record(robotsKind, "sre")
			if kept != tc.kept || rec.Held() || rec.Credential != nil {
				t.Errorf("the sync after the look left the record as %+v (kept: %t), want it closed and naming no key "+
					"(kept: %t)", rec, kept, tc.kept)
			}
		})
	}
}

// A LOOK BETWEEN TWO SYNCS IS ONE MORE PASS OF THE SAME WAIT: the integration's phase, who
// it waits for and when it is asked next are what a writing sync in the look's place leaves.
//
// Mutation: have a look say nothing of the agent, and it reads as ready until the next sync,
// whose wait then begins anew.
func TestALookBetweenTwoSyncsKeepsTheIntegrationsWait(t *testing.T) {
	t.Parallel()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	for name, set := range map[string]func(*harness){
		"it waits for a person": func(h *harness) {
			h.v.Wait[seataccess.OpCreate] = &seataccess.Waiting{Detail: "Fill in its key"}
		},
		"the vendor refused it": func(h *harness) {
			h.v.Refuse[seataccess.OpCreate] = &seataccess.Refusal{Said: "No seats left", Actor: seataccess.ByYou}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			passes := func(second func(h *harness) []integration.Finding) (states []integration.State, waits []time.Duration) {
				h := newHarness()
				set(h)
				write := func(h *harness) []integration.Finding { return h.sync(t, on, nil).Findings }
				var state integration.State
				for _, pass := range []func(*harness) []integration.Finding{write, second, write} {
					state, _ = integration.Observe(state, robotsKind, pass(h), nil, at)
					states = append(states, state)
					waits = append(waits, integration.DefaultSchedule.Next(state.Report, state.Attempts))
				}
				return states, waits
			}
			looked, waits := passes(func(h *harness) []integration.Finding { return h.look(t, on) })
			synced, want := passes(func(h *harness) []integration.Finding { return h.sync(t, on, nil).Findings })
			for i, state := range looked {
				if state.Report.Phase == integration.PhaseReady {
					t.Errorf("after pass %d the integration is ready while its agent waits", i+1)
				}
			}
			if !reflect.DeepEqual(looked, synced) || !slices.Equal(waits, want) {
				t.Errorf("with a look between: %+v, waits %v\nwith syncs alone: %+v, waits %v", looked, waits, synced, want)
			}
		})
	}
}

// WHAT A LOOK COMES UPON FIRST is said on the integration, since no record of the agent's
// has it yet. The writing sync after it says it on the agent's row.
//
// Mutation: mark it as the agent's own, and nobody is told: the list leaves it to a row
// that says nothing.
func TestWhatALookComesUponFirstIsSaidOnTheIntegration(t *testing.T) {
	t.Parallel()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	for name, tc := range map[string]struct {
		then *config.Company
		set  func(*seataccesstest.Account)
		kind integration.FindingKind
	}{
		"somebody turned it off there": {on, func(a *seataccesstest.Account) { a.Enabled[robots] = false }, integration.FindingIdentityFailed},
		"its level is not offered": {company(&config.RoleConnection{Enabled: yes(), Level: "gone"}), func(*seataccesstest.Account) {},
			integration.FindingUnknownTier},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			h.sync(t, on, nil)
			if got := h.look(t, on); len(got) != 0 {
				t.Fatalf("of an agent that works a look says %+v", got)
			}
			if err := h.v.Mutate("sre", tc.set); err != nil {
				t.Fatal(err)
			}
			if got := h.look(t, tc.then); len(got) != 1 || got[0].Kind != tc.kind || got[0].Seat || got[0].Subject != "sre" {
				t.Errorf("a look says %+v, want one %s on the integration", got, tc.kind)
			}
			if got := h.record(t).Lanes[robots].Sync; got == nil || got.Outcome != seataccess.OutcomeOK {
				t.Errorf("a look left the last sync as %+v", got)
			}
		})
	}
}

// A DRY RUN READS THE VENDOR AND CHANGES NOTHING.
func TestSyncWithNoSinkIsADryRun(t *testing.T) {
	t.Parallel()
	h := newHarness()
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
		Ledger: h.ledger,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(h.v.Applied) != 0 {
		t.Fatalf("a dry run applied %v", h.v.Applied)
	}
}

// TWO CLOCKS, EACH MOVED BY ITS OWN PASS: every pass that reads the vendor
// moves ObservedAt, a dry run included, and only a writing sync moves Sync, so
// a row can say it was just checked without claiming it was just applied.
func TestEveryPassMovesTheCheckAndOnlyAWritingSyncMovesTheSync(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	pass := func(write bool, now time.Time, vendor seataccess.Vendor) {
		t.Helper()
		in := seataccess.SyncInput{
			Fleet:  fleettime.New(func() time.Time { return now }, nil),
			Vendor: vendor, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger,
			Pass: "pass", By: "reconcile loop", Now: func() time.Time { return now },
		}
		if write {
			in.Sink = h.sink
		}
		if _, err := seataccess.Sync(t.Context(), in); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	}
	clocks := func() (observed, synced time.Time) {
		t.Helper()
		lr := h.record(t).Lanes[robots]
		if lr.Sync == nil {
			t.Fatalf("lane = %+v, want a sync recorded", lr)
		}
		return lr.ObservedAt, lr.Sync.At
	}

	pass(true, at, h.v)
	if observed, synced := clocks(); !observed.Equal(at) || !synced.Equal(at) {
		t.Fatalf("a writing sync: checked %v, synced %v; want both %v", observed, synced, at)
	}
	dry := at.Add(10 * time.Minute)
	pass(false, dry, h.v)
	if observed, synced := clocks(); !observed.Equal(dry) || !synced.Equal(at) {
		t.Fatalf("a dry run: checked %v, synced %v; want checked %v and synced %v",
			observed, synced, dry, at)
	}
	unreadDry := dry.Add(10 * time.Minute)
	pass(false, unreadDry, faultingVendor{Vendor: h.v, fault: "sre"})
	if observed, synced := clocks(); !observed.Equal(dry) || !synced.Equal(at) {
		t.Fatalf("a dry run that could not read the seat: checked %v, synced %v; want "+
			"neither moved (%v, %v)", observed, synced, dry, at)
	}
	unread := unreadDry.Add(10 * time.Minute)
	pass(true, unread, faultingVendor{Vendor: h.v, fault: "sre"})
	if observed, synced := clocks(); !observed.Equal(dry) || !synced.Equal(unread) {
		t.Fatalf("a writing sync that could not read the seat: checked %v, synced %v; want "+
			"the check kept at %v and the failure recorded at %v", observed, synced, dry, unread)
	}
}

// A DISCONNECT TURNS EVERY SEAT OFF, and removes where asked.
func TestSyncDisconnectTurnsEverySeatOff(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, c, nil)
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Sink: h.sink,
		Disconnect: true, Asks: map[string]seataccess.Ask{"sre": {Remove: true}},
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if h.v.Account("sre") != nil {
		t.Fatal("a disconnect asked to remove left the account")
	}
	if !slices.Contains(h.sink.Forgotten, "ROBOTS_APP_KEY_SRE") {
		t.Fatalf("forgotten = %v, want the key cleared", h.sink.Forgotten)
	}
}

// A VENDOR THE COMPANY DOES NOT PROVISION is not configured, not a fault.
func TestSyncAnswersNotConfigured(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.NotConfigured = true
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: company(nil)}, Ledger: h.ledger, Sink: h.sink,
	})
	if !errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("Sync = %v, want ErrNotConfigured", err)
	}
}

// A VENDOR THAT REFUSES THE COMPANY AT OPEN IS ONE FINDING, NOT A FAULT: no
// seat is observed or changed, and the vendor's reason and remedy reach the
// integration's status. A vendor that does not answer still fails the sync.
func TestSyncReportsACompanyTheVendorRefusesAsOneFinding(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.OpenErr = &seataccess.Refusal{
		Said: "Acme Robots refuses the organization's API key", Remedy: "Make a new API key, or correct the one named",
		Actor: seataccess.ByYou, ActionURL: "https://robots.example.com/api-keys",
	}
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %+v, want the one refusal", report.Findings)
	}
	f := report.Findings[0]
	if f.Kind != integration.FindingIdentityFailed || f.Subject != "" ||
		f.Detail != "Acme Robots refuses the organization's API key" || f.Remedy == "" || f.ActionURL == "" {
		t.Errorf("finding = %+v, want the vendor's reason, remedy and page on the integration", f)
	}
	if len(h.v.Applied) != 0 || len(report.Records) != 0 {
		t.Errorf("a refused company was synced: applied %v, records %v", h.v.Applied, report.Records)
	}
	if _, ok := h.ledger.Record(robotsKind, "sre"); ok {
		t.Error("a refused company wrote the ledger")
	}

	h.v.OpenErr = errors.New("dial tcp: connection refused")
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: company(nil)}, Ledger: h.ledger, Sink: h.sink,
	})
	if err == nil || errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("Sync = %v, want the vendor not answering to fail the sync", err)
	}
}

// AN ACCOUNT FROM BEFORE THE LEDGER IS ADOPTED, NEVER DUPLICATED: the seat is
// on, the vendor shows its account under the engine's naming, and the sync
// records it and moves it to the document's setting.
func TestSyncAdoptsAnAccountItHasNoRecordOf(t *testing.T) {
	t.Parallel()
	h := newHarness()
	before := h.v.Seed("sre", "b", nil, robots)
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	for _, step := range h.v.Applied {
		if strings.Contains(step, "/create/") {
			t.Fatalf("applied %v: an existing account was created again", h.v.Applied)
		}
	}
	rec := h.record(t)
	if rec.Account == nil || !rec.Account.Adopted || rec.Account.ID != before.ID {
		t.Fatalf("account = %+v, want %s adopted", rec.Account, before.ID)
	}
	if got := h.v.Account("sre").Level[robots]; got != "a" {
		t.Fatalf("level = %q, want the document's a", got)
	}
}

// NOTHING IS TAKEN AWAY FROM AN ACCOUNT THE LEDGER DOES NOT RECORD: it may not
// be this engine's. A seat that is off, or asked to be removed, leaves it be.
func TestSyncTakesNothingAwayWithoutALedgerRow(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Seed("sre", "a", nil, robots)
	off := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	h.sync(t, off, nil)
	h.sync(t, off, map[string]seataccess.Ask{"sre": {Remove: true}})
	if len(h.v.Applied) != 0 {
		t.Fatalf("applied %v to an account the ledger never recorded", h.v.Applied)
	}
	if acct := h.v.Account("sre"); acct == nil || !acct.Enabled[robots] {
		t.Fatalf("account = %+v, want it untouched", acct)
	}
}

// A CREDENTIAL SEALED OUTSIDE THE SYNC is the account's: it is recorded and
// never minted over.
func TestSyncAdoptsACredentialSealedOutsideIt(t *testing.T) {
	t.Parallel()
	h := newHarness()
	acct := h.v.Seed("sre", "a", nil, robots)
	acct.Sealed = &seataccess.Credential{Variable: "ROBOTS_APP_KEY_SRE", MintedAt: at}
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	for _, step := range h.v.Applied {
		if strings.Contains(step, "/mint/") {
			t.Fatalf("applied %v: a sealed credential was minted over", h.v.Applied)
		}
	}
	if rec := h.record(t); rec.Credential == nil || rec.Credential.Variable != "ROBOTS_APP_KEY_SRE" {
		t.Fatalf("credential = %+v, want the sealed one recorded", rec.Credential)
	}
}

// A STEP THAT SEALED ONLY AN ACCOUNT'S OTHER VALUES records no credential: the
// seat has nothing it can use until the credential itself is sealed.
func TestSyncRecordsACredentialOnlyWhenTheCredentialItselfIsSealed(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v = seataccesstest.NewVendor(robotsKind, "BOT_TOKEN", "SIGNING_SECRET")
	h.v.Levels = map[seataccess.Lane][]seataccess.Level{}
	h.v.MintOnly = []string{"SIGNING_SECRET"}
	c := company(&config.RoleConnection{Enabled: yes()})
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Sink: h.sink,
	})
	if err != nil {
		t.Fatalf("Sync: %v (findings %+v)", err, report.Findings)
	}
	if rec := h.record(t); rec.Credential != nil {
		t.Fatalf("credential = %+v, want none until the bot token is sealed", rec.Credential)
	}
	if _, ok := h.sink.Held("ROBOTS_SIGNING_SECRET_SRE"); !ok {
		t.Fatal("the signing secret the step minted was not sealed")
	}
}

// AN OP'S LATER STEP IS HANDED WHAT ITS EARLIER STEPS DID, and the outcome
// carries the vendor's sentence for what each step actually did.
func TestAStepIsHandedItsOpsEarlierResults(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.StepsPerOp = map[seataccess.Op]int{seataccess.OpCreate: 2}
	h.v.Did = map[seataccess.Op]string{seataccess.OpCreate: "Created crewlet-sre with View"}
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if !slices.Equal(h.v.Priors, []int{0, 1}) {
		t.Fatalf("priors = %v, want the second step handed the first's result", h.v.Priors)
	}
	for _, step := range h.record(t).Lanes[robots].Sync.Steps {
		if step.Text != "Created crewlet-sre with View" {
			t.Errorf("step text = %q, want the vendor's sentence", step.Text)
		}
	}
}

// THE CREDENTIAL AN OP REPLACES STAYS TOLD to its later steps, though the record has the
// new one by then: a step that deletes the old one would else delete the new one.
func TestAStepIsHandedTheCredentialItsOpBeganWith(t *testing.T) {
	t.Parallel()
	h := newHarness()
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	h.sync(t, on, nil)
	rec := h.record(t)
	rec.Credential.ID = "key-1"
	if err := h.ledger.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	h.v.StepsPerOp = map[seataccess.Op]int{seataccess.OpRotate: 2}
	h.sync(t, on, map[string]seataccess.Ask{"sre": {Rotate: true}})
	if want := []string{"", "key-1", "key-1"}; !slices.Equal(h.v.Credentials, want) {
		t.Errorf("the create's step and the rotation's two were told %q, want %q", h.v.Credentials, want)
	}
	if now := h.record(t).Credential; now == nil || now.ID == "key-1" {
		t.Errorf("the record has %+v after the rotation, want the new one", now)
	}
}

// faultingVendor reads every seat but one, which it names as a seat fault.
// It is a fault of no kind anybody knows, where err is nil.
type faultingVendor struct {
	*seataccesstest.Vendor
	fault string
	err   error
}

func (v faultingVendor) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return faultingSession{Session: s, fault: v.fault, err: cmp.Or(v.err, errors.New("the vendor timed out reading this account"))}, err
}

type faultingSession struct {
	seataccess.Session
	fault string
	err   error
}

func (s faultingSession) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	obs, err := s.Session.Observe(ctx, in)
	if err != nil {
		return nil, err
	}
	delete(obs, s.fault)
	return obs, seataccess.SeatFaults{s.fault: s.err}
}

// ONE SEAT THE VENDOR COULD NOT READ IS THAT SEAT'S FAULT: it is recorded on
// its lanes and planned nothing, and every other seat is synced as usual.
func TestASeatTheVendorCouldNotReadFaultsAlone(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	c.Roles = append(c.Roles, config.Role{Name: "Ops", Handle: "ops",
		Integrations: atRobots(&config.RoleConnection{Enabled: yes(), Level: "a"})})
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: faultingVendor{Vendor: h.v, fault: "ops"}, Open: seataccess.OpenInput{Config: c},
		Ledger: h.ledger, Sink: h.sink, Pass: "pass-1", By: "reconcile loop",
		Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("one unreadable seat failed the kind: %v", err)
	}
	if rec := h.record(t); !rec.Held() {
		t.Errorf("the readable seat was not synced: %+v", rec)
	}
	if h.v.Account("ops") != nil {
		t.Error("the unreadable seat was acted on from no answer")
	}
	ops, ok := h.ledger.Record(robotsKind, "ops")
	if !ok {
		t.Fatal("the unreadable seat's fault was not recorded")
	}
	for lane, lr := range ops.Lanes {
		if lr.Sync == nil || lr.Sync.Outcome != seataccess.OutcomeFailed || lr.Sync.Error == nil ||
			lr.Sync.Error.Step != seataccess.VerbObserve || lr.Sync.Error.Actor != seataccess.ByCrewlet {
			t.Errorf("%s: %+v", lane, lr.Sync)
		}
	}
	if len(report.Findings) != 1 || report.Findings[0].Subject != "ops" || report.Findings[0].Kind != integration.FindingIdentityPending {
		t.Errorf("findings = %+v, want the one unreadable seat, for Crewlet to try again", report.Findings)
	}
}

// A VENDOR THAT IS AWAY IS NO AGENT'S FAULT. The seat it had no answer for keeps what was
// last known of it and has no finding, and the report says it once. Somebody who asked for
// that seat's sync is told on its row, and a disconnect answers for every account.
//
// Mutation: record it as any fault, and the first case has a finding and a failed sync.
func TestAVendorThatIsAwayIsNoAgentsFault(t *testing.T) {
	t.Parallel()
	away := &integration.Plain{Says: "Robots could not be reached.", Err: errors.New("dial tcp"), Unreached: true}
	for name, tc := range map[string]struct {
		set      func(*seataccess.SyncInput)
		said     bool // once, for every seat
		recorded bool
	}{
		"a pass":               {func(*seataccess.SyncInput) {}, true, false},
		"a look":               {func(in *seataccess.SyncInput) { in.Sink, in.Handles = nil, []string{"sre"} }, true, false},
		"asked for on its row": {func(in *seataccess.SyncInput) { in.Handles = []string{"sre"} }, true, true},
		"a disconnect":         {func(in *seataccess.SyncInput) { in.Disconnect = true }, false, true},
		"a step it does not take": {func(in *seataccess.SyncInput) {
			in.Open.Config = company(&config.RoleConnection{Enabled: yes(), Level: "b"})
			in.Vendor = stoppedVendor{in.Vendor.(faultingVendor).Vendor, away}
		}, false, true}, // it showed this seat's account
		"beside one that it showed": {func(in *seataccess.SyncInput) {
			in.Open.Config.Roles = append(in.Open.Config.Roles, config.Role{Name: "Ops", Handle: "ops",
				Integrations: atRobots(&config.RoleConnection{Enabled: yes(), Level: "a"})})
			in.Vendor.(faultingVendor).Seed("ops", "a", nil)
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
			h.sync(t, c, nil)
			before := h.record(t)
			sync := seataccess.SyncInput{
				Fleet:  fleettime.New(func() time.Time { return at }, nil),
				Vendor: faultingVendor{Vendor: h.v, fault: "sre", err: fmt.Errorf("robots: %w", away)}, Open: seataccess.OpenInput{Config: c},
				Ledger: h.ledger, Sink: h.sink, Pass: "pass-2", By: "reconcile loop",
				Now: func() time.Time { return at.Add(time.Hour) },
			}
			tc.set(&sync)
			report, err := seataccess.Sync(t.Context(), sync)
			if err != nil {
				t.Fatal(err)
			}
			if (report.Away != nil) != tc.said || tc.said && !errors.Is(report.Away, away.Err) {
				t.Errorf("the vendor is said to be away: %v", report.Away)
			}
			if told := !tc.said || name == "asked for on its row"; (len(report.Findings) > 0) != told {
				t.Errorf("findings = %+v", report.Findings)
			}
			for _, f := range report.Findings {
				if f.Kind != integration.FindingIdentityPending || f.Subject != "sre" || f.Remedy != "Crewlet tries again by itself" {
					t.Errorf("a person is sent to it: %+v", f)
				}
			}
			after := h.record(t)
			if !tc.recorded && !reflect.DeepEqual(after, before) {
				t.Errorf("its record was  %+v\nand is now %+v", before, after)
			}
			last := after.Lanes[robots].Sync
			if tc.recorded && (last.Outcome != seataccess.OutcomeFailed || last.Error.Said != "Robots could not be reached" || last.Error.Actor != seataccess.ByCrewlet) {
				t.Errorf("its row says %+v, %+v", last, last.Error)
			}
		})
	}
}

// A VENDOR THAT SHOWED NOBODY'S ACCOUNT AND MAKES NONE IS AWAY TOO, said once and beside the
// failed sync of the agent it was asked to make one for.
func TestAVendorThatMakesNoFirstAccountIsAway(t *testing.T) {
	t.Parallel()
	h := newHarness()
	away := &integration.Plain{Says: "Robots could not be reached.", Err: errors.New("dial tcp"), Unreached: true}
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: stoppedVendor{h.v, away}, Open: seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
		Ledger: h.ledger, Sink: h.sink, Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(report.Away, away.Err) || len(report.Findings) != 0 {
		t.Errorf("the report has %v, and %+v", report.Away, report.Findings)
	}
	if last := h.record(t).Lanes[robots].Sync; last == nil || last.Outcome != seataccess.OutcomeFailed || last.Error.Actor != seataccess.ByCrewlet {
		t.Errorf("its row says %+v", last)
	}
}

// stoppedVendor reads every seat and takes no step, for err.
type stoppedVendor struct {
	seataccess.Vendor
	err error
}

func (v stoppedVendor) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return stoppedSession{s, v.err}, err
}

type stoppedSession struct {
	seataccess.Session
	err error
}

func (s stoppedSession) Apply(context.Context, seataccess.ApplyInput) (seataccess.StepResult, error) {
	return seataccess.StepResult{}, s.err
}

// A FINDING IS THE VENDOR'S SENTENCE ALONE, since the list it is drawn in already names
// the integration.
func TestAFindingIsTheVendorsSentenceAlone(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Refuse[seataccess.OpCreate] = &seataccess.Refusal{Said: "the key may not manage users", Actor: seataccess.ByYou}
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	if len(report.Findings) != 1 || report.Findings[0].Detail != "the key may not manage users" {
		t.Fatalf("findings = %+v, want the vendor's sentence alone", report.Findings)
	}
}

// A GRANT ITS VENDOR IS STILL APPLYING HOLDS THE TOOL, NEVER THE SYNC. The sync
// ends OK with no finding, since a waiting sync means a person's step; the
// lane's record keeps the settling, fleet-wide; the tool reads waiting with
// its reason until the settling ends and builtin after; and the first sync past
// its end clears it from the record.
//
// Mutation: record the settling as a Waiting, and the sync raises the approval
// finding; drop it from the record, or ToolOf's check, and the tool reads builtin.
func TestASettlingGrantHoldsTheToolNotTheSync(t *testing.T) {
	t.Parallel()
	h := newHarness()
	const why = "the vendor is still applying the grant"
	until := at.Add(10 * time.Minute)
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{seataccess.OpCreate: {Reason: why, Until: until}}
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	if report := h.sync(t, c, nil); len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want none: nobody owes a step", report.Findings)
	}
	lane := h.record(t).Lanes[robots]
	if lane.Sync == nil || lane.Sync.Outcome != seataccess.OutcomeOK || lane.Settling == nil ||
		lane.Settling.Reason != why || !lane.Settling.Until.Equal(fleetAt(at).DeadlineIn(10*time.Minute)) {
		t.Fatalf("lane = %+v, want an OK sync whose grant is settling", lane)
	}
	want, _ := seataccess.DesiredOf(c, &c.Roles[0], robots)
	for name, tc := range map[string]struct {
		now    time.Time
		tool   seataccess.ToolState
		reason string
	}{
		"while it settles":    {at, seataccess.ToolWaiting, why},
		"once it has settled": {until, seataccess.ToolBuiltin, ""},
	} {
		tool, reason := seataccess.ToolOf(c, robots, want, lane.Observed, lane.Settling, fleetAt(tc.now))
		if tool != tc.tool || reason != tc.reason {
			t.Errorf("%s: tool %q (%q), want %q (%q)", name, tool, reason, tc.tool, tc.reason)
		}
	}

	h.v.Settle = nil
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return until }, nil),
		Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Sink: h.sink,
		Pass: "pass-2", By: "reconcile loop", Now: func() time.Time { return until },
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if got := h.record(t).Lanes[robots].Settling; got != nil {
		t.Errorf("a settling past its end is still recorded: %+v", got)
	}
}

// A SEAT WHOSE ACCESS OUTGROWS ITS LEDGER RECORD IS NOT SYNCED: 5,000 projects
// of 64 bytes take its record past internal/coord's MaxSeatAccessBytes, which
// the store refuses, so a create the vendor made could never be recorded and
// the next pass would not know it made it. The vendor is asked nothing, and
// the seat's record and the integration say why, naming the lane.
//
// Mutation: let fits report every record fitting, and the account is
// created.
func TestASeatWhoseAccessOutgrowsItsLedgerRecordIsNotSynced(t *testing.T) {
	t.Parallel()
	projects := make([]string, 5000)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%063d", i)
	}
	v := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	v.Levels[robots] = []seataccess.Level{{ID: "30", Name: "Developer"}}
	v.Scope[robots] = projects
	ledger := seataccesstest.NewLedger()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "30", Scope: projects})
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: v, Open: seataccess.OpenInput{Config: c}, Ledger: ledger, Sink: seataccesstest.NewSink(),
		Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(v.Applied) != 0 {
		t.Fatalf("the vendor was asked %v for a seat whose record cannot be kept", v.Applied[:min(len(v.Applied), 3)])
	}
	rec, ok := ledger.Record(robotsKind, "sre")
	if !ok {
		t.Fatal("the ledger holds no record for sre")
	}
	got := rec.Lanes[robots].Sync
	if got == nil || got.Outcome != seataccess.OutcomeFailed || got.Error == nil ||
		got.Error.Step != seataccess.VerbScope || got.Error.Actor != seataccess.ByYou {
		t.Fatalf("the seat's sync = %+v, want a scope failure for a person to narrow", got)
	}
	if len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Detail, "access on robots") ||
		!strings.Contains(report.Findings[0].Detail, "5000 scope entries") {
		t.Fatalf("findings = %+v, want one naming the lane and its scope", report.Findings)
	}
}

// A STEP THAT WAITS FOR A TRIP keeps its button on the agent's row, by the trip's name:
// where it leads is worked out as somebody presses it, so the record has no address. Its
// words are somebody else's and are held to the bound of every other.
func TestAStepThatWaitsForATripKeepsItsButton(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Wait[seataccess.OpCreate] = &seataccess.Waiting{
		Detail: "Its robot has to be made", Trip: &seataccess.Trip{Name: "create", Label: strings.Repeat("<", 100_000)},
	}
	report := h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), nil)
	got := h.record(t).Lanes[robots].Sync
	if got.Outcome != seataccess.OutcomeWaiting || got.Error == nil || got.Error.Said != "Its robot has to be made" ||
		got.Error.ActionURL != "" || got.Error.Trip == nil || got.Error.Trip.Name != "create" {
		t.Fatalf("the row has %+v, for %+v", got.Error, got)
	}
	if label := got.Error.Trip.Label; !strings.HasPrefix(label, "<<<") || len(label) > seataccess.MaxSeatAccessTextBytes {
		t.Errorf("its button's words are %d bytes", len(label))
	}
	if len(report.Findings) != 1 || report.Findings[0].ActionURL != "" {
		t.Errorf("the integration says %+v", report.Findings)
	}
}

// looking is a vendor that keeps what each session was told the ledger says.
type looking struct {
	*seataccesstest.Vendor
	told map[string]seataccess.Record
}

func (l *looking) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	if _, err := l.Vendor.Open(ctx, in); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *looking) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	l.told = in.Records
	return l.Vendor.Observe(ctx, in)
}

// THE SYNC AFTER A TRIP LOOKS FOR WHAT IT MADE, as after a create that nobody answered:
// the account it finds is the engine's own. And it knows that a credential which came with
// the trip is another than the ledger's, whose id and age are of the one before.
func TestTheSyncAfterATripLooksForWhatItMade(t *testing.T) {
	t.Parallel()
	was := &seataccess.Credential{Variable: "ROBOTS_APP_KEY_SRE", ID: "key-1", MintedAt: at.Add(-time.Hour), Source: seataccess.CredentialMinted}
	now := &seataccess.Credential{Variable: "ROBOTS_APP_KEY_SRE", MintedAt: at}
	held := &seataccess.Account{ID: "acct-1", CreatedAt: at.Add(-time.Hour), State: seataccess.AccountActive}
	for name, c := range map[string]struct {
		account *seataccess.Account
		had     *seataccess.Credential
		ask     seataccess.Ask
		tried   bool   // that the vendor is asked as after a create nobody answered
		adopted bool   // that the account counts as somebody else's
		id      string // of the credential that the ledger ends with
		by      string // and who brought it
	}{
		"nothing known, and no trip":         {ask: seataccess.Ask{}, adopted: true},
		"nothing known":                      {ask: seataccess.Ask{Back: true}, tried: true},
		"nothing known, and one brought":     {ask: seataccess.Ask{Back: true, Brought: true}, tried: true, by: "ada"},
		"an account, and nothing brought":    {account: held, had: was, ask: seataccess.Ask{Back: true}, id: "key-1"},
		"an account, and a credential of it": {account: held, had: was, ask: seataccess.Ask{Back: true, Brought: true}, by: "ada"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			v := &looking{Vendor: h.v}
			h.v.Seed("sre", "a", nil, robots).Sealed = now
			if c.account != nil {
				if err := h.ledger.Put(t.Context(), seataccess.Record{Kind: robotsKind, Handle: "sre", Account: c.account, Credential: c.had}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
				Fleet:  fleettime.New(func() time.Time { return at }, nil),
				Vendor: v, Open: seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
				Ledger: h.ledger, Sink: h.sink, Pass: "pass-1", By: "ada", Now: func() time.Time { return at },
				Asks: map[string]seataccess.Ask{"sre": c.ask},
			}); err != nil {
				t.Fatal(err)
			}
			told := v.told["sre"]
			if told.Tried.Equal(at) != c.tried || (told.Credential != nil) != (c.id != "") {
				t.Errorf("the vendor is asked with %+v", told)
			}
			rec := h.record(t)
			if rec.Account == nil || rec.Account.Adopted != c.adopted || !rec.Tried.IsZero() {
				t.Errorf("the ledger has %+v, tried %s", rec.Account, rec.Tried)
			}
			if got := rec.Credential; got == nil || got.ID != c.id || got.By != c.by || c.id == "" && !got.MintedAt.Equal(at) {
				t.Errorf("the ledger has the credential %+v", got)
			}
		})
	}
}
