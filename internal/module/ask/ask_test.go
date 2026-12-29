package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptrace"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const api = "https://api.meter.example.com"

// bench is an asker of the made-up meter's program, with a vendor and settings of the
// test's own.
type bench struct {
	*Asker
	program asktest.Program

	mu     sync.Mutex
	stored map[string]any
	got    []string // each request the vendor got: method, address, who signed it
	answer http.HandlerFunc
	cut    error // what the line says once a request is on it, where it breaks

	// settling says that a change of the agents is still being applied there.
	settling bool

	// agents are those that a program which looks as them can look as.
	agents func() ([]string, bool, error)

	// given is what the company gives each agent, and as who each works there.
	given func(handle string) (Access, error)
	as    As

	// finds is a file that an agent named.
	finds func(agent, named string) (*File, error)

	// signIn is who of the company signed in at the vendor, and unread why nobody can say.
	signIn *call.SignIn
	unread error
}

// line is the way to the bench's vendor.
type line struct {
	*bench
	to http.RoundTripper
}

func (l line) RoundTrip(r *http.Request) (*http.Response, error) {
	if l.cut != nil {
		httptrace.ContextClientTrace(r.Context()).WroteHeaders()
		return nil, l.cut
	}
	return l.to.RoundTrip(r)
}

// newBench is a bench whose definition has some passages replaced.
func newBench(t *testing.T, replace ...string) *bench {
	t.Helper()
	file, err := os.ReadFile("../testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(replace); i += 2 {
		if !bytes.Contains(file, []byte(replace[i])) {
			t.Fatalf("the definition has no %q", replace[i])
		}
		file = bytes.Replace(file, []byte(replace[i]), []byte(replace[i+1]), 1)
	}
	return benchOf(t, file)
}

// benchOf is [newBench] with another definition's program.
func benchOf(t *testing.T, file []byte) *bench {
	t.Helper()
	d, err := module.Parse(file)
	if err != nil {
		t.Fatal(err)
	}
	return benchFor(t, d)
}

// benchFor is a bench of d, whose connection rests on another one where d is a product's.
func benchFor(t *testing.T, d *module.Definition) *bench {
	t.Helper()
	b := &bench{program: asktest.Program{}, given: func(string) (Access, error) { return Access{}, nil }, stored: map[string]any{
		"company.region": "eu", "company.admin_key": "the-key-of-the-company", "company.org": "acme",
		"agent.name of ada": "Ada", "agent.token of ada": "the-token-of-ada",
	}}
	read := func(_ context.Context, agent, place string) (any, bool, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if place == "agent.handle" {
			return agent, true, nil
		}
		if strings.HasPrefix(place, "agent.") {
			place += " of " + agent
		}
		v, ok := b.stored[place]
		return v, ok, nil
	}
	way := &http.Client{Transport: line{bench: b, to: httpxtest.InProcess(t, b).Transport}}
	var under *call.Caller
	if d.Base != nil {
		var err error
		if under, err = call.New(call.Options{Definition: d.Base, Connection: "under", HTTP: way,
			SignIn: func(context.Context) (*call.SignIn, error) { return b.signIn, b.unread },
			Stored: func(ctx context.Context, _, place string) (any, bool, error) {
				return read(ctx, "", "base."+strings.TrimPrefix(place, "company."))
			}}); err != nil {
			t.Fatal(err)
		}
	}
	sender, err := call.New(call.Options{Definition: d, Connection: "meter_eu", Stored: read, Base: under, HTTP: way,
		SignIn: func(context.Context) (*call.SignIn, error) { return b.signIn, b.unread },
		NotYet: func(context.Context, string) (bool, error) { return b.settling, nil }})
	if err != nil {
		t.Fatal(err)
	}
	b.Asker, err = New(Options{Definition: d, Connection: "meter_eu", Program: host.Program{Module: "meter"},
		Runner: b.program, Sender: sender, Stored: read, Agents: func() ([]string, bool, error) { return b.agents() },
		Access: func(handle string) (As, Access, error) {
			may, err := b.given(handle)
			return b.as, may, err
		},
		Files: func(_ context.Context, agent, named string) (*File, error) { return b.finds(agent, named) }})
	if err != nil {
		t.Fatal(err)
	}
	b.now = func() time.Time { return time.Date(2026, 12, 27, 6, 0, 0, 0, time.FixedZone("CET", 3600)) }
	return b
}

func (b *bench) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.got = append(b.got, strings.TrimSpace(fmt.Sprintf("%s https://%s%s %s%s%s", r.Method, r.Host, r.URL.RequestURI(),
		r.Header.Get("X-Admin"), r.Header.Get("X-Session"), r.Header.Get("Authorization"))))
	answer := b.answer
	b.mu.Unlock()
	if answer != nil {
		answer(w, r)
		return
	}
	fmt.Fprint(w, `{"ok":true}`)
}

// requests are what the vendor got.
func (b *bench) requests() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.got, "\n")
}

// tool asks for one of the definition's tools as ada.
func (b *bench) tool(t *testing.T, name string, do func(context.Context, asktest.Question) (any, error)) (*ToolAnswer, error) {
	t.Helper()
	b.program["tool"] = do
	tool, ok := b.Definition.Tool(name)
	if !ok {
		t.Fatalf("the definition has no tool %s", name)
	}
	return b.Tool(t.Context(), "ada", tool, map[string]any{"month": "2026-11"})
}

// company asks about the company, which keep, where there is one, keeps what the
// program finds.
func (b *bench) company(t *testing.T, keep Keeper, do func(context.Context, asktest.Question) (any, error)) (*CompanyAnswer, error) {
	t.Helper()
	b.program["company"] = do
	return b.Company(t.Context(), keep)
}

// vault is a [Keeper] that notes what it is given.
type vault struct {
	mu   sync.Mutex
	what map[string]string
	fail error
}

func (k *vault) keep(_ context.Context, agent, name, value string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil {
		return k.fail
	}
	if k.what == nil {
		k.what = map[string]string{}
	}
	k.what[agent+"/"+name] = value
	return nil
}

