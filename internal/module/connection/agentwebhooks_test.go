package connection_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const (
	public    = "https://crewlet.example.com"
	adasInbox = public + "/webhooks/desk/ada"
	bobsInbox = public + "/webhooks/desk/bob"

	adasSecret = "MODULE_DESK__HOOK__ADA"

	agentsHook = "    hook: {label: Webhook secret, secret: true, by: program}\n"
)

// hook is a robot's own webhook, as its vendor has it.
type hook struct {
	URL    string `json:"url"`
	Note   string `json:"note"` // which secret it has, as whoever set it called it
	Secret string `json:"secret,omitempty"`
}

// newHooked is the robots' vendor, where each robot has a webhook of its own that the
// program sees to. The engine makes the secret of each, and the program keeps its number and
// when it had one switched on.
func newHooked(t *testing.T) *works {
	t.Helper()
	w := newWorks(t)
	w.definition = strings.Replace(moduletest.Apps(), agentsHook,
		"    hook: {secret: true, make: token}\n    number: {label: Webhook, by: program}\n    woken: {label: Switched on, by: program}\n", 1)
	w.program["webhook"] = w.webhook
	return w
}

// webhook sets a robot's webhook to what it is asked for, where that is something else, and
// tells of one that it had to switch on. One that is to go it deletes.
func (w *works) webhook(ctx context.Context, q asktest.Question) (any, error) {
	const mine = "https://api.robots.example.com/v1/robots/me/hook"
	var asked ask.WebhookQuestion
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	w.saw(asked)
	if asked.Want == ask.WantGone {
		got, err := q.Send(ctx, protocol.Request{Method: http.MethodDelete, URL: mine, As: "agent"})
		if err == nil && got.Status != http.StatusOK {
			return ask.WebhookAnswer{Refused: &ask.Refused{Said: "It is told " + strings.TrimSpace(got.Body)}}, nil
		}
		return ask.WebhookAnswer{}, err
	}
	got, err := q.Get(ctx, mine, "agent")
	if err != nil {
		return nil, err
	}
	var there hook
	if err := json.Unmarshal([]byte(got.Body), &there); err != nil || there.Secret != "" {
		return nil, fmt.Errorf("the webhook reads %d %s: %w", got.Status, got.Body, err)
	}
	var out ask.WebhookAnswer
	if woken, _ := asked.Agent.Settings["woken"].(string); woken != "" {
		out.Found = []ask.Found{{Kind: integration.FindingDeliveriesMissed, Title: "Webhook was switched off", Said: "It was off until " + woken + "."}}
	}
	switch {
	case there.URL == asked.Address && there.Note == asked.Fingerprint:
		return out, nil
	case asked.Test:
		out.Found = append(out.Found, ask.Found{Kind: integration.FindingIngressPending, Title: "Webhook elsewhere", Said: "It is set at the next pass."})
		return out, nil
	}
	got, err = q.Send(ctx, protocol.Request{Method: http.MethodPatch, URL: mine, As: "agent", Body: []protocol.Piece{
		{Text: fmt.Sprintf(`{"url": %q, "note": %q, "secret": "`, asked.Address, asked.Fingerprint)},
		{Secret: &protocol.Secret{Place: "agent.hook", In: protocol.InJSON}}, {Text: `"}`}}})
	if err == nil && got.Status != http.StatusOK {
		err = fmt.Errorf("the vendor answers %d %s", got.Status, got.Body)
	}
	out.Keep = map[string]string{"number": "number of " + asked.Agent.Handle}
	return out, err
}

