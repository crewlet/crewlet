package seataccess_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// finishing is a vendor with something left to do for each account that works. It notes
// whom it is handed, and can't read one seat's account, or finds another's credential gone.
type finishing struct {
	*seataccesstest.Vendor
	unread, gone string
	fails        error
	handed       *[]string // nil until it was asked
}

func (v finishing) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return finishingSession{Session: s, of: v}, err
}

type finishingSession struct {
	seataccess.Session
	of finishing
}

func (s finishingSession) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	obs, err := s.Session.Observe(ctx, in)
	obs = shownGone(obs, s.of.gone)
	if s.of.unread != "" {
		delete(obs, s.of.unread)
		return obs, seataccess.SeatFaults{s.of.unread: errors.New("the vendor timed out reading this account")}
	}
	return obs, err
}

func (s finishingSession) Finish(_ context.Context, works map[string]seataccess.Record) error {
	*s.of.handed = []string{}
	for _, handle := range slices.Sorted(maps.Keys(works)) {
		*s.of.handed = append(*s.of.handed, handle+" as "+works[handle].Account.ID)
	}
	return s.of.fails
}

func (s finishingSession) Findings() []integration.Finding {
	return []integration.Finding{{Kind: integration.FindingIngressBlocked, Subject: "sre", Detail: fmt.Sprintf("it was handed %d", len(*s.of.handed))}}
}

// WHAT IS LEFT TO DO FOR AN ACCOUNT IS DONE FOR EACH THAT WORKS by the end of the sync, whatever
// became of the others: one that is on at the vendor and in the document, was read, and takes its
// credential, with no change to it still being applied. The session's findings come after.
func TestAVendorFinishesForEachAccountThatWorks(t *testing.T) {
	t.Parallel()
	refused := &seataccess.Refusal{Said: "it may not", Actor: seataccess.ByYou}
	const ops, sre = "ops as acct-1", "sre as acct-3"
	for name, c := range map[string]struct {
		sre  config.RoleConnection // what the document has for it by now
		then func(h *harness, v *finishing, in *seataccess.SyncInput)
		want []string
	}{
		"both do":    {want: []string{ops, sre}},
		"one is off": {sre: config.RoleConnection{Enabled: no()}, want: []string{ops}},
		"one is off, and its credential stays": {sre: config.RoleConnection{Enabled: no()}, then: func(h *harness, _ *finishing, _ *seataccess.SyncInput) {
			h.v.Refuse[seataccess.OpRevoke] = refused
		}, want: []string{ops}},
		"one was turned off there": {then: func(h *harness, _ *finishing, _ *seataccess.SyncInput) { h.v.Account("sre").Enabled[robots] = false }, want: []string{ops}},
		"one could not be read":    {then: func(_ *harness, v *finishing, _ *seataccess.SyncInput) { v.unread = "sre" }, want: []string{ops}},
		"one's credential is gone, and there is a new one": {then: func(_ *harness, v *finishing, _ *seataccess.SyncInput) { v.gone = "sre" },
			want: []string{ops, sre}},
		"one's credential is gone, and there is none": {then: func(h *harness, v *finishing, _ *seataccess.SyncInput) {
			v.gone, h.v.Refuse[seataccess.OpMint] = "sre", refused
		}, want: []string{ops}},
		"one has another level": {sre: config.RoleConnection{Level: "b"}, want: []string{ops, sre}},
		"one's level is still being applied": {sre: config.RoleConnection{Level: "b"}, then: func(h *harness, _ *finishing, _ *seataccess.SyncInput) {
			h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{seataccess.OpLevel: {Reason: "it takes a while", Until: at.Add(time.Minute)}}
		}, want: []string{ops}},
		"one's level was refused": {sre: config.RoleConnection{Level: "b"}, then: func(h *harness, _ *finishing, _ *seataccess.SyncInput) {
			h.v.Refuse[seataccess.OpLevel] = refused
		}, want: []string{ops, sre}},
		"one left the company": {then: func(_ *harness, _ *finishing, in *seataccess.SyncInput) {
			in.Open.Config.Roles = slices.DeleteFunc(in.Open.Config.Roles, func(r config.Role) bool { return r.Handle == "sre" })
		}, want: []string{ops}},
		"the sync is of one": {then: func(_ *harness, _ *finishing, in *seataccess.SyncInput) { in.Handles = []string{"sre"} }, want: []string{sre}},
		"it only looks":      {then: func(_ *harness, _ *finishing, in *seataccess.SyncInput) { in.Sink = nil }, want: []string{ops, sre}},
		"it is disconnected": {then: func(_ *harness, _ *finishing, in *seataccess.SyncInput) { in.Disconnect = true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness()
			both := func(sre config.RoleConnection) *config.Company {
				if sre.Enabled == nil {
					sre.Enabled = yes()
				}
				if sre.Level == "" {
					sre.Level = "a"
				}
				doc := company(&sre)
				doc.Roles = append(doc.Roles, config.Role{Name: "Ops", Handle: "ops",
					Integrations: atRobots(&config.RoleConnection{Enabled: yes(), Level: "a"})})
				return doc
			}
			h.sync(t, both(config.RoleConnection{}), nil)
			var handed []string
			v := finishing{Vendor: h.v, handed: &handed}
			in := seataccess.SyncInput{
				Fleet: fleettime.New(func() time.Time { return at }, nil),
				Open:  seataccess.OpenInput{Config: both(c.sre)}, Ledger: h.ledger, Sink: h.sink,
				Pass: "pass-2", By: "reconcile loop", Now: func() time.Time { return at },
			}
			if c.then != nil {
				c.then(h, &v, &in)
			}
			in.Vendor = v
			report, err := seataccess.Sync(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(handed)
			if !slices.Equal(handed, c.want) || (handed == nil) != (c.want == nil) {
				t.Errorf("it is handed %q, want %q", handed, c.want)
			}
			last := report.Findings[len(report.Findings)-1]
			if want := fmt.Sprintf("it was handed %d", len(c.want)); last.Detail != want {
				t.Errorf("what the session found is %q, want %q", last.Detail, want)
			}
		})
	}
}

// A VENDOR THAT CAN'T FINISH ENDS THE SYNC, which then says nothing of what is left: it does so
// where the pass itself is over.
func TestAVendorThatCannotFinishEndsTheSync(t *testing.T) {
	t.Parallel()
	h, over := newHarness(), errors.New("the pass is over")
	var handed []string
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: finishing{Vendor: h.v, handed: &handed, fails: over},
		Open:   seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
		Ledger: h.ledger, Sink: h.sink, Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
	})
	if !errors.Is(err, over) || len(handed) != 1 || len(report.Findings) != 0 {
		t.Errorf("of %q it came to %v, and it tells %+v", handed, err, report.Findings)
	}
	if rec := h.record(t); !rec.Held() {
		t.Errorf("what was done by then is not recorded: %+v", rec)
	}
}
