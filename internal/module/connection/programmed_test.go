package connection_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

// robot is one account at the robots' vendor, which is marked with whom it is for.
type robot struct {
	ID     string `json:"id"`
	For    string `json:"for"`
	On     bool   `json:"on"`
	Tokens []string
	ask.Access
}

// works is the robots' vendor, and the program that Crewlet runs for it: a good one,
// where a test puts nothing else in its place.
type works struct {
	t          *testing.T
	definition string
	program    asktest.Program
	runner     ask.Runner // what runs it, where a test has another than the program itself
	sealed     store
	ledger     *seataccesstest.Ledger
	addresses  func(agent string) ask.Addresses // none, where a test has no trips

	mu      sync.Mutex
	robots  []*robot
	made    int
	changes []string // each step the program was asked for
	deleted []string // each token that was, and the one it was asked with
	cut     bool     // the line breaks once a request is on it
	busy    bool     // no token can be ended now
	away    error    // the line breaks before a request is on it
	bad     int      // it answers this to everything

	hooks  map[string]hook // each robot's own webhook, by the agent it is for
	seenTo []string        // whose webhook the program was asked about, and where it is to lead

	options ask.OptionsAnswer
}

func newWorks(t *testing.T) *works {
	t.Helper()
	w := &works{t: t, definition: moduletest.Robots, sealed: store{Sink: seataccesstest.NewSink()}, ledger: seataccesstest.NewLedger()}
	w.program = asktest.Program{"options": w.offer, "accounts": w.accounts, "change": w.change}
	w.options = ask.OptionsAnswer{
		Scope:  &ask.ScopeOffer{Entries: []ask.Entry{{Value: "p1", Label: "Web"}, {Value: "p2", Label: "App"}}},
		Grants: []ask.GrantOffer{{Value: "logs.read", Label: "Read logs", Reads: true}, {Value: "dns.write", Label: "Write DNS"}},
	}
	if err := w.sealed.Record(t.Context(), "KEY", "the-key"); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *works) offer(context.Context, asktest.Question) (any, error) { return w.options, nil }

func (w *works) find(id string) *robot {
	for _, r := range w.robots {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// accounts finds an agent's by its id, or by its mark where it has none yet.
func (w *works) accounts(_ context.Context, q asktest.Question) (any, error) {
	var asked ask.AccountsQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]*ask.Seen{}
	for _, m := range asked.Agents {
		seen := &ask.Seen{}
		for _, r := range w.robots {
			if m.Account != nil && r.ID == m.Account.ID || m.Account == nil && r.For == m.Handle {
				*seen = ask.Seen{There: true, On: r.On, ID: r.ID, Name: "robot-" + r.For, Access: r.Access, Credential: ask.Gone}
				if len(r.Tokens) > 0 {
					seen.Credential = ask.Good
				}
			}
		}
		out[m.Handle] = seen
	}
	return ask.AccountsAnswer{Agents: out}, nil
}

func (w *works) change(ctx context.Context, q asktest.Question) (any, error) {
	var asked ask.ChangeQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	me, base := asked.Agent, "https://api.robots.example.com/v1/robots"
	w.mu.Lock()
	w.changes = append(w.changes, fmt.Sprintf("%s %s %d/%d", me.Handle, asked.Change, asked.Step+1, asked.Steps))
	var mine *robot
	if me.Account != nil {
		mine = w.find(me.Account.ID)
	}
	w.mu.Unlock()
	var out ask.ChangeAnswer
	token := func(id string) error {
		got, err := q.Post(ctx, base+"/"+id+"/tokens", "company", map[string]any{}, map[string]string{"agent.token": "token"})
		if err != nil {
			return err
		}
		var said struct{ ID string }
		if err := json.Unmarshal([]byte(got.Body), &said); err != nil || got.Unkept != "" {
			return fmt.Errorf("no token: %s %s", got.Body, got.Unkept)
		}
		out.Made = said.ID
		return nil
	}
	set := func(change func(r *robot)) {
		w.mu.Lock()
		defer w.mu.Unlock()
		change(mine)
	}
	switch seataccess.Op(asked.Change) {
	case seataccess.OpCreate:
		if asked.Step == 1 {
			return &out, token(me.Account.ID)
		}
		got, err := q.Post(ctx, base, "company", robot{For: me.Handle, Access: me.Access}, nil)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(got.Body), &out); err != nil {
			return nil, err
		}
		out.Name = "robot-" + me.Handle
		return &out, nil
	case seataccess.OpMint:
		return &out, token(mine.ID)
	case seataccess.OpEnable:
		set(func(r *robot) { r.On, r.Access = true, me.Access })
		if me.Credential == nil {
			return &out, token(mine.ID)
		}
	case seataccess.OpRotate:
		if asked.Step == 0 {
			if err := token(mine.ID); err != nil {
				return nil, err
			}
		}
		if asked.Step < asked.Steps-1 {
			return &out, nil
		}
		old := base + "/" + mine.ID + "/tokens/" + me.Credential.ID
		got, err := q.Send(ctx, protocol.Request{Method: http.MethodDelete, URL: old, As: "agent"})
		if err != nil {
			return nil, err
		}
		if got.Status != http.StatusOK {
			return nil, fmt.Errorf("the old token stays: %s", got.Body)
		}
		out.Dead = []string{"token"} // the old one, whose place the new one has by now
	case seataccess.OpLevel, seataccess.OpScope, seataccess.OpGrants:
		set(func(r *robot) { r.Access = me.Access })
	case seataccess.OpDisable:
		set(func(r *robot) { r.On = false })
	case seataccess.OpRevoke:
		set(func(r *robot) { r.Tokens = nil })
	case seataccess.OpRemove:
		w.mu.Lock()
		w.robots = slices.DeleteFunc(w.robots, func(r *robot) bool { return r == mine })
		w.mu.Unlock()
	}
	return &out, nil
}

// ServeHTTP makes a robot, and a token for one. A robot deletes its tokens itself.
func (w *works) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch r.URL.Path {
	case "/v1/robots/me/hook":
		w.serveHook(rw, r)
		return
	case "/v1/tokens/end":
		if w.busy {
			http.Error(rw, "later", http.StatusServiceUnavailable)
			return
		}
		w.changes = append(w.changes, "end of "+strings.TrimPrefix(r.FormValue("token"), "secret-of-"))
		return
	}
	if r.Method == http.MethodDelete {
		id, token, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/robots/"), "/tokens/")
		by := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer secret-of-")
		if !slices.Contains(w.find(id).Tokens, by) {
			http.Error(rw, "who are you?", http.StatusUnauthorized)
			return
		}
		w.find(id).Tokens = slices.DeleteFunc(w.find(id).Tokens, func(one string) bool { return one == token })
		w.deleted = append(w.deleted, token+" with "+by)
		return
	}
	if r.Header.Get("X-Admin") != "the-key" {
		http.Error(rw, "who are you?", http.StatusUnauthorized)
		return
	}
	w.made++
	if id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/robots/"), "/tokens"); ok {
		token := fmt.Sprintf("tok-%d", w.made)
		w.find(id).Tokens = append(w.find(id).Tokens, token)
		fmt.Fprintf(rw, `{"id": %q, "token": "secret-of-%s"}`, token, token)
		return
	}
	made := &robot{}
	if err := json.NewDecoder(r.Body).Decode(made); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	made.ID, made.On = fmt.Sprintf("rob-%d", w.made), true
	w.robots = append(w.robots, made)
	fmt.Fprintf(rw, `{"id": %q}`, made.ID)
}

// RoundTrip is the line to the vendor. One that is cut has carried the request.
func (w *works) RoundTrip(r *http.Request) (*http.Response, error) {
	if w.away != nil {
		return nil, w.away
	}
	if w.bad != 0 {
		return httpxtest.InProcess(w.t, answers(w.bad, `{"message": "It is not well."}`)).Transport.RoundTrip(r)
	}
	got, err := httpxtest.InProcess(w.t, w).Transport.RoundTrip(r)
	if w.cut && err == nil {
		_ = got.Body.Close()
		httptrace.ContextClientTrace(r.Context()).WroteHeaders()
		return nil, errors.New("connection reset by peer")
	}
	return got, err
}

func (w *works) company(roles ...string) *config.Company {
	w.t.Helper()
	doc := `integrations: {desk: {settings: {key: "${KEY}"}}}` + "\nroles:\n  - {name: Boss}\n"
	for _, role := range roles {
		doc += "  - {name: " + role + "}\n"
	}
	return company(w.t, w.definition, doc)
}

// input is a sync of the company's agents as the engine makes one.
func (w *works) input(c *config.Company) seataccess.SyncInput {
	w.t.Helper()
	of, err := connection.Of(c, "desk")
	if err != nil {
		w.t.Fatal(err)
	}
	vendor, _ := seataccess.VendorOf(c, "desk")
	stored := of.Stored(w.sealed.Held)
	sender, err := call.New(call.Options{Definition: of.Module, Connection: of.Name, Stored: stored, HTTP: &http.Client{Transport: w}})
	if err != nil {
		w.t.Fatal(err)
	}
	runner := w.runner
	if runner == nil {
		runner = w.program
	}
	asker, err := ask.New(ask.Options{Definition: of.Module, Connection: of.Name, Program: host.Program{Module: "robots"},
		Runner: runner, Sender: sender, Stored: stored, Addresses: w.addresses,
		Agents: func() ([]string, bool, error) { return of.Able(w.known(c), w.sealed.Held) }})
	if err != nil {
		w.t.Fatal(err)
	}
	return seataccess.SyncInput{
		Vendor: vendor, Ledger: w.ledger, Sink: w.sealed, Pass: "test", By: "test", Fleet: fleettime.New(nil, nil),
		Open: seataccess.OpenInput{Config: c, Sink: w.sealed,
			Reads: connection.Reads{Connection: of.Name, Sender: sender, Asker: asker, Read: w.sealed.Held}},
	}
}

// known is who each agent of the company is there, by the ledger, as the engine has it.
func (w *works) known(c *config.Company) func() ([]deliver.Agent, bool) {
	return func() ([]deliver.Agent, bool) {
		var out []deliver.Agent
		for _, r := range c.Roles {
			rec, _ := w.ledger.Record("desk", r.Handle)
			ids, name, _ := connection.Account(rec)
			on, lost := connection.On(rec, "desk")
			out = append(out, deliver.Agent{Handle: r.Handle, IDs: ids, Name: name, On: on, Lost: lost})
		}
		return out, true
	}
}

func (w *works) run(in seataccess.SyncInput) []integration.Finding {
	w.t.Helper()
	w.changes = nil
	report, err := seataccess.Sync(w.t.Context(), in)
	if err != nil {
		w.t.Fatal(err)
	}
	return report.Findings
}

func (w *works) sync(roles ...string) []integration.Finding {
	w.t.Helper()
	return w.run(w.input(w.company(roles...)))
}

