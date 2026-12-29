package connection_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const (
	handAda    = "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1]}}"
	handAdaOff = "Ada, integrations: {desk: {enabled: false, level: build, scope: [p1]}}"

	adasNumber = "MODULE_DESK__NUMBER__ADA"
)

// newByHand is the robots' vendor where a person makes each account and pastes its token, and
// the program sees to its webhook. Ada has an account there, and nothing is pasted for her yet.
func newByHand(t *testing.T) *works {
	t.Helper()
	w := newHooked(t)
	w.definition = moduletest.Hooked()
	w.robots = []*robot{{ID: "rob-7", For: "ada", On: true, Tokens: []string{"tok-7"}, Access: ask.Access{Level: "build", Scope: []string{"p1"}}}}
	return w
}

// paste saves token as what the agent signs in with.
func (w *works) paste(token string) {
	w.t.Helper()
	if err := w.sealed.Record(w.t.Context(), robotToken, "secret-of-"+token); err != nil {
		w.t.Fatal(err)
	}
}

// newAtWork is [newByHand], as each of as sets it up, once Ada is in and has her webhook.
func newAtWork(t *testing.T, as ...func(*works)) *works {
	t.Helper()
	w := newByHand(t)
	for _, set := range as {
		set(w)
	}
	w.paste("tok-7")
	w.run(w.at(public, handAda))
	if w.did("ada", "ok", "webhook of ada"); w.hooks["ada"].URL != adasInbox {
		t.Fatalf("the premise: her webhook leads to %q", w.hooks["ada"].URL)
	}
	w.seenTo = nil
	return w
}

// ends has the vendor end the token of an agent that is turned off.
func (w *works) ends() {
	w.definition = strings.NewReplacer("\nagent:\n", "\nagent:\n  revoke: {post: https://api.robots.example.com/v1/tokens/end, as: ending}\n",
		"\nauth:\n", "\nauth:\n  ending: {form: {token: \"{agent.token}\"}}\n").Replace(w.definition)
}

// nothingLeft fails where something is still sealed for Ada.
func (w *works) nothingLeft() {
	w.t.Helper()
	for _, name := range []string{robotToken, adasSecret, adasNumber} {
		if _, held := w.sealed.Held(name); held {
			w.t.Errorf("%s is still sealed", name)
		}
	}
}

// WHAT CREWLET SET AT AN ACCOUNT THAT A PERSON MADE GOES WITH ITS AGENT, however that goes: once,
// and before anything is forgotten that signs in there. The account is theirs, and stays.
func TestAnAgentThatGoesTakesItsWebhookAlong(t *testing.T) {
	t.Parallel()
	disconnects := func(_ *works, in *seataccess.SyncInput) { in.Disconnect = true }
	removes := func(_ *works, in *seataccess.SyncInput) {
		in.Disconnect, in.Asks = true, map[string]seataccess.Ask{"ada": {Remove: true}}
	}
	for name, c := range map[string]struct {
		as   []func(*works)
		role string
		then func(w *works, in *seataccess.SyncInput)
		ends []string // what else is done at the vendor
	}{
		"turned off":       {role: handAdaOff},
		"left the company": {role: "Bob"},
		"disconnected":     {role: handAda, then: disconnects},
		"disconnected, and nobody can read its account": {role: handAda, then: func(w *works, in *seataccess.SyncInput) {
			w.unreadable("ada")
			in.Disconnect = true
		}},
		"left the company, then disconnected":            {role: "Bob", then: disconnects},
		"disconnected, and its account is to be removed": {role: handAda, then: removes},
		"disconnected, its account to be removed and its token to be ended": {as: []func(*works){(*works).ends}, role: handAda, then: removes,
			ends: []string{"end of tok-7"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAtWork(t, c.as...)
			pass := func() []integration.Finding {
				in := w.at(public, c.role)
				if c.then != nil {
					c.then(w, &in)
				}
				w.seenTo = nil
				return w.run(in)
			}
			found := pass()
			if want := []string{"ada at " + adasInbox + ", to go"}; !slices.Equal(w.seenTo, want) {
				t.Errorf("the program is asked about %q, want %q", w.seenTo, want)
			}
			if _, there := w.hooks["ada"]; there || !slices.Equal(w.changes, append([]string{"no webhook of ada"}, c.ends...)) || len(found) > 0 {
				t.Errorf("her webhook is there still: %t, after %q, and it tells %+v", there, w.changes, found)
			}
			w.nothingLeft()
			if len(w.robots) != 1 || !w.robots[0].On || !slices.Equal(w.robots[0].Tokens, []string{"tok-7"}) {
				t.Errorf("the account a person made is %+v by now", w.robots)
			}
			if rec, there := w.ledger.Record("desk", "ada"); there && rec.Held() {
				t.Errorf("the ledger still has her as %+v", rec.Account)
			}
			if found = pass(); w.seenTo != nil || len(found) > 0 {
				t.Errorf("the next pass asks about %q, and tells %+v", w.seenTo, found)
			}
		})
	}
}

