package connection_test

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const steps, register = "  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n", "  register: {by: program}\n"

// registers is the desk whose program registers the webhook, and looks at the company
// too where looks says so.
func registers(t *testing.T, looks bool) string {
	t.Helper()
	if !looks {
		return desk(t, "hosts: [", "program: {protocol: 1}\nhosts: [", steps, register)
	}
	file := programmed(t)
	if strings.Count(file, steps) != 1 {
		t.Fatal("the desk has other steps")
	}
	return strings.Replace(file, steps, register, 1)
}

// answering is a program's side of a question that it answers with says or fails with.
func answering[A any](asked *[]string, name string, says A, fails error) func(context.Context, asktest.Question) (any, error) {
	return func(context.Context, asktest.Question) (any, error) {
		*asked = append(*asked, name)
		return says, fails
	}
}

// TestAProgramGivesTheVendorTheAddress holds what the engine has ready by the time a
// program is to register the webhook, and that nobody is asked to do that any more.
func TestAProgramGivesTheVendorTheAddress(t *testing.T) {
	var asked []string
	var hook ask.WebhookQuestion
	secret, told := "", ""
	l := lookAsking(t, registers(t, true), ready, variables{"KEY": "sk-1"}, fine, nil)
	asker, err := askerOf(asktest.Program{
		"company": answering(&asked, "company", ask.CompanyAnswer{}, nil),
		"webhook": func(_ context.Context, q asktest.Question) (any, error) {
			asked = append(asked, "webhook")
			secret, _ = l.kept.read(signer)
			told = string(q.Raw)
			return ask.WebhookAnswer{Keep: map[string]string{"team": "Acme"}}, q.Into(&hook)
		},
	}, l.Connection, l.pass.Sender, l.Stored(l.kept.read))
	if err != nil {
		t.Fatal(err)
	}
	l.pass.Asker = asker
	if got := l.found(t); len(got) > 0 || !slices.Equal(asked, []string{"company", "webhook"}) {
		t.Errorf("asked %v, it leaves %v", asked, got)
	}
	if hook.Want != ask.WantKept || hook.Address != "https://crewlet.example.com/webhooks/desk" || hook.Test {
		t.Errorf("the question is %+v", hook)
	}
	if len(secret) < 40 || strings.Contains(told, secret) {
		t.Errorf("by then there is a secret of %d characters, and the program is told %s", len(secret), told)
	}
	if l.kept.values[team] != "Acme" || l.kept.flushed != 2 {
		t.Errorf("it kept %v, and flushed %d times", l.kept.values, l.kept.flushed)
	}

	// WHAT NOBODY DOES BY HAND IS NOT ON THE PAGE, and the address still takes events.
	if c := l.Connection; c.Pasted("") != "" || c.Inbound("") != "/webhooks/desk" {
		t.Errorf("the page has the address %q, and events come to %q", c.Pasted(""), c.Inbound(""))
	}
	if of := l.Kept("", l.kept.read); slices.ContainsFunc(of, func(k connection.Kept) bool { return k.SecretName == signer }) || len(of) == 0 {
		t.Errorf("the page has %+v", of)
	}
	if !slices.Contains(l.Sealed(""), signer) {
		t.Errorf("only %v would go with the connection", l.Sealed(""))
	}

	l.pass.Seal, l.kept.wrote = nil, nil
	l.found(t)
	if !hook.Test || len(l.kept.wrote) > 0 {
		t.Errorf("a look that only looks asks %+v, and wrote %v", hook, l.kept.wrote)
	}
}

// companyByHand are the robots' apps where the program registers each agent's address, and a
// person gives the vendor the company's.
func companyByHand() string {
	return strings.Replace(moduletest.Apps(), register, register+"  steps: {company: [Add its address.]}\n", 1)
}