// went is how an agent's last sync ended, and what it was told.
func (w *works) went(handle string) string {
	rec, _ := w.ledger.Record("desk", handle)
	last := rec.Lanes["desk"].Sync
	switch {
	case last == nil:
		return "never"
	case last.Error != nil:
		return string(last.Outcome) + ": " + last.Error.Said
	}
	return string(last.Outcome)
}

// did wants these steps to have been asked of the program, and the agent's sync to
// have ended so.
func (w *works) did(handle, went string, steps ...string) {
	w.t.Helper()
	if !slices.Equal(w.changes, steps) {
		w.t.Errorf("the program was asked for %q, want %q", w.changes, steps)
	}
	if got := w.went(handle); got != went {
		w.t.Errorf("%s's sync went %q, want %q", handle, got, went)
	}
}

const (
	robotAda    = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1], grants: [{permission: dns.write}]}}"
	robotAdaOff = "Ada, integrations: {desk: {enabled: false, level: build, scope: [p1], grants: [{permission: dns.write}]}}"
	robotBob    = "Bob, integrations: {desk: {enabled: true}}"
	robotToken  = "MODULE_DESK__TOKEN__ADA"
)

// THE PROGRAM MAKES AN AGENT ITS ACCOUNT with what the document says, only the engine
// keeps what it signs in with, and a pass that finds all of it as it should be asks for
// no change.
func TestAProgramMakesAnAgentsAccount(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	if found := w.sync(robotAda, robotBob); len(found) != 0 {
		t.Errorf("a sync in which all went well tells %+v", found)
	}
	w.did("ada", "ok", "ada create 1/2", "ada create 2/2", "bob create 1/2", "bob create 2/2")
	if got := *w.robots[0]; got.For != "ada" || got.Level != "build" || !slices.Equal(got.Scope, []string{"p1"}) || len(got.Grants) != 1 ||
		got.Grants[0].Permission != "dns.write" {
		t.Errorf("the vendor was asked for %+v", got)
	}
	if got := w.robots[1]; got.Level != "view" || len(got.Scope) != 0 {
		t.Errorf("an agent whose level is unsaid was given %+v", got)
	}
	rec, _ := w.ledger.Record("desk", "ada")
	if rec.Account == nil || rec.Account.ID != "rob-1" || rec.Account.Name != "robot-ada" || rec.Account.Adopted || !rec.Tried.IsZero() {
		t.Errorf("the ledger has the account as %+v, tried %s", rec.Account, rec.Tried)
	}
	if rec.Credential == nil || rec.Credential.ID != "tok-2" || rec.Credential.Variable != robotToken || rec.Credential.MintedAt.IsZero() {
		t.Errorf("the ledger has its credential as %+v", rec.Credential)
	}
	if got, _ := w.sealed.Held(robotToken); got != "secret-of-tok-2" {
		t.Errorf("sealed for it is %q", got)
	}
	steps := rec.Lanes["desk"].Sync.Steps
	if len(steps) != 2 || steps[0].Text != "Create the robot Ada at Build" || steps[0].Note != "It has no password." ||
		steps[1].Text != "Create a token for its account" || steps[1].Verb != seataccess.VerbMint {
		t.Errorf("a person reads the steps as %+v", steps)
	}

	w.sync(robotAda, robotBob)
	w.did("ada", "ok")
}

// WHAT THE DOCUMENT CHANGES IS CHANGED THERE, and so is what somebody changed at the
// vendor by hand.
func TestAProgramHoldsAnAccountToTheDocument(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.sync(robotAda)
	w.sync("Ada, integrations: {desk: {enabled: true, level: admin, scope: [p1, p2]}}")
	w.did("ada", "ok", "ada level 1/1", "ada scope 1/1", "ada grants 1/1")
	rec, _ := w.ledger.Record("desk", "ada")
	var said []string
	for _, s := range rec.Lanes["desk"].Sync.Steps {
		said = append(said, s.Text)
	}
	if want := []string{
		"Give its account the level Admin at Acme Robots", "Let its account reach Web and App at Acme Robots",
		"Take Write DNS from its account at Acme Robots",
	}; !slices.Equal(said, want) {
		t.Errorf("a person reads %q, want %q", said, want)
	}
	w.robots[0].Level = "view"
	w.sync("Ada, integrations: {desk: {enabled: true, level: admin, scope: [p1, p2]}}")
	w.did("ada", "ok", "ada level 1/1")
	if w.robots[0].Level != "admin" {
		t.Errorf("a level changed by hand is %q after the sync", w.robots[0].Level)
	}
	if rec, _ := w.ledger.Record("desk", "ada"); !rec.Lanes["desk"].Sync.Steps[0].Drift {
		t.Error("a change made by hand is not told from one of the document's")
	}
}

// A NEW CREDENTIAL TAKES THE OLD ONE'S PLACE, which the program deletes by its id and
// signed with the new one: in the step that made that, or in one after it.
func TestAProgramRotatesACredential(t *testing.T) {
	t.Parallel()
	const remove = `      remove: ["Delete the robot {account}"]`
	for name, c := range map[string]struct {
		says  string // the definition, of the change
		steps []string
	}{
		"in one step":  {"", []string{"ada rotate 1/1"}},
		"in two steps": {`      rotate: ["Create a new token for {account}", "Delete its old one"]`, []string{"ada rotate 1/2", "ada rotate 2/2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.definition = strings.Replace(w.definition, remove, remove+"\n"+c.says, 1)
			w.sync(robotAda)
			in := w.input(w.company(robotAda))
			in.Asks = map[string]seataccess.Ask{"ada": {Rotate: true}}
			w.run(in)
			w.did("ada", "ok", c.steps...)
			rec, _ := w.ledger.Record("desk", "ada")
			if got, _ := w.sealed.Held(robotToken); got != "secret-of-tok-3" || rec.Credential.ID != "tok-3" || !slices.Equal(w.robots[0].Tokens, []string{"tok-3"}) {
				t.Errorf("sealed is %q, the ledger has %q and the vendor %q", got, rec.Credential.ID, w.robots[0].Tokens)
			}
			if want := []string{"tok-2 with tok-3"}; !slices.Equal(w.deleted, want) {
				t.Errorf("the vendor deleted %q, want %q", w.deleted, want)
			}
			// ONE THE VENDOR NO LONGER HAS is made anew.
			w.robots[0].Tokens = nil
			w.sync(robotAda)
			w.did("ada", "ok", "ada mint 1/1")
		})
	}
}

// WHAT AN AGENT LOSES IS TAKEN AWAY AT THE VENDOR, whether it was turned off or left the
// company, and what is sealed for it goes as well.
func TestAProgramTakesAnAccountAway(t *testing.T) {
	t.Parallel()
	for name, off := range map[string][]string{"turned off": {robotAdaOff}, "left": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.sync(robotAda)
			w.sync(off...)
			w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
			if _, held := w.sealed.Held(robotToken); held || w.robots[0].On || len(w.robots[0].Tokens) != 0 {
				t.Errorf("sealed for it: %v; the vendor has %+v", held, w.robots[0])
			}
			w.sync(off...)
			w.did("ada", "ok")
			w.sync(robotAda)
			w.did("ada", "ok", "ada enable 1/1")
			if got, _ := w.sealed.Held(robotToken); got == "" || !w.robots[0].On {
				t.Errorf("turned on again it has %q", got)
			}
			w.sync(off...)
			in := w.input(w.company(off...))
			in.Asks = map[string]seataccess.Ask{"ada": {Remove: true}}
			w.run(in)
			w.did("ada", "never", "ada remove 1/1")
			if len(w.robots) != 0 {
				t.Errorf("the vendor still has %+v", w.robots[0])
			}
			if rec, _ := w.ledger.Record("desk", "ada"); rec.Held() {
				t.Errorf("the ledger still has %+v", rec.Account)
			}
		})
	}
}

const (
	sharedAda     = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1], identity: company}}"
	sharedAdaOwn  = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1], identity: own}}"
	sharedAdaNone = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}"
)

// newShared is the robots' vendor where agents may work as the company, as use says.
func newShared(t *testing.T, use string) *works {
	w := newWorks(t)
	w.definition, w.options.Grants = moduletest.Shared(use), nil
	return w
}

// AN AGENT THAT WORKS AS THE COMPANY HAS NO ACCOUNT MADE, and one it had is turned off, ended
// and KEPT: without its record it would count as turned off by hand, and never come back.
func TestAnAgentMovesBetweenItsOwnAccountAndTheCompanys(t *testing.T) {
	t.Parallel()
	w := newShared(t, "allowed")
	w.sync(sharedAda)
	w.did("ada", "ok")
	w.sync(sharedAdaNone)
	w.did("ada", "ok", "ada create 1/2", "ada create 2/2")
	w.sync(sharedAda)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
	if _, held := w.sealed.Held(robotToken); held || len(w.robots) != 1 || w.robots[0].On {
		t.Errorf("sealed for it: %v; the vendor has %+v", held, w.robots)
	}
	if rec, _ := w.ledger.Record("desk", "ada"); !rec.Held() || rec.Account.ID != "rob-1" {
		t.Errorf("the ledger has its account as %+v", rec.Account)
	}
	w.sync(strings.Replace(sharedAda, "p1", "p9", 1)) // which no account can be narrowed to, and it needs none
	w.did("ada", "ok")
	w.sync(sharedAdaOwn)
	w.did("ada", "ok", "ada enable 1/1")
	if got, _ := w.sealed.Held(robotToken); got == "" || !w.robots[0].On {
		t.Errorf("with its own again it has %q", got)
	}
	in := w.input(w.company(sharedAda))
	in.Asks = map[string]seataccess.Ask{"ada": {Remove: true}}
	w.run(in)
	if rec, _ := w.ledger.Record("desk", "ada"); rec.Held() || len(w.robots) != 0 {
		t.Errorf("removed, the ledger has %+v and the vendor %+v", rec.Account, w.robots)
	}
}

// WHO AN AGENT WORKS AS THAT NOBODY CHOSE FOR IS THE MODULE'S WORD, and the program and the
// Agents tab hear the same.
func TestTheModuleSaysWhoAnAgentWorksAs(t *testing.T) {
	t.Parallel()
	for use, want := range map[string]ask.As{"allowed": ask.AsOwn, "default": ask.AsCompany} {
		for part, as := range map[string]ask.As{sharedAda: ask.AsCompany, sharedAdaOwn: ask.AsOwn, sharedAdaNone: want} {
			w := newShared(t, use)
			w.options.Own = &ask.Closed{Why: "Acme has no seat left"}
			c := w.company(part)
			ada := &c.Roles[1]
			of, err := connection.Of(c, "desk")
			if err != nil {
				t.Fatal(err)
			}
			got, may := of.Access("ada", fleettime.New(nil, nil))
			if got != as || may.Level != "build" || !of.On("ada") || of.HasOwn("ada") != (as == ask.AsOwn) {
				t.Errorf("%s, %s: it works as %q with %+v", use, part, got, may)
			}
			vendor, _ := seataccess.VendorOf(c, "desk")
			session, err := vendor.Open(t.Context(), w.input(c).Open)
			if err != nil {
				t.Fatal(err)
			}
			offer, err := session.Options(t.Context(), "desk")
			if err != nil || seataccess.UnreadOffers(c, "desk")["desk"].Identity != seataccess.IdentityMode(want) ||
				offer.OwnUnavailable != "Acme has no seat left" {
				t.Errorf("%s: the tab is offered %+v, %v", use, offer, err)
			}
			d, _ := seataccess.DesiredAt(c, ada, "desk", fleettime.New(nil, nil))
			if state := seataccess.ToolStateOf(c, "desk", d, seataccess.Observed{}); (state == seataccess.ToolBuiltin) != (as == ask.AsCompany) {
				t.Errorf("%s, %s: with no account its tools are %s", use, part, state)
			}
			if raw := ada.Integrations.Connections["desk"].Identity; raw != string(d.Identity) {
				t.Errorf("%s: what is written is %q, and read %q", part, raw, d.Identity)
			}
		}
	}
}

