package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const (
	console   = "https://console.robots.example.com"
	wayBack   = "https://crewlet.example.com/trips/desk"
	tripState = "the_state-of-a-trip.0123456789"
)

// approvals is the robots' vendor where a person makes each agent's robot and approves
// it, and a program that sends them there. A robot is off until it is approved.
type approvals struct {
	*works
	asked []ask.TripBackQuestion
}

func newApprovals(t *testing.T) *approvals {
	t.Helper()
	w := &approvals{works: newWorks(t)}
	w.definition = moduletest.Visits()
	w.addresses = func(string) ask.Addresses { return ask.Addresses{Back: wayBack} }
	w.program["change"] = w.waits
	w.program["trip"] = w.leads
	w.program["trip_back"] = w.lands
	return w
}

// waits has a create wait for whichever trip is next.
func (w *approvals) waits(ctx context.Context, q asktest.Question) (any, error) {
	var asked ask.ChangeQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	if asked.Change != string(seataccess.OpCreate) && asked.Change != string(seataccess.OpMint) {
		return w.change(ctx, q)
	}
	w.changes = append(w.changes, fmt.Sprintf("%s %s %d/%d", asked.Agent.Handle, asked.Change, asked.Step+1, asked.Steps))
	next := "create"
	if asked.Agent.Settings["token"] == true && asked.Change == string(seataccess.OpCreate) {
		next = "approve"
	}
	return &ask.ChangeAnswer{Waits: &ask.Waits{For: "Its robot has to be there", Trip: next}}, nil
}

// leads sends a person to the console, with the state that brings them back.
func (w *approvals) leads(_ context.Context, q asktest.Question) (any, error) {
	var asked ask.TripQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	return &ask.TripAnswer{Open: console + "/" + asked.Trip + "?for=" + asked.Agent.Handle + "&state=" + asked.State}, nil
}

// lands makes a token for the robot that somebody made, and nothing once it is approved.
func (w *approvals) lands(ctx context.Context, q asktest.Question) (any, error) {
	var asked ask.TripBackQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	w.asked = append(w.asked, asked)
	if asked.Trip == "approve" {
		return &ask.TripBackAnswer{}, nil
	}
	got, err := q.Post(ctx, "https://api.robots.example.com/v1/robots/"+asked.Query["robot"]+"/tokens", "company",
		map[string]any{}, map[string]string{"agent.token": "token"})
	switch {
	case err != nil:
		return nil, err
	case got.Unkept != "":
		return nil, errors.New("its token was not kept: " + got.Unkept)
	case strings.Contains(got.Body, "secret-of-"):
		return nil, errors.New("the program reads the token: " + got.Body)
	}
	return &ask.TripBackAnswer{Then: "approve"}, nil
}

// trip is ada's of that name, for a company with these agents.
func (w *approvals) trip(name string, roles ...string) (*connection.Connection, connection.Reads, connection.Trip) {
	w.t.Helper()
	in := w.input(w.company(roles...))
	c, err := connection.Of(in.Open.Config, "desk")
	if err != nil {
		w.t.Fatal(err)
	}
	t := connection.Trip{Name: name, Agent: seataccess.SeatRef{Handle: "ada", Name: "Ada"}, Fleet: fleettime.New(nil, nil)}
	if rec, held := w.ledger.Record("desk", "ada"); held {
		t.Record = &rec
	}
	return c, in.Open.Reads.(connection.Reads), t
}

// back has ada's trip end, with what the vendor put into the address.
func (w *approvals) back(name string, query url.Values) (connection.Landed, error) {
	w.t.Helper()
	c, reads, t := w.trip(name, robotAda)
	return c.CameBack(w.t.Context(), reads, w.sealed, t, query, signedIn)
}

// signedIn is whoever set out, who is still let in.
func signedIn(context.Context) error { return nil }

// after is the sync that follows a trip.
func (w *approvals) after(landed connection.Landed) {
	w.t.Helper()
	in := w.input(w.company(robotAda))
	in.Asks = map[string]seataccess.Ask{"ada": {Back: true, Brought: landed.Brought}}
	in.Handles = []string{"ada"}
	w.run(in)
}