// TestNoWebhookIsAskedForThatCouldNotBe holds that a program is not sent to register an
// address there is none of, or that a person gives, or with credentials the vendor just
// refused: what is left on the card is the one thing to do about it.
func TestNoWebhookIsAskedForThatCouldNotBe(t *testing.T) {
	refused := ask.CompanyAnswer{Refused: &ask.Refused{Said: "The key is of another account"}}
	for name, c := range map[string]struct {
		file     string // the desk that registers its webhook, where none is named
		settings string
		looks    bool // the program looks at the company too, and says says
		says     ask.CompanyAnswer
		fails    error
		status   int
		change   func(l *look)
		want     []string
	}{
		"no public address": {settings: ready, change: func(l *look) { l.pass.PublicURL = "" },
			want: []string{"ingress_blocked server.public_url"}},
		"half a form":    {settings: `url: "${DESK}"`, want: []string{"credential_missing integrations.desk"}},
		"a wrong answer": {settings: ready + `, country: "${KEY}"`, want: []string{"credential_missing integrations.desk.settings.country"}},
		"a key the vendor refuses": {settings: ready, status: http.StatusUnauthorized,
			want: []string{"credential_rejected integrations.desk"}},
		"a key the program refuses": {settings: ready, looks: true, says: refused, want: []string{"credential_rejected integrations.desk"}},
		"a look that failed":        {settings: ready, looks: true, fails: errors.New("nobody there")},
		"a person gives this one":   {file: companyByHand(), settings: `key: "${KEY}"`},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			l := lookAsking(t, cmp.Or(c.file, registers(t, c.looks)), c.settings, variables{"KEY": "sk-1"}, answers(cmp.Or(c.status, http.StatusOK), `{"team": {"name": "Acme"}}`),
				asktest.Program{
					"company": answering(&asked, "company", c.says, c.fails),
					"webhook": answering(&asked, "webhook", ask.WebhookAnswer{}, nil),
				})
			if c.change != nil {
				c.change(l)
			}
			findings, err := l.Converge(t.Context(), l.pass)
			var got []string
			for _, f := range findings {
				got = append(got, string(f.Kind)+" "+f.Subject)
			}
			if !slices.Equal(got, c.want) || (err != nil) != (c.fails != nil) {
				t.Errorf("it leaves %v, %v, want %v", got, err, c.want)
			}
			if slices.Contains(asked, "webhook") {
				t.Errorf("the program was asked %v", asked)
			}
		})
	}
}

// TestARefusedKeyThatOnlyOnePartNeedsStopsNothingElse holds that the webhook is still seen to
// where the program finds an optional key refused, such as the atlas's. A required one that is
// refused ends the look ([TestNoWebhookIsAskedForThatCouldNotBe]).
func TestARefusedKeyThatOnlyOnePartNeedsStopsNothingElse(t *testing.T) {
	var asked []string
	l := lookAsking(t, registers(t, true), ready, variables{"KEY": "sk-1", signer: "made"}, fine, asktest.Program{
		"company": answering(&asked, "company", ask.CompanyAnswer{Found: []ask.Found{{
			Kind: integration.FindingGrantShort, Title: "Atlas token refused", Said: "The desk did not accept it.", About: "key"}}}, nil),
		"webhook": answering(&asked, "webhook", ask.WebhookAnswer{}, nil),
	})
	if got := l.found(t); !slices.Equal(got, []string{"grant_short integrations.desk.settings.key"}) || !slices.Equal(asked, []string{"company", "webhook"}) {
		t.Errorf("asked %v, it leaves %v", asked, got)
	}
}

