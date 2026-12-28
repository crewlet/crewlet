package connection_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/redeliver/redelivertest"
)

const (
	adaAndBob = "roles:\n  - {name: Ada, integrations: {desk: {enabled: true}}}\n  - {name: Bob, integrations: {desk: {enabled: true}}}\n"

	robotsLog = "https://api.robots.example.com/deliveries"
)

// everyHook are the secrets that prove each address there: the company's, ada's and bob's.
var everyHook = variables{"MODULE_DESK__KEY": "k", "MODULE_DESK__HOOK": "s-0", "MODULE_DESK__HOOK__ADA": "s-1", "MODULE_DESK__HOOK__BOB": "s-2",
	"MODULE_DESK__TOKEN__ADA": "ada", "MODULE_DESK__TOKEN__BOB": "bob"}

// missedAt are the addresses that a company with roles is caught up on at the robots' service,
// whose program answers with p and whose API with api. held is what is sealed for them.
func missedAt(t *testing.T, definition, roles string, held *kept, p asktest.Program, api http.HandlerFunc) []redeliver.Target {
	t.Helper()
	c := connected(t, definition, roles)
	stored := c.Stored(held.read)
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, HTTP: httpxtest.InProcess(t, api)})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Sender: sender, Stored: stored,
		Program: host.Program{Module: "desk"}, Runner: p})
	if err != nil {
		t.Fatal(err)
	}
	return c.Missed(asker, held.read, func() (connection.Sealer, error) { return held, nil },
		func(agent string) string { return "https://crewlet.example.com" + c.Inbound(agent) })
}

// TestAModulesAddressIsCaughtUpOnAlike holds a module's address to what every vendor's
// webhook is. Its program reads the app's log and has one sent again as a real one does, by
// requests that the app may refuse.
func TestAModulesAddressIsCaughtUpOnAlike(t *testing.T) {
	t.Parallel()
	redelivertest.Run(t, func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
		t.Helper()
		api := func(w http.ResponseWriter, r *http.Request) {
			answer, status := at.Look, 0
			if try, again := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/deliveries/"), "/again"); again {
				answer, status = at.Resend(try)
			}
			switch answer {
			case redelivertest.Limited:
				w.Header().Set("Retry-After", strconv.Itoa(int(redelivertest.Wait.Seconds())))
				w.WriteHeader(http.StatusTooManyRequests)
			case redelivertest.Refused:
				w.WriteHeader(http.StatusForbidden)
			default:
				_, _ = w.Write([]byte(strconv.Itoa(status)))
			}
		}
		of := func(got asktest.Reply, err error) error {
			if err == nil && got.Status != http.StatusOK {
				err = errors.New("the app answers " + strconv.Itoa(got.Status))
			}
			return err
		}
		targets := missedAt(t, moduletest.Apps(), adaAndBob, &kept{values: everyHook}, asktest.Program{
			"missed": func(ctx context.Context, q asktest.Question) (any, error) {
				if err := of(q.Get(ctx, robotsLog, "agent")); err != nil {
					return nil, err
				}
				tries := []ask.Try{}
				for _, try := range at.Tries {
					tries = append(tries, ask.Try{Delivery: try.Delivery, ID: try.ID, At: try.At, Status: &try.Status, Again: try.Again})
				}
				return ask.MissedAnswer{Tries: tries}, nil
			},
			"resend": func(ctx context.Context, q asktest.Question) (any, error) {
				var asked ask.ResendQuestion
				if err := q.Into(&asked); err != nil {
					return nil, err
				}
				got, err := q.Post(ctx, robotsLog+"/"+asked.ID+"/again", "agent", map[string]any{}, nil)
				if err := of(got, err); err != nil {
					return nil, err
				}
				status, err := strconv.Atoi(got.Body)
				return ask.ResendAnswer{Status: &status}, err
			},
		}, api)
		if len(targets) != 3 {
			t.Fatalf("there are %d addresses, and the company, ada and bob have one each", len(targets))
		}
		return redelivertest.Vendor{Target: targets[1], Source: "desk", Agent: "ada", Tells: true}
	})
}

