package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// sshQuery is the access query of ssh over a company with one server and the CTO on
// none, with the integration on or off. Each has a revision of its own: the engine keeps
// what a connection offers by it, so two on one revision are answered from each other's.
func sshQuery(t *testing.T, on bool) setupapi.AccessQuery {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(strings.NewReplacer("ON", strconv.FormatBool(on), "HOSTKEY", sshHostKey(t)).Replace(`
name: Acme
providers:
  sandbox: {fake: true}
  llm: {zulu: {model: claude-sonnet-5}}
integrations:
  ssh:
    enabled: ON
    provisioning: {certificate_authority: "${SSH_CERTIFICATE_AUTHORITY}"}
    hosts: [{id: web-1, address: web-1.example.com, host_keys: ["HOSTKEY"], users: {read: crewlet-read}}]
roles:
  - {name: CTO, handle: cto, llm: zulu}
`)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	roster, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	return setupapi.AccessQuery{Kind: integration.KindSSH, Company: cfg, Roster: roster, Revision: "ssh on: " + strconv.FormatBool(on)}
}

// A PLAN IS WHAT THE SYNC WOULD DO: an agent's access at a module is set up step by step,
// so turning it on is planned. Its access to servers is the document alone, so that
// promises no step.
//
// Mutation: draw no plan at a connection, or a step for SSH, and a case here fails.
func TestAPlanIsDrawnOnlyWhereTheSyncTakesSteps(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, atDesk("https://desk.example.com", "false"))
	company := e.Company()
	for lane, c := range map[seataccess.Lane]struct {
		query   setupapi.AccessQuery
		handle  string
		want    seataccess.Desired
		planned bool
	}{
		desk: {setupapi.AccessQuery{Kind: "desk", Company: company.Config, Roster: company.Org, Revision: "rev-1"},
			"ada", seataccess.Desired{Enabled: true}, true},
		seataccess.LaneSSH: {sshQuery(t, true), "cto", seataccess.Desired{Enabled: true, Scope: []string{"web-1"}}, false},
	} {
		api := e.SeatAccessAPI(nil)
		plan, err := api.Plan(t.Context(), c.query, seataccess.Draft{
			Seats: map[string]map[seataccess.Lane]seataccess.Desired{c.handle: {lane: c.want}}})
		if err != nil {
			t.Fatalf("%s: plan: %v", lane, err)
		}
		if len(plan.Plans) != 1 || (len(plan.Plans[0].Steps) > 0) != c.planned {
			t.Errorf("%s: turning %s on is planned as %+v, want steps %v", lane, c.handle, plan.Plans, c.planned)
		}
		answer, err := api.Answer(t.Context(), c.query)
		if err != nil {
			t.Fatalf("%s: answer: %v", lane, err)
		}
		for _, seat := range answer.Seats {
			la := seat.Lanes[lane]
			// THE STATUS IS THE ENGINE'S, read off the lane as answered.
			if want := seataccess.StatusOf(answer, la, seat.Departed); la.Status != want {
				t.Errorf("%s: %s reads %q, want %q", lane, seat.Handle, la.Status, want)
			}
		}
	}
}