// TestWhatAProgramFindsOfItsWebhookIsOnTheCard holds what a person reads of it, beside
// what the check found, and that a program without an answer ends nothing else.
func TestWhatAProgramFindsOfItsWebhookIsOnTheCard(t *testing.T) {
	short := ask.CompanyAnswer{Found: []ask.Found{{Kind: integration.FindingCoveragePartial, Title: "Old tickets", Said: "Some are hidden."}}}
	const at, stopped = "integrations.desk", "the desk answered 502."
	for name, c := range map[string]struct {
		says  ask.WebhookAnswer
		fails error
		want  integration.Finding
	}{
		"a refusal": {says: ask.WebhookAnswer{Refused: &ask.Refused{Said: "The key may not register webhooks.", Remedy: "Add Webhooks: Write.", URL: "https://desk.example.com/keys"}},
			want: integration.Finding{Kind: integration.FindingIngressBlocked, Subject: at, Title: "Webhook refused",
				Detail: "The key may not register webhooks", Remedy: "Add Webhooks: Write", ActionURL: "https://desk.example.com/keys"}},
		"a refusal without a remedy": {says: ask.WebhookAnswer{Refused: &ask.Refused{Said: "The key may not register webhooks"}},
			want: integration.Finding{Kind: integration.FindingIngressBlocked, Subject: at, Title: "Webhook refused",
				Detail: "The key may not register webhooks", Remedy: "Look at Acme Desk"}},
		"something about it": {says: ask.WebhookAnswer{Found: []ask.Found{{Kind: integration.FindingApprovalRequired, Title: "Webhook waits", Said: "An owner has to confirm it.", Remedy: "Confirm it."}}},
			want: integration.Finding{Kind: integration.FindingApprovalRequired, Subject: at, Title: "Webhook waits",
				Detail: "An owner has to confirm it", Remedy: "Confirm it"}},
		"no answer": {fails: errors.New(stopped),
			want: integration.Finding{Kind: integration.FindingIngressPending, Subject: at, Title: "Webhook not settled",
				Detail: "The Acme Desk module could not see to it that events arrive: the desk answered 502",
				Remedy: "Wait for the next try, or check again"}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			l := lookAsking(t, registers(t, true), ready, variables{"KEY": "sk-1", signer: "made"}, fine, asktest.Program{
				"company": answering(&asked, "company", short, nil),
				"webhook": answering(&asked, "webhook", c.says, c.fails),
			})
			found, err := l.Converge(t.Context(), l.pass)
			if err != nil || len(found) != 2 || found[0].Title != "Old tickets" || !same(found[1], c.want) {
				t.Errorf("it found\n %+v, %v\nwant\n %+v", found, err, c.want)
			}
		})
	}
}

// TestWhatAWebhookBringsHasToReachTheEngine holds that a look fails where the secret of a
// webhook is sealed and the engine did not hear of it: every event would be refused.
func TestWhatAWebhookBringsHasToReachTheEngine(t *testing.T) {
	l := lookAsking(t, registers(t, false), ready, variables{"KEY": "sk-1", signer: "made", team: "Acme"}, answers(http.StatusOK, `{"team": {"name": "Acme"}}`),
		asktest.Program{"webhook": func(ctx context.Context, q asktest.Question) (any, error) {
			return nil, errors.New("it stops here")
		}})
	if _, err := l.Converge(t.Context(), l.pass); err != nil || l.kept.flushed > 0 {
		t.Fatalf("a program without an answer fails the look with %v, flushed %d times", err, l.kept.flushed)
	}
	l = lookAsking(t, registers(t, true), ready, variables{"KEY": "sk-1", signer: "made"}, answers(http.StatusOK, `{"session": "s-1"}`),
		asktest.Program{"company": answering(new([]string), "", ask.CompanyAnswer{}, nil), "webhook": func(ctx context.Context, q asktest.Question) (any, error) {
			if _, err := login(ctx, q); err != nil {
				return nil, err
			}
			return nil, errors.New("it stops here")
		}})
	l.kept.lost = errors.New("nobody was told")
	if _, err := l.Converge(t.Context(), l.pass); !errors.Is(err, l.kept.lost) || l.kept.values[session] != "s-1" {
		t.Errorf("the look says %v, and kept %v", err, l.kept.values)
	}
}