// failed is err as a run that came to nothing, which it has to be.
func failed(t *testing.T, err error) *host.RunError {
	t.Helper()
	run, ok := errors.AsType[*host.RunError](err)
	if !ok {
		t.Fatalf("it says %v, which is no run's failure", err)
	}
	return run
}

// second is what a call that failed says.
func second[T any](_ T, err error) error { return err }

func same(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	var a, b any
	if err := errors.Join(json.Unmarshal(got, &a), json.Unmarshal([]byte(want), &b)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s is\n%s\nand should be\n%s", what, got, want)
	}
}

// TestAQuestionSaysEveryAnswerAndNoSecret holds the questions as a program gets them,
// which is what every module's author builds on: every answer by its name and in its
// type, and of a secret only that there is one.
func TestAQuestionSaysEveryAnswerAndNoSecret(t *testing.T) {
	const base = `"now":"2026-12-27T05:00:00Z","module":{"name":"meter","version":"0.2.0"},"connection":"meter_eu",
		"company":{"region":"eu","region.host":"eu","admin_key":true,"org":"acme"}`
	const minute, two = `"until":"2026-12-27T05:01:00Z",`, `"until":"2026-12-27T05:02:00Z",`
	b := newBench(t)
	var asked json.RawMessage
	note := func(answer any) func(context.Context, asktest.Question) (any, error) {
		return func(_ context.Context, q asktest.Question) (any, error) { asked = q.Raw; return answer, nil }
	}
	if _, err := b.tool(t, "usage", note(ToolAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a tool's question", asked, `{"do":"tool",`+minute+base+`,"tool":"usage","args":{"month":"2026-11"},
		"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}}}`)
	if _, err := b.company(t, nil, note(CompanyAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a test's question", asked, `{"do":"company",`+minute+base+`,"test":true}`)
	if _, err := b.company(t, new(vault).keep, note(CompanyAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a pass's question", asked, `{"do":"company",`+two+base+`,"test":false}`)
	const place = `"address":"https://crewlet.example.com/webhooks/meter_eu"`
	if _, err := b.hook(t, new(vault).keep, note(WebhookAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a webhook's question", asked, `{"do":"webhook",`+minute+base+`,"want":"kept",`+place+`,"test":false}`)
	if _, err := b.hook(t, nil, note(WebhookAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a look at the webhook", asked, `{"do":"webhook",`+minute+base+`,"want":"kept",`+place+`,"test":true}`)
	if _, err := b.RemoveWebhook(t.Context(), Agent{}, address); err != nil {
		t.Fatal(err)
	}
	same(t, "a webhook that is to go", asked, `{"do":"webhook",`+minute+base+`,"want":"gone",`+place+`,"test":false}`)

	b.stored = map[string]any{"agent.name of ada": "Ada"}
	if _, err := b.tool(t, "usage", note(ToolAnswer{})); err != nil {
		t.Fatal(err)
	}
	same(t, "a question before anybody answered", asked, `{"do":"tool","now":"2026-12-27T05:00:00Z",`+minute+`
		"module":{"name":"meter","version":"0.2.0"},"connection":"meter_eu","company":{"region":"eu","region.host":"eu"},
		"tool":"usage","args":{"month":"2026-11"},"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{}}}`)
}

// TestAProgramIsToldWhatAVendorIsToTrust holds that a key the engine made is told by what
// it shows of itself, and the key only by that there is one.
func TestAProgramIsToldWhatAVendorIsToTrust(t *testing.T) {
	b := benchOf(t, []byte(moduletest.Cloud))
	b.stored = map[string]any{"agent.name of ada": "Ada", "company.slug": "acme", "company.region": "eu-1", "company.anchor": "acme:42:anchor/ab1"}
	for place, m := range map[string]module.Make{"company.authority": module.MakeAuthority, "company.key": module.MakeES256} {
		secret, err := m.New(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		b.stored[place] = secret
	}
	var raw json.RawMessage
	if _, err := b.tool(t, "explain", func(_ context.Context, q asktest.Question) (any, error) { raw = q.Raw; return ToolAnswer{}, nil }); err != nil {
		t.Fatal(err)
	}
	var asked struct{ Company map[string]any }
	if err := json.Unmarshal(raw, &asked); err != nil {
		t.Fatal(err)
	}
	certificate, err := module.MakeAuthority.Public(b.stored["company.authority"].(string), "certificate")
	if err != nil {
		t.Fatal(err)
	}
	c := asked.Company
	if c["authority"] != true || c["key"] != true || c["authority.certificate"] != certificate || c["anchor.account"] != "42" || strings.Contains(string(raw), "PRIVATE") {
		t.Errorf("a program is told %v", c)
	}
	for _, name := range module.MakeES256.Publics() {
		if text, _ := c["key."+name].(string); text == "" {
			t.Errorf("a program is not told the key's %s", name)
		}
	}
	if _, told := c["anchor.profile"]; told {
		t.Error("a program is told a part that the text has not")
	}
}

// TestAStoreThatIsAwayAsksNothing holds that a program is never told that something is
// missing which nobody could look up.
func TestAStoreThatIsAwayAsksNothing(t *testing.T) {
	b := newBench(t)
	away := errors.New("the store is away")
	b.Stored = func(context.Context, string, string) (any, bool, error) { return nil, false, away }
	never := func(context.Context, asktest.Question) (any, error) {
		t.Error("the program was asked")
		return nil, nil
	}
	if _, err := b.tool(t, "usage", never); !errors.Is(err, away) {
		t.Errorf("a tool says %v", err)
	}
	if _, err := b.company(t, nil, never); !errors.Is(err, away) {
		t.Errorf("a test says %v", err)
	}
	if _, err := b.hook(t, nil, never); !errors.Is(err, away) {
		t.Errorf("a webhook says %v", err)
	}
}

// TestAToolIsToldWhatItsAgentMay holds that a program hears of the agent that calls what the
// company gives it, for a call and for a plan of one, and that neither is asked where nobody
// can say.
func TestAToolIsToldWhatItsAgentMay(t *testing.T) {
	b := newBudget(t, "spend")
	given := Access{Level: "build", Permissions: map[string]module.PermissionLevel{"contents": module.PermissionRead}, Scope: []string{"p1"},
		Grants: []Grant{{Permission: "dns.write"}}}
	var asked struct {
		Agent struct {
			Handle, Level string
			Settings      map[string]any
			Permissions   map[string]module.PermissionLevel
			Scope         []string
			Grants        []Grant
		}
	}
	b.given = func(handle string) (Access, error) {
		if handle != "ada" {
			t.Errorf("what %q may do is asked of ada's call", handle)
		}
		return given, nil
	}
	hear := func(_ context.Context, q asktest.Question) (any, error) { return map[string]any{}, q.Into(&asked) }
	b.program["plan"] = hear
	if _, err := b.tool(t, "usage", hear); err != nil {
		t.Fatal(err)
	}
	for _, do := range []Do{DoTool, DoPlan} {
		if do == DoPlan {
			asked.Agent.Level = ""
			budget, _ := b.Definition.Tool("budget")
			_, _ = b.Plan(t.Context(), "ada", budget, map[string]any{"most": 50.0}) // what it answers is no plan
		}
		a := asked.Agent
		if a.Handle != "ada" || a.Settings["token"] != true || !reflect.DeepEqual(Access{a.Level, a.Permissions, a.Scope, a.Grants}, given) {
			t.Errorf("%s: the program hears of %+v", do, a)
		}
	}
	away := errors.New("the company is not read yet")
	b.given = func(string) (Access, error) { return Access{}, away }
	if _, err := b.tool(t, "usage", func(context.Context, asktest.Question) (any, error) { return nil, errors.New("asked") }); !errors.Is(err, away) {
		t.Errorf("a call that nobody can say the reach of ends in %v", err)
	}
}

// AN AGENT THAT WORKS AS THE COMPANY HAS NOTHING OF ITS OWN THERE: its program hears so, in a
// call and in a plan, is told of no credential of the agent's, and can sign with none.
func TestAnAgentThatWorksAsTheCompanySignsWithNothingOfItsOwn(t *testing.T) {
	b := newBudget(t, "spend")
	b.Definition.Agent.Keeps = []module.Keep{{Name: "token"}}
	for as, want := range map[As]string{AsOwn: "<nil>", AsCompany: `the question is not about an agent "ada"`} {
		b.as = as
		for _, do := range []Do{DoTool, DoPlan} {
			var asked struct {
				Agent struct {
					As       As
					Settings map[string]any
				}
			}
			var signed error
			hear := func(ctx context.Context, q asktest.Question) (any, error) {
				_, signed = q.Send(ctx, protocol.Request{Method: "GET", URL: api + "/v1/me", As: "agent", Agent: "ada"})
				return map[string]any{}, q.Into(&asked)
			}
			b.program[string(do)] = hear
			if do == DoTool {
				_, _ = b.tool(t, "usage", hear)
			} else {
				budget, _ := b.Definition.Tool("budget")
				_, _ = b.Plan(t.Context(), "ada", budget, map[string]any{"most": 50.0})
			}
			if _, told := asked.Agent.Settings["token"]; asked.Agent.As != as || told != (as == AsOwn) {
				t.Errorf("%s as %s: the program hears of %+v", do, as, asked.Agent)
			}
			if fmt.Sprint(signed) != want {
				t.Errorf("%s as %s: signing as the agent ends in %v, want %s", do, as, signed, want)
			}
		}
	}
}

// WHY NOBODY CAN GET AN ACCOUNT OF ITS OWN NOW is said where a company chooses, and not elsewhere.
func TestAProgramSaysThatNoAccountCanBeMadeNow(t *testing.T) {
	const closed = `{"own":{"why":"Acme has no seat left","fix":"Buy one."}}`
	for file, want := range map[string]string{moduletest.Shared("allowed"): "", moduletest.Robots: "leaves no choice of that"} {
		b := benchOf(t, []byte(file))
		b.program[string(DoOptions)] = says(closed, nil)
		got, err := b.Offer(t.Context())
		if want == "" && (err != nil || got.Own == nil || got.Own.Why != "Acme has no seat left") ||
			want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("it is read as %+v, %v, want %q", got, err, want)
		}
	}
}

// TestAToolsAnswerIsWhatTheAgentReads holds what becomes of each kind of answer.
func TestAToolsAnswerIsWhatTheAgentReads(t *testing.T) {
	for name, c := range map[string]struct {
		said any
		want string
	}{
		"a text":     {map[string]any{"output": "Used 5\nof 7."}, "Used 5\nof 7."},
		"an object":  {map[string]any{"output": map[string]any{"used": 5}}, `{"used":5}`},
		"a number":   {map[string]any{"output": json.RawMessage("12345678901234567890")}, "12345678901234567890"},
		"nothing":    {map[string]any{}, ""},
		"null":       {map[string]any{"output": nil}, ""},
		"empty text": {map[string]any{"output": ""}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			answer, err := b.tool(t, "usage", func(context.Context, asktest.Question) (any, error) { return c.said, nil })
			if err != nil || answer.Refused != nil || answer.Text() != c.want {
				t.Errorf("the agent reads %+v, %v; want %q", answer, err, c.want)
			}
		})
	}
	b := newBench(t)
	answer, err := b.tool(t, "usage", func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"output": "and more", "refused": map[string]any{
			"said": "  The month\u202e is\n not over.\x00 " + strings.Repeat("a", 700), "remedy": "Ask for\ta month that is.", "url": "javascript:alert(1)"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := answer.Refused
	if r == nil || answer.Output != nil || !strings.HasPrefix(r.Said, "The month is not over. aaa") || len([]rune(r.Said)) != maxSaid ||
		r.Remedy != "Ask for a month that is." || r.URL != "" {
		t.Errorf("a refusal reads %+v beside %q", r, answer.Output)
	}
}

// TestAnAnswerOfAnotherShapeIsNone holds that what the engine does not understand
// fails the run, where reading past it would lose what the program meant.
func TestAnAnswerOfAnotherShapeIsNone(t *testing.T) {
	for name, said := range map[string]string{
		"an unknown word":     `{"note":"a"}`,
		"another case":        `{"Refused":{"said":"a"}}`,
		"another type":        `{"facts":"a"}`,
		"a list":              `[]`,
		"a word in a refusal": `{"refused":{"said":"a","why":"b"}}`,
		"a time that is none": `{"ends":"tomorrow"}`,
		"a silent refusal":    `{"refused":{"said":" ","remedy":"Do it again."}}`,

		"an id nobody keeps":       `{"keep":{"team":"a"}}`,
		"a setting":                `{"keep":{"region":"us"}}`,
		"a secret":                 `{"keep":{"session":"a"}}`,
		"an empty id":              `{"keep":{"org":""}}`,
		"an id of two lines":       `{"keep":{"org":"a\nb"}}`,
		"a kind nobody knows":      `{"found":[{"kind":"storm","title":"a","said":"b"}]}`,
		"a kind of the engine's":   `{"found":[{"kind":"credential_expiring","title":"a","said":"b"}]}`,
		"about something unknown":  `{"found":[{"kind":"grant_short","title":"a","said":"b","about":"team"}]}`,
		"about a further value":    `{"found":[{"kind":"grant_short","title":"a","said":"b","about":"region.host"}]}`,
		"something without a name": `{"found":[{"kind":"grant_short","title":"\u200b","said":"b"}]}`,
		"something untold":         `{"found":[{"kind":"grant_short","title":"a"}]}`,
		"more than a line's facts": `{"facts":[` + strings.TrimSuffix(strings.Repeat(`{"label":"a","value":"b"},`, maxFacts+1), ",") + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			b, sealed := newBench(t), &vault{}
			_, err := b.company(t, sealed.keep, func(context.Context, asktest.Question) (any, error) { return json.RawMessage(said), nil })
			if run := failed(t, err); run.Reason != host.Broke || !strings.HasPrefix(run.Why, `its answer to "company" `) {
				t.Errorf("it says %v", err)
			}
			if len(sealed.what) > 0 {
				t.Errorf("it kept %v all the same", sealed.what)
			}
		})
	}
	b := newBench(t)
	_, err := b.tool(t, "usage", func(context.Context, asktest.Question) (any, error) { return map[string]any{"answer": "a"}, nil })
	if run := failed(t, err); run.Reason != host.Broke {
		t.Errorf("a tool's says %v", err)
	}
}

// TestACompanysAnswerIsKeptAndShown holds what reaches the engine of an answer about
// the company.
func TestACompanysAnswerIsKeptAndShown(t *testing.T) {
	b, sealed := newBench(t), &vault{}
	const said = `{"ends":"2027-03-01T00:00:00Z","keep":{"org":"acme inc"},"facts":[{"label":"Signs\nin as","value":"Ana"}],
		"found":[{"kind":"grant_short","title":"Usage\u200b of  old months","said":"The key can't read them.","remedy":"Add history","url":"https://meter.example.com/keys","about":"admin_key"}]}`
	program := func(context.Context, asktest.Question) (any, error) { return json.RawMessage(said), nil }
	answer, err := b.company(t, sealed.keep, program)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Found{Kind: integration.FindingGrantShort, Title: "Usage of old months", Said: "The key can't read them.",
		Remedy: "Add history", URL: "https://meter.example.com/keys", About: "admin_key"}); len(answer.Found) != 1 || answer.Found[0] != want {
		t.Errorf("it found %+v", answer.Found)
	}
	if len(answer.Facts) != 1 || answer.Facts[0] != (Fact{Label: "Signs in as", Value: "Ana"}) {
		t.Errorf("the facts are %+v", answer.Facts)
	}
	if got := answer.Ends.Format(time.RFC3339); got != "2027-03-01T00:00:00Z" {
		t.Errorf("it ends %s", got)
	}
	if !maps.Equal(sealed.what, map[string]string{"/org": "acme inc"}) {
		t.Errorf("the engine kept %v", sealed.what)
	}
	sealed.fail = errors.New("the store is away")
	if _, err := b.company(t, sealed.keep, program); !errors.Is(err, sealed.fail) {
		t.Errorf("an id that is not kept says %v", err)
	}
}

// TestWhatOnlyLooksChangesNothing holds that a question which may change nothing
// can't, whatever its program sends, and that a listed request which only reads goes
// out all the same.
func TestWhatOnlyLooksChangesNothing(t *testing.T) {
	send := func(ctx context.Context, q asktest.Question) (any, error) {
		_, refused := q.Post(ctx, api+"/v1/limits", "company", map[string]any{"most": 5}, nil)
		read, err := q.Post(ctx, api+"/graphql", "company", map[string]any{"operationName": "Usage"}, nil)
		return map[string]any{"output": fmt.Sprintf("%v | %s %v", refused, read.Body, err)}, nil
	}
	b := newBench(t)
	answer, err := b.tool(t, "usage", send)
	if err != nil {
		t.Fatal(err)
	}
	// Where a change goes comes first: a write that is listed as a read asks nobody.
	if got := answer.Text(); !strings.HasPrefix(got, `the question "tool" only looks, and this request may change something at the app. `+
		`A change belongs in a tool that says writes: true, `) ||
		!strings.HasSuffix(got, `| {"ok":true} <nil>`) {
		t.Errorf("a tool that only reads hears %s", got)
	}
	if got := b.requests(); got != "POST "+api+"/graphql the-key-of-the-company" {
		t.Errorf("the vendor got\n%s", got)
	}

	b = newBench(t)
	if _, err := b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := send(ctx, q)
		return CompanyAnswer{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if got := b.requests(); got != "POST "+api+"/graphql the-key-of-the-company" {
		t.Errorf("a test let the vendor get\n%s", got)
	}

	b = newBench(t)
	if _, err := b.tool(t, "limit", send); err != nil {
		t.Fatal(err)
	}
	if got := b.requests(); !strings.HasPrefix(got, "POST "+api+"/v1/limits the-key-of-the-company\n") {
		t.Errorf("a tool that writes let the vendor get\n%s", got)
	}
}

// TestARunThatWroteAndHasNoAnswerSaysSo holds that a program which ends without an
// answer is not taken for one that did nothing, or the caller would have it done twice.
func TestARunThatWroteAndHasNoAnswerSaysSo(t *testing.T) {
	stop := errors.New("it stops here")
	for name, c := range map[string]struct {
		send  func(context.Context, asktest.Question) error
		wrote bool
	}{
		"nothing sent": {func(context.Context, asktest.Question) error { return nil }, false},
		"a read": {func(ctx context.Context, q asktest.Question) error {
			_, err := q.Get(ctx, api+"/v1/limits", "company")
			return err
		}, false},
		"a write kept back": {func(ctx context.Context, q asktest.Question) error {
			_, err := q.Post(ctx, "https://elsewhere.example/", "company", nil, nil)
			if err == nil {
				return errors.New("it was sent")
			}
			return nil
		}, false},
		"a write": {func(ctx context.Context, q asktest.Question) error {
			_, err := q.Post(ctx, api+"/v1/limits", "company", nil, nil)
			return err
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			_, err := b.tool(t, "limit", func(ctx context.Context, q asktest.Question) (any, error) {
				if err := c.send(ctx, q); err != nil {
					t.Error(err)
				}
				return nil, stop
			})
			if run := failed(t, err); run.Reason != host.Failed || run.Why != stop.Error() {
				t.Errorf("it says %v", err)
			}
			if unfinished, ok := errors.AsType[*Unfinished](err); ok != c.wrote || ok && !strings.Contains(unfinished.Error(), "may have been made") {
				t.Errorf("a change may have been made: %v, want %v (%v)", ok, c.wrote, err)
			}
		})
	}
	b := newBench(t)
	_, err := b.tool(t, "limit", func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Post(ctx, api+"/v1/limits", "company", nil, nil)
		return ToolAnswer{Refused: &Refused{}}, err
	})
	if _, ok := errors.AsType[*Unfinished](err); !ok || failed(t, err).Reason != host.Broke {
		t.Errorf("an answer the engine can't read says %v", err)
	}
}

// TestAProgramsWordsAreInTheLogAtDebugAlone holds that a run which came to nothing is
// never silent on its node, and that the lines somebody may collect off it have none of
// the program's words.
func TestAProgramsWordsAreInTheLogAtDebugAlone(t *testing.T) {
	var logs strings.Builder
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	_, err := newBench(t).tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		q.Calls.Log(ctx, slog.LevelError, "its-words in a line")
		return nil, &host.RunError{Module: "meter", Reason: host.Crashed, Why: "its-words of why", Said: "its-words of a panic"}
	})
	failed(t, err)
	var told []string
	for line := range strings.Lines(logs.String()) {
		var l struct{ Level, Msg string }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		told = append(told, l.Level+" "+l.Msg)
		if words := strings.Contains(line, "its-words"); words != (l.Level == "DEBUG") {
			t.Errorf("the program's words are in it: %v\n%s", words, line)
		}
	}
	if got := strings.Join(told, ", "); got != "DEBUG module_program_said, WARN module_program_failed, DEBUG module_program_failed_why" {
		t.Errorf("the log says %s", got)
	}
}

// TestARequestIsSignedForWhoTheQuestionIsAbout holds that a program signs with no
// other agent's own.
func TestARequestIsSignedForWhoTheQuestionIsAbout(t *testing.T) {
	b := newBench(t)
	b.stored["agent.token of bob"] = "the-token-of-bob"
	var said []string
	_, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		for _, agent := range []string{"", "ada", "bob"} {
			_, err := q.Send(ctx, protocol.Request{Method: "GET", URL: api + "/v1/me", As: "agent", Agent: agent})
			said = append(said, fmt.Sprint(err))
		}
		return ToolAnswer{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(said, "\n"); got != "<nil>\n<nil>\nthe question is not about an agent \"bob\"" {
		t.Errorf("the program hears\n%s", got)
	}
	if got := b.requests(); got != strings.TrimSuffix(strings.Repeat("GET "+api+"/v1/me Bearer the-token-of-ada\n", 2), "\n") {
		t.Errorf("the vendor got\n%s", got)
	}
	_, err = b.company(t, nil, func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Get(ctx, api+"/v1/me", "agent")
		return nil, err
	})
	if run := failed(t, err); !strings.Contains(run.Why, "names no agent") {
		t.Errorf("a question about the company hears %v", err)
	}
}

// What a program says a request is signed for reaches what signs it.
func TestARequestIsSignedForWhatTheProgramSays(t *testing.T) {
	b := newBench(t, "  session:\n    headers", "  team:\n    where: {team: \"[a-z]+\"}\n    headers: {Authorization: \"Bearer {agent.token} for {request.team}\"}\n  session:\n    headers")
	_, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Send(ctx, protocol.Request{Method: "GET", URL: api + "/v1/me", As: "team", Where: map[string]string{"team": "core"}})
		return ToolAnswer{}, err
	})
	if got := b.requests(); err != nil || got != "GET "+api+"/v1/me Bearer the-token-of-ada for core" {
		t.Errorf("the vendor got %q, %v", got, err)
	}
}

// TestASecretIsSealedBeforeTheProgramReadsOn holds that a credential the vendor gives
// once is kept whatever becomes of the run, that the program never holds it, and that
// the run's next request is signed with it.
func TestASecretIsSealedBeforeTheProgramReadsOn(t *testing.T) {
	session := map[string]string{"company.session": "data.token", "company.org": "data.org"}
	give := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Token", "the-new-session")
		fmt.Fprint(w, `{"data":{"token":"the-new-session","org":"acme inc"},"also":"the-new-session"}`)
	}
	b, sealed := newBench(t), &vault{}
	b.answer = give
	_, err := b.company(t, sealed.keep, func(ctx context.Context, q asktest.Question) (any, error) {
		answer, err := q.Calls.Send(ctx, protocol.Request{Method: "POST", URL: api + "/v1/sessions", As: "company", Keeps: session})
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(answer.Body)
		if got := string(body); err != nil || answer.Unkept != "" || strings.Contains(got, "the-new-session") ||
			got != `{"data":{"token":"[withheld]","org":"acme inc"},"also":"[withheld]"}` || answer.Header.Get("X-Token") != call.Withheld {
			t.Errorf("the program reads %s, %q, %v", got, answer.Header.Get("X-Token"), err)
		}
		if want := map[string]string{"/session": "the-new-session", "/org": "acme inc"}; !maps.Equal(sealed.what, want) {
			t.Errorf("by then the engine kept %v", sealed.what)
		}
		_, err = q.Get(ctx, api+"/v1/me", "session")
		return nil, errors.Join(err, errors.New("it stops here"))
	})
	if run := failed(t, err); run.Why != "it stops here" {
		t.Errorf("it says %v", err)
	}
	if got := b.requests(); !strings.HasSuffix(got, "GET "+api+"/v1/me the-new-session") {
		t.Errorf("the vendor got\n%s", got)
	}

	for name, c := range map[string]struct {
		answer http.HandlerFunc
		fail   error
		unkept string
	}{
		"a store that is away": {give, errors.New("the store is away"), "the engine could not seal company.org"},
		"nothing at its place": {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":{"org":"a"}}`) }, nil,
			"the answer has nothing at data.token, where company.session should be"},
		"a no": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"data":{"token":"another-session","org":"a"}}`)
		}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b, sealed := newBench(t), &vault{fail: c.fail}
			b.answer = c.answer
			_, err := b.company(t, sealed.keep, func(ctx context.Context, q asktest.Question) (any, error) {
				reply, err := q.Post(ctx, api+"/v1/sessions", "company", nil, session)
				if err == nil && reply.Unkept != c.unkept {
					t.Errorf("the program hears %+v, want %q", reply, c.unkept)
				}
				if strings.Contains(reply.Body, "the-new-session") {
					t.Errorf("the program reads %s", reply.Body)
				}
				return CompanyAnswer{}, err
			})
			if err != nil {
				t.Error(err)
			}
			if _, ok := sealed.what["/session"]; ok {
				t.Errorf("the engine kept %v", sealed.what)
			}
		})
	}
}

// cutOff runs a program for somebody who is gone by the time that it has answered.
type cutOff struct {
	Runner
	gone context.CancelFunc
}

func (c cutOff) Run(ctx context.Context, p host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	defer c.gone()
	return c.Runner.Run(ctx, p, question, calls)
}

// TestWhatAnAnswerSaysIsKeptForSomebodyWhoIsGone holds that the ids of what the program made
// at the vendor are sealed once it has said them, whatever became of whoever asked: nobody
// would find it there again without them.
func TestWhatAnAnswerSaysIsKeptForSomebodyWhoIsGone(t *testing.T) {
	for do, ask := range map[Do]func(ctx context.Context, b *bench, keep Keeper) error{
		DoCompany: func(ctx context.Context, b *bench, keep Keeper) error { return second(b.Company(ctx, keep)) },
		DoWebhook: func(ctx context.Context, b *bench, keep Keeper) error {
			return second(b.KeepWebhook(ctx, "", address, keep))
		},
	} {
		b, sealed := newBench(t), &vault{}
		ctx, cancel := context.WithCancel(t.Context())
		b.Runner = cutOff{b.Runner, cancel}
		b.answering(do, `{"keep":{"org":"acme inc"}}`, nil)
		err := ask(ctx, b, func(ctx context.Context, agent, name, value string) error {
			return errors.Join(ctx.Err(), sealed.keep(ctx, agent, name, value))
		})
		if err != nil || ctx.Err() == nil || sealed.what["/org"] != "acme inc" {
			t.Errorf("%s: the engine kept %v, and it came to %v", do, sealed.what, err)
		}
	}
}

// TestWhatAProgramMayNotKeepIsRefusedBeforeItIsSent holds that no credential is made
// at the vendor for a value the engine would not take.
func TestWhatAProgramMayNotKeepIsRefusedBeforeItIsSent(t *testing.T) {
	for name, c := range map[string]struct{ place, from, want string }{
		"a value nobody keeps":  {"company.team", "id", `"company.team" is no value the program brings`},
		"a setting":             {"company.admin_key", "id", `"company.admin_key" is no value the program brings`},
		"a name without a half": {"org", "id", `"org" is no value the program brings`},
		"half a name":           {"company.org.id", "id", `"company.org.id" is no value the program brings`},
		"no path":               {"company.org", "a..b", `"a..b" is no path into an answer`},
	} {
		t.Run(name, func(t *testing.T) {
			b, sealed := newBench(t), &vault{}
			_, err := b.company(t, sealed.keep, func(ctx context.Context, q asktest.Question) (any, error) {
				_, err := q.Post(ctx, api+"/v1/sessions", "company", nil, map[string]string{c.place: c.from})
				return nil, err
			})
			if run := failed(t, err); !strings.HasPrefix(run.Why, c.want) {
				t.Errorf("it says %q, want %q", run.Why, c.want)
			}
			if got := b.requests(); got != "" || len(sealed.what) > 0 {
				t.Errorf("the vendor got %s, and the engine kept %v", got, sealed.what)
			}
		})
	}
	b := newBench(t)
	keep := func(ctx context.Context, q asktest.Question) (any, error) {
		_, err := q.Post(ctx, api+"/v1/sessions", "company", nil, map[string]string{"company.org": "id"})
		return nil, err
	}
	if _, err := b.company(t, nil, keep); failed(t, err).Why != `the question "company" keeps nothing` {
		t.Errorf("a test says %v", err)
	}
	if _, err := b.tool(t, "limit", keep); failed(t, err).Why != `the question "tool" keeps nothing` {
		t.Errorf("a tool says %v", err)
	}
	if got := b.requests(); got != "" {
		t.Errorf("the vendor got %s", got)
	}
}

// TestARequestTheEngineCannotReadIsRefused holds the parts of a request that no
// question has yet, and a header whose value nobody could tell.
func TestARequestTheEngineCannotReadIsRefused(t *testing.T) {
	const key, signers = "    admin_key: {kind: secret, label: Admin key}\n", "\nauth:\n"
	for want, r := range map[string]protocol.Request{
		"a file is sent by what a plan writes alone, and never by the program": {Body: []protocol.Piece{{Text: "a"}, {File: "args.image"}}},
		`the question "tool" has no secret to write into a body`:               {Body: []protocol.Piece{{Secret: &protocol.Secret{Place: "company.admin_key", In: protocol.InJSON}}}},
		"the header X-Note is there twice":                                     {Headers: map[string]string{"X-Note": "a", "x-note": "b"}},
		`the request goes out as "admin", and may go out as`:                   {As: "admin"},
		"{company.session} has no value yet, and the request can":              {As: "session"},
		"{company.read_key} has no value yet, and the request ca":              {As: "reader"},
	} {
		b := newBench(t, key, key+"    read_key: {kind: secret, label: Read key, optional: true}\n",
			signers, signers+"  reader: {headers: {Authorization: \"Bearer {company.read_key}\"}}\n")
		r.Method, r.URL = "GET", api+"/v1/me"
		if r.As == "" {
			r.As = "company"
		}
		_, err := b.tool(t, "limit", func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Send(ctx, r)
			if _, refused := errors.AsType[protocol.Refusal](err); !refused {
				t.Errorf("%v is no refusal", err)
			}
			return nil, err
		})
		if run := failed(t, err); !strings.HasPrefix(run.Why, want) {
			t.Errorf("it says %q, want %q", run.Why, want)
		}
		if got := b.requests(); got != "" {
			t.Errorf("%s: the vendor got %s", want, got)
		}
	}
}

// TestARequestWithoutAnAnswerIsAFailure holds that a program tells a request that got
// no answer from one that was never sent, and one that may have changed something from
// one that can't have.
func TestARequestWithoutAnAnswerIsAFailure(t *testing.T) {
	b := newBench(t)
	b.cut = io.ErrUnexpectedEOF
	_, err := b.tool(t, "limit", func(ctx context.Context, q asktest.Question) (any, error) {
		if failure, failed := errors.AsType[protocol.Failure](second(q.Get(ctx, api+"/v1/limits", "company"))); !failed || failure.Unsure {
			t.Errorf("a read says %+v", failure)
		}
		_, err := q.Post(ctx, api+"/v1/limits", "company", nil, nil)
		if failure, failed := errors.AsType[protocol.Failure](err); !failed || !failure.Unsure {
			t.Errorf("a write says %+v", failure)
		}
		return nil, err
	})
	if run := failed(t, err); !strings.HasPrefix(run.Why, "POST "+api+"/v1/limits: ") || !strings.HasSuffix(run.Why, "(it may have been done)") {
		t.Errorf("it says %q", run.Why)
	}
	if _, ok := errors.AsType[*Unfinished](err); !ok {
		t.Errorf("%v does not say that a change may have been made", err)
	}
}

// TestTheAnswersARunHoldsAreBounded holds that a program which reads none of its
// answers can't fill the engine's memory, and that one which does goes on.
func TestTheAnswersARunHoldsAreBounded(t *testing.T) {
	b := newBench(t)
	page := strings.Repeat("a", 7<<20)
	b.answer = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, page) }
	_, err := b.tool(t, "limit", func(ctx context.Context, q asktest.Question) (any, error) {
		r := protocol.Request{Method: "POST", URL: api + "/v1/pages", As: "company"}
		var held []protocol.Response
		for range maxHeld / len(page) {
			answer, err := q.Calls.Send(ctx, r)
			if err != nil {
				return nil, err
			}
			held = append(held, answer)
		}
		_, err := q.Calls.Send(ctx, r)
		if _, failed := errors.AsType[protocol.Failure](err); !failed || !strings.Contains(err.Error(), "come to more than 32 MB") {
			t.Errorf("one more says %v", err)
		}
		if err := held[0].Body.Close(); err != nil {
			return nil, err
		}
		_ = held[0].Body.Close() // twice is once
		if _, err = q.Calls.Send(ctx, r); err != nil {
			t.Errorf("after one is read, the next says %v", err)
		}
		if _, err = q.Calls.Send(ctx, r); err == nil {
			t.Error("there was room for one, and two were held")
		}
		return ToolAnswer{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestARunAsksForSoMuchAndNoMore holds that a program which asks in a loop ends.
func TestARunAsksForSoMuchAndNoMore(t *testing.T) {
	b := newBench(t)
	asked := 0
	_, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		for {
			if _, err := q.Calls.Read(ctx, "a"); err != nil {
				return nil, err
			}
			asked++
		}
	})
	if run := failed(t, err); asked != maxAsks || run.Why != "this run has asked for 10000 things, and that is the most" {
		t.Errorf("after %d it says %v", asked, err)
	}
	for name, one := range map[string]func(context.Context, asktest.Question) error{
		"a request": func(ctx context.Context, q asktest.Question) error { _, err := q.Get(ctx, api, "company"); return err },
		"a value it keeps": func(ctx context.Context, q asktest.Question) error {
			return q.Calls.Write(ctx, "a", json.RawMessage("1"))
		},
	} {
		_, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
			for range maxAsks {
				if _, err := q.Calls.Read(ctx, "a"); err != nil {
					return nil, err
				}
			}
			return nil, one(ctx, q)
		})
		if run := failed(t, err); !strings.Contains(run.Why, "that is the most") {
			t.Errorf("%s says %v", name, err)
		}
	}
}

// TestAProgramRemembersForItsConnection holds what a program has the engine remember,
// and its bounds.
func TestAProgramRemembersForItsConnection(t *testing.T) {
	b := newBench(t)
	in := func(do func(ctx context.Context, q asktest.Question) error) error {
		_, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) { return ToolAnswer{}, do(ctx, q) })
		return err
	}
	if err := in(func(ctx context.Context, q asktest.Question) error {
		if v, err := q.Calls.Read(ctx, "zones"); v != nil || err != nil {
			t.Errorf("a value nobody wrote is %s, %v", v, err)
		}
		return q.Calls.Write(ctx, "zones", json.RawMessage(`["a"]`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := in(func(ctx context.Context, q asktest.Question) error {
		v, err := q.Calls.Read(ctx, "zones")
		if string(v) != `["a"]` {
			t.Errorf("the next run reads %s", v)
		}
		if err := errors.Join(err, q.Calls.Write(ctx, "zones", json.RawMessage("null"))); err != nil {
			return err
		}
		if v, _ := q.Calls.Read(ctx, "zones"); v != nil {
			t.Errorf("a forgotten value is %s", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for want, write := range map[string]func(ctx context.Context, c protocol.Calls) error{
		"a key has between 1 and 200 characters": func(ctx context.Context, c protocol.Calls) error { return c.Write(ctx, "", json.RawMessage("1")) },
		"a key has between 1 and 200 characters ": func(ctx context.Context, c protocol.Calls) error {
			return c.Write(ctx, strings.Repeat("a", 201), json.RawMessage("1"))
		},
		"a value has at most 64 KB": func(ctx context.Context, c protocol.Calls) error {
			return c.Write(ctx, "a", make(json.RawMessage, maxValue+1))
		},
		"the connection has 256 keys already": func(ctx context.Context, c protocol.Calls) error {
			for i := range maxKeys {
				if err := c.Write(ctx, fmt.Sprint(i), json.RawMessage("1")); err != nil {
					return fmt.Errorf("key %d: %w", i, err)
				}
			}
			if err := c.Write(ctx, "0", json.RawMessage("2")); err != nil {
				return fmt.Errorf("another value: %w", err)
			}
			return c.Write(ctx, "one more", json.RawMessage("1"))
		},
		"the connection's values come to more than 1024 KB": func(ctx context.Context, c protocol.Calls) error {
			for i := range maxState / maxValue {
				if err := c.Write(ctx, fmt.Sprint(i), make(json.RawMessage, maxValue)); err != nil {
					return fmt.Errorf("value %d: %w", i, err)
				}
			}
			if err := c.Write(ctx, "0", make(json.RawMessage, maxValue)); err != nil {
				return fmt.Errorf("another value: %w", err)
			}
			return c.Write(ctx, "one more", json.RawMessage("1"))
		},
	} {
		b = newBench(t)
		if run := failed(t, in(func(ctx context.Context, q asktest.Question) error { return write(ctx, q.Calls) })); !strings.HasPrefix(run.Why, strings.TrimSpace(want)) {
			t.Errorf("it says %q, want %q", run.Why, want)
		}
	}
}

// TestWhatWasLearntWithAnotherKeyIsForgotten holds that a program never takes what it
// learnt of one account for another's: it can't see that the key was replaced.
func TestWhatWasLearntWithAnotherKeyIsForgotten(t *testing.T) {
	b := newBench(t)
	reads := func(want string) {
		t.Helper()
		if _, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
			if v, _ := q.Calls.Read(ctx, "zones"); string(v) != want {
				t.Errorf("it remembers %q, want %q", v, want)
			}
			return ToolAnswer{}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	put := func(place string, value any) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.stored[place] = value
	}
	learn := func(ctx context.Context, q asktest.Question) (any, error) {
		return ToolAnswer{}, q.Calls.Write(ctx, "zones", json.RawMessage(`["a"]`))
	}
	if _, err := b.tool(t, "usage", learn); err != nil {
		t.Fatal(err)
	}
	put("agent.token of ada", "another-token-of-ada")
	reads(`["a"]`)
	put("company.admin_key", "the-key-of-another-account")
	reads("")
	if _, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		return ToolAnswer{}, q.Calls.Write(ctx, "roles", json.RawMessage(`["b"]`))
	}); err != nil {
		t.Fatal(err)
	}
	reads("") // beside what is learnt of the other account
	if _, err := b.tool(t, "usage", func(ctx context.Context, q asktest.Question) (any, error) {
		// REPLACED WHILE A PROGRAM IS AT WORK: what this one learns is of the old one.
		put("company.admin_key", "the-key-of-a-third")
		return learn(ctx, q)
	}); err != nil {
		t.Fatal(err)
	}
	reads("")
}

// TestAQuestionEndsInItsTime holds that a program which never answers is told as slow,
// and one whose caller left as that, each at the moment its question said.
func TestAQuestionEndsInItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.now = time.Now
		wait := func(ctx context.Context, q asktest.Question) (any, error) {
			<-ctx.Done()
			var said struct{ Until time.Time }
			if err := q.Into(&said); err != nil || !said.Until.Equal(time.Now()) {
				t.Errorf("it is ended at %s, and was told %s, %v", time.Now(), said.Until, err)
			}
			return nil, ctx.Err()
		}
		began := time.Now()
		_, err := b.tool(t, "usage", wait)
		if run := failed(t, err); run.Reason != host.TooSlow || run.Why != `it had no answer to "tool" after 1m0s` {
			t.Errorf("it says %v", err)
		}
		if took := time.Since(began); took != toolWithin {
			t.Errorf("it took %s", took)
		}
		b.program["company"] = wait
		ctx, leave := context.WithTimeout(t.Context(), time.Second)
		defer leave()
		if _, err := b.Company(ctx, nil); !errors.Is(err, context.DeadlineExceeded) || errors.As(err, new(*host.RunError)) {
			t.Errorf("a caller that left hears %v", err)
		}
	})
}

// TestAnAskerNeedsItsParts holds that what cannot ask is refused when it is made.
func TestAnAskerNeedsItsParts(t *testing.T) {
	whole := newBench(t).Options
	for name, without := range map[string]func(*Options){
		"no definition": func(o *Options) { o.Definition = nil },
		"no program":    func(o *Options) { d := *o.Definition; d.Program = nil; o.Definition = &d },
		"no connection": func(o *Options) { o.Connection = "" },
		"no runner":     func(o *Options) { o.Runner = nil },
		"no sender":     func(o *Options) { o.Sender = nil },
		"a nil caller":  func(o *Options) { o.Sender = (*call.Caller)(nil) },
		"no store":      func(o *Options) { o.Stored = nil },
		"nobody to look as": func(o *Options) {
			d, p := *o.Definition, *o.Definition.Program
			p.AsAgents = true
			d.Program, o.Definition, o.Agents = &p, &d, nil
		},
	} {
		o := whole
		if without(&o); o.Definition != nil && o.Definition.Program != nil && name == "no program" {
			t.Fatal("the case changes nothing")
		}
		if _, err := New(o); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if !DoTool.Valid() || Do("x").Valid() {
		t.Error("the set of questions does not know its own")
	}
}
