package seataccess_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	_ "github.com/crewlet/crewlet/internal/module/connection" // answers for a company's connections
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

const (
	desk   = seataccess.Lane("desk")
	deskEU = seataccess.Lane("desk_eu")
)

// atDesk is a company with two connections to one module, whose agent is on at
// the first.
func atDesk(t *testing.T) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
		"integrations: {desk: {}, desk_eu: {module: desk}}\n" +
		"roles: [{name: SRE, handle: sre, integrations: {desk: {enabled: true, settings: {signature: Yours}}}}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Desk}); err != nil {
		t.Fatal(err)
	}
	return c
}

// A CONNECTION IS AN INTEGRATION BESIDE THE ENGINE'S OWN, with the one lane of
// its name and called what its module is, and only the company that made it has
// it.
func TestAConnectionStandsBesideTheEnginesOwn(t *testing.T) {
	t.Parallel()
	c := atDesk(t)
	if got, want := seataccess.KindsIn(c), append(seataccess.Kinds(), "desk", "desk_eu"); !slices.Equal(got, want) {
		t.Errorf("its agents may be set up at %q, want %q", got, want)
	}
	if got, want := seataccess.LanesIn(c), append(seataccess.Lanes(), desk, deskEU); !slices.Equal(got, want) {
		t.Errorf("its agents have the lanes %q, want %q", got, want)
	}
	for lane, want := range map[seataccess.Lane]string{desk: "Acme Desk", deskEU: "Acme Desk (desk_eu)", seataccess.LaneSSH: "SSH"} {
		if got := seataccess.LaneNameIn(c, lane); got != want {
			t.Errorf("%s is called %q, want %q", lane, got, want)
		}
	}
	if v, ok := seataccess.VendorOf(c, "desk_eu"); !ok || v.Kind() != "desk_eu" {
		t.Errorf("desk_eu's agents are managed by %v", v)
	}
	other := &config.Company{Name: "Other"}
	for name, of := range map[string]*config.Company{"another company": other, "no company": nil} {
		if v, ok := seataccess.VendorOf(of, "desk"); ok {
			t.Errorf("%s has %v", name, v)
		}
		if got := seataccess.KindsIn(of); !slices.Equal(got, seataccess.Kinds()) {
			t.Errorf("%s's agents may be set up at %q", name, got)
		}
	}
	for kind, want := range map[integration.Kind]string{
		"desk": "MODULE_DESK__TOKEN__SRE", "desk_eu": "CONNECTION_DESK_EU__DESK__TOKEN__SRE",
	} {
		v, _ := seataccess.VendorOf(c, kind)
		if got := v.Catalog(); got.SinkName(got.Credentials[0], "sre") != want {
			t.Errorf("an agent's secret at %s is sealed as %s, want %s", kind, got.SinkName(got.Credentials[0], "sre"), want)
		}
	}
}

// ONE PACKAGE ANSWERS FOR A COMPANY'S CONNECTIONS, as one does for each
// integration of the engine's own.
func TestOnlyOnePackageAnswersForConnections(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("a second one took its place")
		}
	}()
	seataccess.RegisterConnected(func(*config.Company, string) (seataccess.Vendor, bool) { return nil, false })
}