// saw notes whose webhook the program is asked about, and where it is to lead.
func (w *works) saw(asked ask.WebhookQuestion) {
	who, does := "the company", ""
	if asked.Agent != nil {
		who = asked.Agent.Handle
	}
	switch {
	case asked.Test:
		does = ", to look"
	case asked.Want == ask.WantGone:
		does = ", to go"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seenTo = append(w.seenTo, who+" at "+asked.Address+does)
}

// serveHook is a robot's own webhook, which its token reads, sets and deletes. The secret is
// never shown.
func (w *works) serveHook(rw http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer secret-of-")
	at := slices.IndexFunc(w.robots, func(r *robot) bool { return slices.Contains(r.Tokens, token) })
	if at < 0 {
		http.Error(rw, "who are you?", http.StatusUnauthorized)
		return
	}
	if w.hooks == nil {
		w.hooks = map[string]hook{}
	}
	whose := w.robots[at].For
	if r.Method == http.MethodDelete {
		delete(w.hooks, whose)
		w.changes = append(w.changes, "no webhook of "+whose)
		return
	}
	if r.Method == http.MethodPatch {
		var set hook
		if err := json.NewDecoder(r.Body).Decode(&set); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		w.hooks[whose] = set
		w.changes = append(w.changes, "webhook of "+whose)
	}
	shown := w.hooks[whose]
	shown.Secret = ""
	_ = json.NewEncoder(rw).Encode(shown)
}

// at is a sync of a deployment that vendors reach at base.
func (w *works) at(base string, roles ...string) seataccess.SyncInput {
	w.t.Helper()
	in := w.input(w.company(roles...))
	in.Open.WebhookBase = base
	return in
}

// asksAbout is whose webhook the program is asked for in a sync, whatever comes of it.
func (w *works) asksAbout(in seataccess.SyncInput) []string {
	w.t.Helper()
	w.seenTo = nil
	w.run(in)
	slices.Sort(w.seenTo)
	return w.seenTo
}

// AN AGENT'S OWN WEBHOOK FOLLOWS THE DEPLOYMENT, as the company's does. An app made before
// vendors could reach it has none until they can; from then on it is set anew wherever the
// address or the secret is another one, with the secret that the engine made for this agent, and
// left alone at every other pass.
func TestAnAgentsWebhookFollowsTheDeployment(t *testing.T) {
	t.Parallel()
	const elsewhere = "https://new.example.com"
	w := newHooked(t)
	if got := w.asksAbout(w.at("", robotAda, robotBob)); got != nil {
		t.Errorf("without an address to give the vendor the program is asked about %q", got)
	}
	w.did("ada", "ok", "ada create 1/2", "ada create 2/2", "bob create 1/2", "bob create 2/2")

	is := func(when, base string, changes ...string) {
		t.Helper()
		want := []string{"ada at " + base + "/webhooks/desk/ada", "bob at " + base + "/webhooks/desk/bob"}
		if got := w.asksAbout(w.at(base, robotAda, robotBob)); !slices.Equal(got, want) {
			t.Errorf("%s: the program is asked about %q, want %q", when, got, want)
		}
		slices.Sort(w.changes)
		if !slices.Equal(w.changes, changes) {
			t.Errorf("%s: it changed %q, want %q", when, w.changes, changes)
		}
		for _, whose := range []string{"ada", "bob"} {
			secret, _ := w.sealed.Held("MODULE_DESK__HOOK__" + strings.ToUpper(whose))
			if got := w.hooks[whose]; got.URL != base+"/webhooks/desk/"+whose || got.Secret != secret || secret == "" {
				t.Errorf("%s: %s's webhook leads to %q, and has the engine's secret: %t", when, whose, got.URL, got.Secret == secret)
			}
			if number, _ := w.sealed.Held("MODULE_DESK__NUMBER__" + strings.ToUpper(whose)); number != "number of "+whose {
				t.Errorf("%s: for %s the engine keeps %q", when, whose, number)
			}
		}
	}
	is("the first pass with an address", public, "webhook of ada", "webhook of bob")
	is("the next", public)
	is("once the address moved", elsewhere, "webhook of ada", "webhook of bob")
	if err := w.sealed.Record(t.Context(), adasSecret, "another-secret-of-ada"); err != nil {
		t.Fatal(err)
	}
	is("once ada's secret is another one", elsewhere, "webhook of ada")
	if w.hooks["ada"].Secret == w.hooks["bob"].Secret {
		t.Error("two agents share a secret")
	}
}

// ONLY AN AGENT THAT CAN SIGN IN HAS A WEBHOOK TO SEE TO: one that is on, whose account is
// there and on, and takes its credential. A change that the vendor is still applying is waited
// for, or its no would be taken for one to the webhook.
func TestWhoseWebhookIsSeenTo(t *testing.T) {
	t.Parallel()
	const seesAda, seesBob = "ada at " + adasInbox, "bob at " + bobsInbox
	both := []string{seesAda, seesBob}
	for name, c := range map[string]struct {
		ada  string // her role, where it is another one by now
		then func(w *works)
		with func(in *seataccess.SyncInput)
		want []string
	}{
		"both can":                  {want: both},
		"one is turned off":         {ada: robotAdaOff, want: []string{seesBob}},
		"one can't be turned off":   {ada: robotAdaOff, then: func(w *works) { w.failing(seataccess.OpDisable) }, want: []string{seesBob}},
		"one was turned off there":  {then: func(w *works) { w.robots[0].On = false }, want: []string{seesBob}},
		"one was deleted there":     {then: func(w *works) { w.robots = w.robots[1:] }, want: both},  // and is made again
		"one's token was deleted":   {then: func(w *works) { w.robots[0].Tokens = nil }, want: both}, // and another one made
		"one's can't be made again": {then: func(w *works) { w.robots[0].Tokens = nil; w.failing(seataccess.OpMint) }, want: []string{seesBob}},
		"one was made, and got no token": {then: func(w *works) {
			w.robots = w.robots[1:]
			w.tokenless("ada")
			w.sync(robotAda, robotBob)
		}, want: []string{seesBob}},
		"one could not be read": {then: func(w *works) { w.unreadable("ada") }, want: []string{seesBob}},
		"one has another level": {ada: strings.Replace(robotAda, "level: build", "level: view", 1), want: both},
		"one's level is still being applied": {ada: strings.Replace(robotAda, "level: build", "level: view", 1),
			then: func(w *works) { w.settling("2m") }, want: []string{seesBob}},
		"one's level could not be changed": {ada: strings.Replace(robotAda, "level: build", "level: view", 1),
			then: func(w *works) { w.failing(seataccess.OpLevel) }, want: both},
		"the sync is of one agent": {with: func(in *seataccess.SyncInput) { in.Handles = []string{"ada"} }, want: []string{seesAda}},
		"nobody can reach it":      {with: func(in *seataccess.SyncInput) { in.Open.WebhookBase = "" }},
		"it is disconnected":       {with: func(in *seataccess.SyncInput) { in.Disconnect = true }},
		"the company's key is gone": {then: func(w *works) {
			if err := w.sealed.Forget(w.t.Context(), "KEY"); err != nil {
				w.t.Fatal(err)
			}
		}},
		"a person gives the vendor the address": {then: func(w *works) {
			w.definition = strings.Replace(w.definition, register, register+"  steps: {agent: [Add its address.]}\n", 1)
		}},
		"their secrets come with the webhook, which their apps were made without": {then: func(w *works) {
			const token = "    token: {label: Token, secret: true, by: program}\n"
			w.definition = strings.Replace(moduletest.Apps(), token+agentsHook, strings.ReplaceAll(agentsHook+token, "program}", "program, once: true}"), 1)
			for _, whose := range []string{"ADA", "BOB"} {
				if err := w.sealed.Forget(w.t.Context(), "MODULE_DESK__HOOK__"+whose); err != nil {
					w.t.Fatal(err)
				}
			}
		}, want: both},
		"it comes with the account": {then: func(w *works) {
			w.definition = strings.Replace(moduletest.Apps(), register, "  steps: {company: [Add its address.]}\n", 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHooked(t)
			w.sync(robotAda, robotBob)
			w.did("bob", "ok", "ada create 1/2", "ada create 2/2", "bob create 1/2", "bob create 2/2")
			if c.then != nil {
				c.then(w)
			}
			role := robotAda
			if c.ada != "" {
				role = c.ada
			}
			in := w.at(public, role, robotBob)
			if c.with != nil {
				c.with(&in)
			}
			if got := w.asksAbout(in); !slices.Equal(got, c.want) {
				t.Errorf("the program is asked about %q, want %q", got, c.want)
			}
		})
	}
}

// unreadable has the program say that it could not read agent's account.
func (w *works) unreadable(agent string) {
	good := w.program["accounts"]
	w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := good(ctx, q)
		if said, ok := answer.(ask.AccountsAnswer); ok && said.Agents[agent] != nil {
			said.Agents[agent] = &ask.Seen{Failed: "It answered 500."}
		}
		return answer, err
	}
}

// tokenless has no token come of any change to agent, at a vendor that can't tell what an
// account has.
func (w *works) tokenless(agent string) {
	looks, changes := w.program["accounts"], w.program["change"]
	w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := looks(ctx, q)
		if said, ok := answer.(ask.AccountsAnswer); ok && said.Agents[agent] != nil {
			said.Agents[agent].Credential = ""
		}
		return answer, err
	}
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.ChangeQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		if asked.Agent.Handle == agent && (asked.Step > 0 || asked.Change == string(seataccess.OpMint)) {
			return nil, errors.New("it stops here")
		}
		return changes(ctx, q)
	}
}