// EACH STEP IS SAID BEFORE IT IS TAKEN, in its turn, and what stays at the app under the last.
func TestTheStepsOfAnAgentWhoseWebhookGoes(t *testing.T) {
	t.Parallel()
	const forgets, leaves = "revoke crewlet: Forget what it signs in to Acme Robots with", " [Its robot stays there.]"
	w := newByHand(t)
	w.definition = strings.Replace(w.definition, "\nagent:\n", "\nagent:\n  leaves: Its robot stays there.\n", 1)
	byProgram := w.definition
	steps := func(op seataccess.Op) (all []string) {
		for _, step := range w.at(public, handAda).Vendor.Steps(
			seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", op, seataccess.Desired{}, seataccess.Observed{Exists: true}) {
			all = append(all, fmt.Sprintf("%s %s: %s [%s]", step.Verb, step.By, step.Text, step.Note))
		}
		return all
	}
	w.definition = strings.NewReplacer("  register: {by: program}\n", "  steps: [Paste the address at the robot.]\n",
		"    number: {label: Webhook, by: program}\n", "").Replace(byProgram)
	if got, want := steps(seataccess.OpDisable), []string{forgets + leaves}; !slices.Equal(got, want) {
		t.Errorf("where a person pasted its address, the steps are\n%q, want\n%q", got, want)
	}
	w.definition = byProgram
	want := []string{"remove crewlet: Take its webhook away at Acme Robots []", forgets + leaves}
	if got := steps(seataccess.OpDisable); !slices.Equal(got, want) {
		t.Errorf("turned off, its steps are\n%q, want\n%q", got, want)
	}
	w.ends()
	want = []string{want[0], forgets + " []", "revoke crewlet: End that at Acme Robots" + leaves}
	for _, op := range []seataccess.Op{seataccess.OpDisable, seataccess.OpRemove} {
		if got := steps(op); !slices.Equal(got, want) {
			t.Errorf("with a token to end, the steps of %q are\n%q, want\n%q", op, got, want)
		}
	}
}

// THE WEBHOOK GOES BEFORE THE CREDENTIAL IS ENDED at the vendor, which would take nothing with
// it afterwards, and what came to nothing is done again with the rest.
func TestAWebhookGoesBeforeItsAgentsTokenIsEnded(t *testing.T) {
	t.Parallel()
	w := newByHand(t)
	w.ends()
	w.paste("tok-7")
	w.run(w.at(public, handAda))

	w.sealed.FailForget = errors.New("the store is away")
	w.run(w.at(public, handAdaOff))
	w.did("ada", "failed: clear "+strings.Join([]string{robotToken, adasSecret, adasNumber}, ", ")+": the store is away", "no webhook of ada")
	w.sealed.FailForget, w.busy = nil, true
	w.run(w.at(public, handAdaOff))
	w.did("ada", "failed: ending what it signed in with at Acme Robots: POST https://api.robots.example.com/v1/tokens/end: "+
		"503, the vendor failed: later (it may have been done)", "no webhook of ada")
	w.nothingLeft()
	// WHAT WENT IS NOT ASKED FOR AGAIN, nor told of, though nothing signs in for it any more.
	w.busy, w.seenTo = false, nil
	if found := w.run(w.at(public, handAdaOff)); len(found) > 0 || w.seenTo != nil {
		t.Errorf("once her token can be ended the program is asked about %q, and it tells %+v", w.seenTo, found)
	}
	w.did("ada", "ok", "end of tok-7")
	var did []string
	rec, _ := w.ledger.Record("desk", "ada")
	for _, step := range rec.Lanes["desk"].Sync.Steps {
		did = append(did, string(step.Step.Verb)+": "+step.Text)
	}
	if want := []string{"remove: Had no webhook to take away at Acme Robots", "revoke: Forget what it signs in to Acme Robots with",
		"revoke: End that at Acme Robots"}; !slices.Equal(did, want) {
		t.Errorf("it did\n%q, want\n%q", did, want)
	}
}