// A PERSON MAKES AN AGENT'S ACCOUNT ON TWO TRIPS: each step that waits for one shows its
// button, the program is told whom it is for, what the first brings is sealed before the
// program reads on, and the sync after the second finds an account of the engine's own.
func TestAPersonMakesAnAgentsAccountOnTwoTrips(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	waits := func(trip, label string) {
		t.Helper()
		rec, _ := w.ledger.Record("desk", "ada")
		failed := rec.Lanes["desk"].Sync.Error
		if failed == nil || failed.Trip == nil || *failed.Trip != (seataccess.Trip{Name: trip, Label: label}) || failed.ActionURL != "" {
			t.Fatalf("the agent's row has %+v, want the button of %s", failed, trip)
		}
		if rec.Held() || rec.Credential != nil {
			t.Errorf("before it is approved the ledger has %+v and %+v", rec.Account, rec.Credential)
		}
	}
	w.sync(robotAda)
	w.did("ada", "waiting: Its robot has to be there", "ada create 1/2")
	waits("create", "Create the robot at Acme")

	c, reads, trip := w.trip("create", robotAda)
	way, err := c.SetOut(t.Context(), reads, trip, tripState)
	if err != nil || way.Open != console+"/create?for=ada&state="+tripState {
		t.Fatalf("they set out to %+v: %v", way, err)
	}

	// THE PERSON MAKES IT, and the vendor sends them back with which it is.
	w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada"})
	landed, err := w.back("create", url.Values{"state": {tripState}, "robot": {"rob-7"}})
	if err != nil || landed != (connection.Landed{Then: "approve", Brought: true}) {
		t.Fatalf("the first trip ends with %+v: %v", landed, err)
	}
	got := w.asked[0]
	if got.Agent.Handle != "ada" || !got.Agent.On || got.Agent.Level != "build" || len(got.Agent.Grants) != 1 || got.Back != wayBack ||
		len(got.Query) != 1 || got.Query["robot"] != "rob-7" {
		t.Errorf("the program is told %+v", got)
	}
	if held, _ := w.sealed.Held(robotToken); held != "secret-of-tok-1" {
		t.Errorf("sealed for it is %q", held)
	}
	w.robots[0].For = "" // which the vendor does not show before it is approved
	w.after(landed)
	w.did("ada", "waiting: Its robot has to be there", "ada create 1/2")
	waits("approve", "Approve the robot at Acme")

	w.robots[0].For, w.robots[0].On, w.robots[0].Access = "ada", true, got.Agent.Access
	if landed, err = w.back("approve", url.Values{"state": {tripState}}); err != nil || landed != (connection.Landed{}) {
		t.Fatalf("the second trip ends with %+v: %v", landed, err)
	}
	w.after(landed)
	w.did("ada", "ok")
	rec, _ := w.ledger.Record("desk", "ada")
	if rec.Account == nil || rec.Account.ID != "rob-7" || rec.Account.Adopted || !rec.Tried.IsZero() {
		t.Errorf("the ledger has the account as %+v, tried %s", rec.Account, rec.Tried)
	}
	if cred := rec.Credential; cred == nil || cred.Variable != robotToken || cred.MintedAt.IsZero() || cred.Source != seataccess.CredentialMinted {
		t.Errorf("the ledger has its credential as %+v", cred)
	}
}

// AN AGENT THAT WAS TURNED OFF BETWEEN TWO TRIPS has made what nobody else takes away.
func TestWhatATripMadeIsFoundForAnAgentThatIsOffByNow(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.sync(robotAda)
	w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada", On: true})
	landed, err := w.back("create", url.Values{"robot": {"rob-7"}})
	if err != nil {
		t.Fatal(err)
	}
	in := w.input(w.company(robotAdaOff))
	in.Asks = map[string]seataccess.Ask{"ada": {Back: true, Brought: landed.Brought}}
	w.run(in)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
	if _, held := w.sealed.Held(robotToken); held || w.robots[0].On {
		t.Errorf("the robot is left as %+v, its token held: %t", w.robots[0], held)
	}
}