// AN OFFER THAT COULD NOT BE READ VOUCHES FOR NOTHING, AND IS NEVER KEPT.
//
// While the module's program fails no level is offered, so a turn-on at one asks a step-up,
// whatever its file says of that level. The next to ask is answered by the program, and that
// is kept. SSH switched off needs no vendor, so its offer is whole and kept too.
//
// Mutation: cache what failed, and the program is not asked again.
func TestAFailedOfferReadIsNeverKept(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	fails := errors.New("the robots do not answer")
	(&standInHost{Program: asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
		return map[string]any{}, fails
	}}}).on(e)
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada}]
`, moduletest.Robots)
	kept := func(q setupapi.AccessQuery) bool {
		e.offers.mu.Lock()
		defer e.offers.mu.Unlock()
		last := e.offers.read[q.Kind]
		return last.revision == q.Revision && last.whole
	}
	robots := setupapi.AccessQuery{Kind: "desk", Company: e.Company().Config, Roster: e.Company().Org, Revision: "rev-1"}
	for _, c := range []struct {
		fails  error
		levels int
	}{{fails, 0}, {nil, 3}} {
		fails = c.fails
		offers := e.seatOffers(t.Context(), robots.Kind, robots.Company, robots.Roster, robots.Revision, false)
		if len(offers) != 1 || len(offers[0].Levels) != c.levels || kept(robots) != (c.fails == nil) {
			t.Fatalf("the program failing with %v, the robots offer %+v (kept %t), want %d levels, kept only where read",
				c.fails, offers, kept(robots), c.levels)
		}
		on := seataccess.Desired{Enabled: true, Level: "view"}
		if asks := seataccess.AsksStepUp(offers[0], seataccess.Desired{}, on); asks != (c.fails != nil) {
			t.Errorf("the program failing with %v, a turn-on to view asks a step-up: %t", c.fails, asks)
		}
	}
	off := sshQuery(t, false)
	if offers := e.seatOffers(t.Context(), off.Kind, off.Company, off.Roster, off.Revision, false); len(offers) != 1 || !kept(off) {
		t.Errorf("SSH switched off offers %+v (kept %t), want it kept", offers, kept(off))
	}
}

// THE AGENTS TAB DOES NOT WAIT FOR WHAT THE APP OFFERS: it answers with the agents at once and says
// the offer is being read, exactly while one read of the connection runs. An answer is asked for
// again once it is old, sooner where the app did not give it, and meanwhile it is shown. One
// connection keeps one answer, and another revision ends the read of the last.
//
// Mutation: read the offer as a write does, and the first answer waits; start a read for each
// asking, and the app is asked twice; call a read pending only where nothing was read, and an old
// offer is shown as the current one; store what an ended read found, and it replaces the last.
func TestTheAgentsTabDoesNotWaitForWhatTheAppOffers(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	start := time.Now()
	var (
		asked, ended, later atomic.Int64
		gate                atomic.Pointer[chan struct{}]
		fails               atomic.Bool
		project             atomic.Value
	)
	e.offers.now = func() time.Time { return start.Add(time.Duration(later.Load())) }
	pass := func(d time.Duration) { later.Add(int64(d)) }
	blocked := func() chan struct{} {
		c := make(chan struct{})
		gate.Store(&c)
		return c
	}
	release := blocked()
	fails.Store(true)
	project.Store("alpha")
	(&standInHost{Program: asktest.Program{"options": func(ctx context.Context, _ asktest.Question) (any, error) {
		held := *gate.Load()
		asked.Add(1)
		select {
		case <-held:
		case <-ctx.Done():
			// ENDED, not timed out.
			if errors.Is(ctx.Err(), context.Canceled) {
				ended.Add(1)
			}
			return nil, ctx.Err()
		}
		if fails.Load() {
			return nil, errors.New("the robots do not answer")
		}
		return map[string]any{"scope": map[string]any{"entries": []any{map[string]any{"value": project.Load()}}}}, nil
	}}}).on(e)
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada}]
`, moduletest.Robots)
	api := e.SeatAccessAPI(nil)
	tab := func(revision string, pending bool, projects ...string) {
		t.Helper()
		answer, err := api.Answer(t.Context(), setupapi.AccessQuery{Kind: "desk", Company: e.Company().Config,
			Roster: e.Company().Org, Revision: revision, Shown: true})
		if err != nil || len(answer.Seats) != 1 || len(answer.Options) != 1 {
			t.Fatalf("the tab reads %+v (%v)", answer, err)
		}
		if got := answer.Options[0].Scope; answer.OptionsPending != pending || !slices.Equal(got, projects) {
			t.Errorf("at %s the tab reads pending %t with %v, want %t with %v",
				revision, answer.OptionsPending, got, pending, projects)
		}
	}
	read := func(times int64) {
		t.Helper()
		e.offers.reads.Wait()
		if got := asked.Load(); got != times {
			t.Fatalf("the app was asked %d times, want %d", got, times)
		}
	}

	// A SILENT APP: one read for two tabs, and none again until it is old.
	tab("rev-1", true)
	tab("rev-1", true)
	close(release)
	read(1)
	tab("rev-1", false)
	// A WRITE DOES NOT JUDGE BY AN ANSWER THE APP DID NOT GIVE: it asks.
	e.seatOffers(t.Context(), "desk", e.Company().Config, e.Company().Org, "rev-1", false)
	read(2)
	pass(optionsDeadline - time.Second)
	tab("rev-1", false)
	read(2)
	fails.Store(false)
	pass(time.Second)
	tab("rev-1", true)
	read(3)
	tab("rev-1", false, "alpha")

	// A WHOLE ANSWER stands for its time, then is shown while it is read again.
	pass(optionsTTL - time.Second)
	tab("rev-1", false, "alpha")
	read(3)
	release = blocked()
	project.Store("beta")
	pass(time.Second)
	tab("rev-1", true, "alpha")
	close(release)
	read(4)
	tab("rev-1", false, "beta")

	// ANOTHER REVISION ends the read under way and shows what was last read.
	blocked()
	tab("rev-2", true, "beta")
	eventually(t, "the app is asked at rev-2", func() bool { return asked.Load() == 5 })
	release = blocked()
	tab("rev-3", true, "beta")
	eventually(t, "the read at rev-2 ends", func() bool { return ended.Load() == 1 })
	project.Store("gamma")
	close(release)
	read(6)
	tab("rev-3", false, "gamma")
	for i := range 10 {
		tab(fmt.Sprintf("rev-%d", i+4), true, "gamma")
		read(int64(i + 7))
	}
	if held := len(e.offers.read); held != 1 {
		t.Errorf("ten revisions on, the cache holds %d answers", held)
	}

	// A READ THAT WAS ENDED STORES NOTHING.
	blocked()
	tab("rev-14", true, "gamma")
	e.offers.stop()
	if got := e.offers.read["desk"].revision; got != "rev-13" {
		t.Errorf("an ended read left the answer of %q, want rev-13's", got)
	}
	tab("rev-14", false, "gamma")
}

