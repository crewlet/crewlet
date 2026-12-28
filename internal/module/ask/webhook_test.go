package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// address is where the bench's deployment takes the meter's events.
const address = "https://crewlet.example.com/webhooks/meter_eu"

// hook asks for the webhook at address, which keep, where there is one, keeps what the
// program finds of.
func (b *bench) hook(t *testing.T, keep Keeper, do func(context.Context, asktest.Question) (any, error)) (*WebhookAnswer, error) {
	t.Helper()
	b.program["webhook"] = do
	return b.KeepWebhook(t.Context(), "", address, keep)
}

// telling is a request that has a secret written into its body.
func telling(place string, in protocol.SecretIn) protocol.Request {
	return protocol.Request{Method: "POST", URL: api + "/v1/hooks", As: "company", Body: []protocol.Piece{
		{Text: `{"headers":"{\"X-Meter-Token\":\"`}, {Secret: &protocol.Secret{Place: place, In: in}}, {Text: `\"}"}`}}}
}

// TestAProgramComparesASecretItNeverHas holds how a program keeps a webhook in line: the
// vendor is told the secret that proves its events, and a program that reads it back
// sees whether it is still that one, wherever in the answer it stands.
func TestAProgramComparesASecretItNeverHas(t *testing.T) {
	b, sealed := newBench(t), &vault{}
	b.stored["company.hook_secret"] = "the-secret-of-today"
	const today, before = `{"headers":"{\"X-Meter-Token\":\"the-secret-of-today\"}"}`, `{"headers":"{\"X-Meter-Token\":\"an-older-one\"}"}`
	there := before
	b.answer = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			body, _ := io.ReadAll(r.Body)
			there = string(body)
		}
		w.Header().Set("X-Hook", "for the-secret-of-today")
		fmt.Fprint(w, there)
	}
	const inLine = `{"headers":"{\"X-Meter-Token\":\"[withheld]\"}"}`
	answer, err := b.hook(t, sealed.keep, func(ctx context.Context, q asktest.Question) (any, error) {
		read, err := q.Get(ctx, api+"/v1/hooks", "company")
		if err != nil || read.Body != before {
			t.Errorf("an older secret reads %s, %v", read.Body, err)
		}
		if read, err = q.Send(ctx, telling("company.hook_secret", protocol.InJSON)); err != nil || read.Body != inLine {
			t.Errorf("what it just wrote reads %s, %v", read.Body, err)
		}
		got, err := q.Calls.Send(ctx, protocol.Request{Method: "GET", URL: api + "/v1/hooks", As: "company"})
		if err != nil || got.Header.Get("X-Hook") != "for [withheld]" {
			t.Errorf("a header reads %q, %v", got.Header.Get("X-Hook"), err)
		}
		return WebhookAnswer{Keep: map[string]string{"org": "acme inc"}}, err
	})
	if err != nil || answer.Refused != nil {
		t.Fatalf("%+v, %v", answer, err)
	}
	if there != today {
		t.Errorf("the vendor was told %s", there)
	}
	if want := map[string]string{"/org": "acme inc"}; !maps.Equal(sealed.what, want) {
		t.Errorf("the engine kept %v", sealed.what)
	}
}