// TURNING AN AGENT ON OR OFF AT A CONNECTION KEEPS ITS ANSWERS, and changes the
// one role: documents share what a copy did not change.
func TestAnAgentIsTurnedOnAndOffAtAConnection(t *testing.T) {
	t.Parallel()
	role := &atDesk(t).Roles[0]
	if d, present := seataccess.DesiredOf(nil, role, desk); !present || !d.Enabled {
		t.Errorf("the desk's is %+v (%v)", d, present)
	}
	if d, present := seataccess.DesiredOf(nil, role, deskEU); present || d.Enabled {
		t.Errorf("the other desk's is %+v (%v)", d, present)
	}
	// ANSWERS ALONE TURN NOBODY ON: a person fills them in before.
	unsaid := &config.Role{Name: "Ada"}
	unsaid.Integrations.Connections = map[string]config.RoleConnection{"desk": {Settings: map[string]any{"signature": "Hers"}}}
	if d, present := seataccess.DesiredOf(nil, unsaid, desk); !present || d.Enabled {
		t.Errorf("with answers and no word on it, it is %+v (%v)", d, present)
	}
	draft := *role
	for _, set := range []struct {
		lane seataccess.Lane
		on   bool
	}{{desk, false}, {deskEU, true}} {
		if err := seataccess.SetDesired(&draft, set.lane, seataccess.Desired{Enabled: set.on}); err != nil {
			t.Fatal(err)
		}
		if d, present := seataccess.DesiredOf(nil, &draft, set.lane); !present || d.Enabled != set.on {
			t.Errorf("%s set to %v is %+v (%v)", set.lane, set.on, d, present)
		}
	}
	if got := draft.Integrations.Connections["desk"].Settings["signature"]; got != "Yours" {
		t.Errorf("turned off, its answer is %v", got)
	}
	if d, _ := seataccess.DesiredOf(nil, role, desk); !d.Enabled || len(role.Integrations.Connections) != 1 {
		t.Errorf("the draft changed the role it was made from: %+v", role.Integrations.Connections)
	}
}

// THE ENGINE OFFERS A MODULE'S TOOLS ITSELF, so an agent that is on there needs
// no tool server.
func TestAnAgentsToolsAtAConnectionAreTheEngines(t *testing.T) {
	t.Parallel()
	c := atDesk(t)
	on, there := seataccess.Desired{Enabled: true}, seataccess.Observed{Exists: true, Enabled: true}
	if got := seataccess.ToolStateOf(c, desk, on, there); got != seataccess.ToolBuiltin {
		t.Errorf("on, its tools are %s", got)
	}
	if got := seataccess.ToolStateOf(c, desk, seataccess.Desired{}, there); got != seataccess.ToolOff {
		t.Errorf("off, its tools are %s", got)
	}
}

// signedIn is a vendor whose agents are whoever their credential signs in as,
// and whose session has a finding of its own.
type signedIn struct {
	*seataccesstest.Vendor
	follows bool
	found   []integration.Finding
}

func (v signedIn) Catalog() seataccess.Catalog {
	cat := v.Vendor.Catalog()
	cat.SignedIn = v.follows
	return cat
}

func (v signedIn) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return reporting{Session: s, found: v.found}, err
}

type reporting struct {
	seataccess.Session
	found []integration.Finding
}

func (r reporting) Findings() []integration.Finding { return r.found }