// A PROGRAM THAT THIS NODE HAS NOT BEGUN WITH IS NO ANSWER of the app's, as in a small node's
// first minutes: the tab goes on saying that it is being read, and each look asks again at
// once, until the app has answered. What it answered then stays while a later read has not
// begun. Mutations: let it stand as a silent app's answer does; let it replace an answer.
func TestTheAgentsTabGoesOnReadingUntilTheProgramHasBegun(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	start := time.Now()
	var later time.Duration // changed only while nothing reads
	e.offers.now = func() time.Time { return start.Add(later) }
	var asked, busy atomic.Int64
	busy.Store(2)
	(&standInHost{Program: asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
		asked.Add(1)
		if busy.Add(-1) >= 0 {
			return nil, &host.RunError{Module: "robots", Reason: host.NotReady, Why: "it has not begun", Err: context.DeadlineExceeded}
		}
		return map[string]any{"scope": map[string]any{"entries": []any{map[string]any{"value": "alpha"}}}}, nil
	}}}).on(e)
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada}]
`, moduletest.Robots)
	api := e.SeatAccessAPI(nil)
	look := func(when string, pending bool, projects ...string) {
		t.Helper()
		answer, err := api.Answer(t.Context(), setupapi.AccessQuery{Kind: "desk", Company: e.Company().Config,
			Roster: e.Company().Org, Revision: "rev-1", Shown: true})
		if err != nil || len(answer.Options) != 1 {
			t.Fatalf("%s the tab reads %+v (%v)", when, answer, err)
		}
		if got := answer.Options[0].Scope; answer.OptionsPending != pending || !slices.Equal(got, projects) {
			t.Errorf("%s it reads pending %t with %v, want %t with %v", when, answer.OptionsPending, got, pending, projects)
		}
		e.offers.reads.Wait()
	}

	look("at first", true)
	look("with a program that had not begun", true)
	look("with one that had not begun twice", true)
	look("once the app has answered", false, "alpha")

	later = optionsTTL
	busy.Store(1)
	look("with an old answer", true, "alpha")
	look("with a read of it that had not begun", true, "alpha")
	look("once it is read again", false, "alpha")
	if got := asked.Load(); got != 5 {
		t.Errorf("the program was asked %d times, want 5", got)
	}
}

// asAgents is a module that looks as the agents whose accounts can be used, with Ada and Ben on
// there, at whose accounts nothing is known yet. Each sees a project of their own.
func asAgents(t *testing.T, answered func(ctx context.Context) error) *Engine {
	t.Helper()
	e := connectedEngine(t, "")
	t.Cleanup(e.offers.stop)
	start := time.Now()
	e.offers.now = func() time.Time { return start } // nothing grows old by itself
	(&standInHost{Program: asktest.Program{"options": func(ctx context.Context, q asktest.Question) (any, error) {
		var as ask.OptionsQuestion
		if err := q.Into(&as); err != nil {
			return nil, err
		}
		var sees []any
		for _, a := range as.Agents {
			sees = append(sees, map[string]any{"value": "of-" + a.Handle})
		}
		if err := answered(ctx); err != nil {
			return nil, err
		}
		return map[string]any{"scope": map[string]any{"entries": sees}}, nil
	}}}).on(e)
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true, level: view}}}
  - {name: Ben, integrations: {desk: {enabled: true, level: view}}}
`, strings.Replace(moduletest.Robots, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1))
	e.refreshParties(t.Context(), e.Company())
	return e
}