// TestAFingerprintTellsOneSecretFromAnother holds how a program sees that the vendor signs
// with an older secret, where the vendor shows none: a look is told it too. It is of a
// secret the engine made and of no other, which could be guessed from it.
func TestAFingerprintTellsOneSecretFromAnother(t *testing.T) {
	b := newBench(t)
	var told string
	hears := func(_ context.Context, q asktest.Question) (any, error) {
		asked := WebhookQuestion{}
		err := q.Into(&asked)
		told = asked.Fingerprint
		return WebhookAnswer{}, err
	}
	of := func(secret string, keep Keeper) string {
		t.Helper()
		b.stored["company.hook_secret"] = secret
		if _, err := b.hook(t, keep, hears); err != nil {
			t.Fatal(err)
		}
		return told
	}
	today := of("the-secret-of-today", new(vault).keep)
	if len(today) != 12 || today != of("the-secret-of-today", nil) {
		t.Errorf("a sync is told %q, and a look %q", today, told)
	}
	if older := of("an-older-one", nil); len(older) != 12 || older == today {
		t.Errorf("another secret has %q, and today's %q", older, today)
	}
	if none := of("", nil); none != "" {
		t.Errorf("before there is a secret it is %q", none)
	}
	b.stored["company.hook_secret"] = "the-secret-of-today"
	if _, err := b.RemoveWebhook(t.Context(), Agent{}, address); err != nil || told != "" {
		t.Errorf("a webhook that goes is told %q, %v", told, err)
	}
	b = newBench(t, "hook_secret: {secret: true, make: token}", "hook_secret: {secret: true, by: program}")
	if brought := of("the-vendors-own", nil); brought != "" {
		t.Errorf("a secret that the vendor made is told as %q", brought)
	}
}

// TestASecretIsWrittenAsItsPlaceNeedsIt holds that a secret of any characters reaches
// the vendor as it is, whatever it is written into.
func TestASecretIsWrittenAsItsPlaceNeedsIt(t *testing.T) {
	const secret = `a "b\c" & d=ü<e>"`
	for in, c := range map[protocol.SecretIn]struct {
		before, after string
		read          func(body string) (string, error)
	}{
		protocol.InJSON: {`{"secret":"`, `"}`, func(body string) (string, error) {
			var got struct{ Secret string }
			err := json.Unmarshal([]byte(body), &got)
			return got.Secret, err
		}},
		protocol.InForm: {"secret=", "&on=true", func(body string) (string, error) {
			form, err := url.ParseQuery(body)
			return form.Get("secret"), err
		}},
	} {
		t.Run(string(in), func(t *testing.T) {
			b := newBench(t)
			b.stored["company.hook_secret"] = secret
			var got string
			b.answer = func(_ http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err == nil {
					got, err = c.read(string(body))
				}
				if err != nil {
					t.Error(err)
				}
			}
			_, err := b.hook(t, new(vault).keep, func(ctx context.Context, q asktest.Question) (any, error) {
				_, err := q.Send(ctx, protocol.Request{Method: "POST", URL: api + "/v1/hooks", As: "company", Body: []protocol.Piece{
					{Text: c.before}, {Secret: &protocol.Secret{Place: "company.hook_secret", In: in}}, {Text: c.after}}})
				return WebhookAnswer{}, err
			})
			if err != nil || got != secret {
				t.Errorf("the vendor reads %q, %v", got, err)
			}
		})
	}
}