// A WEBHOOK THAT STAYS HOLDS NOTHING UP: the agent signs in nowhere, and a person is told where
// there is one to delete. Of an agent that never got in there is none.
func TestAWebhookThatStaysIsToldOf(t *testing.T) {
	t.Parallel()
	const stays = "Its webhook at Acme Robots may still be there: "
	left := func(detail, remedy, url string) []integration.Finding {
		return []integration.Finding{{Kind: integration.FindingRegistrationOrphaned, Subject: "ada", Title: "Webhook left behind",
			Detail: detail, Remedy: remedy, ActionURL: url}}
	}
	forgets := func(name string) func(*works) {
		return func(w *works) {
			if err := w.sealed.Forget(w.t.Context(), name); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		role  string // "" for one that is off
		then  func(w *works)
		found []integration.Finding
	}{
		"refused": {then: (*works).keepsWebhooks, found: left(stays+"An owner has to let it go", "Delete it under Hooks", "https://api.robots.example.com/hooks")},
		"refused as it left": {role: "Bob", then: (*works).keepsWebhooks,
			found: left("Ada has left the company. "+stays+"An owner has to let it go", "Delete it under Hooks", "https://api.robots.example.com/hooks")},
		"the program breaks": {then: func(w *works) {
			w.program["webhook"] = func(context.Context, asktest.Question) (any, error) { return nil, errors.New("no such host") }
		}, found: left(stays+"no such host", "Delete it at Acme Robots", "")},
		"no node runs the program": {then: func(w *works) { w.runner = stopped{} }, found: left(stays+"the node stops", "Delete it at Acme Robots", "")},
		"its account takes the token no longer": {then: func(w *works) { w.robots[0].Tokens = nil },
			found: left(stays+"It is told who are you?", "Delete it at Acme Robots", "")},
		"its token is gone here": {then: forgets(robotToken),
			found: left(stays+"nothing is left that it signed in with", "Delete it at Acme Robots", "")},
		"its token is gone here, as it left": {role: "Bob", then: forgets(robotToken),
			found: left("Ada has left the company. "+stays+"nothing is left that it signed in with", "Delete it at Acme Robots", "")},
		"the company's key is gone": {then: forgets("KEY"),
			found: left(stays+"the company's own setup is not finished", "Delete it at Acme Robots", "")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAtWork(t)
			c.then(w)
			role := handAdaOff
			if c.role != "" {
				role = c.role
			}
			if found := w.run(w.at(public, role)); !slices.EqualFunc(found, c.found, same) {
				t.Errorf("it tells\n%+v\nwant\n%+v", found, c.found)
			}
			w.nothingLeft()
			if rec, _ := w.ledger.Record("desk", "ada"); rec.Held() {
				t.Errorf("the ledger still has her as %+v", rec.Account)
			}
			w.seenTo = nil
			if found := w.run(w.at(public, role)); !slices.EqualFunc(found, c.found, same) || w.seenTo != nil {
				t.Errorf("the pass after asks about %q, and tells\n%+v\nwant\n%+v", w.seenTo, found, c.found)
			}
		})
	}
}

// stopped is a node that runs no program any more.
type stopped struct{ asktest.Program }

func (stopped) Run(context.Context, host.Program, json.RawMessage, protocol.Calls) (json.RawMessage, error) {
	return nil, errors.New("the node stops")
}

// AN ACCOUNT TO BE REMOVED IS OUT OF THE LEDGER THOUGH SOMETHING OF IT STAYS, all of which is
// told: a disconnect waits until the ledger has none.
func TestARemovedAccountIsForgottenThoughItsWebhookStays(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		as   []func(*works)
		busy bool // the vendor ends no token
		left []string
	}{
		"nothing to end":           {left: []string{"Webhook left behind"}},
		"with a token to end":      {as: []func(*works){(*works).ends}, left: []string{"Webhook left behind"}},
		"whose token is not ended": {as: []func(*works){(*works).ends}, busy: true, left: []string{"Webhook left behind", "Credential left behind"}},
	} {
		w := newAtWork(t, c.as...)
		w.keepsWebhooks()
		w.busy = c.busy
		in := w.at(public, handAda)
		in.Disconnect, in.Asks = true, map[string]seataccess.Ask{"ada": {Remove: true}}
		var left []string
		for _, f := range w.run(in) {
			left = append(left, f.Title)
		}
		if !slices.Equal(left, c.left) {
			t.Errorf("%s: it tells of %q, want %q", name, left, c.left)
		}
		if rec, _ := w.ledger.Record("desk", "ada"); rec.Held() {
			t.Errorf("%s: the ledger still has her as %+v", name, rec.Account)
		}
		w.nothingLeft()
	}
}