// accountRecord is what a sync writes of an agent that it finds at desk by id, on there or not.
func accountRecord(handle, id string, on bool) seataccess.Record {
	return seataccess.Record{Kind: integration.Kind(desk), Handle: handle, Account: &seataccess.Account{ID: id, Name: handle},
		Lanes: map[seataccess.Lane]seataccess.LaneRecord{desk: {Observed: seataccess.Observed{Exists: true, Enabled: on}}}}
}

// WHAT A MODULE LISTS AS THE AGENTS IS JUDGED ONLY WHILE THEIR ACCOUNTS ARE THOSE IT LOOKED AS,
// though the revision stays: once an agent's is known, comes on or goes, it is asked again. Not
// where a sync says the same or another connection's account changes, nor while the connection is
// leaving. An answer that was on its way when an account changed is not kept, nor put in place of
// one read since.
//
// Mutation: judge by the last offer whoever the agents are; make every connection's old; note
// the accounts as the read ends; or ask one that is leaving.
func TestAnOfferIsJudgedByOnlyWhileTheAgentsAccountsStand(t *testing.T) {
	t.Parallel()
	var asked int
	var meanwhile func()
	e := asAgents(t, func(context.Context) error {
		asked++
		if now := meanwhile; now != nil {
			meanwhile = nil
			now()
		}
		return nil
	})
	e.notify.accounts = notify.Accounts{} // read, and nobody has one
	e.refreshParties(t.Context(), e.Company())
	finds := func(kind, handle, id string, on bool) {
		t.Helper()
		u := coord.SeatAccessUpdate{Kind: kind, Handle: handle}
		if id != "" {
			value, err := json.Marshal(accountRecord(handle, id, on))
			if err != nil {
				t.Fatal(err)
			}
			u.Value = value
		}
		account, held, err := signedInAs(u)
		if err != nil {
			t.Fatal(err)
		}
		e.accountChanged(t.Context(), u, account, held)
	}
	look := func(leaving bool) seataccess.Options {
		t.Helper()
		offers := e.seatOffers(t.Context(), integration.Kind(desk), e.Company().Config, e.Company().Org, "rev-1", leaving)
		if len(offers) != 1 {
			t.Fatalf("the robots offer %+v", offers)
		}
		return offers[0]
	}
	for _, step := range []struct {
		name              string
		change, meanwhile func()
		leaving           bool
		want              []string
		asked             int
	}{
		{name: "nobody is known"},
		{name: "Ada's account waits for a person", change: func() { finds("desk", "ada", "R-1", false) }},
		{name: "hers comes on", change: func() { finds("desk", "ada", "R-1", true) }, want: []string{"of-ada"}, asked: 1},
		{name: "a sync says the same", change: func() { finds("desk", "ada", "R-1", true) }, want: []string{"of-ada"}, asked: 1},
		{name: "another connection's changes", change: func() { finds("desk_eu", "ben", "R-9", true) }, want: []string{"of-ada"}, asked: 1},
		{name: "it is leaving as Ben's comes on", change: func() { finds("desk", "ben", "R-2", true) }, leaving: true, want: []string{"of-ada"}, asked: 1},
		{name: "it stays after all", want: []string{"of-ada", "of-ben"}, asked: 2},
		{name: "Ada has another, and Ben's goes while the module answers, which somebody sees first",
			change:    func() { finds("desk", "ada", "R-3", true) },
			meanwhile: func() { finds("desk", "ben", "", false); look(false) }, want: []string{"of-ada", "of-ben"}, asked: 4},
		{name: "what was read since stands", want: []string{"of-ada"}, asked: 4},
		{name: "Ben's is back while the module answers", change: func() { finds("desk", "ada", "R-4", true) },
			meanwhile: func() { finds("desk", "ben", "R-2", true) }, want: []string{"of-ada"}, asked: 5},
		{name: "after that", want: []string{"of-ada", "of-ben"}, asked: 6},
	} {
		if step.change != nil {
			step.change()
		}
		meanwhile = step.meanwhile
		if got := look(step.leaving); !slices.Equal(got.Scope, step.want) || asked != step.asked || (got.ScopeUnlisted == "") != (step.want != nil) {
			t.Errorf("%s: it lists %q (%q) and the module was asked %d times, want %q and %d", step.name,
				got.Scope, got.ScopeUnlisted, asked, step.want, step.asked)
		}
	}
}