// TestOnlyTheSecretMadeForTheVendorIsTold holds that a program can't have a key written
// where somebody reads it: not one a person typed, and none at all for a question that
// is about something else, only looks, or takes the webhook away.
func TestOnlyTheSecretMadeForTheVendorIsTold(t *testing.T) {
	const hook, none = "company.hook_secret", "has no secret to write into a body"
	pass := func(b *bench, t *testing.T, tell func(context.Context, asktest.Question) (any, error)) error {
		return second(b.hook(t, new(vault).keep, tell))
	}
	for name, c := range map[string]struct {
		replace []string
		place   string
		secret  string
		ask     func(b *bench, t *testing.T, tell func(context.Context, asktest.Question) (any, error)) error
		want    string
	}{
		"for the webhook": {nil, hook, "the-secret-of-today", pass, ""},
		"for the company": {nil, hook, "the-secret-of-today", func(b *bench, t *testing.T, tell func(context.Context, asktest.Question) (any, error)) error {
			return second(b.company(t, new(vault).keep, tell))
		}, `the question "company" ` + none},
		"in a look": {nil, hook, "the-secret-of-today", func(b *bench, t *testing.T, tell func(context.Context, asktest.Question) (any, error)) error {
			return second(b.hook(t, nil, tell))
		}, `the question "webhook" ` + none},
		"as it goes": {nil, hook, "the-secret-of-today", func(b *bench, t *testing.T, tell func(context.Context, asktest.Question) (any, error)) error {
			b.program["webhook"] = tell
			return second(b.RemoveWebhook(t.Context(), Agent{}, address))
		}, `the question "webhook" ` + none},
		"a key somebody typed": {nil, "company.admin_key", "the-secret-of-today", pass,
			`"company.admin_key" is written into no body: only company.hook_secret is`},
		"before it is made": {nil, hook, "", pass, "company.hook_secret has no value yet"},
		"one the vendor made": {[]string{"hook_secret: {secret: true, make: token}", "hook_secret: {secret: true, by: program}"}, hook,
			"the-secret-of-today", pass, `the question "webhook" ` + none},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, c.replace...)
			b.stored["company.hook_secret"] = c.secret
			err := c.ask(b, t, func(ctx context.Context, q asktest.Question) (any, error) {
				_, err := q.Send(ctx, telling(c.place, protocol.InJSON))
				return WebhookAnswer{}, err
			})
			if c.want == "" {
				if err != nil || b.requests() == "" {
					t.Errorf("the vendor got %q, %v", b.requests(), err)
				}
				return
			}
			if run := failed(t, err); !strings.HasPrefix(run.Why, c.want) || b.requests() != "" {
				t.Errorf("it says %q, want %q, and the vendor got %q", run.Why, c.want, b.requests())
			}
		})
	}
}