// AN ACCOUNT IS WHOEVER THE CREDENTIAL SIGNS IN AS, where the catalog says so:
// a person who pastes another account's is followed, or that account's own acts
// would wake the agent. Everywhere else the ledger names what the engine made.
func TestTheRecordFollowsWhoAnAgentSignsInAs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		follows bool
		want    string
	}{"signed in": {true, "acct-pasted"}, "made": {false, ""}} {
		h := newHarness()
		found := integration.Finding{Kind: integration.FindingCredentialExpiring, Subject: "sre", Detail: "Its token ends tomorrow."}
		sync := func() seataccess.SyncReport {
			report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
				Fleet:  fleettime.New(nil, nil),
				Vendor: signedIn{Vendor: h.v, follows: tc.follows, found: []integration.Finding{found}},
				Open:   seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
				Ledger: h.ledger, Sink: h.sink, Pass: "pass-1", By: "reconcile loop",
			})
			if err != nil {
				t.Fatal(err)
			}
			return report
		}
		sync()
		first := h.record(t).Account.ID
		h.v.Account("sre").ID = "acct-pasted"
		report := sync()
		if got, want := h.record(t).Account.ID, firstOf(tc.want, first); got != want {
			t.Errorf("%s: the account is %s, want %s", name, got, want)
		}
		if !slices.ContainsFunc(report.Findings, func(f integration.Finding) bool { return f.Detail == found.Detail }) {
			t.Errorf("%s: what the session found is not said: %+v", name, report.Findings)
		}
	}
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// A FAULT AT A CONNECTION NAMES THE APP a person looks at, and not the name its
// block has.
func TestAFaultAtAConnectionNamesTheApp(t *testing.T) {
	t.Parallel()
	v := seataccesstest.NewVendor("desk_eu", "TOKEN")
	clear(v.Levels) // on or off is all there is at a connection
	ledger := seataccesstest.NewLedger()
	c := atDesk(t)
	if err := seataccess.SetDesired(&c.Roles[0], deskEU, seataccess.Desired{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(nil, nil),
		Vendor: failing{Vendor: v}, Open: seataccess.OpenInput{Config: c}, Ledger: ledger,
		Sink: seataccesstest.NewSink(), Pass: "pass-1", By: "reconcile loop",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := ledger.Record("desk_eu", "sre")
	result := rec.Lanes[deskEU].Sync
	if result == nil || result.Error == nil || !strings.Contains(result.Error.Remedy, "Acme Desk (desk_eu)") {
		t.Fatalf("the agent's sync says %+v, for %+v", result, result.Error)
	}

	answer := seataccess.Answer{Kind: "desk_eu", Name: "Acme Desk (desk_eu)", Seats: []seataccess.SeatAnswer{{Handle: "sre", Name: "SRE",
		Lanes: map[seataccess.Lane]seataccess.LaneAnswer{deskEU: {Desired: seataccess.Desired{Enabled: true}, Sync: result}}}}}
	if view, ok := seataccess.ViewOf(answer, "sre", deskEU, seataccess.ViewQuery{}); !ok || view.Integration != "Acme Desk (desk_eu)" {
		t.Errorf("its view is of %q (%v)", view.Integration, ok)
	}
	if _, ok := seataccess.ViewOf(answer, "sre", desk, seataccess.ViewQuery{}); ok {
		t.Error("the answer of one connection has a view of the other")
	}
	changed := answer.Seats[0].Lanes[deskEU]
	changed.Sync, changed.Observed.ChangedByHandAt = nil, time.Unix(1, 0)
	changed.Plan = []seataccess.Step{{Op: seataccess.OpEnable, By: seataccess.ByCrewlet}}
	answer.Seats[0].Lanes[deskEU] = changed
	answer.SetStatuses()
	if got := answer.Seats[0].Lanes[deskEU].StatusLabel; got != "Changed at Acme Desk (desk_eu)" {
		t.Errorf("changed there by hand, its status reads %q", got)
	}
}

// failing is a vendor nothing can be done at.
type failing struct{ *seataccesstest.Vendor }

func (v failing) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return failingSession{s}, err
}

type failingSession struct{ seataccess.Session }

func (failingSession) Apply(context.Context, seataccess.ApplyInput) (seataccess.StepResult, error) {
	return seataccess.StepResult{}, errors.New("the vendor timed out")
}

// levelledDesk is [atDesk] with levels, its agent on at the one level says.
func levelledDesk(t *testing.T, level string, on bool) *config.Company {
	t.Helper()
	file := strings.Replace(moduletest.Desk, "    account: {id: id}\n", "    account: {id: id}\n    level: role\n", 1)
	file = strings.Replace(file, "agent:\n", `agent:
  access: {levels: [{value: read, label: Read}, {value: answer, label: Answer}, {value: run, label: Run it, administers: true}]}
`, 1)
	c, err := config.ParseCompanyDocument(fmt.Appendf(nil, "name: Acme\n%sintegrations: {desk: {}}\n"+
		"roles: [{name: SRE, handle: sre, integrations: {desk: {enabled: %t, level: %q}}}]\n", moduletest.Installed, on, level))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	return c
}

// AN UNSAID LEVEL IS THE FIRST wherever an agent's setting is read, and it is kept
// as it is set.
func TestAnAgentsLevelAtAConnection(t *testing.T) {
	t.Parallel()
	for level, want := range map[string]string{"": "read", "answer": "answer"} {
		c := levelledDesk(t, level, true)
		if d, _ := seataccess.DesiredOf(c, &c.Roles[0], desk); d.Level != want {
			t.Errorf("at %q its level is %q, want %q", level, d.Level, want)
		}
	}
	c := levelledDesk(t, "", true)
	if err := seataccess.SetDesired(&c.Roles[0], desk, seataccess.Desired{Enabled: true, Level: "run"}); err != nil {
		t.Fatal(err)
	}
	if got := c.Roles[0].Integrations.Connections["desk"].Level; got != "run" {
		t.Errorf("set to run, the document has %q", got)
	}
}

// AN AGENT WITHOUT A BLOCK HAS NOTHING CHOSEN, so whoever turns it on where levels are chosen
// chooses one. Turned on without that it has what a block with no word on its level has, which
// [seataccess.Unchosen] says before there is a block.
func TestAnAgentWithoutABlockHasNothingChosen(t *testing.T) {
	t.Parallel()
	c := levelledDesk(t, "", true)
	nobody := &config.Role{Name: "Ada"}
	if d, present := seataccess.DesiredOf(c, nobody, desk); present || d.Level != "" {
		t.Errorf("without a block it is %+v (%v)", d, present)
	}
	said, _ := seataccess.DesiredOf(c, &c.Roles[0], desk)
	said.Enabled = false
	if got := seataccess.Unchosen(c, desk); got.Level != "read" || !reflect.DeepEqual(got, said) {
		t.Errorf("turned on by nobody's choice it would have %+v, want %+v", got, said)
	}
}

// PERMISSIONS ARE WRITTEN TO THE AGENT'S PART OF THE CONNECTION, and none leaves no empty
// setting behind.
func TestPermissionsAreWrittenToTheAgentsPart(t *testing.T) {
	t.Parallel()
	c := levelledDesk(t, "", true)
	for _, want := range []seataccess.Permissions{{"contents": module.PermissionWrite}, nil} {
		if err := seataccess.SetDesired(&c.Roles[0], desk, seataccess.Desired{Enabled: true, Permissions: want}); err != nil {
			t.Fatal(err)
		}
		if got := c.Roles[0].Integrations.Connections["desk"].Permissions; !maps.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("set to %v, the document has %v", want, got)
		}
	}
}