// A TRIP FOR A NEW CREDENTIAL takes the old one's place in the ledger too, whose id is of
// a token that is not the agent's any more.
func TestATripBringsAnAgentItsNextCredential(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.program["change"] = w.change
	w.sync(robotAda)
	before, _ := w.ledger.Record("desk", "ada")
	if before.Credential == nil || before.Credential.ID != "tok-2" {
		t.Fatalf("the ledger has %+v", before.Credential)
	}
	w.program["change"] = w.waits
	w.robots[0].Tokens = nil // somebody deleted it
	w.sync(robotAda)
	w.did("ada", "waiting: Its robot has to be there", "ada mint 1/1")

	landed, err := w.back("create", url.Values{"robot": {w.robots[0].ID}})
	if err != nil || !landed.Brought {
		t.Fatalf("%+v, %v", landed, err)
	}
	w.after(landed)
	w.did("ada", "ok")
	rec, _ := w.ledger.Record("desk", "ada")
	if held, _ := w.sealed.Held(robotToken); held != "secret-of-tok-3" || rec.Credential == nil || rec.Credential.ID != "" ||
		rec.Credential.MintedAt.IsZero() || rec.Account.ID != before.Account.ID {
		t.Errorf("sealed is %q, and the ledger has %+v for %+v", held, rec.Credential, rec.Account)
	}
}

// WHAT IS REFUSED CHANGES NOTHING, since what the trip brought may be another agent's: what
// was sealed before is sealed again, and where nothing was, nothing is.
func TestATripThatIsRefusedLeavesWhatStood(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]string{"nothing": "", "a token": "the-one-before"} {
		w := newApprovals(t)
		if before != "" {
			if err := w.sealed.Record(t.Context(), robotToken, before); err != nil {
				t.Fatal(err)
			}
		}
		w.robots = append(w.robots, &robot{ID: "rob-8", For: "bob"})
		var stood string
		w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
			if _, err := w.lands(ctx, q); err != nil {
				return nil, err
			}
			stood, _ = w.sealed.Held(robotToken)
			return &ask.TripBackAnswer{Refused: &ask.Refused{Said: "That is Bob's robot", Remedy: "Approve Ada's", URL: console + "/robots"}}, nil
		}
		landed, err := w.back("create", url.Values{"robot": {"rob-8"}})
		refusal, ok := seataccess.RefusalOf(err)
		if !ok || refusal.Said != "That is Bob's robot" || refusal.Remedy != "Approve Ada's" || refusal.ActionURL != console+"/robots" ||
			landed != (connection.Landed{}) {
			t.Errorf("over %s: the trip ends with %+v and %v", name, landed, err)
		}
		if held, there := w.sealed.Held(robotToken); held != before || there != (before != "") {
			t.Errorf("over %s: sealed is %q afterwards", name, held)
		}
		if stood != "secret-of-tok-1" {
			t.Errorf("over %s: the test sealed %q in between, and so shows nothing", name, stood)
		}
	}
}

// WHAT ANOTHER HAS SEALED SINCE STAYS as a trip is refused: two people may be at the vendor for
// one agent, and what the other one brought is no part of this trip. Of two values that a trip
// brings under one name neither is left.
//
// Mutations: put back what stood there first whatever stands there now; put back in the order
// they were sealed in.
func TestARefusedTripLeavesWhatAnotherHasSealedSince(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		brings, after int // how many it brings, and after which the other one lands, 0 for never
		want          string
	}{
		"after the one":   {1, 1, "the-other's"},
		"between the two": {2, 1, "the-other's"},
		"after both":      {2, 2, "the-other's"},
		"never":           {2, 0, "the-one-before"},
	} {
		w := newApprovals(t)
		if err := w.sealed.Record(t.Context(), robotToken, "the-one-before"); err != nil {
			t.Fatal(err)
		}
		w.robots = append(w.robots, &robot{ID: "rob-8", For: "bob"})
		w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
			for i := range c.brings {
				if _, err := w.lands(ctx, q); err != nil {
					return nil, err
				}
				if i+1 == c.after {
					if err := w.sealed.Record(ctx, robotToken, "the-other's"); err != nil {
						return nil, err
					}
				}
			}
			return &ask.TripBackAnswer{Refused: &ask.Refused{Said: "That is Bob's robot"}}, nil
		}
		_, err := w.back("create", url.Values{"robot": {"rob-8"}})
		if held, _ := w.sealed.Held(robotToken); held != c.want {
			t.Errorf("%s: sealed is %q, want %q", name, held, c.want)
		}
		if _, refused := seataccess.RefusalOf(err); !refused {
			t.Errorf("%s: the trip ends with %v", name, err)
		}
	}
}