// TestAWebhookGoesWithItsConnection holds when a disconnect asks the program to take the
// webhook away, and that it does not end before the program did, whatever is in its way, and
// says that in a person's words. Mutation: hand the page the fault's own line.
func TestAWebhookGoesWithItsConnection(t *testing.T) {
	const address = "https://crewlet.example.com/webhooks/desk"
	for name, c := range map[string]struct {
		file     string
		settings string
		says     ask.WebhookAnswer
		fails    error
		silent   bool // the vendor, for what the program asks it
		asked    bool
		want     string // a person's words, of which none is the engine's
	}{
		"one it registered":       {file: registers(t, true), settings: ready, asked: true},
		"one a person set up":     {file: programmed(t), settings: ready},
		"one of a file":           {file: moduletest.Desk, settings: ready},
		"the agents' alone":       {file: companyByHand(), settings: `key: "${KEY}"`},
		"a setup nobody finished": {file: registers(t, true), settings: `url: "${DESK}"`},
		"one that may not go": {file: registers(t, true), settings: ready, asked: true,
			says: ask.WebhookAnswer{Refused: &ask.Refused{Said: "The key may not.", Remedy: "Remove it at the desk."}},
			want: "Acme Desk's webhook is still there: The key may not. Remove it at the desk, then disconnect again."},
		"one the program says nothing to do about": {file: registers(t, true), settings: ready, asked: true,
			says: ask.WebhookAnswer{Refused: &ask.Refused{Said: "The key may not."}},
			want: "Acme Desk's webhook is still there: The key may not. Look at Acme Desk, then disconnect again."},
		"one nobody can say": {file: registers(t, true), settings: ready, asked: true,
			fails: &host.RunError{Module: "desk", Reason: host.Failed, Why: "nobody there."},
			want:  "Acme Desk's webhook may still be there: The Acme Desk module failed: nobody there."},
		"a vendor that is silent": {file: registers(t, true), settings: ready, asked: true, silent: true,
			want: "Acme Desk's webhook may still be there: Acme Desk could not be reached: the connection was refused or timed out."},
		"a program that is not ready": {file: registers(t, true), settings: ready, asked: true,
			fails: &host.RunError{Module: "desk", Reason: host.NotReady, Why: "it is still getting ready"},
			want:  "Acme Desk's webhook may still be there: Acme Desk is still getting ready on this server."},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			var hook ask.WebhookQuestion
			l := lookAt(t, c.file, c.settings, variables{"KEY": "sk-1"}, fine)
			var asker *ask.Asker
			if l.Module.Program != nil {
				sender, err := call.New(call.Options{Definition: l.Module, Connection: l.Name, Stored: l.Stored(l.kept.read),
					HTTP: &http.Client{Transport: shut{}}})
				if err != nil {
					t.Fatal(err)
				}
				asker, err = askerOf(asktest.Program{"webhook": func(ctx context.Context, q asktest.Question) (any, error) {
					asked = append(asked, "webhook")
					if err := q.Into(&hook); err != nil {
						return nil, err
					}
					if c.silent {
						_, err := q.Send(ctx, get(q, "/api/team"))
						return nil, err
					}
					return c.says, c.fails
				}}, l.Connection, sender, l.Stored(l.kept.read))
				if err != nil {
					t.Fatal(err)
				}
			}
			err := l.Unregister(t.Context(), asker, l.kept.read, address)
			plain, ok := errors.AsType[*integration.Plain](err)
			if ok != (c.want != "") || !ok && err != nil || ok && (plain.Says != c.want || plain.Unreached != c.silent) {
				t.Errorf("it says %#v, want %q", err, c.want)
			}
			if (len(asked) > 0) != c.asked || c.asked && (hook.Want != ask.WantGone || hook.Address != address || hook.Test) {
				t.Errorf("the program was asked %v: %+v", asked, hook)
			}
			if _, ok := errors.AsType[*host.RunError](err); ok != (c.fails != nil || c.silent) {
				t.Errorf("it fails as %T", err)
			}
		})
	}
}