// A MODULE'S LEVEL THAT ADMINISTERS ASKS FOR A FRESH SIGN-IN, as one of the
// engine's own integrations does, and so does a level of an offer nobody read.
func TestAModulesLevelThatAdministersAsksAStepUp(t *testing.T) {
	t.Parallel()
	offers := func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		if kind != "desk" {
			t.Errorf("%s was asked what it offers", kind)
		}
		levels, _ := seataccess.KnownLevels(levelledDesk(t, "", true), kind, desk)
		return map[seataccess.Lane]seataccess.Options{desk: {Lane: desk, Levels: levels}}
	}
	unread := func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		return seataccess.UnreadOffers(nil, kind)
	}
	for _, c := range []struct {
		was, is string
		wasOn   bool
		offers  seataccess.Offers
		asks    bool
	}{
		{"answer", "run", true, offers, true},
		{"run", "run", false, offers, true},
		{"read", "answer", true, offers, false},
		{"run", "answer", true, offers, false},
		{"run", "run", true, offers, false},
		{"read", "answer", true, unread, true},
		{"run", "read", true, unread, false},
	} {
		got := seataccess.RaisesBetween(levelledDesk(t, c.was, c.wasOn), levelledDesk(t, c.is, true), c.offers)
		if (len(got) == 1 && got[0] == seataccess.Raise{Kind: "desk", Handle: "sre", Lane: desk}) != c.asks || !c.asks && len(got) > 0 {
			t.Errorf("from %q (on: %v) to %q asks for %+v", c.was, c.wasOn, c.is, got)
		}
	}
}

// A MODULE'S FILE NAMES A CHANGE AND ITS STEPS as the engine does.
func TestAModuleNamesEachChangeAndStep(t *testing.T) {
	t.Parallel()
	var changes []string
	for _, op := range seataccess.Ops() {
		changes = append(changes, string(op))
	}
	if !slices.Equal(module.Changes, changes) {
		t.Errorf("a file may word the changes %q, and the engine makes %q", module.Changes, changes)
	}
	for _, verb := range module.Verbs {
		if !seataccess.StepVerb(verb).Valid() {
			t.Errorf("a file may draw a step as %q, which is none of the engine's", verb)
		}
	}
}