// THE AGENTS TAB ASKS AGAIN AT ONCE when a sync's record of an agent reaches this node, on the
// revision it was saved at, and shows the last offer until the app has answered: the second agent's
// projects are there to pick once the first is on. A read under way is ended, for it looks as who
// the agents were. What a node reads of the ledger as it starts counts as a change too.
//
// Mutation: tell the offers of no change, or not of the watch's first answer; let the read under
// way go on; or show nothing while the next one runs.
func TestTheAgentsTabAsksAgainOnceAnAccountChanges(t *testing.T) {
	t.Parallel()
	var asked, ended atomic.Int64
	var gate atomic.Pointer[chan struct{}]
	hold := func() chan struct{} {
		c := make(chan struct{})
		gate.Store(&c)
		return c
	}
	close(hold())
	e := asAgents(t, func(ctx context.Context) error {
		held := *gate.Load()
		asked.Add(1)
		select {
		case <-held:
			return nil
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) { // not at its own deadline
				ended.Add(1)
			}
			return ctx.Err()
		}
	})
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	finds := func(handle, id string) {
		t.Helper()
		if err := ledger.Put(t.Context(), accountRecord(handle, id, true)); err != nil {
			t.Fatal(err)
		}
	}
	known := func(handle, id string) {
		t.Helper()
		waitFor(t, handle+" to be known here as "+id, func() bool {
			e.notify.rebuilding.Lock() // held until the offers were told
			defer e.notify.rebuilding.Unlock()
			return slices.Equal(e.notify.accounts["desk"][handle].IDs, []string{id})
		})
	}
	api := e.SeatAccessAPI(nil)
	tab := func(pending bool, projects ...string) {
		t.Helper()
		answer, err := api.Answer(t.Context(), setupapi.AccessQuery{Kind: integration.Kind(desk), Company: e.Company().Config,
			Roster: e.Company().Org, Revision: "rev-1", Shown: true})
		if err != nil || len(answer.Options) != 1 {
			t.Fatalf("the tab reads %+v (%v)", answer, err)
		}
		if got := answer.Options[0].Scope; answer.OptionsPending != pending || !slices.Equal(got, projects) {
			t.Errorf("the tab reads pending %t with %v, want %t with %v", answer.OptionsPending, got, pending, projects)
		}
	}

	// BEFORE THE LEDGER IS READ here, nobody can be looked as.
	finds("ada", "R-1")
	tab(true)
	e.offers.reads.Wait()
	tab(false)
	e.startModuleAccounts(t.Context())
	t.Cleanup(e.stopModuleAccounts)
	known("ada", "R-1")
	tab(true)
	e.offers.reads.Wait()
	tab(false, "of-ada")

	// THE NEXT AGENT, and one more change while the app is asked as the two.
	hold()
	finds("ben", "R-2")
	known("ben", "R-2")
	tab(true, "of-ada")
	waitFor(t, "the app to be asked as both", func() bool { return asked.Load() == 2 })
	finds("ada", "R-3")
	known("ada", "R-3")
	waitFor(t, "that read to end", func() bool { return ended.Load() == 1 })
	close(hold())
	tab(true, "of-ada")
	e.offers.reads.Wait()
	tab(false, "of-ada", "of-ben")
	if got := asked.Load(); got != 3 {
		t.Errorf("the app was asked %d times, want 3", got)
	}
}