// EACH ADDRESS IS ASKED FOR ON ITS OWN, as whoever it is of, and is limited apart from the
// others where it is an agent's. One that nothing could prove a delivery at is not asked
// for, nor that of an agent who is off, which would be turned away, nor that of one who can't
// sign in: a secret that the engine makes is there before the account.
func TestWhichAddressesAreCaughtUpOn(t *testing.T) {
	t.Parallel()
	var asked []string
	program := asktest.Program{"missed": func(_ context.Context, q asktest.Question) (any, error) {
		var is ask.MissedQuestion
		err := q.Into(&is)
		who := "the company"
		if is.Agent != nil {
			who = is.Agent.Handle
		}
		asked = append(asked, who+" at "+is.Address)
		return ask.MissedAnswer{Tries: []ask.Try{}}, err
	}}
	addresses := func(definition, roles string, held variables) (credentials []string) {
		t.Helper()
		asked = nil
		for _, target := range missedAt(t, definition, roles, &kept{values: held}, program, nil) {
			if _, err := target.Failed(t.Context()); err != nil {
				t.Error(err)
			}
			if _, err := target.Wake(t.Context()); err != nil || target.Synchronous() || target.Pace() != time.Second {
				t.Errorf("%s has a pace of %s, waits for an answer: %t, %v", target.Name(), target.Pace(), target.Synchronous(), err)
			}
			credentials = append(credentials, target.Credential())
		}
		return credentials
	}
	const company, adas, bobs = "connection desk", "connection desk agent ada", "connection desk agent bob"
	if got := addresses(moduletest.Apps(), adaAndBob, everyHook); !slices.Equal(got, []string{company, adas, bobs}) {
		t.Errorf("the addresses are limited as %q", got)
	}
	if want := []string{"the company at https://crewlet.example.com/webhooks/desk", "ada at https://crewlet.example.com/webhooks/desk/ada",
		"bob at https://crewlet.example.com/webhooks/desk/bob"}; !slices.Equal(asked, want) {
		t.Errorf("the program is asked about %q", asked)
	}
	unproven := maps.Clone(everyHook)
	delete(unproven, "MODULE_DESK__HOOK")
	off := strings.Replace(adaAndBob, "{name: Bob, integrations: {desk: {enabled: true}}}", "{name: Bob, integrations: {desk: {enabled: false}}}", 1)
	if got := addresses(moduletest.Apps(), off, unproven); !slices.Equal(got, []string{adas}) {
		t.Errorf("with bob off and no secret of the company's they are %q", got)
	}
	accountless := maps.Clone(everyHook)
	delete(accountless, "MODULE_DESK__TOKEN__ADA")
	if got := addresses(moduletest.Apps(), adaAndBob, accountless); !slices.Equal(got, []string{company, bobs}) {
		t.Errorf("with a secret for ada and no account they are %q", got)
	}
	const steps = "  steps: [Add the address with this secret.]\n"
	byHand := strings.Replace(pastedWithWebhooks(), steps, steps+"  missed: {by: program, horizon: 72h}\n", 1)
	for _, whose := range []string{"ADA", "BOB"} { // a token that proves by itself is a long one
		accountless["MODULE_DESK__HOOK__"+whose] = strings.Repeat(whose, 16)
	}
	if got := addresses(byHand, adaAndBob, accountless); !slices.Equal(got, []string{bobs}) {
		t.Errorf("with a secret for ada and nothing filled in they are %q", got)
	}
	if got := addresses(strings.Replace(moduletest.Apps(), "  missed: {by: program, horizon: 72h}\n", "", 1), adaAndBob, everyHook); got != nil {
		t.Errorf("of an app that keeps none they are %q", got)
	}
	if got := addresses(moduletest.Robots, adaAndBob, everyHook); got != nil {
		t.Errorf("of a module without a webhook they are %q", got)
	}
}

// A LOG IS READ AS FAR BACK AS THE APP KEEPS IT, and no further: it may send nothing older.
func TestALogIsReadAsFarBackAsTheAppKeepsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		for _, target := range missedAt(t, moduletest.Apps(), adaAndBob, &kept{values: everyHook}, asktest.Program{"missed": func(_ context.Context, q asktest.Question) (any, error) {
			var is ask.MissedQuestion
			err := q.Into(&is)
			if asked++; !is.Since.Equal(time.Now().Add(-72 * time.Hour)) {
				t.Errorf("at %s it is asked for what there was since %s, and the app keeps that for 72 hours", time.Now(), is.Since)
			}
			return ask.MissedAnswer{Tries: []ask.Try{}}, err
		}}, nil) {
			if _, err := target.Failed(t.Context()); err != nil {
				t.Error(err)
			}
		}
		if asked != 3 {
			t.Errorf("it is asked %d times, and the company, ada and bob have an address each", asked)
		}
	})
}