// failing has the program come to nothing at every change of this kind.
func (w *works) failing(op seataccess.Op) {
	good := w.program["change"]
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.ChangeQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		if asked.Change == string(op) {
			return nil, errors.New("it stops here")
		}
		return good(ctx, q)
	}
}

// settling has the vendor take so long to apply each change.
func (w *works) settling(long string) {
	good := w.program["change"]
	w.program["change"] = func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := good(ctx, q)
		if said, ok := answer.(*ask.ChangeAnswer); ok {
			said.Settles = long
		}
		return answer, err
	}
}

// WHAT KEEPS ONE AGENT'S WEBHOOK FROM WORKING IS THAT AGENT'S: said of it, whatever it is, and
// in the way of no other one's.
func TestWhatIsWrongWithAWebhookIsSaidOfItsAgent(t *testing.T) {
	t.Parallel()
	w := newHooked(t)
	good, away := w.program["webhook"], errors.New("the store is away")
	w.sealed.FailRecord = map[string]error{"MODULE_DESK__NUMBER__DAN": away}
	w.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.WebhookQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		switch asked.Agent.Handle {
		case "ada":
			return ask.WebhookAnswer{Refused: &ask.Refused{Said: "It is suspended.", Remedy: "Lift that at Acme.", URL: "https://api.robots.example.com/ada"}}, nil
		case "bob":
			return nil, errors.New("no such host")
		}
		return good(ctx, q)
	}
	role := func(name string) string { return name + ", integrations: {desk: {enabled: true}}" }
	found := w.run(w.at(public, role("Ada"), role("Bob"), role("Cleo"), role("Dan"), role("Eve")))
	want := []integration.Finding{
		{Kind: integration.FindingIngressBlocked, Subject: "ada", Title: "Webhook refused", Detail: "It is suspended",
			Remedy: "Lift that at Acme", ActionURL: "https://api.robots.example.com/ada"},
		{Kind: integration.FindingIngressPending, Subject: "bob", Title: "Webhook not settled",
			Detail: "The Acme Robots module could not see to it that events arrive: no such host", Remedy: "Wait for the next try, or check again"},
		{Kind: integration.FindingIngressPending, Subject: "dan", Title: "Webhook not settled",
			Detail: "The Acme Robots module could not see to it that events arrive: ", Remedy: "Wait for the next try, or check again"},
	}
	if !slices.EqualFunc(found, want, func(got, want integration.Finding) bool {
		if want.Subject == "dan" && strings.Contains(got.Detail, away.Error()) {
			got.Detail = want.Detail
		}
		return same(got, want)
	}) {
		t.Errorf("it found\n%+v\nwant\n%+v", found, want)
	}
	if got := slices.Sorted(maps.Keys(w.hooks)); !slices.Equal(got, []string{"cleo", "dan", "eve"}) {
		t.Errorf("the webhooks of %q were set", got)
	}
}