// TestNoAnswerShowsASecretTheEngineHolds holds the promise a module is installed on: its
// program never holds a key, one that the vendor sends back least of all.
func TestNoAnswerShowsASecretTheEngineHolds(t *testing.T) {
	b := newBench(t)
	b.stored["company.hook_secret"], b.stored["company.session"] = "the-secret-of-today", "tiny"
	b.answer = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"of ada": "the-token-of-ada", "own": "the-key-of-the-company", "hook": "the-secret-of-today", "short": "tiny"}`)
	}
	read := ""
	if _, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := q.Get(ctx, api+"/v1/keys", "company")
		read = answer.Body
		return ToolAnswer{}, err
	}); err != nil {
		t.Fatal(err)
	}
	// One of a few letters is found in half of all texts, and is no credential.
	same(t, "the answer", json.RawMessage(read), `{"of ada": "[withheld]", "own": "[withheld]", "hook": "[withheld]", "short": "tiny"}`)
}

// TestAWebhooksAnswerSpeaksOfTheWebhook holds each question to findings of its own: one
// of another kind would be shown as something it is not.
func TestAWebhooksAnswerSpeaksOfTheWebhook(t *testing.T) {
	found := func(kind integration.FindingKind) []Found {
		return []Found{{Kind: kind, Title: "Events are off", Said: "The app switched it off."}}
	}
	for kind, of := range map[integration.FindingKind]struct{ webhook, company bool }{
		integration.FindingIngressBlocked:       {true, false},
		integration.FindingIngressPending:       {true, false},
		integration.FindingRegistrationOrphaned: {true, true},
		integration.FindingDeliveriesMissed:     {true, false},
		integration.FindingCredentialRejected:   {false, false},
		integration.FindingGrantShort:           {false, true},
	} {
		b := newBench(t)
		_, hook := b.hook(t, nil, func(context.Context, asktest.Question) (any, error) { return WebhookAnswer{Found: found(kind)}, nil })
		_, company := b.company(t, nil, func(context.Context, asktest.Question) (any, error) { return CompanyAnswer{Found: found(kind)}, nil })
		for what, c := range map[string]struct {
			err  error
			fine bool
		}{"the webhook": {hook, of.webhook}, "the company": {company, of.company}} {
			if c.fine != (c.err == nil) || !c.fine && !strings.Contains(failed(t, c.err).Why, "of the kind") {
				t.Errorf("%s, of %s: %v", kind, what, c.err)
			}
		}
	}
	for name, said := range map[string]WebhookAnswer{
		"a secret":       {Keep: map[string]string{"session": "s-1"}},
		"no such value":  {Keep: map[string]string{"team": "Acme"}},
		"no word of why": {Refused: &Refused{Remedy: "Wait"}},
	} {
		if err := second(newBench(t).hook(t, nil, func(context.Context, asktest.Question) (any, error) { return said, nil })); err == nil {
			t.Errorf("%s is taken for an answer", name)
		}
	}
}

// robotsHooks is where the robots' service has its webhooks.
const robotsHooks = robots + "/v1/hooks"

// newApps is a bench of the robots' service, where the company has a webhook and each robot
// one of its own. The engine makes the secret of each, and the program keeps its number.
func newApps(t *testing.T) *bench {
	t.Helper()
	const (
		number   = "    number: {label: Webhook, by: program}\n"
		companys = "    hook: {secret: true, make: token}\n"
		agents   = "    hook: {label: Webhook secret, secret: true, by: program}\n"
	)
	b := benchOf(t, []byte(strings.NewReplacer(companys, number+companys, agents, number+companys).Replace(moduletest.Apps())))
	maps.Copy(b.stored, map[string]any{
		"company.key": "the-key-of-the-company", "company.hook": "the-secret-of-the-company",
		"agent.hook of ada": "the-secret-of-ada", "agent.hook of bob": "the-secret-of-bob", "agent.token of bob": "the-token-of-bob",
	})
	return b
}

// TestAnAgentsWebhookIsAskedForAsTheAgents holds that a program sets up the webhook of one
// agent's address with that agent's credentials, the company's beside them and no other
// agent's, and that it hears of the secret that proves this address alone.
func TestAnAgentsWebhookIsAskedForAsTheAgents(t *testing.T) {
	b, sealed := newApps(t), &vault{}
	var asked struct {
		WebhookQuestion
		raw json.RawMessage
	}
	ask := func(agent string, keep Keeper, does func(context.Context, asktest.Question) error) {
		t.Helper()
		asked.WebhookQuestion = WebhookQuestion{}
		b.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
			asked.raw = q.Raw
			return WebhookAnswer{Keep: map[string]string{"number": "7"}}, errors.Join(q.Into(&asked.WebhookQuestion), does(ctx, q))
		}
		if _, err := b.KeepWebhook(t.Context(), agent, address, keep); err != nil {
			t.Fatal(err)
		}
	}
	nothing := func(context.Context, asktest.Question) error { return nil }

	ask("", new(vault).keep, nothing)
	companys := asked.Fingerprint
	if asked.Agent != nil || len(companys) != 12 {
		t.Errorf("of the company's address it is asked %s", asked.raw)
	}
	ask("bob", new(vault).keep, nothing)
	bobs := asked.Fingerprint
	ask("ada", sealed.keep, func(ctx context.Context, q asktest.Question) error {
		for _, as := range []string{"agent", "company"} {
			if _, err := q.Send(ctx, protocol.Request{Method: "PATCH", URL: robotsHooks, As: as}); err != nil {
				return err
			}
		}
		_, err := q.Send(ctx, protocol.Request{Method: "GET", URL: robotsHooks, As: "agent", Agent: "bob"})
		if err == nil || !strings.Contains(err.Error(), `the question is not about an agent "bob"`) {
			t.Errorf("signing as bob says %v", err)
		}
		return nil
	})
	if asked.Agent == nil || asked.Agent.Handle != "ada" || asked.Agent.Name != "Ada" || asked.Agent.Settings["hook"] != true ||
		asked.Want != WantKept || asked.Address != address || asked.Test {
		t.Errorf("of ada's address it is asked %s", asked.raw)
	}
	if len(asked.Fingerprint) != 12 || asked.Fingerprint == companys || asked.Fingerprint == bobs {
		t.Errorf("ada's secret has the fingerprint %q, bob's %q and the company's %q", asked.Fingerprint, bobs, companys)
	}
	if got, want := b.requests(), "PATCH "+robotsHooks+" Bearer the-token-of-ada\nPATCH "+robotsHooks+" the-key-of-the-company"; got != want {
		t.Errorf("the vendor got\n%s\nwant\n%s", got, want)
	}
	if want := map[string]string{"ada/number": "7"}; !maps.Equal(sealed.what, want) {
		t.Errorf("the engine kept %v, want %v", sealed.what, want)
	}

	// A LOOK IS TOLD ALL OF IT, and changes nothing.
	fingerprint := asked.Fingerprint
	ask("ada", nil, func(ctx context.Context, q asktest.Question) error {
		if _, err := q.Send(ctx, protocol.Request{Method: "PATCH", URL: robotsHooks, As: "agent"}); err == nil {
			t.Error("a look changed the webhook")
		}
		return nil
	})
	if !asked.Test || asked.Agent == nil || asked.Fingerprint != fingerprint {
		t.Errorf("a look is asked %s", asked.raw)
	}
}

// TestAnAgentsWebhookGoesAsTheAgent holds that a program takes the webhook of one agent's address
// away with that agent's credentials, also of an agent that has left the company: its name is the
// one that it had, and of what it was given only the secrets are known. No fingerprint is told of
// a secret that nobody is to have any more.
func TestAnAgentsWebhookGoesAsTheAgent(t *testing.T) {
	b := newApps(t)
	b.stored["agent.number of bob"] = "7"
	for _, c := range []struct {
		agent    Agent
		address  string
		settings map[string]any
	}{
		{Agent{Handle: "ada", Name: "Ada"}, address, map[string]any{"token": true, "hook": true}},
		{Agent{Handle: "bob", Name: "Bob"}, "", map[string]any{"token": true, "hook": true, "number": "7"}}, // the document has no Bob
	} {
		var asked WebhookQuestion
		b.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Send(ctx, protocol.Request{Method: "DELETE", URL: robotsHooks, As: "agent"})
			return WebhookAnswer{}, errors.Join(q.Into(&asked), err)
		}
		if _, err := b.RemoveWebhook(t.Context(), c.agent, c.address); err != nil {
			t.Fatal(err)
		}
		who := asked.Agent
		if asked.Want != WantGone || asked.Address != c.address || asked.Test || asked.Fingerprint != "" || who == nil {
			t.Fatalf("of %s the program is asked %+v", c.agent.Name, asked)
		}
		if who.Handle != c.agent.Handle || who.Name != c.agent.Name || who.Short == "" || !maps.Equal(who.Settings, c.settings) {
			t.Errorf("it is told that %s is %+v", c.agent.Name, *who)
		}
	}
	if got, want := b.requests(), "DELETE "+robotsHooks+" Bearer the-token-of-ada\nDELETE "+robotsHooks+" Bearer the-token-of-bob"; got != want {
		t.Errorf("the vendor got\n%s\nwant\n%s", got, want)
	}
}

// TestAnAgentsVendorIsToldThatAgentsSecret holds that a program can have the vendor told the
// secret of the address it is asked about, and of no other one.
func TestAnAgentsVendorIsToldThatAgentsSecret(t *testing.T) {
	for _, c := range []struct{ agent, place, told, want string }{
		{"ada", "agent.hook", "the-secret-of-ada", ""},
		{"bob", "agent.hook", "the-secret-of-bob", ""},
		{"", "company.hook", "the-secret-of-the-company", ""},
		{"ada", "company.hook", "", `"company.hook" is written into no body: only agent.hook is`},
		{"", "agent.hook", "", `"agent.hook" is written into no body: only company.hook is`},
		{"ada", "agent.token", "", `"agent.token" is written into no body: only agent.hook is`},
	} {
		b, told := newApps(t), ""
		b.answer = func(_ http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			told = string(body)
		}
		b.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Send(ctx, protocol.Request{Method: "POST", URL: robotsHooks, As: "company",
				Body: []protocol.Piece{{Secret: &protocol.Secret{Place: c.place, In: protocol.InJSON}}}})
			return WebhookAnswer{}, err
		}
		_, err := b.KeepWebhook(t.Context(), c.agent, address, new(vault).keep)
		if c.want == "" && err != nil || c.want != "" && !strings.HasPrefix(failed(t, err).Why, c.want) || told != c.told {
			t.Errorf("at the address of %q, %s: the vendor was told %q, and it came to %v", c.agent, c.place, told, err)
		}
	}
}

// TestASecretTheEngineDidNotMakeForAnAgentIsNotTold holds each address to its own rule: that
// the engine made the company's secret says nothing of the one that came with an account.
func TestASecretTheEngineDidNotMakeForAnAgentIsNotTold(t *testing.T) {
	b := benchOf(t, []byte(moduletest.Apps()))
	maps.Copy(b.stored, map[string]any{"company.key": "k", "company.hook": "the-secret-of-the-company", "agent.hook of ada": "the-vendors-own"})
	var asked WebhookQuestion
	b.program["webhook"] = func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Send(ctx, protocol.Request{Method: "POST", URL: robotsHooks, As: "agent",
			Body: []protocol.Piece{{Secret: &protocol.Secret{Place: "agent.hook", In: protocol.InJSON}}}})
		return WebhookAnswer{}, errors.Join(q.Into(&asked), err)
	}
	_, err := b.KeepWebhook(t.Context(), "ada", address, new(vault).keep)
	if why := failed(t, err).Why; why != `the question "webhook" has no secret to write into a body` || asked.Agent == nil || asked.Fingerprint != "" {
		t.Errorf("it says %q, and tells the fingerprint %q", why, asked.Fingerprint)
	}
}

// TestAnAgentsWebhookSpeaksOfThatAgent holds an answer about one agent's address to that
// agent: what it keeps is the agent's, and what it finds is about the agent.
func TestAnAgentsWebhookSpeaksOfThatAgent(t *testing.T) {
	found := func(about string) []Found {
		return []Found{{Kind: integration.FindingDeliveriesMissed, Title: "Events were lost", Said: "It was off.", About: about}}
	}
	for name, c := range map[string]struct {
		file, agent string
		said        WebhookAnswer
		why         string
	}{
		"what it found":            {"", "ada", WebhookAnswer{Found: found("")}, ""},
		"a setting of the company": {"", "ada", WebhookAnswer{Found: found("key")}, "finds something about a setting of the company's, and was asked about an agent's address"},
		"the company's own":        {"", "", WebhookAnswer{Found: found("key")}, ""},
		"a value of the company's": {"    number: {label: Webhook, by: program}\n", "ada", WebhookAnswer{Keep: map[string]string{"number": "7"}},
			"which is no value of an agent's the program brings"},
		"a secret": {"", "ada", WebhookAnswer{Keep: map[string]string{"token": "t-2"}}, "a secret: the request that brings it says so"},
	} {
		const companys = "    hook: {secret: true, make: token}\n"
		b, sealed := benchOf(t, []byte(strings.Replace(moduletest.Apps(), companys, companys+c.file, 1))), &vault{}
		b.program["webhook"] = func(context.Context, asktest.Question) (any, error) { return c.said, nil }
		_, err := b.KeepWebhook(t.Context(), c.agent, address, sealed.keep)
		if c.why == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if no := failed(t, err); no.Reason != host.Broke || !strings.Contains(no.Why, c.why) || sealed.what != nil {
			t.Errorf("%s: the engine kept %v, and it is %s: %s", name, sealed.what, no.Reason, no.Why)
		}
	}
}