// keepsWebhooks has the vendor let no webhook go.
func (w *works) keepsWebhooks() {
	w.program["webhook"] = func(context.Context, asktest.Question) (any, error) {
		return ask.WebhookAnswer{Refused: &ask.Refused{Said: "An owner has to let it go.", Remedy: "Delete it under Hooks.",
			URL: "https://api.robots.example.com/hooks"}}, nil
	}
}

// leftBehind reports whether a webhook is told of that stayed at the vendor.
func leftBehind(found []integration.Finding) bool {
	return slices.ContainsFunc(found, func(f integration.Finding) bool { return f.Kind == integration.FindingRegistrationOrphaned })
}

// ONE THAT WENT AFTER ALL IS TOLD OF NO MORE. What it goes by was still there for another try,
// since the store was away.
func TestAWebhookThatWentIsToldOfNoMore(t *testing.T) {
	t.Parallel()
	w := newAtWork(t)
	good := w.program["webhook"]
	w.keepsWebhooks()
	w.sealed.FailForget = errors.New("the store is away")
	if found := w.run(w.at(public, handAdaOff)); !leftBehind(found) {
		t.Fatalf("the premise: the first try tells %+v", found)
	}
	w.program["webhook"], w.sealed.FailForget = good, nil
	if found := w.run(w.at(public, handAdaOff)); len(found) > 0 || len(w.hooks) != 0 {
		t.Errorf("the second leaves %d webhooks, and tells %+v", len(w.hooks), found)
	}
	w.nothingLeft()
}

// AN AGENT THAT EVER GOT IN MAY HAVE A WEBHOOK, also with something left to do on its account, and
// at an app that doesn't say who signs in. One that never did has none to delete.
func TestWhoseWebhookMayBeThereStill(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		as    func(w *works)
		with  string // what the document says of her there, beside whether she is on
		token string
		has   bool // a webhook
	}{
		"in": {with: ", level: build, scope: [p1]", token: "tok-7", has: true},
		"in, at a level she shouldn't have": {with: ", level: build, scope: [p1]", token: "tok-7", has: true,
			as: func(w *works) { w.robots[0].Level = "view" }},
		"in, at an app that doesn't say so": {token: "tok-7", has: true, as: func(w *works) {
			company, rest, _ := strings.Cut(w.definition, "\nagent:\n")
			before, _, _ := strings.Cut(rest, "  check: {by: program}\n")
			_, after, _ := strings.Cut(rest, "\nwebhook:\n")
			w.definition = company + "\nagent:\n" + before + "\nwebhook:\n" + after
		}},
		"never got in": {with: ", level: build, scope: [p1]", token: "tok-9", as: func(w *works) {
			w.program["accounts"] = func(context.Context, asktest.Question) (any, error) {
				return ask.AccountsAnswer{Agents: map[string]*ask.Seen{"ada": {}}}, nil
			}
		}},
	} {
		w := newByHand(t)
		if c.as != nil {
			c.as(w)
		}
		w.paste(c.token)
		w.run(w.at(public, "Ada, integrations: {desk: {enabled: true"+c.with+"}}"))
		if _, there := w.hooks["ada"]; there != c.has {
			t.Fatalf("%s: the premise: she has a webhook: %t, after %s", name, there, w.went("ada"))
		}
		w.keepsWebhooks()
		found := w.run(w.at(public, "Ada, integrations: {desk: {enabled: false"+c.with+"}}"))
		if leftBehind(found) != c.has || len(found) > 1 {
			t.Errorf("%s: it tells %+v", name, found)
		}
		w.nothingLeft()
	}
}

// AN AGENT IS TOLD TO THE PROGRAM BY NAME WHERE NO VENDOR COULD REACH THIS DEPLOYMENT, and an
// address it doesn't have is none: the program knows its webhook by what it kept of that.
func TestAWebhookGoesWithoutAnAddress(t *testing.T) {
	t.Parallel()
	w := newAtWork(t)
	var asked []ask.WebhookQuestion
	w.program["webhook"] = func(_ context.Context, q asktest.Question) (any, error) {
		var about ask.WebhookQuestion
		err := q.Into(&about)
		asked = append(asked, about)
		return ask.WebhookAnswer{}, err
	}
	w.run(w.at("", "Bob"))
	if len(asked) != 1 || asked[0].Want != ask.WantGone || asked[0].Address != "" || asked[0].Test || asked[0].Fingerprint != "" {
		t.Fatalf("the program is asked %+v", asked)
	}
	who := asked[0].Agent
	if who == nil || who.Handle != "ada" || who.Name != "Ada" || who.Settings["token"] != true || who.Settings["number"] != "number of ada" {
		t.Errorf("it is told of the agent %+v", who)
	}
}