// A WEBHOOK THAT HAD BEEN SWITCHED OFF IS TOLD OF ITS AGENT for as long as the program finds
// that worth it: from what it kept as it had one of the events sent again, the pass after is asked
// with it, and tells.
func TestAWebhookThatHadBeenOffIsToldOfItsAgent(t *testing.T) {
	t.Parallel()
	w := newHooked(t)
	w.program["resend"] = func(context.Context, asktest.Question) (any, error) {
		return ask.ResendAnswer{Keep: map[string]string{"woken": "five o'clock"}}, nil
	}
	in := w.at(public, robotAda, robotBob)
	if found := w.run(in); len(found) != 0 {
		t.Errorf("two webhooks that work leave %+v", found)
	}
	of, err := connection.Of(w.company(robotAda, robotBob), "desk")
	if err != nil {
		t.Fatal(err)
	}
	reads, _ := w.at(public, robotAda, robotBob).Open.Reads.(connection.Reads)
	for _, target := range of.Missed(reads.Asker, w.sealed.Held, func() (connection.Sealer, error) { return w.sealed, nil },
		func(agent string) string { return public + of.Inbound(agent) }) {
		if strings.HasSuffix(target.Credential(), " ada") {
			if err := target.Redeliver(t.Context(), redeliver.Failure{Attempt: "12"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := integration.Finding{Kind: integration.FindingDeliveriesMissed, Subject: "ada", Title: "Webhook was switched off",
		Detail: "It was off until five o'clock", Remedy: "Look at Acme Robots"}
	if found := w.run(w.at(public, robotAda, robotBob)); len(found) != 1 || !same(found[0], want) {
		t.Errorf("after one was sent again it tells\n%+v\nwant\n%+v", found, want)
	}
	if w.changes != nil {
		t.Errorf("a webhook that is as it should be was changed: %q", w.changes)
	}
}

// A LOOK THAT ONLY LOOKS ASKS TOO, so that what a pass told stays told, and it changes nothing.
func TestALookAtAnAgentsWebhookChangesNothing(t *testing.T) {
	t.Parallel()
	w := newHooked(t)
	w.sync(robotAda)
	in := w.at(public, robotAda)
	in.Sink, in.Open.Sink = nil, nil
	w.changes, w.seenTo = nil, nil
	found := w.run(in)
	if want := []string{"ada at " + adasInbox + ", to look"}; !slices.Equal(w.seenTo, want) {
		t.Errorf("the program is asked about %q, want %q", w.seenTo, want)
	}
	if len(found) != 1 || found[0].Kind != integration.FindingIngressPending || found[0].Subject != "ada" {
		t.Errorf("it found %+v", found)
	}
	if _, kept := w.sealed.Held("MODULE_DESK__NUMBER__ADA"); kept || w.changes != nil || len(w.hooks["ada"].URL) > 0 {
		t.Errorf("a look keeps a value: %t, and changed %q", kept, w.changes)
	}
}

// AN ACCOUNT THAT A PERSON MADE has its webhook set by the program too, once what they fill in
// for the agent is there: until then nothing could sign in as it.
func TestAnAccountAPersonMadeHasItsWebhookSet(t *testing.T) {
	t.Parallel()
	w := newByHand(t)
	if got := w.asksAbout(w.at(public, handAda)); got != nil {
		t.Errorf("before its token is filled in the program is asked about %q", got)
	}
	w.did("ada", "waiting: Fill in its \"Token\".")
	if err := w.sealed.Record(t.Context(), robotToken, "secret-of-tok-7"); err != nil {
		t.Fatal(err)
	}
	if got, want := w.asksAbout(w.at(public, handAda)), []string{"ada at " + adasInbox}; !slices.Equal(got, want) {
		t.Errorf("once it is, the program is asked about %q, want %q", got, want)
	}
	if secret, _ := w.sealed.Held(adasSecret); w.hooks["ada"].URL != adasInbox || w.hooks["ada"].Secret != secret || secret == "" {
		t.Errorf("the webhook leads to %q, and has the engine's secret: %t", w.hooks["ada"].URL, w.hooks["ada"].Secret == secret)
	}
}

// MANY AGENTS' WEBHOOKS TAKE NO MORE THAN THEIR PART OF A PASS: they are asked a few at a time,
// not always the same ones first, and what there was no time for is told of each agent. A pass
// that is over tells nothing of them.
func TestManyWebhooksHaveTheirPartOfAPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newHooked(t)
		var roles []string
		for _, name := range []string{"Ada", "Bob", "Cleo", "Dan", "Eve", "Fay", "Gus", "Hal", "Ida", "Jon"} {
			roles = append(roles, name+", integrations: {desk: {enabled: true}}")
		}
		w.sync(roles...)
		var (
			now, most atomic.Int64
			mu        sync.Mutex
			began     time.Time
			first     []string // whom a pass asks about at once
		)
		begin := func() {
			mu.Lock()
			defer mu.Unlock()
			began, first = time.Now(), nil
		}
		w.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
			var asked ask.WebhookQuestion
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			mu.Lock()
			if time.Since(began) == 0 {
				first = append(first, asked.Agent.Handle)
			}
			mu.Unlock()
			defer now.Add(-1)
			for at := now.Add(1); ; {
				if before := most.Load(); at <= before || most.CompareAndSwap(before, at) {
					break
				}
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		begin()
		found := w.run(w.at(public, roles...))
		if took := time.Since(began); took != 2*time.Minute || most.Load() != 4 {
			t.Errorf("ten webhooks that hang took %s, %d of them at a time", took, most.Load())
		}
		var slow, left int
		for _, f := range found {
			switch {
			case f.Kind != integration.FindingIngressPending:
				t.Errorf("it found %+v", f)
			case strings.HasSuffix(f.Detail, "it had no answer to \"webhook\" after 1m0s"):
				slow++
			case strings.HasSuffix(f.Detail, "this pass had no time left for it"):
				left++
			}
		}
		// The second four are cut short by the end of the round itself.
		if len(found) != 10 || slow < 4 || slow+left != 10 {
			t.Errorf("of ten webhooks %d are told to be slow and %d to be left over, in\n%+v", slow, left, found)
		}

		// NOBODY IS LEFT OVER EVERY TIME: five passes don't all begin with the same four.
		starts := map[string]bool{}
		for range 5 {
			begin()
			w.run(w.at(public, roles...))
			mu.Lock()
			slices.Sort(first)
			starts[strings.Join(first, " ")] = true
			mu.Unlock()
		}
		if len(starts) == 1 {
			t.Errorf("every pass begins with %q", slices.Collect(maps.Keys(starts)))
		}

		// A PASS NEAR ITS END has less for them, and one that ends says nothing.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		begin()
		if _, err := seataccess.Sync(ctx, w.at(public, roles...)); err != nil || time.Since(began) != 30*time.Second {
			t.Errorf("of the minute that a pass has left they took %s, %v", time.Since(began), err)
		}
		gone, end := context.WithCancel(t.Context())
		w.program["webhook"] = func(ctx context.Context, _ asktest.Question) (any, error) {
			end()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if report, err := seataccess.Sync(gone, w.at(public, roles...)); !errors.Is(err, context.Canceled) || len(report.Findings) != 0 {
			t.Errorf("a pass that is over tells %+v, %v", report.Findings, err)
		}
	})
}