// WHOEVER IS SIGNED OUT WHILE THE PROGRAM IS AT WORK LEAVES NOTHING BEHIND, neither what it
// brings then nor what it had brought before, and the same where nobody can tell whether they
// are. What stood stands again, and the program's own word on the trip counts for nothing.
//
// Mutations: ask nothing; ask once, before the first; leave what was kept until then; take the
// program's word for it.
func TestATripKeepsNothingOnceWhoeverSetOutIsSignedOut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		keeps int // how many of the two it brings are kept before they are out
		says  error
	}{
		"before the first":     {0, errors.New("their session has ended")},
		"between the two":      {1, errors.New("their session has ended")},
		"nobody can tell then": {1, errors.New("nobody can tell")},
		"never":                {keeps: 2},
	} {
		w := newApprovals(t)
		if err := w.sealed.Record(t.Context(), robotToken, "the-one-before"); err != nil {
			t.Fatal(err)
		}
		w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada"})
		w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
			for range 2 {
				if _, err := q.Post(ctx, "https://api.robots.example.com/v1/robots/rob-7/tokens", "company", map[string]any{},
					map[string]string{"agent.token": "token"}); err != nil {
					return nil, err
				}
			}
			return &ask.TripBackAnswer{Then: "approve"}, nil
		}
		asked := 0
		at, reads, trip := w.trip("create", robotAda)
		landed, err := at.CameBack(t.Context(), reads, w.sealed, trip, nil, func(context.Context) error {
			if asked++; asked > c.keeps {
				return c.says
			}
			return nil
		})
		held, _ := w.sealed.Held(robotToken)
		refusal, refused := seataccess.RefusalOf(err)
		switch {
		case c.says == nil && (err != nil || landed != connection.Landed{Then: "approve", Brought: true} || held != "secret-of-tok-2" || asked != 2):
			t.Errorf("%s: they land with %+v and %v, sealed is %q, asked %d times", name, landed, err, held, asked)
		case c.says != nil && (!refused || refusal.Said != c.says.Error() || landed != connection.Landed{} || held != "the-one-before"):
			t.Errorf("%s: they land with %+v and %v, and sealed is %q", name, landed, err, held)
		}
	}
}

// A TRIP MAY FIND WHAT IS THE COMPANY'S TOO, such as who owns the account there. That is
// sealed as the company's, and it isn't what the agent signs in with. A refusal takes it back
// as it does the agent's.
func TestATripKeepsTheCompanysApartFromTheAgents(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*ask.Refused{"done": nil, "refused": {Said: "That is another company's robot"}} {
		w := newApprovals(t)
		const check = "  check: {by: program}\n"
		if strings.Count(w.definition, check) != 1 {
			t.Fatalf("the definition has %q %d times", check, strings.Count(w.definition, check))
		}
		w.definition = strings.Replace(w.definition, check, check+"  keeps:\n    token: {label: Owner's token, secret: true, by: program}\n", 1)
		w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada"})
		w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
			got, err := q.Post(ctx, "https://api.robots.example.com/v1/robots/rob-7/tokens", "company", map[string]any{},
				map[string]string{"company.token": "token"})
			if err == nil && got.Unkept != "" {
				err = errors.New("it was not kept: " + got.Unkept)
			}
			return &ask.TripBackAnswer{Refused: refused}, err
		}
		landed, err := w.back("create", nil)
		if _, no := seataccess.RefusalOf(err); no != (refused != nil) || err != nil && !no || landed != (connection.Landed{}) {
			t.Errorf("%s: the trip ends with %+v and %v", name, landed, err)
		}
		want := map[string]string{"done": "secret-of-tok-1"}[name]
		if held, _ := w.sealed.Held("MODULE_DESK__TOKEN"); held != want {
			t.Errorf("%s: the company's is sealed as %q, want %q", name, held, want)
		}
		if held, there := w.sealed.Held(robotToken); there {
			t.Errorf("%s: the agent's is sealed as %q", name, held)
		}
	}
}

// flushes is the store where the engine reads anew only what a flush ends. read is ada's
// token at each.
type flushes struct {
	store
	read  []string
	fails error
}

func (f *flushes) Flush(context.Context) error {
	held, _ := f.Held(robotToken)
	f.read = append(f.read, held)
	return f.fails
}