// WHAT CHANGED AS ONE WAS SENT AGAIN IS WRITTEN ALONE, under a name of its own and only
// where it is another than the one there: a pass may be keeping other values meanwhile, on
// another node, and each write has every node read its values anew.
func TestSendingAgainWritesOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	const hook, woken = "    hook: {", "    woken: {label: Switched on, by: program}\n"
	held := &kept{values: variables{"MODULE_DESK__KEY": "k", "MODULE_DESK__HOOK": "s-0", "MODULE_DESK__HOOK__ADA": "s-1", "MODULE_DESK__TOKEN__ADA": "ada"}}
	var says map[string]string
	targets := missedAt(t, strings.ReplaceAll(moduletest.Apps(), hook, woken+hook), adaAndBob, held, asktest.Program{
		"resend": func(context.Context, asktest.Question) (any, error) { return ask.ResendAnswer{Keep: says}, nil },
	}, nil)
	if len(targets) != 2 {
		t.Fatalf("there are %d addresses, and the company and ada have one each", len(targets))
	}
	for _, step := range []struct {
		target int
		says   string
		wrote  []string
	}{
		{0, "", nil}, {0, "at five", []string{"MODULE_DESK__WOKEN"}}, {0, "at five", nil}, {1, "at five", []string{"MODULE_DESK__WOKEN__ADA"}},
		{0, "at six", []string{"MODULE_DESK__WOKEN"}},
	} {
		if says = nil; step.says != "" {
			says = map[string]string{"woken": step.says}
		}
		held.wrote, held.flushed = nil, 0
		if err := targets[step.target].Redeliver(t.Context(), redeliver.Failure{Attempt: "12"}); err != nil {
			t.Error(err)
		}
		if !slices.Equal(held.wrote, step.wrote) || held.flushed != len(step.wrote) {
			t.Errorf("%s keeps %q: %q were written, and it was told %d times", targets[step.target].Name(), step.says, held.wrote, held.flushed)
		}
	}
}

// ONE WEBHOOK THAT STILL FAILS HOLDS NO OTHER BACK: several may lead to one address, as one
// for each repository does, and the app counts each one's failures by itself.
func TestEachWebhookOfAnAddressIsLetBeByItself(t *testing.T) {
	t.Parallel()
	at := func(minutes int) time.Time { return time.Now().Add(-time.Duration(minutes) * time.Minute) }
	failed := 503
	var sent []string
	targets := missedAt(t, moduletest.Apps(), "", &kept{values: variables{"MODULE_DESK__KEY": "k", "MODULE_DESK__HOOK": "s-0"}}, asktest.Program{
		"missed": func(context.Context, asktest.Question) (any, error) {
			return ask.MissedAnswer{Tries: []ask.Try{
				{Delivery: "a", ID: "1", Hook: "web", At: at(1), Status: &failed}, {Delivery: "b", ID: "2", Hook: "web", At: at(2), Status: &failed},
				{Delivery: "c", ID: "3", Hook: "api", At: at(3), Status: &failed},
			}}, nil
		},
		"resend": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.ResendQuestion
			err := q.Into(&asked)
			sent = append(sent, asked.Hook+" "+asked.ID)
			if asked.Hook == "web" {
				return ask.ResendAnswer{Status: &failed}, err
			}
			return ask.ResendAnswer{}, err
		},
	}, nil)
	fleet := coordmemory.NewFleet()
	c := redeliver.CatchUp{Memory: fleet, Claims: fleet, Edge: fleet}
	outs := c.Drain(t.Context(), time.Time{}, targets...)
	if !slices.Equal(sent, []string{"web 1", "api 3"}) || len(outs) != 1 || !errors.Is(outs[0].Stopped, redeliver.ErrStillFailing) {
		t.Errorf("the app was asked for %q, and it came to %+v", sent, outs)
	}
}