// AN APP THAT DOES NOT ANSWER LEAVES NO ID TO READ: its agents' levels and what they work in
// have the names that the last sync recorded, or that the module's own file has, and nothing is
// offered by them. What this node keeps of the app's own answers is not touched by it.
//
// Mutation: answer the tab with the offer as it was read, and the ids are all it has.
func TestASilentAppIsReadByTheNamesKnownLast(t *testing.T) {
	t.Parallel()
	before, rest, _ := strings.Cut(moduletest.Robots, "    levels:\n")
	_, after, _ := strings.Cut(rest, "    scope:")
	listed := before + "    levels: program\n    scope:" + after
	for name, tc := range map[string]struct {
		module, level string
		words         *seataccess.GrantWords
		grant, scope  string
	}{
		"the program's level": {listed, "r7", &seataccess.GrantWords{Level: &seataccess.Level{ID: "r7", Name: "Release manager"},
			ScopeNames: map[string]string{"p1": "Storefront"}}, "Release manager", "Storefront"},
		"the file's level, never synced": {moduletest.Robots, "build", nil, "Build", "p1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := connectedEngine(t, "")
			(&standInHost{Program: asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
				return nil, errors.New("the robots do not answer")
			}}}).on(e)
			runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, level: `+tc.level+`, scope: [p1]}}}]
`, tc.module)
			ledger, err := e.SeatAccessLedger()
			if err != nil {
				t.Fatal(err)
			}
			if err := ledger.Put(t.Context(), seataccess.Record{Kind: "desk", Handle: "ada", Name: "Ada",
				Lanes: map[seataccess.Lane]seataccess.LaneRecord{desk: {Words: tc.words}}}); err != nil {
				t.Fatal(err)
			}
			q := setupapi.AccessQuery{Kind: "desk", Company: e.Company().Config, Roster: e.Company().Org, Revision: "rev-1"}
			answer, err := e.SeatAccessAPI(nil).Answer(t.Context(), q)
			if err != nil {
				t.Fatal(err)
			}
			row, ok := seataccess.RowOf(answer, "ada", desk)
			if !ok || row.Grant != tc.grant || row.Scope != tc.scope {
				t.Errorf("her row reads %q for %q, want %q for %q", row.Grant, row.Scope, tc.grant, tc.scope)
			}
			// THE FORMS' WORDS HAVE THE SAME NAMES, and wait for no app.
			named, err := e.SeatAccessAPI(nil).LastNamed(t.Context(), q.Company, q.Kind)
			if level, scope := named.LevelName(tc.level), named.ScopeName("p1"); err != nil || level != tc.grant || scope != tc.scope {
				t.Errorf("a form reads %q for %q (%v), want %q for %q", level, scope, err, tc.grant, tc.scope)
			}
			if offer := answer.Options[0]; len(offer.Levels) != 0 || len(offer.Scope) != 0 {
				t.Errorf("a silent app offers %+v and %v", offer.Levels, offer.Scope)
			}
			for _, o := range e.seatOffers(t.Context(), q.Kind, q.Company, q.Roster, q.Revision, true) {
				if len(o.UnlistedLevels) != 0 || len(o.ScopeNames) != 0 {
					t.Errorf("what is kept of the app's own answer has %+v and %v in it", o.UnlistedLevels, o.ScopeNames)
				}
			}
		})
	}
}

// AN APP THAT IS BEING DISCONNECTED IS NOT ASKED WHAT IT OFFERS, since one that never answers
// would hold back the word that it is leaving. What it said last stands, however old it is.
//
// Mutation: ask it all the same, and the answer waits; keep to the cache's time, and the levels go.
func TestAnAppThatIsLeavingIsNotAsked(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	var asked atomic.Int32
	(&standInHost{Program: asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
		asked.Add(1)
		return map[string]any{}, nil
	}}}).on(e)
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada}]
`, moduletest.Robots)
	levels := func(revision string, leaving bool) int {
		t.Helper()
		offers := e.seatOffers(t.Context(), "desk", e.Company().Config, e.Company().Org, revision, leaving)
		if len(offers) != 1 {
			t.Fatalf("the robots offer %+v", offers)
		}
		return len(offers[0].Levels)
	}
	if got := levels("rev-1", true); got != 0 || asked.Load() != 0 {
		t.Errorf("leaving and never read, it offers %d levels and was asked %d times", got, asked.Load())
	}
	if got := levels("rev-1", false); got != 3 || asked.Load() != 1 {
		t.Fatalf("connected, it offers %d levels and was asked %d times", got, asked.Load())
	}
	e.offers.mu.Lock()
	kept := e.offers.read["desk"]
	kept.at = kept.at.Add(-2 * optionsTTL)
	e.offers.read["desk"] = kept
	e.offers.mu.Unlock()
	if got := levels("rev-1", true); got != 3 || asked.Load() != 1 {
		t.Errorf("leaving, it offers %d levels and was asked %d times, want what it said last", got, asked.Load())
	}
	if got := levels("rev-1", false); got != 3 || asked.Load() != 2 {
		t.Errorf("connected again, it offers %d levels and was asked %d times, want it asked anew", got, asked.Load())
	}

	// THE ANSWER'S OWN WORD OF IT DECIDES, by the fleet's status.
	store, err := e.IntegrationStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordPass(t.Context(), integration.AskTeardown(integration.State{}, "desk", false, iam.Actor{})); err != nil {
		t.Fatal(err)
	}
	answer, err := e.SeatAccessAPI(nil).Answer(t.Context(), setupapi.AccessQuery{Kind: "desk",
		Company: e.Company().Config, Roster: e.Company().Org, Revision: "rev-2"})
	if err != nil || !answer.Disconnecting || len(answer.Options) != 1 || asked.Load() != 2 {
		t.Errorf("while it is disconnected the tab reads %+v (%v), and the app was asked %d times", answer, err, asked.Load())
	}
}