// THE ENGINE READS WHAT A TRIP BROUGHT ONCE IT IS SETTLED, and never a token that is put back
// again: until then it goes on with the one before. That it reads on is no matter of course
// either, and where it can't the trip ends with a fault, refused or not.
func TestTheEngineReadsWhatATripBroughtOnceItIsSettled(t *testing.T) {
	t.Parallel()
	const mine, bobs = "secret-of-tok-1", "That is Bob's robot"
	for name, c := range map[string]struct {
		refused, brings bool
		fails           error
		read            []string
		says            string
	}{
		"brought":                 {brings: true, read: []string{mine}},
		"nothing brought":         {},
		"refused":                 {brings: true, refused: true, read: []string{"the-one-before"}, says: bobs},
		"brought, and unread":     {brings: true, fails: errors.New("the store is away"), read: []string{mine}, says: "Acme Robots: the store is away"},
		"refused, and still read": {brings: true, refused: true, fails: errors.New("the store is away"), read: []string{"the-one-before"}, says: "Acme Robots: " + bobs + ", and the store is away"},
	} {
		w := newApprovals(t)
		seal := &flushes{store: w.sealed, fails: c.fails}
		if err := w.sealed.Record(t.Context(), robotToken, "the-one-before"); err != nil {
			t.Fatal(err)
		}
		w.robots = append(w.robots, &robot{ID: "rob-8", For: "bob"})
		w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
			answer := &ask.TripBackAnswer{}
			if c.brings {
				if _, err := w.lands(ctx, q); err != nil {
					return nil, err
				}
			}
			if c.refused {
				answer.Refused = &ask.Refused{Said: bobs}
			}
			return answer, nil
		}
		at, reads, trip := w.trip("create", robotAda)
		_, err := at.CameBack(t.Context(), reads, seal, trip, url.Values{"robot": {"rob-8"}}, signedIn)
		if !slices.Equal(seal.read, c.read) {
			t.Errorf("%s: the engine reads %q, want %q", name, seal.read, c.read)
		}
		refusal, refused := seataccess.RefusalOf(err)
		if refused {
			err = errors.New(refusal.Said)
		}
		if refused != (c.refused && c.fails == nil) || (err == nil) != (c.says == "") || err != nil && err.Error() != c.says {
			t.Errorf("%s: it ends with %v, refused %t, want %s", name, err, refused, c.says)
		}
	}
}

// WHAT COULD NOT BE PUT BACK IS A FAULT, with the program's own words in it: another agent's
// token is still sealed as this one's, so the sync after it looks at it as brought.
func TestATripSaysWhatItCouldNotPutBack(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.robots = append(w.robots, &robot{ID: "rob-8", For: "bob"})
	w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
		if _, err := w.lands(ctx, q); err != nil {
			return nil, err
		}
		w.sealed.FailForget = errors.New("the store is away")
		return &ask.TripBackAnswer{Refused: &ask.Refused{Said: "That is Bob's robot"}}, nil
	}
	landed, err := w.back("create", url.Values{"robot": {"rob-8"}})
	if err == nil || err.Error() != "Acme Robots: That is Bob's robot, and putting back "+robotToken+": the store is away" || !landed.Brought {
		t.Errorf("the trip ends with %+v and %v", landed, err)
	}
	if _, refused := seataccess.RefusalOf(err); refused {
		t.Error("it ends as a refusal, which changes nothing")
	}
}

// A PROGRAM THAT CRASHES may have made an app whose key is shown once, so what it brought
// stays; and one whose key could not be sealed is told so, to undo the app.
func TestWhatATripBroughtOutlivesItsProgram(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada"})
	w.program["trip_back"] = func(ctx context.Context, q asktest.Question) (any, error) {
		if _, err := w.lands(ctx, q); err != nil {
			return nil, err
		}
		return nil, errors.New("it crashed")
	}
	landed, err := w.back("create", url.Values{"robot": {"rob-7"}})
	if held, _ := w.sealed.Held(robotToken); held != "secret-of-tok-1" || !landed.Brought || err == nil || !strings.Contains(err.Error(), "it crashed") {
		t.Errorf("sealed is %q, and the trip ends with %+v and %v", held, landed, err)
	}

	w = newApprovals(t)
	w.robots = append(w.robots, &robot{ID: "rob-7", For: "ada"})
	w.sealed.FailRecord = map[string]error{robotToken: errors.New("the store is away")}
	if landed, err = w.back("create", url.Values{"robot": {"rob-7"}}); err == nil || !strings.Contains(err.Error(), "its token was not kept: ") {
		t.Errorf("a token that was not sealed: %+v, %v", landed, err)
	}
	if _, held := w.sealed.Held(robotToken); held {
		t.Error("a token that was not sealed is held")
	}
}