// WHAT THE VENDOR GIVES OUT ONCE STAYS WHILE THE AGENT IS OFF, since nobody could have it again:
// no step forgets it, and turning the agent on needs nothing new. It goes with the account,
// whoever deletes that, and once the program says that it is dead.
func TestWhatIsGivenOutOnceOutlivesOff(t *testing.T) {
	t.Parallel()
	turnedOff := func(t *testing.T) *works {
		t.Helper()
		w := newWorks(t)
		w.definition = strings.Replace(moduletest.Robots, "secret: true, by: program}", "secret: true, by: program, once: true}", 1)
		w.sync(robotAda)
		w.sync(robotAdaOff)
		w.did("ada", "ok", "ada disable 1/1")
		return w
	}
	held := func(w *works) string { token, _ := w.sealed.Held(robotToken); return token }

	w := turnedOff(t)
	w.sync(robotAdaOff)
	w.did("ada", "ok")
	rec, _ := w.ledger.Record("desk", "ada")
	if held(w) != "secret-of-tok-2" || rec.Credential == nil || rec.Credential.ID != "tok-2" || w.robots[0].On {
		t.Errorf("off, it has %q and %+v, and the vendor has %+v", held(w), rec.Credential, w.robots[0])
	}
	w.sync(robotAda)
	w.did("ada", "ok", "ada enable 1/1")
	if held(w) != "secret-of-tok-2" || !w.robots[0].On {
		t.Errorf("turned on again it has %q, and the vendor %+v", held(w), w.robots[0])
	}

	for name, ends := range map[string]func(w *works){
		"a person deletes the account": func(w *works) {
			in := w.input(w.company(robotAdaOff))
			in.Asks = map[string]seataccess.Ask{"ada": {Remove: true}}
			w.run(in)
			w.did("ada", "never", "ada remove 1/1")
		},
		"the account is gone": func(w *works) {
			w.robots = nil
			w.sync(robotAdaOff)
			w.did("ada", "ok")
		},
		"the program says it is dead": func(w *works) {
			w.sync(robotAda)
			good := w.program["change"]
			w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
				answer, err := good(ctx, q)
				if said, ok := answer.(*ask.ChangeAnswer); ok {
					said.Dead = []string{"token"}
				}
				return answer, err
			}
			w.sync(robotAdaOff)
			w.did("ada", "ok", "ada disable 1/1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := turnedOff(t)
			ends(w)
			if rec, _ := w.ledger.Record("desk", "ada"); held(w) != "" || rec.Credential != nil {
				t.Errorf("it still has %q, and the ledger %+v", held(w), rec.Credential)
			}
		})
	}
}

// BESIDE ONE THAT CAN BE BROUGHT AGAIN, a revoke deletes that one alone, and once: it is what
// the agent signs in with, wherever the file has it, and what turning the agent on brings. Both
// go with the account.
func TestARevokeDeletesWhatCanBeBroughtAgain(t *testing.T) {
	t.Parallel()
	const app = "MODULE_DESK__APP__ADA"
	w := newWorks(t)
	w.definition = strings.Replace(moduletest.Robots, "    token:", "    app: {label: App secret, secret: true, by: program, once: true}\n    token:", 1)
	if err := w.sealed.Record(t.Context(), app, "given-out-once"); err != nil { // as a trip brings it
		t.Fatal(err)
	}
	holds := func(token string) {
		t.Helper()
		kept, _ := w.sealed.Held(app)
		got, _ := w.sealed.Held(robotToken)
		rec, _ := w.ledger.Record("desk", "ada")
		if kept != "given-out-once" || got != token || (rec.Credential != nil) != (token != "") ||
			rec.Credential != nil && rec.Credential.Variable != robotToken {
			t.Errorf("it has %q and %q, and the ledger %+v, want the token %q", kept, got, rec.Credential, token)
		}
	}
	w.sync(robotAda)
	holds("secret-of-tok-2")
	w.sync(robotAdaOff)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
	holds("")
	w.sync(robotAdaOff)
	w.did("ada", "ok")
	w.sync(robotAda)
	w.did("ada", "ok", "ada enable 1/1")
	holds("secret-of-tok-3")
	in := w.input(w.company(robotAdaOff))
	in.Asks = map[string]seataccess.Ask{"ada": {Remove: true}}
	w.run(in)
	if kept, held := w.sealed.Held(app); held {
		t.Errorf("without an account it still has %q", kept)
	}
}

// A CREDENTIAL THAT SOMEBODY DELETED IS NONE THAT THIS NODE HAS YET TO READ, whatever else of the
// agent's is sealed: the agent can be turned off, and has another as it is turned on again. One
// that the store does have stops the pass, as another node has only just sealed it.
func TestACredentialDeletedByHandIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.definition = strings.Replace(moduletest.Robots, "    token:", "    app: {label: App secret, secret: true, by: program, once: true}\n    token:", 1)
	if err := w.sealed.Record(t.Context(), "MODULE_DESK__APP__ADA", "given-out-once"); err != nil {
		t.Fatal(err)
	}
	w.sync(robotAda)
	in := w.input(w.company(robotAda))
	reads := in.Open.Reads.(connection.Reads)
	reads.Read = func(name string) (string, bool) {
		if name == robotToken {
			return "", false
		}
		return w.sealed.Held(name)
	}
	in.Open.Reads = reads
	w.run(in)
	w.did("ada", "failed: this node has not read "+robotToken+" yet")

	if err := w.sealed.Forget(t.Context(), robotToken); err != nil {
		t.Fatal(err)
	}
	w.sync(robotAdaOff)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
	w.sync(robotAda)
	w.did("ada", "ok", "ada enable 1/1")
	if got, _ := w.sealed.Held(robotToken); got != "secret-of-tok-3" {
		t.Errorf("turned on again it has %q", got)
	}
}

// A CREATE NOBODY ANSWERED IS LOOKED FOR, never made twice: by its mark, and for an
// agent that is off by then as well.
func TestAnAccountOfACreateWithoutAnAnswerIsFound(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		next  string
		steps []string
	}{
		"still on": {robotAda, []string{"ada mint 1/1"}},
		"off":      {robotAdaOff, []string{"ada disable 1/1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.cut = true
			w.sync(robotAda)
			rec, _ := w.ledger.Record("desk", "ada")
			if len(w.changes) != 1 || rec.Held() || rec.Tried.IsZero() || !strings.HasPrefix(w.went("ada"), "failed: ") {
				t.Fatalf("after %q the ledger has %+v, tried %s: %s", w.changes, rec.Account, rec.Tried, w.went("ada"))
			}
			w.cut = false
			w.sync(c.next)
			w.did("ada", "ok", c.steps...)
			rec, _ = w.ledger.Record("desk", "ada")
			if len(w.robots) != 1 || !rec.Held() || rec.Account.ID != "rob-1" || rec.Account.Adopted || !rec.Tried.IsZero() {
				t.Errorf("the vendor has %d robots, the ledger %+v, tried %s", len(w.robots), rec.Account, rec.Tried)
			}
		})
	}
}

// AN ACCOUNT FOUND THERE AND OFF WAITS FOR A PERSON where the engine has no record of it:
// somebody may have turned it off for a reason. One its own create left behind does not.
func TestAnAccountFoundOffIsNotTurnedOn(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.robots = []*robot{{ID: "rob-9", For: "ada"}}
	w.sync(robotAda)
	w.did("ada", "waiting: the account was turned off at Acme Robots by somebody else")
	in := w.input(w.company(robotAda))
	in.Asks = map[string]seataccess.Ask{"ada": {Reenable: true}}
	w.run(in)
	w.did("ada", "ok", "ada enable 1/1")
	if !w.robots[0].On {
		t.Error("a person turned it on again, and it is off")
	}

	own := newWorks(t)
	own.cut = true
	own.sync(robotAda)
	own.cut, own.robots[0].On, own.changes = false, false, nil
	own.sync(robotAda)
	own.did("ada", "ok", "ada enable 1/1")
}

// late has the vendor take two minutes until it shows what a change wrote: accounts answers
// what it says here until a test takes that away.
func (w *works) late(says *ask.Seen) {
	now := w.program["change"]
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := now(ctx, q)
		if out, ok := answer.(*ask.ChangeAnswer); ok {
			out.Settles = "2m"
		}
		return answer, err
	}
	w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
		if says == nil || w.made == 0 {
			return w.accounts(ctx, q)
		}
		return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": says}}, nil
	}
}

// AN ANSWER FROM BEFORE THE LAST CHANGE IS NOBODY'S CHANGE while the vendor still applies it:
// no account is made twice, none counts as turned off by hand, and nothing is put back.
func TestAnAnswerFromBeforeAChangeIsNoChange(t *testing.T) {
	t.Parallel()
	given := ask.Access{Level: "build", Scope: []string{"p1"}, Grants: []ask.Grant{{Permission: "dns.write"}}}
	for name, old := range map[string]struct {
		says ask.Seen
		then []string // what is asked for once the time is over, when it is a change after all
		went string
	}{
		"there is no account yet": {
			then: []string{"ada create 1/2", "ada create 2/2"}, went: "ok",
		},
		"it is still off": {
			says: ask.Seen{There: true, ID: "rob-1", Access: given, Credential: ask.Good},
			went: "waiting: the account was turned off at Acme Robots by somebody else",
		},
		"it has what it had": {
			says: ask.Seen{There: true, On: true, ID: "rob-1", Access: ask.Access{Level: "view"}, Credential: ask.Good},
			then: []string{"ada level 1/1", "ada scope 1/1", "ada grants 1/1"}, went: "ok",
		},
		"its credential is not known yet": {
			says: ask.Seen{There: true, On: true, ID: "rob-1", Access: given, Credential: ask.Gone},
			then: []string{"ada mint 1/1"}, went: "ok",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.late(&old.says)
			w.sync(robotAda)
			w.did("ada", "ok", "ada create 1/2", "ada create 2/2")
			w.sync(robotAda)
			w.did("ada", "ok")
			rec, _ := w.ledger.Record("desk", "ada")
			if got := rec.Lanes["desk"].Observed; !got.Enabled || got.Level != "build" || !got.ChangedByHandAt.IsZero() {
				t.Errorf("a person reads %+v of an account that nobody changed", got)
			}

			in := w.input(w.company(robotAda))
			in.Fleet = fleettime.New(func() time.Time { return time.Now().Add(time.Hour) }, nil)
			w.run(in)
			w.did("ada", old.went, old.then...)
		})
	}
}