// AN AGENT THAT IS ON AT SSH HAS NO ACCESS WHILE THE COMPANY HAS SSH OFF, or without the key
// the engine signs with: its row says what it waits for and offers no tool, whatever the
// last sync recorded of it. Connected again, it reads as working with nothing to sync.
//
// Mutation: leave the integration out of the status or of the tool, and a case fails.
func TestAnAgentWaitsForSSHToBeConnected(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://desk.example.com")
	on := seataccess.Desired{Enabled: true, Level: config.SSHLevelRead, Scope: []string{"web-1"}}
	query := func(ssh func(*config.Company)) setupapi.AccessQuery {
		q := sshQuery(t, true)
		if err := seataccess.SetDesired(&q.Company.Roles[0], seataccess.LaneSSH, on); err != nil {
			t.Fatal(err)
		}
		ssh(q.Company)
		return q
	}
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Put(t.Context(), seataccess.Record{Kind: integration.KindSSH, Handle: "cto", Name: "CTO",
		Lanes: map[seataccess.Lane]seataccess.LaneRecord{seataccess.LaneSSH: {
			Observed: seataccess.Observed{Exists: true, Enabled: true, Level: on.Level, Scope: on.Scope},
			Sync:     &seataccess.SyncResult{Outcome: seataccess.OutcomeOK}}}}); err != nil {
		t.Fatal(err)
	}
	const waits = "Waiting for SSH to be connected"
	for name, c := range map[string]struct {
		ssh   func(*config.Company)
		label string
		tool  seataccess.ToolState
	}{
		"connected":     {func(*config.Company) {}, "In sync", seataccess.ToolBuiltin},
		"switched off":  {func(c *config.Company) { c.Integrations.SSH.Enabled = false }, waits, seataccess.ToolOff},
		"without a key": {func(c *config.Company) { c.Integrations.SSH.Provisioning = nil }, waits, seataccess.ToolOff},
		"never set up":  {func(c *config.Company) { c.Integrations.SSH = nil }, waits, seataccess.ToolOff},
	} {
		answer, err := e.SeatAccessAPI(nil).Answer(t.Context(), query(c.ssh))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		row := answer.Seats[0].Lanes[seataccess.LaneSSH]
		if row.StatusLabel != c.label || row.Tool != c.tool || len(row.Plan) != 0 {
			t.Errorf("%s: the row reads %q with its tools %s and steps %v, want %q, %s and none",
				name, row.StatusLabel, row.Tool, row.Plan, c.label, c.tool)
		}
		// AS THE ASSISTANT READS IT, from the same answer.
		if view, _ := seataccess.RowOf(answer, "cto", seataccess.LaneSSH); view.StatusLabel != c.label {
			t.Errorf("%s: the assistant reads %q, want %q", name, view.StatusLabel, c.label)
		}
	}
}