// AN APP IS MADE WITH THE ADDRESS IT SENDS PEOPLE BACK TO, so where Crewlet has none the
// program is not asked to begin, and is still asked to take away.
func TestNothingIsMadeThatNobodyCouldFinish(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.program["change"] = w.change
	w.sync(robotAda)
	w.addresses = nil
	w.robots[0].Tokens = nil
	w.sync(robotAda, robotBob)
	w.did("bob", "failed: Acme Robots has to send somebody back to Crewlet for this, and Crewlet does not know its own address")
	w.did("ada", w.went("bob"))
	rec, _ := w.ledger.Record("desk", "bob")
	if got := rec.Lanes["desk"].Sync.Error; got.Remedy != "Set api.external_url" || got.Actor != seataccess.ByYou {
		t.Errorf("bob's row says %+v", got)
	}
	w.sync(robotAdaOff)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
}

// WHAT A PERSON BROUGHT WHILE THE CREATE WAITED IS THE CREATE'S, whose later steps go on
// from there: it counts as brought, and the ledger has it at once.
func TestAChangeEndsWithWhatATripBrought(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	w.sync(robotAda)
	w.robots = append(w.robots, &robot{ID: "rob-7", For: "", On: true})
	landed, err := w.back("create", url.Values{"robot": {"rob-7"}})
	if err != nil {
		t.Fatal(err)
	}
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.ChangeQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		w.changes = append(w.changes, fmt.Sprintf("%s %s %d/%d", asked.Agent.Handle, asked.Change, asked.Step+1, asked.Steps))
		if asked.Step > 0 {
			return &ask.ChangeAnswer{}, nil
		}
		return &ask.ChangeAnswer{ID: "rob-7", Name: "robot-ada"}, nil
	}
	w.after(landed)
	w.did("ada", "ok", "ada create 1/2", "ada create 2/2")
	rec, _ := w.ledger.Record("desk", "ada")
	if cred := rec.Credential; cred == nil || cred.Variable != robotToken || cred.MintedAt.IsZero() || rec.Account == nil || rec.Account.ID != "rob-7" {
		t.Errorf("the ledger has %+v and %+v", rec.Account, cred)
	}

	// WITHOUT A TRIP'S, a create that brought nothing is still one that brought nothing.
	w.sync(robotAda, robotBob)
	if went := w.went("bob"); !strings.HasSuffix(went, "brought nothing that the agent signs in with") {
		t.Errorf("bob's went %q", went)
	}
	if !slices.Contains(w.changes, "bob create 2/2") {
		t.Errorf("the program was asked for %q", w.changes)
	}
}

// A NODE THAT CANNOT RUN THE PROGRAM says so, rather than sending anybody anywhere.
func TestATripNeedsWhatRunsTheProgram(t *testing.T) {
	t.Parallel()
	w := newApprovals(t)
	c, _, trip := w.trip("create", robotAda)
	if _, err := c.SetOut(t.Context(), connection.Reads{}, trip, tripState); err == nil {
		t.Error("somebody set out with nothing that runs the program")
	}
	if _, err := c.CameBack(t.Context(), connection.Reads{}, w.sealed, trip, url.Values{}, signedIn); err == nil {
		t.Error("somebody came back with nothing that runs the program")
	}
	w.program["trip"] = func(context.Context, asktest.Question) (any, error) {
		return &ask.TripAnswer{Refused: &ask.Refused{Said: "Nobody can make one now"}}, nil
	}
	_, reads, _ := w.trip("create", robotAda)
	_, err := c.SetOut(t.Context(), reads, trip, tripState)
	if refusal, ok := seataccess.RefusalOf(err); !ok || refusal.Said != "Nobody can make one now" || refusal.Remedy != "Check it at Acme Robots" {
		t.Errorf("a program that lets nobody go says %v", err)
	}
}