// WHAT A PERSON DOES IN CREWLET MEANWHILE IS DONE, whatever the vendor still shows.
func TestAnAgentIsTurnedOffWhileItsAccountSettles(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.late(&ask.Seen{})
	w.sync(robotAda)
	w.sync(robotAdaOff)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1")
	if w.robots[0].On || len(w.robots[0].Tokens) > 0 {
		t.Errorf("the account of an agent that somebody turned off is %+v", w.robots[0])
	}
	w.late(&ask.Seen{There: true, On: true, ID: "rob-1", Credential: ask.Good})
	w.sync(robotAdaOff)
	w.did("ada", "ok")
}

// A SYNC THAT FAILED HAS NOTHING TO WAIT FOR: what the program says is what there is.
func TestAFailedChangeIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.late(nil)
	change := w.program["change"]
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.ChangeQuestion
		if err := q.Into(&asked); err != nil || asked.Change != "scope" {
			return change(ctx, q)
		}
		return nil, errors.New("the vendor is away")
	}
	w.sync(robotAda)
	more := "Ada, integrations: {desk: {enabled: true, level: admin, scope: [p1, p2], grants: [{permission: dns.write}]}}"
	w.sync(more)
	if rec, _ := w.ledger.Record("desk", "ada"); rec.Lanes["desk"].Sync.Outcome != seataccess.OutcomeFailed || rec.Lanes["desk"].Settling == nil {
		t.Fatalf("the sync that was to fail while a change settles left %+v", rec.Lanes["desk"])
	}
	w.robots[0].On = false
	w.sync(more)
	w.did("ada", "waiting: the account was turned off at Acme Robots by somebody else")
}

// WHAT THE PROGRAM COULD NOT SAY stays said while a change settles.
func TestAnAgentThatCannotBeReadIsSaidWhileItSettles(t *testing.T) {
	t.Parallel()
	for name, says := range map[string]*ask.Seen{
		"refused": {Refused: &ask.Refused{Said: "Somebody deleted the team"}}, "failed": {Failed: "the vendor is away"},
		"another account": {There: true, On: true, ID: "rob-7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.late(says)
			w.sync(robotAda)
			w.sync(robotAda)
			if went := w.went("ada"); len(w.changes) > 0 || went == "ok" {
				t.Errorf("the sync went %q and asked for %q, though nobody could read the account", went, w.changes)
			}
		})
	}
}

// ONE AGENT'S TROUBLE IS ITS OWN, and nothing is changed for an agent nobody could read.
func TestAnAgentTheProgramCannotReadIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		seen *ask.Seen
		want string
	}{
		"left out":        {nil, "failed: Acme Robots did not say what its account is: the integration's program said nothing about its account"},
		"failed":          {&ask.Seen{Failed: "it broke"}, "failed: Acme Robots did not say what its account is: it broke"},
		"refused":         {&ask.Seen{Refused: &ask.Refused{Said: "the plan has no robots", Remedy: "Upgrade"}}, "failed: the plan has no robots"},
		"another account": {&ask.Seen{There: true, On: true, ID: "rob-9"}, "failed: Acme Robots answered with the account rob-9 for one it made as rob-1"},
		"no such level":   {&ask.Seen{There: true, On: true, ID: "rob-1", Access: ask.Access{Level: "owner"}}, `failed: Acme Robots did not say what its account is: the integration's program answered with an account that has the level "owner", which is none of the definition's`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.sync(robotAda)
			w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
				all, err := w.accounts(ctx, q)
				if err == nil {
					all.(ask.AccountsAnswer).Agents["ada"] = c.seen
				}
				return all, err
			}
			w.sync("Ada, integrations: {desk: {enabled: true, level: view}}", robotBob)
			w.did("ada", c.want, "bob create 1/2", "bob create 2/2")
			if got := w.went("bob"); got != "ok" {
				t.Errorf("the other agent's sync went %q", got)
			}
			if rec, _ := w.ledger.Record("desk", "ada"); !rec.Held() || rec.Account.ID != "rob-1" {
				t.Errorf("the ledger has %+v for it", rec.Account)
			}
		})
	}
}

// WHAT A STEP MADE STANDS, whatever became of the step, and one that says it is done has
// to have brought what the change is for.
func TestWhatBecameOfAStep(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer ask.ChangeAnswer
		want   string
		held   bool
	}{
		"waits": {ask.ChangeAnswer{Before: ask.Before{ID: "rob-5"}, Waits: &ask.Waits{For: "Accept the invitation", URL: "https://robots.example.com/accept"}},
			"waiting: Accept the invitation", true},
		"refused":            {ask.ChangeAnswer{Before: ask.Before{ID: "rob-5"}, Refused: &ask.Refused{Said: "there is no seat left"}}, "failed: there is no seat left", true},
		"without an account": {ask.ChangeAnswer{}, "failed: Acme Robots's program says that it made the account, and not which one it is", false},
		"without a credential": {ask.ChangeAnswer{Before: ask.Before{ID: "rob-5"}},
			"failed: Acme Robots's program says that it is done, and brought nothing that the agent signs in with", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			from := strings.Index(w.definition, "    changes:\n")
			w.definition = w.definition[:from] + w.definition[strings.Index(w.definition, "\nauth:\n"):] // a create of one step
			w.program["change"] = func(context.Context, asktest.Question) (any, error) { return c.answer, nil }
			w.sync("Ada, integrations: {desk: {enabled: true}}")
			if got := w.went("ada"); got != c.want {
				t.Errorf("its sync went %q, want %q", got, c.want)
			}
			if rec, _ := w.ledger.Record("desk", "ada"); rec.Held() != c.held {
				t.Errorf("the ledger has %+v", rec.Account)
			}
		})
	}
}

// WHAT A CHANGE FINDS OF THE COMPANY'S is sealed as the company's, and stands for nothing
// that the agent was to be given, whatever it is called.
func TestAChangeKeepsTheCompanysApartFromTheAgents(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	from := strings.Index(w.definition, "    changes:\n")
	w.definition = w.definition[:from] + w.definition[strings.Index(w.definition, "\nauth:\n"):] // a create of one step
	w.definition = strings.Replace(w.definition, "  check: {by: program}\n",
		"  check: {by: program}\n  keeps:\n    token: {label: Owner's token, secret: true, by: program}\n", 1)
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Post(ctx, "https://api.robots.example.com/v1/robots", "company", map[string]any{"for": "ada"}, map[string]string{"company.token": "id"})
		return ask.ChangeAnswer{Before: ask.Before{ID: "rob-1"}}, err
	}
	w.sync("Ada, integrations: {desk: {enabled: true}}")
	if got := w.went("ada"); got != "failed: Acme Robots's program says that it is done, and brought nothing that the agent signs in with" {
		t.Errorf("its sync went %q", got)
	}
	if got, _ := w.sealed.Held("MODULE_DESK__TOKEN"); got != "rob-1" {
		t.Errorf("the company's is sealed as %q", got)
	}
	if got, there := w.sealed.Held(robotToken); there {
		t.Errorf("the agent's is sealed as %q", got)
	}
}

// AN APP THAT IS AWAY FOR THE AGENTS IS SAID ONCE, IN A PERSON'S WORDS, whatever the program
// says of each, and leaves each agent's row as it was. So it is where it fails of itself.
//
// Mutation: make a plain error of what the program says, and each agent has a finding.
func TestAnAppAwayForTheAgentsIsSaidOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		breaks          func(*works)
		says            string
		silent, failing bool
		whole           bool // the program gives the whole question up
	}{
		"no answer":           {func(w *works) { w.away = errors.New("connection refused") }, "Acme Robots could not be reached", true, false, false},
		"it never answers":    {func(w *works) { w.away = context.DeadlineExceeded }, "Acme Robots did not answer in time.", true, false, false},
		"nor any of its time": {func(w *works) { w.away = context.DeadlineExceeded }, "Acme Robots did not answer in time.", true, false, true},
		"an error of its own": {func(w *works) { w.bad = http.StatusServiceUnavailable },
			"Acme Robots answered with an error of its own (503).", false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.sync(robotAda, robotBob)
			ada, _ := w.ledger.Record("desk", "ada")
			accounts := w.program["accounts"]
			w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
				failed := "reading its details"
				if got, err := q.Get(ctx, "https://api.robots.example.com/v1/robots/me", "company"); err != nil {
					failed += ": " + err.Error()
				} else {
					failed += fmt.Sprintf(": Acme answered with the status %d (down)", got.Status)
				}
				if c.whole {
					return nil, errors.New(failed)
				}
				return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": {Failed: failed}, "bob": {Failed: failed}}}, nil
			}
			c.breaks(w)
			report, err := seataccess.Sync(t.Context(), w.input(w.company(robotAda, robotBob)))
			away := report.Away
			if c.whole {
				away = err // the pass ends on it there and then
			} else if err != nil {
				t.Fatal(err)
			}
			plain, ok := errors.AsType[*integration.Plain](away)
			if !ok || !strings.HasPrefix(plain.Says, c.says) || plain.Unreached != c.silent || plain.Failing != c.failing {
				t.Fatalf("the vendor is said to be away: %+v", away)
			}
			if !strings.Contains(plain.Error(), "reading its details") {
				t.Errorf("the program's words are lost: %v", plain)
			}
			if len(report.Findings) != 0 {
				t.Errorf("somebody is sent to it: %+v", report.Findings)
			}
			if now, _ := w.ledger.Record("desk", "ada"); !reflect.DeepEqual(now, ada) {
				t.Errorf("ada's record was  %+v\nand is now %+v", ada, now)
			}
			w.program["accounts"], w.away, w.bad = accounts, nil, 0
			w.sync(robotAda, robotBob)
			w.did("bob", "ok")
		})
	}
}