// WHAT WAS TYPED FOR AN AGENT AND IS NO SECRET LEAVES THE DOCUMENT WITH IT. Its webhook goes all
// the same, by what is sealed, and the program is told of no answer that is there no more.
func TestAWebhookGoesByWhatIsSealed(t *testing.T) {
	t.Parallel()
	const token = "    token: {kind: secret, label: Token}\n"
	w := newByHand(t)
	w.definition = strings.Replace(w.definition, token, "    team: {kind: text, label: Team}\n"+token, 1)
	w.paste("tok-7")
	w.run(w.at(public, "Ada, integrations: {desk: {enabled: true, level: build, scope: [p1], settings: {team: t-1}}}"))
	w.did("ada", "ok", "webhook of ada")
	good := w.program["webhook"]
	var told map[string]any
	w.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var about ask.WebhookQuestion
		if err := q.Into(&about); err != nil {
			return nil, err
		}
		told = about.Agent.Settings
		return good(ctx, q)
	}
	if found := w.run(w.at(public, "Bob")); len(found) > 0 {
		t.Errorf("it tells %+v", found)
	}
	if _, asked := told["team"]; told["token"] != true || asked {
		t.Errorf("the program is told of %+v", told)
	}
	if !slices.Equal(w.changes, []string{"no webhook of ada"}) {
		t.Errorf("at the vendor it did %q", w.changes)
	}
	w.nothingLeft()
}

// WEBHOOKS THAT DON'T GO HAVE ONE MINUTE OF A PASS TOGETHER, so that a disconnect of many agents
// comes to its end: the rest are not asked for, and told of as the others are.
func TestWebhooksThatHangHoldNoDisconnectUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newByHand(t)
		w.robots = nil
		var roles []string
		for i, name := range []string{"Ada", "Bob", "Cleo", "Dan"} {
			handle, token := strings.ToLower(name), fmt.Sprintf("tok-%d", i)
			roles = append(roles, strings.Replace(handAda, "Ada", name, 1))
			w.robots = append(w.robots, &robot{ID: "rob-" + handle, For: handle, On: true, Tokens: []string{token},
				Access: ask.Access{Level: "build", Scope: []string{"p1"}}})
			if err := w.sealed.Record(t.Context(), "MODULE_DESK__TOKEN__"+strings.ToUpper(name), "secret-of-"+token); err != nil {
				t.Fatal(err)
			}
		}
		if found := w.run(w.at(public, roles...)); len(found) > 0 || len(w.hooks) != 4 {
			t.Fatalf("the premise: %d of four have a webhook, and it tells %+v", len(w.hooks), found)
		}
		var asked atomic.Int64
		w.program["webhook"] = func(ctx context.Context, _ asktest.Question) (any, error) {
			asked.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		began, in := time.Now(), w.at(public, roles...)
		in.Disconnect = true
		found := w.run(in)
		if took := time.Since(began); took != time.Minute || asked.Load() != 1 {
			t.Errorf("four webhooks that hang took %s, and %d of them were asked for", took, asked.Load())
		}
		var said []string
		for _, f := range found {
			said = append(said, f.Subject+": "+f.Detail)
		}
		want := []string{"ada: Its webhook at Acme Robots may still be there: it had no answer to \"webhook\" after 1m0s"}
		for _, handle := range []string{"bob", "cleo", "dan"} {
			want = append(want, handle+": Its webhook at Acme Robots may still be there: this pass had no time left to ask for it")
		}
		if slices.Sort(said); !slices.Equal(said, want) {
			t.Errorf("it tells\n%q\nwant\n%q", said, want)
		}
		w.nothingLeft()
	})
}

// A PASS THAT IS OVER FORGETS NOTHING, so the next one can still ask.
func TestAPassThatEndsKeepsWhatAWebhookGoesBy(t *testing.T) {
	t.Parallel()
	w := newAtWork(t)
	good := w.program["webhook"]
	ctx, end := context.WithCancel(t.Context())
	w.program["webhook"] = func(ctx context.Context, _ asktest.Question) (any, error) {
		end()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if report, _ := seataccess.Sync(ctx, w.at(public, handAdaOff)); leftBehind(report.Findings) {
		t.Errorf("a pass that is over tells %+v", report.Findings)
	}
	if _, held := w.sealed.Held(robotToken); !held {
		t.Fatal("a pass that was over forgot what she signs in with")
	}
	w.program["webhook"] = good
	if found := w.run(w.at(public, handAdaOff)); len(found) > 0 || len(w.hooks) != 0 {
		t.Errorf("the next pass leaves %d webhooks, and tells %+v", len(w.hooks), found)
	}
	w.nothingLeft()
}