// AN AGENT IS TURNING OFF WHILE ITS INTEGRATION IS BEING DISCONNECTED, as the fleet's status of
// it says, and the assistant is told why. A status left over once the company is no longer
// connected there says nothing.
//
// Mutation: take the answer's Disconnecting from anything but the status, and a case fails.
func TestAnAgentIsTurningOffDuringADisconnect(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://desk.example.com")
	q := sshQuery(t, true)
	if err := seataccess.SetDesired(&q.Company.Roles[0], seataccess.LaneSSH,
		seataccess.Desired{Enabled: true, Level: config.SSHLevelRead, Scope: []string{"web-1"}}); err != nil {
		t.Fatal(err)
	}
	store, err := e.IntegrationStore()
	if err != nil {
		t.Fatal(err)
	}
	reads := func(when string, leaving bool, label, reason string) {
		t.Helper()
		answer, err := e.SeatAccessAPI(nil).Answer(t.Context(), q)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		view, _ := seataccess.RowOf(answer, "cto", seataccess.LaneSSH)
		if answer.Disconnecting != leaving || view.StatusLabel != label || view.Reason != reason {
			t.Errorf("%s: disconnecting %t, and the row reads %q for %q; want %t, %q for %q", when,
				answer.Disconnecting, view.StatusLabel, view.Reason, leaving, label, reason)
		}
	}
	if err := store.RecordPass(t.Context(), integration.AskTeardown(integration.State{}, integration.KindSSH, false,
		iam.Actor{})); err != nil {
		t.Fatal(err)
	}
	reads("during it", true, "Turning off", "Crewlet is disconnecting SSH.")
	q.Company.Integrations.SSH = nil
	reads("with its status left over", false, "Waiting for SSH to be connected", "")
}

// A VENDOR'S ANSWER KEEPS THE CATALOG'S FACTS and marks a scoped lane's scope
// read, so an empty list means none, not unread. Mutation: take the vendor's
// answer whole, and a scoped lane reads as unscoped and unread.
func TestALiveOfferKeepsTheCatalogsFactsAndMarksItsScopeRead(t *testing.T) {
	t.Parallel()
	base := seataccess.Options{Lane: seataccess.LaneSSH, Rotatable: true, Scoped: true, ScopeRequired: true}
	live := liveOffer(base, seataccess.Options{Lane: seataccess.LaneSSH, Live: true,
		Scope: []string{"web-1"}, ScopeNames: map[string]string{"web-1": "Web 1"}})
	if !live.Rotatable || !live.Scoped || !live.ScopeRequired || !live.ScopeLive || !live.Live ||
		len(live.Scope) != 1 || live.ScopeNames["web-1"] != "Web 1" {
		t.Fatalf("live offer = %+v", live)
	}
	unscoped := liveOffer(seataccess.Options{Lane: "desk"}, seataccess.Options{Lane: "desk", Live: true})
	if unscoped.Scoped || unscoped.ScopeLive {
		t.Errorf("an unscoped lane = %+v, want neither scoped nor read", unscoped)
	}
	// THE VENDOR'S PAGE IS THE VENDOR'S, beside what the catalog keeps.
	const page = "https://admin.example.com/apps"
	paged := liveOffer(seataccess.Options{Lane: "desk", Rotatable: true},
		seataccess.Options{Lane: "desk", ActionURL: page})
	if !paged.Rotatable || paged.ActionURL != page {
		t.Errorf("a live offer with a page = %+v, want it rotatable with its page", paged)
	}
}