// WHAT IS REFUSED TO EVERYBODY IS SAID WITH ITS REMEDY. Where nobody can be read that is
// one finding and nothing changes, and where nobody can be given anything an agent that is
// off is turned off all the same.
func TestAWholeQuestionMayBeRefused(t *testing.T) {
	t.Parallel()
	no := &ask.Refused{Said: "The key is read-only.", Remedy: "Paste an owner's.", URL: "https://robots.example.com/key"}
	w := newWorks(t)
	w.sync(robotAda)
	accounts, options := w.program["accounts"], w.program["options"]

	w.program["accounts"] = func(context.Context, asktest.Question) (any, error) { return ask.AccountsAnswer{Refused: no}, nil }
	found := w.sync(robotAdaOff)
	if len(found) != 1 || found[0].Subject != "" || found[0].Kind != integration.FindingIdentityFailed || found[0].Detail != "The key is read-only" ||
		found[0].Remedy != "Paste an owner's" || found[0].ActionURL != no.URL {
		t.Errorf("a person is told %+v", found)
	}
	w.did("ada", "ok")

	w.program["accounts"] = accounts
	asked := 0
	w.program["options"] = func(context.Context, asktest.Question) (any, error) {
		asked++
		return ask.OptionsAnswer{Refused: no}, nil
	}
	found = w.sync(robotAdaOff, robotBob, "Eve, integrations: {desk: {enabled: true}}")
	w.did("bob", "failed: The key is read-only", "ada disable 1/1", "ada revoke 1/1")
	if got := w.went("eve"); got != "failed: The key is read-only" || asked != 1 {
		t.Errorf("the third agent's sync went %q, and what can be given was asked %d times", got, asked)
	}
	if len(found) != 2 || found[0].Kind != integration.FindingIdentityFailed || found[0].Remedy != "Paste an owner's" {
		t.Errorf("a person is told %+v", found)
	}
	w.program["options"] = options
	w.sync(robotAdaOff, robotBob)
	w.did("bob", "ok", "bob create 1/2", "bob create 2/2")
}

// AN AGENT READS A MISSING PERMISSION IN THE VENDOR'S WORDS where the file has them, and
// in general ones where it doesn't, never in none.
func TestAModuleSaysHowAPermissionIsAskedFor(t *testing.T) {
	t.Parallel()
	const own = "      permission: a permission of the robot's, such as logs.read\n      refusal: 403 and the name of the permission\n"
	if strings.Count(moduletest.Robots, own) != 1 {
		t.Fatal("the definition no longer says how a permission is asked for")
	}
	for name, c := range map[string]struct{ without, permission, refusal string }{
		"in its own words": {"", "a permission of the robot's, such as logs.read", "403 and the name of the permission"},
		"in the engine's":  {own, "what Acme Robots calls it", "an answer that the account may not"},
	} {
		w := newWorks(t)
		w.definition = strings.Replace(w.definition, c.without, "", 1)
		got := w.input(w.company()).Vendor.Catalog().Lanes[0].GrantTerms
		want := seataccess.GrantTerms{Permission: c.permission, Refusal: c.refusal, Scope: "each project by its name, else every project it reaches",
			Whole: "every project it reaches", Account: "the whole account"}
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}

// WHAT AN AGENT CAN BE GIVEN IS WHAT THE PROGRAM SAYS NOW, beside what the file fixes.
func TestAProgramSaysWhatCanBeGiven(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.options = ask.OptionsAnswer{
		Where: "https://robots.example.com/members", VendorAccount: "Acme",
		Levels: []ask.LevelOffer{{Value: "admin", Closed: &ask.Closed{Why: "The key is not an owner's", Fix: "Paste an owner's"}}},
		Scope:  &ask.ScopeOffer{Entries: []ask.Entry{{Value: "p1", Label: "Web", Detail: "web.example.com", Group: "Sites"}, {Value: "p2"}}, Open: true},
		Grants: []ask.GrantOffer{
			{Value: "logs.read", Reads: true, InLevel: "build", AtMostHours: 1000},
			{Value: "billing", Label: "Billing", Account: true, Closed: &ask.Closed{Why: "The key lacks it", Fix: "Billing: Edit", URL: "https://robots.example.com/key"}},
		},
	}
	in := w.input(w.company())
	sess, err := in.Vendor.Open(t.Context(), in.Open)
	if err != nil {
		t.Fatal(err)
	}
	got, err := seataccess.ReadOptions(t.Context(), in.Vendor, sess, in.Open, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Levels) != 3 || got.Levels[2].Unavailable != "The key is not an owner's. Paste an owner's" || !got.Levels[2].Administers || got.Levels[1].Unavailable != "" {
		t.Errorf("the levels are %+v", got.Levels)
	}
	if !slices.Equal(got.Scope, []string{"p1", "p2"}) || !got.ScopeOpen || !got.Scoped || got.ScopeNames["p1"] != "Web" || got.ScopeDetails["p1"] != "web.example.com" || got.ScopeGroups["p1"] != "Sites" {
		t.Errorf("the scope is %+v", got)
	}
	if got.VendorAccount != "Acme" || got.ActionURL != "https://robots.example.com/members" || got.GrantWhole != "every project it reaches" ||
		got.GrantAccount != "the whole account" || !slices.Equal(got.GrantScope, []string{"p1", "p2"}) {
		t.Errorf("around it stands %+v", got)
	}
	logs, billing := got.Grants[0], got.Grants[1]
	if logs.Name != "logs.read" || logs.Write || logs.InLevel != "build" || logs.ScopeKind != "project" || logs.MaxHours != seataccess.MaxGrantHours {
		t.Errorf("one permission is %+v", logs)
	}
	if !billing.Write || billing.ScopeKind != seataccess.GrantScopeAccount || billing.Unavailable != "The key lacks it" ||
		!slices.Equal(billing.Missing, []string{"Billing: Edit"}) || billing.ActionURL != "https://robots.example.com/key" {
		t.Errorf("the other is %+v", billing)
	}
}

// WHAT THE COMPANY'S KEY LACKS FOR A GRANT is added at the vendor, called as its module is
// and not by the connection's name.
func TestAGrantThatWaitsNamesTheVendor(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.options.Grants = []ask.GrantOffer{{Value: "billing", Closed: &ask.Closed{Why: "The key lacks it", Fix: "Billing: Edit"}}}
	const remedy = "Add Billing: Edit to the company's own credential at Acme Robots, or remove the grant"
	found := w.sync(strings.Replace(robotAda, "dns.write", "billing", 1))
	if !slices.ContainsFunc(found, func(f integration.Finding) bool { return f.Kind == integration.FindingGrantShort && f.Remedy == remedy }) {
		t.Errorf("it says %+v", found)
	}
	// SO DOES A PASS THAT ONLY LOOKS, which is recorded as this one is.
	in := w.input(w.company(strings.Replace(robotAda, "dns.write", "billing", 1)))
	in.Sink, in.Open.Sink = nil, nil
	if again := w.run(in); !reflect.DeepEqual(again, found) {
		t.Errorf("a look says %+v, where the sync said %+v", again, found)
	}
}

// THE FIRST AGENT'S PAGE IS OPEN WITH NOBODY ON, at a vendor that only the agents can look
// at. The program is not asked then, and a person names what the agent reaches.
func TestTheFirstAgentIsGivenWhatAPersonNames(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.definition = strings.Replace(w.definition, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)
	w.program["options"] = func(context.Context, asktest.Question) (any, error) { return nil, errors.New("asked with nobody on") }
	in := w.input(w.company())
	sess, err := in.Vendor.Open(t.Context(), in.Open)
	if err != nil {
		t.Fatal(err)
	}
	got, err := seataccess.ReadOptions(t.Context(), in.Vendor, sess, in.Open, "desk")
	if err != nil {
		t.Fatal(err)
	}
	const none = "Once an agent is on here, this lists what Acme Robots shows it. Name the first project yourself."
	if !got.ScopeOpen || len(got.Scope) != 0 || got.ScopeUnlisted != none || len(got.Levels) != 3 {
		t.Errorf("it offers %+v", got)
	}
}

// WHAT A PERSON TYPES IS HELD TO A PATTERN THE BROWSER READS, and never to Go's: there `\A` is
// the letter A, so no entry ever fits and a first agent can be given nothing. One that a browser
// isn't given is said in words all the same. Mutation: send Pattern.String().
func TestATypedEntryIsHeldToAPatternTheBrowserReads(t *testing.T) {
	t.Parallel()
	const plain = "empty: every project}"
	for name, c := range map[string]struct{ shape, typed, format string }{
		"digits":                   {`{pattern: "[0-9]{1,20}", says: "an ID, which is digits alone"}`, "(?:[0-9]){1,20}", "an ID, which is digits alone"},
		"more ways with each turn": {`{pattern: "[a-z]+(/[a-z]+)+", says: "a whole path"}`, "", "a whole path"},
		"none":                     {"", "", ""},
	} {
		w := newWorks(t)
		if strings.Count(w.definition, plain) != 1 {
			t.Fatal("the definition no longer says what an agent reaches")
		}
		if c.shape != "" {
			w.definition = strings.Replace(w.definition, plain, "empty: every project, shape: "+c.shape+"}", 1)
		}
		in := w.input(w.company())
		sess, err := in.Vendor.Open(t.Context(), in.Open)
		if err != nil {
			t.Fatal(err)
		}
		got, err := seataccess.ReadOptions(t.Context(), in.Vendor, sess, in.Open, "desk")
		if err != nil || got.ScopeTyped != c.typed || got.ScopeFormat != c.format {
			t.Errorf("%s: the page is given %q, in words %q (%v), want %q and %q", name, got.ScopeTyped, got.ScopeFormat, err, c.typed, c.format)
		}
	}
}

// THE FIRST AGENT DOESN'T WAIT FOR ITSELF at such a vendor: the sync that finds out who it is
// asks first what it can be given. From then on the program looks as that agent.
func TestTheFirstAgentIsTurnedOnBeforeAnybodyCanLook(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.definition = strings.Replace(w.definition, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)
	var as []string
	w.program["options"] = func(_ context.Context, q asktest.Question) (any, error) {
		var asked ask.OptionsQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		for _, a := range asked.Agents {
			as = append(as, a.Handle)
		}
		return w.options, nil
	}
	if found := w.sync(robotAda); len(found) != 0 || len(as) != 0 {
		t.Errorf("the first agent's sync tells %+v, and the program looked as %q", found, as)
	}
	w.did("ada", "ok", "ada create 1/2", "ada create 2/2")
	if got := w.robots[0].Grants; len(got) != 1 || got[0].Permission != "dns.write" {
		t.Errorf("the first agent was given %+v, where nobody can say yet what there is to give", got)
	}

	w.sync(robotAda, robotBob)
	if w.did("bob", "ok", "bob create 1/2", "bob create 2/2"); !slices.Equal(as, []string{"ada"}) {
		t.Errorf("with one agent known the program looks as %q", as)
	}
}

// NOBODY LOOKS AS AN AGENT THAT WAITS FOR A PERSON THERE, though its account is known by then:
// a request of its own can't be signed yet, which would fail the whole pass and keep it, and
// each agent that works, where they are. Once somebody let it in the program looks as it too.
func TestAnAgentThatWaitsForAPersonIsNotLookedAs(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.definition = strings.Replace(w.definition, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)
	var as []string
	w.program["options"] = func(_ context.Context, q asktest.Question) (any, error) {
		var asked ask.OptionsQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		as = nil
		for _, a := range asked.Agents {
			as = append(as, a.Handle)
		}
		return w.options, nil
	}
	letIn := false
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.ChangeQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		answer, err := w.change(ctx, q)
		if out, ok := answer.(*ask.ChangeAnswer); ok && err == nil && !letIn {
			for _, r := range w.robots {
				r.On = r.On && r.For != asked.Agent.Handle
			}
			out.Waits = &ask.Waits{For: "Let it in"}
		}
		return answer, err
	}
	waits := func(handle string) bool { return strings.HasPrefix(w.went(handle), string(seataccess.OutcomeWaiting)) }
	for range 2 { // Its account is known from the first pass on.
		if w.sync(robotAda); !waits("ada") || len(as) != 0 {
			t.Fatalf("ada's sync ended as %q, and the program looked as %q", w.went("ada"), as)
		}
	}
	letIn = true
	w.sync(robotAda)
	w.sync(robotAda)
	if w.did("ada", "ok"); !slices.Equal(as, []string{"ada"}) {
		t.Errorf("once somebody let ada in the program looks as %q", as)
	}
	letIn = false
	w.sync(robotAda, robotBob)
	if w.sync(robotAda, robotBob); w.went("ada") != "ok" || !waits("bob") || !slices.Equal(as, []string{"ada"}) {
		t.Errorf("while bob waits ada's sync ends as %q and bob's as %q, and the program looks as %q", w.went("ada"), w.went("bob"), as)
	}

	// Without bob nothing is missing, for he has shown nothing yet. Without ada something is.
	able := func() (who []string, every bool) {
		t.Helper()
		c := w.company(robotAda, robotBob)
		of, err := connection.Of(c, "desk")
		if err != nil {
			t.Fatal(err)
		}
		if who, every, err = of.Able(w.known(c), w.sealed.Held); err != nil {
			t.Fatal(err)
		}
		return who, every
	}
	if who, every := able(); !slices.Equal(who, []string{"ada"}) || !every {
		t.Errorf("while bob waits %q can be looked as, which is all: %v", who, every)
	}
	w.robots[0].On = false // somebody turned hers off there
	w.sync(robotAda, robotBob)
	if who, every := able(); len(who) != 0 || every {
		t.Errorf("once ada's account is off there %q can be looked as, which is all: %v", who, every)
	}
}

// A TOOL'S PROGRAM IS TOLD WHAT THE DOCUMENT GIVES ITS AGENT, without a permission whose
// time is over.
func TestWhatAnAgentMayIsWhatItHoldsNow(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	of, err := connection.Of(w.company("Ada, integrations: {desk: {enabled: true, level: build, scope: [p1], grants: "+
		"[{permission: dns.write}, {permission: logs.read, expires_at: 2026-12-27T06:00:00Z}]}}", robotBob), "desk")
	if err != nil {
		t.Fatal(err)
	}
	at := func(hour int) fleettime.Clock {
		return fleettime.New(func() time.Time { return time.Date(2026, 12, 27, hour, 0, 0, 0, time.UTC) }, nil)
	}
	forever, ends := ask.Grant{Permission: "dns.write"}, ask.Grant{Permission: "logs.read"}
	for hour, grants := range map[int][]ask.Grant{1: {forever, ends}, 7: {forever}} {
		want := ask.Access{Level: "build", Scope: []string{"p1"}, Grants: grants}
		if as, got := of.Access("ada", at(hour)); as != "" || !reflect.DeepEqual(got, want) {
			t.Errorf("at %d ada may %+v, want %+v", hour, got, want)
		}
	}
	if _, got := of.Access("bob", at(1)); got.Level != of.Module.Levels()[0].Value || got.Scope != nil || got.Grants != nil {
		t.Errorf("an agent whose level is unsaid may %+v", got)
	}
}

// A CREDENTIAL THE PROGRAM MADE IS RENEWED BEFORE IT ENDS, and one that never lasts long
// only once most of its time is over.
func TestAProgramsCredentialIsRenewedInTime(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		age, left time.Duration
		renewed   bool
	}{
		"long to go":           {24 * time.Hour, 200 * 24 * time.Hour, false},
		"soon over":            {300 * 24 * time.Hour, 2 * 24 * time.Hour, true},
		"short, and just made": {time.Hour, 23 * time.Hour, false},
		"short, and old":       {20 * time.Hour, 4 * time.Hour, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorks(t)
			w.sync(robotAda)
			rec, _ := w.ledger.Record("desk", "ada")
			made := *rec.Credential
			made.MintedAt = time.Now().UTC().Add(-c.age)
			rec.Credential = &made
			if err := w.ledger.Put(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
			w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
				all, err := w.accounts(ctx, q)
				if err == nil {
					all.(ask.AccountsAnswer).Agents["ada"].Ends = time.Now().UTC().Add(c.left)
				}
				return all, err
			}
			var had *ask.Seen
			w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
				var asked ask.ChangeQuestion
				if err := q.Into(&asked); err != nil {
					return nil, err
				}
				had = asked.Have
				return w.change(ctx, q)
			}
			found := w.sync(robotAda)
			var want []string
			if c.renewed {
				want = []string{"ada mint 1/1"}
				// THE OLD ONE STILL WORKS, so the program is not told that it is gone.
				if had == nil || had.Credential != ask.Good || had.Ends.IsZero() {
					t.Errorf("the mint is told that the account has %+v", had)
				}
			}
			w.did("ada", "ok", want...)
			if len(found) != 0 {
				t.Errorf("a person is told %+v", found)
			}
		})
	}
}

// THE TEST ON AN AGENT'S OWN FORM is the program's look at the account that what is typed
// signs in to, before it is saved.
func TestAProgramTestsAnAgentsForm(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(48 * time.Hour)
	day := soon.UTC().Format(time.DateOnly)
	chosen := ask.Access{Level: "build", Scope: []string{"p1"}}
	for name, c := range map[string]struct {
		seen  *ask.Seen
		err   error
		apart bool // the program answers without a request
		want  string
	}{
		"its account": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Name: "ada-bot", Access: chosen},
			want: "works: Works. Acme Robots accepts it. | Signs in as: ada-bot"},
		"one that may do more": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Access: ask.Access{Level: "admin", Scope: []string{"p1"}}},
			want: "refused: Its account has the level Admin, and you chose Build. | ! Change that at Acme Robots, or choose here what it has there."},
		"one that may do what nobody knows": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Access: ask.Access{Scope: []string{"p1"}}},
			want: "refused: Its account has no level that Crewlet knows, and you chose Build. | ! Change that at Acme Robots, or choose here what it has there."},
		"one that reaches more": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Access: ask.Access{Level: "build"}},
			want: "refused: Its account may do something else than you chose here. | ! Change that at Acme Robots, or choose here what it has there."},
		"one without a name": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Access: chosen},
			want: "works: Works. Acme Robots accepts it. | Signs in as: rob-7"},
		"one that ends": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Ends: soon, Access: chosen},
			want: "works: Works. Acme Robots accepts it. | Signs in as: rob-7 | Expires: " + day + " | ! It expires soon. Create its replacement before " + day + "."},
		"one that nobody was asked about": {seen: &ask.Seen{There: true, On: true, ID: "rob-7", Access: chosen}, apart: true,
			want: "unchecked: Nothing to test yet. Crewlet asks Acme Robots once this agent works there. | Signs in as: rob-7"},
		"none": {seen: &ask.Seen{},
			want: "refused: Acme Robots did not accept this token. | ! Make a new one at Acme Robots and paste it here."},
		"one off": {seen: &ask.Seen{There: true, ID: "rob-7"}, want: "refused: Acme Robots has turned this account off. | ! Turn it on there, then test again."},
		"refused": {seen: &ask.Seen{Refused: &ask.Refused{Said: "It is a person's.", Remedy: "Paste a robot's.", URL: "https://robots.example.com/keys"}},
			want: "refused: Acme Robots does not work with this. | ! It is a person's. Paste a robot's. <https://robots.example.com/keys>"},
		"none of them": {err: &ask.Refused{Said: "The key is read-only.", Remedy: "Paste an owner's.", URL: "https://robots.example.com/team"},
			want: "refused: Acme Robots does not work with this. | ! The key is read-only. Paste an owner's. <https://robots.example.com/team>"},
		"unread":   {seen: &ask.Seen{Failed: "It answered 500."}, want: "unreachable: The Acme Robots module could not say whether this works. Nothing was saved. Try again. | said: It answered 500."},
		"unasked":  {want: "unreachable: The Acme Robots module could not say whether this works. Nothing was saved. Try again. | said: the integration's program said nothing about its account"},
		"a broken": {err: errors.New("no such host"), want: "unreachable: The Acme Robots module could not say whether this works. Nothing was saved. Try again. | said: no such host"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked ask.AccountsQuestion
			seen, fails := c.seen, c.err
			asks := robotsAsk(httpxtest.InProcess(t, answers(http.StatusOK, `{}`)), func(ctx context.Context, q asktest.Question) (any, error) {
				if !c.apart {
					if _, err := q.Get(ctx, "https://api.robots.example.com/v1/me", "agent"); err != nil {
						return nil, err
					}
				}
				answer := ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": seen}}
				if errors.As(fails, &answer.Refused) {
					return answer, q.Into(&asked)
				}
				return answer, errors.Join(q.Into(&asked), fails)
			})
			of := connected(t, moduletest.Pasted(), "integrations: {desk: {settings: {key: \"${KEY}\"}}}\n"+
				"roles: [{name: Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}}]\n")
			verdict, err := of.Probe("ada", variables{"KEY": "k"}.read, connection.Means{Asker: asks})(t.Context(), setup.Check{
				Field: "token", Value: func(field string) string { return map[string]string{"token": "typed-token"}[field] }})
			if err != nil {
				t.Fatal(err)
			}
			if got := shown(verdict); got != c.want {
				t.Errorf("it says\n %s\nwant\n %s", got, c.want)
			}
			if len(asked.Agents) != 1 || asked.Agents[0].Handle != "ada" || asked.Agents[0].Settings["token"] != true ||
				asked.Agents[0].Name != "Ada" || !reflect.DeepEqual(asked.Agents[0].Access, chosen) {
				t.Errorf("the program was asked about %+v", asked.Agents)
			}
		})
	}
}

// THE FORM OF AN AGENT THAT IS OFF GOES BY WHAT SAVING IT MAKES, where the document says nothing
// of it: the program is asked about the module's first level, and an account with something else
// is told of that. Nobody chose it, so nobody is told that they did, and what else the agent
// could have is the Agents tab's to choose. WHAT THE DOCUMENT DOES SAY OF ONE THAT IS OFF WAS
// CHOSEN, and so was all that one that is on has.
//
// Mutation: ask the program about no level, or word every difference as one from a choice.
func TestTheTestOfAnAgentThatIsOff(t *testing.T) {
	t.Parallel()
	const reaches, required = "    scope: {label: Projects, one: project, empty: every project}\n", "    scope: {label: Projects, one: project, required: true}\n"
	const levels = `    levels:
      - {value: view, label: View, note: Reads projects.}
      - {value: build, label: Build, note: Starts builds.}
      - {value: admin, label: Admin, note: Manages members., administers: true}
`
	own := func(level string) string {
		return strings.Replace(moduletest.Pasted(), reaches, reaches+"    changes: {level: [\""+level+"\"]}\n", 1)
	}
	narrowed := strings.Replace(moduletest.Pasted(), reaches, required, 1)
	listed := strings.Replace(moduletest.Pasted(), levels, "    levels: program\n", 1)
	for name, c := range map[string]struct {
		file, block string
		has         ask.Access
		asked       string // the level that the program is asked about
		want        string
	}{
		"as saving makes it": {has: ask.Access{Level: "view"}, asked: "view", want: "works: Works. Acme Robots accepts it. | Signs in as: ada-bot"},
		"another level": {has: ask.Access{Level: "admin"}, asked: "view",
			want: "refused: Its account has the level Admin, and this turns Ada on at View. | ! " +
				"Give its account the level View at Acme Robots, or choose Admin on the Agents tab first."},
		"another level, and the module says how a person changes it": {file: own("Make a token with the rights of {level}, and paste it for {agent}."),
			has: ask.Access{Level: "build"}, asked: "view",
			want: "refused: Its account has the level Build, and this turns Ada on at View. | ! " +
				"Make a token with the rights of View, and paste it for Ada, or choose Build on the Agents tab first."},
		"a level that nobody knows": {asked: "view",
			want: "refused: Its account has no level that Crewlet knows, and this turns Ada on at View. | ! " +
				"Give its account the level View at Acme Robots."},
		"narrowed": {has: ask.Access{Level: "view", Scope: []string{"p2", "p1"}}, asked: "view",
			want: "refused: Its account reaches only p1 and p2, and this turns Ada on for every project. | ! " +
				"Let its account reach every project at Acme Robots, or choose the same on the Agents tab first."},
		"narrowed, where every agent has to be": {file: narrowed, has: ask.Access{Level: "view", Scope: []string{"p1"}}, asked: "view",
			want: "refused: Its account reaches only p1, and no project is chosen for Ada. | ! Choose the same on the Agents tab first."},
		"more than its level": {has: ask.Access{Level: "view", Grants: []ask.Grant{{Permission: "logs.read"}}}, asked: "view",
			want: "refused: Its account may do more than this turns Ada on with. | ! " +
				"Take logs.read from its account at Acme Robots, or choose the same on the Agents tab first."},
		"a level that the vendor lists": {file: listed, has: ask.Access{Level: "admin"},
			want: "refused: Its account has the level admin, and no level is chosen for Ada. | ! Choose admin on the Agents tab first."},
		"a level that the vendor listed once": {file: listed, has: ask.Access{Level: "r7"},
			want: "refused: Its account has the level Release manager, and no level is chosen for Ada. | ! Choose Release manager on the Agents tab first."},
		"narrowed to what the vendor listed once": {has: ask.Access{Level: "view", Scope: []string{"p7"}}, asked: "view",
			want: "refused: Its account reaches only Storefront, and this turns Ada on for every project. | ! " +
				"Let its account reach every project at Acme Robots, or choose the same on the Agents tab first."},
		"none of those that the vendor lists": {file: listed,
			want: "refused: Its account has no level that Crewlet knows, and no level is chosen for Ada. | ! Choose one on the Agents tab first."},

		"off, with a level in the document": {block: "enabled: false, level: build", has: ask.Access{Level: "admin"}, asked: "build",
			want: "refused: Its account has the level Admin, and you chose Build. | ! Change that at Acme Robots, or choose here what it has there."},
		"off, with a scope in the document": {block: "enabled: false, scope: [p1]", has: ask.Access{Level: "view"}, asked: "view",
			want: "refused: Its account may do something else than you chose here. | ! Change that at Acme Robots, or choose here what it has there."},
		"off, with a grant in the document": {block: "enabled: false, grants: [{id: gaaaaaaaaaa, permission: logs.read, reason: To debug, granted_by: jane, granted_at: 2026-01-02T03:04:05Z}]",
			has: ask.Access{Level: "view"}, asked: "view",
			want: "refused: Its account may do something else than you chose here. | ! Change that at Acme Robots, or choose here what it has there."},
		"on, with no level in the document": {block: "enabled: true", has: ask.Access{Level: "admin"}, asked: "view",
			want: "refused: Its account has the level Admin, and you chose View. | ! Change that at Acme Robots, or choose here what it has there."},
		"on, with none of those that the vendor lists": {file: listed, block: "enabled: true", has: ask.Access{Level: "admin"},
			want: "refused: Its account has the level admin, and no level is chosen for Ada. | ! Choose admin on the Agents tab first."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked ask.AccountsQuestion
			asks := robotsAsk(httpxtest.InProcess(t, answers(http.StatusOK, `{}`)), func(ctx context.Context, q asktest.Question) (any, error) {
				_, err := q.Get(ctx, "https://api.robots.example.com/v1/me", "agent")
				return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": {There: true, On: true, ID: "rob-7", Name: "ada-bot", Access: c.has}}},
					errors.Join(err, q.Into(&asked))
			})
			role := "{name: Ada}"
			if c.block != "" {
				role = "{name: Ada, integrations: {desk: {" + c.block + "}}}"
			}
			of := connected(t, cmp.Or(c.file, moduletest.Pasted()), "integrations: {desk: {settings: {key: \"${KEY}\"}}}\nroles: ["+role+"]\n")
			of.LastNamed = func() seataccess.Options {
				return seataccess.Options{UnlistedLevels: []seataccess.Level{{ID: "r7", Name: "Release manager"}}, ScopeNames: map[string]string{"p7": "Storefront"}}
			}
			verdict, err := of.Probe("ada", variables{"KEY": "k"}.read, connection.Means{Asker: asks})(t.Context(), setup.Check{
				Field: "token", Value: func(field string) string { return map[string]string{"token": "typed-token"}[field] }})
			if err != nil {
				t.Fatal(err)
			}
			if got := shown(verdict); got != c.want {
				t.Errorf("it says\n %s\nwant\n %s", got, c.want)
			}
			if len(asked.Agents) != 1 || asked.Agents[0].Access.Level != c.asked {
				t.Errorf("the program was asked about %+v, want the level %q", asked.Agents, c.asked)
			}
		})
	}
}

// robotsAsk has accounts answer for the robots' program, which reaches the vendor by way.
func robotsAsk(
	way *http.Client, accounts func(context.Context, asktest.Question) (any, error),
) func(*connection.Connection, *call.Caller, connection.Stored) (*ask.Asker, error) {
	return func(of *connection.Connection, _ *call.Caller, stored connection.Stored) (*ask.Asker, error) {
		sender, err := call.New(call.Options{Definition: of.Module, Connection: of.Name, Stored: stored, HTTP: way})
		if err != nil {
			return nil, err
		}
		return ask.New(ask.Options{Definition: of.Module, Connection: of.Name, Program: host.Program{Module: "robots"}, Sender: sender, Stored: stored,
			Runner: asktest.Program{"accounts": accounts}})
	}
}

// robotsForm is what the Test of Ada's form at the robots' says, where a person makes the robot
// and the form asks for settings, with typed in it.
func robotsForm(t *testing.T, settings, field string, typed map[string]string, by connection.Means) setup.Verdict {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), setup.VerifyBudget)
	defer cancel()
	const token = "  settings:\n    token: {kind: secret, label: Token}\n"
	const signed = "  agent:\n    headers: {Authorization: \"Bearer {agent.token}\"}\n"
	file := moduletest.Pasted()
	if !strings.Contains(file, token) || !strings.Contains(file, signed) {
		t.Fatalf("the robots' form is another one now:\n%s", file)
	}
	file = strings.Replace(file, token, settings, 1)
	switch {
	case !strings.Contains(settings, "    token: "):
		file = strings.Replace(file, signed, "", 1)
	case strings.Contains(settings, "    id: "):
		file = strings.Replace(file, signed, strings.Replace(signed, "headers: {", "headers: {X-Id: \"{agent.id}\", ", 1), 1)
	}
	of := connected(t, file, "integrations: {desk: {settings: {key: \"${KEY}\"}}}\n"+
		"roles: [{name: Ada, integrations: {desk: {enabled: true, level: build}}}]\n")
	verdict, err := of.Probe("ada", variables{"KEY": "k"}.read, by)(ctx, setup.Check{
		Field: field, Value: func(field string) string { return typed[field] }})
	if err != nil {
		t.Fatal(err)
	}
	secrets := slices.Collect(maps.Values(typed))
	setuptest.Said(t, "the test", verdict, secrets...)
	return verdict
}

// TestAKeyThatIsNotTakenIsSaidOfTheKey holds that a form whose vendor knows nobody by what was
// just pasted names that by the form's own label, and where another is made as the form's steps
// have it. Where nothing was pasted the form says that nobody is there, which is true then.
// Mutation: say of every form that there is no account.
func TestAKeyThatIsNotTakenIsSaidOfTheKey(t *testing.T) {
	t.Parallel()
	const keys, nobody = "https://robots.example.com/keys", "refused: Acme Robots has no account for this. | ! Check each answer against Acme Robots."
	const token = "  settings:\n    token: {kind: secret, label: API token}\n"
	const refused = "refused: Acme Robots did not accept this API token. | ! Make a new one at Acme Robots and paste it here."
	pasted := map[string]string{"token": "typed-token"}
	for name, c := range map[string]struct {
		settings, field string
		typed           map[string]string
		want            string
	}{
		"it has no page":       {token, "token", pasted, refused},
		"its steps link none":  {"  steps: [Add a robot.]\n" + token, "token", pasted, refused},
		"its steps link one":   {"  steps: [\"Open [the keys](" + keys + ").\", \"Copy it.\"]\n" + token, "token", pasted, refused + " <" + keys + ">"},
		"they link that twice": {"  steps: [\"Open [the keys](" + keys + ").\", \"Back [there](" + keys + "), copy it.\"]\n" + token, "token", pasted, refused + " <" + keys + ">"},
		"they link two":        {"  steps: [\"Sign in [there](https://robots.example.com/in).\", \"Open [the keys](" + keys + ").\"]\n" + token, "token", pasted, refused},
		"one is each agent's":  {"  steps: [\"Open [its keys](" + keys + "/{agent.handle}).\"]\n" + token, "token", pasted, refused + " <" + keys + "/ada>"},
		"one takes an answer":  {"  steps: [\"Open [its keys](" + keys + "/{agent.number}).\"]\n" + token + "    number: {kind: text, label: Number}\n", "token", map[string]string{"token": "typed-token", "number": "7"}, refused},
		"two that sign together": {"  settings:\n    id: {kind: secret, label: Access key}\n    token: {kind: secret, label: Robot's secret}\n", "token",
			map[string]string{"token": "typed-token", "id": "typed-id"},
			"refused: Acme Robots did not accept this access key and this robot's secret. | ! Make new ones at Acme Robots and paste them here."},
		"one that was left out": {"  settings:\n    number: {kind: text, label: Number}\n    token: {kind: secret, label: Token, optional: true}\n", "number",
			map[string]string{"number": "7"}, nobody},
		"a form without one": {"  settings:\n    number: {kind: text, label: Number}\n", "number", map[string]string{"number": "7"}, nobody},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asks := robotsAsk(httpxtest.InProcess(t, answers(http.StatusUnauthorized, `{}`)), func(ctx context.Context, q asktest.Question) (any, error) {
				_, err := q.Get(ctx, "https://api.robots.example.com/v1/me", "company")
				return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": {}}}, err
			})
			if got := shown(robotsForm(t, c.settings, c.field, c.typed, connection.Means{Asker: asks})); got != c.want {
				t.Errorf("it says\n %s\nwant\n %s", got, c.want)
			}
		})
	}
}

// TestAnAgentsTestSaysThatTheVendorIsOutOfReach holds an agent's form to the sentence of the
// company's, whatever its program makes of a vendor that does not answer: the engine's words,
// words of its own, or that nobody is there. Mutation: lay what failed on the module.
func TestAnAgentsTestSaysThatTheVendorIsOutOfReach(t *testing.T) {
	t.Parallel()
	const me, raw = "https://api.robots.example.com/v1/me", "GET https://api.robots.example.com/v1/me: no answer: dial tcp: connection refused"
	const away = "unreachable: Acme Robots could not be reached: the connection was refused or timed out. Nothing was saved. Try again. | said: "
	const slow = "unreachable: Acme Robots did not answer within 10s. Nothing was saved. Try again. | said: "
	const module = "unreachable: The Acme Robots module could not say whether this works. Nothing was saved. Try again. | said: "
	const own = "Robots is away."
	repeats := func(err error) *ask.Seen { return &ask.Seen{Failed: "reading the robot: " + err.Error()} }
	failed := func(error) *ask.Seen { return &ask.Seen{Failed: own} }
	nobody := func(error) *ask.Seen { return &ask.Seen{} }
	for name, c := range map[string]struct {
		answers int                   // how many requests the vendor answers first
		hangs   bool                  // the next one is taken and never answered
		says    func(error) *ask.Seen // what the program makes of that
		want    string
	}{
		"it repeats what it was told": {says: repeats, want: away + "reading the robot: " + raw},
		"it has words of its own":     {says: failed, want: away + own},
		"it says nothing of her":      {says: func(error) *ask.Seen { return nil }, want: away + "the integration's program said nothing about its account"},
		"it finds nobody":             {says: nobody, want: away + raw},
		"it finds nobody after an answer": {answers: 1, says: nobody,
			want: "refused: Acme Robots did not accept this token. | ! Make a new one at Acme Robots and paste it here."},
		"it breaks off later":               {answers: 1, says: repeats, want: away + "reading the robot: " + raw},
		"it fails for something else later": {answers: 1, says: failed, want: module + own},
		"it hangs":                          {hangs: true, says: failed, want: slow + own},
		"it hangs and finds nobody":         {hangs: true, says: nobody, want: slow + "GET " + me + ": no answer: context deadline exceeded"},
		"it hangs later":                    {answers: 1, hangs: true, says: failed, want: slow + own},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				over := make(chan struct{})
				defer close(over)
				left := c.answers
				vendor := httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if left--; left < 0 {
						<-over
					}
					fmt.Fprint(w, `{}`)
				}))
				if !c.hangs {
					vendor = &http.Client{Transport: &breaks{after: c.answers, to: vendor.Transport}}
				}
				asks := robotsAsk(vendor, func(ctx context.Context, q asktest.Question) (any, error) {
					var asked ask.AccountsQuestion
					if err := q.Into(&asked); err != nil {
						return nil, err
					}
					if got := asked.Until.Sub(asked.Now); got != setup.VerifyBudget {
						t.Errorf("the program is given %s of the form's %s", got, setup.VerifyBudget)
					}
					// A PROGRAM GIVES UP IN TIME TO SAY SO, as the SDK has it do.
					ctx, stop := context.WithCancel(ctx)
					defer stop()
					time.AfterFunc(9*time.Second, stop)
					for range c.answers {
						if _, err := q.Get(ctx, me, "agent"); err != nil {
							return nil, err
						}
					}
					_, err := q.Get(ctx, me, "agent")
					if err == nil {
						return nil, errors.New("the vendor answered")
					}
					return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": c.says(err)}}, nil
				})
				got := shown(robotsForm(t, "  settings:\n    token: {kind: secret, label: Token}\n", "token",
					map[string]string{"token": "typed-token"}, connection.Means{Asker: asks}))
				if got != c.want {
					t.Errorf("it says\n %s\nwant\n %s", got, c.want)
				}
			})
		})
	}
}

// breaks is a way to a vendor that nobody is at any longer once so many requests went it.
type breaks struct {
	after int
	to    http.RoundTripper
}

func (b *breaks) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.after--; b.after < 0 {
		return shut{}.RoundTrip(r)
	}
	return b.to.RoundTrip(r)
}

// AN ACCOUNT A PERSON MADE IS READ BY THE PROGRAM and changed by the person.
func TestAProgramReadsAnAccountAPersonMade(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.definition = moduletest.Pasted()
	w.robots = []*robot{{ID: "rob-7", For: "ada", On: true, Tokens: []string{"t"}, Access: ask.Access{Level: "build", Scope: []string{"p2"}}}}

	w.sync("Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}")
	w.did("ada", "waiting: Fill in its \"Token\".")
	if err := w.sealed.Record(t.Context(), robotToken, "pasted"); err != nil {
		t.Fatal(err)
	}
	w.sync("Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}")
	w.did("ada", "waiting: Let its account reach Web at Acme Robots, or choose here what it has there.")
	if rec, _ := w.ledger.Record("desk", "ada"); rec.Account == nil || rec.Account.ID != "rob-7" {
		t.Errorf("the ledger has it as %+v", rec.Account)
	}
	w.sync("Ada, integrations: {desk: {enabled: true, level: build, scope: [p2]}}")
	w.did("ada", "ok")
	w.robots[0].On = false
	w.sync("Ada, integrations: {desk: {enabled: true, level: build, scope: [p2]}}")
	w.did("ada", "failed: its account is turned off at Acme Robots")
	w.robots = nil
	w.sync("Ada, integrations: {desk: {enabled: true, level: build, scope: [p2]}}")
	w.did("ada", "waiting: Acme Robots no longer takes its \"Token\". Paste a new one.")
}

// pastedWithWebhooks is [moduletest.Hooked] where a person adds each webhook.
func pastedWithWebhooks() string {
	return strings.NewReplacer(register, "  steps: [Add the address with this secret.]\n",
		"    number: {label: Webhook, by: program}\n", "").Replace(moduletest.Hooked())
}

// AN ACCOUNT THAT A PERSON MAKES IS NAMED TO THE PROGRAM ONCE IT SAID WHOSE IT IS. What the
// engine has of the agent before that can be a secret that it made itself, and a program that is
// handed an account looks for the one with that id, and finds that there is none.
func TestAProgramIsNamedNoAccountItDidNotSay(t *testing.T) {
	t.Parallel()
	const role = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}"
	w := newWorks(t)
	w.definition = pastedWithWebhooks()
	w.robots = []*robot{{ID: "rob-7", For: "ada", On: true, Tokens: []string{"t"}, Access: ask.Access{Level: "build", Scope: []string{"p1"}}}}
	var named []string
	w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.AccountsQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		for _, m := range asked.Agents {
			if m.Account == nil {
				named = append(named, "none")
			} else {
				named = append(named, m.Account.ID)
			}
		}
		return w.accounts(ctx, q)
	}
	w.sync(role)
	w.did("ada", "waiting: Fill in its \"Token\".")
	if err := w.sealed.Record(t.Context(), robotToken, "pasted"); err != nil {
		t.Fatal(err)
	}
	w.sync(role)
	w.did("ada", "ok")
	w.sync(role)
	if want := []string{"none", "rob-7"}; !slices.Equal(named, want) {
		t.Errorf("the program is told that the agent has %q, want %q", named, want)
	}
}

// EVERY CHANGE CAN BE READ before it is made, whether or not the file words it.
func TestEveryChangeOfAProgramsHasItsStep(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	vendor, _ := seataccess.VendorOf(w.company(), "desk")
	for _, op := range seataccess.Ops() {
		steps := vendor.Steps(seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", op,
			seataccess.Desired{Enabled: true, Level: "build", Grants: []seataccess.Grant{{Permission: "dns.write"}}}, seataccess.Observed{Exists: true})
		if len(steps) == 0 {
			t.Errorf("%s has no step", op)
		}
		for _, s := range steps {
			if s.Text == "" || strings.Contains(s.Text, "{") || !s.Verb.Valid() || s.By != seataccess.ByCrewlet {
				t.Errorf("%s has the step %+v", op, s)
			}
		}
	}
}

// AN ACCOUNT MADE WITHOUT A WEBHOOK IS SAID ONCE THERE IS AN ADDRESS TO GIVE THE VENDOR, where
// one comes with the account alone: no later pass adds it. The connection works without: this
// is no fault of the account.
func TestAnAccountWithoutAWebhookIsSaid(t *testing.T) {
	t.Parallel()
	const hooks = "MODULE_DESK__HOOK__"
	w := newWorks(t)
	withAccount := strings.Replace(moduletest.Apps(), register, "  steps: {company: [Add its address.]}\n", 1)
	w.definition = withAccount
	said := func(base string, roles ...string) []string {
		t.Helper()
		in := w.input(w.company(roles...))
		in.Open.WebhookBase = base
		var without []string
		for _, f := range w.run(in) {
			if phase, _ := f.Kind.Verdict(); f.Kind != integration.FindingCoveragePartial || phase != integration.PhaseReady {
				t.Errorf("it tells %+v", f)
			}
			without = append(without, f.Subjects...)
		}
		return without
	}
	said("", robotAda, robotBob)
	w.did("bob", "ok", "ada create 1/2", "ada create 2/2", "bob create 1/2", "bob create 2/2")
	if got := said("", robotAda, robotBob); got != nil {
		t.Errorf("with no address to give the vendor it tells of %q", got)
	}
	if got := said(public, robotAda, robotBob); !slices.Equal(got, []string{"ada", "bob"}) {
		t.Errorf("of two accounts without a webhook it tells of %q", got)
	}
	if err := w.sealed.Record(t.Context(), hooks+"ADA", "s-1"); err != nil {
		t.Fatal(err)
	}
	if got := said(public, robotAda, robotBob); !slices.Equal(got, []string{"bob"}) {
		t.Errorf("once one has its secret it tells of %q", got)
	}
	if got := said(public, robotAda, "Bob, integrations: {desk: {enabled: false}}"); got != nil {
		t.Errorf("of an agent that is off it tells %q", got)
	}

	// WHERE A PERSON PASTES IT, their form says what is left to do, and where the program gives
	// it to the vendor, the program does.
	w.program["webhook"] = func(context.Context, asktest.Question) (any, error) { return ask.WebhookAnswer{}, nil }
	for name, definition := range map[string]string{
		"a person pastes": strings.Replace(withAccount, "{company: [Add its address.]}", "{company: [Add its address.], agent: [Add its own.]}", 1),
		"the program has": moduletest.Apps(),
	} {
		w.definition = definition
		if got := said(public, robotAda, robotBob); got != nil {
			t.Errorf("where %s the address it tells of %q", name, got)
		}
	}
}
