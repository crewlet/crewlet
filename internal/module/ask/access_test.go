package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const robots = "https://api.robots.example.com"

// says is a program that answers with text, and notes what it was asked.
func says(text string, asked *json.RawMessage) func(context.Context, asktest.Question) (any, error) {
	return func(_ context.Context, q asktest.Question) (any, error) {
		if asked != nil {
			*asked = q.Raw
		}
		return json.RawMessage(text), nil
	}
}

// ada is an agent with an account, bob one that left before its create was answered.
func ada() Member {
	return Member{
		Agent: Agent{Handle: "ada"}, On: true, Access: Access{Level: "build", Scope: []string{"p1"}, Grants: []Grant{{Permission: "logs", Scope: []string{"p1"}}}},
		Account: &Account{ID: "r-1", Name: "ada-bot", Also: []string{"7"}}, Credential: &Credential{ID: "t-1"},
		Applied: &Access{Level: "view"},
	}
}

func bob() Member {
	return Member{Agent: Agent{Handle: "bob", Name: "Bob"}, Tried: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)}
}

// TestAProgramIsToldWhoHasWhatAndWhoShould holds the questions about accounts as a
// program gets them: what the company wants beside what the engine knows, and of a
// secret only that there is one.
func TestAProgramIsToldWhoHasWhatAndWhoShould(t *testing.T) {
	const base = `"now":"2026-12-27T05:00:00Z","module":{"name":"robots","version":"1.0.0"},"connection":"meter_eu","company":{}`
	const isAda = `{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true},"on":true,"level":"build","scope":["p1"],
		"grants":[{"permission":"logs","scope":["p1"]}],"account":{"id":"r-1","name":"ada-bot","also":["7"]},
		"credential":{"id":"t-1"},"applied":{"level":"view"}}`
	b := benchOf(t, []byte(moduletest.Robots))
	var asked json.RawMessage
	b.program[string(DoAccounts)] = says(`{"agents":{}}`, &asked)
	if _, err := b.Accounts(t.Context(), []Member{ada(), bob()}); err != nil {
		t.Fatal(err)
	}
	same(t, "the accounts' question", asked, `{"do":"accounts","until":"2026-12-27T05:01:30Z",`+base+`,"agents":[`+isAda+`,
		{"handle":"bob","name":"Bob","short":"bob-81b637","settings":{},"on":false,"tried":"2026-12-26T01:00:00Z"}]}`)

	b.program[string(DoOptions)] = says(`{}`, &asked)
	if _, err := b.Offer(t.Context()); err != nil {
		t.Fatal(err)
	}
	same(t, "the options' question", asked, `{"do":"options","until":"2026-12-27T05:01:00Z",`+base+`}`)

	b.program[string(DoChange)] = says(`{}`, &asked)
	change := func() {
		t.Helper()
		if _, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Step: 1, Steps: 2, Agent: ada(),
			Have: &Seen{There: true, ID: "r-1"}, Before: []Before{{ID: "r-1", Made: "t-0"}}}, new(vault).keep); err != nil {
			t.Fatal(err)
		}
	}
	const said = `"change":"create","step":1,"steps":2,"agent":` + isAda + `,"have":{"there":true,"id":"r-1"},"before":[{"id":"r-1","made":"t-0"}]}`
	change()
	same(t, "a change's question", asked, `{"do":"change","until":"2026-12-27T05:01:00Z",`+base+`,`+said)
	b.Addresses = func(agent string) Addresses {
		return Addresses{Webhook: "https://crewlet.example.com/webhooks/meter_eu/" + agent}
	}
	change()
	same(t, "a change's question, where agents are sent events", asked, `{"do":"change","until":"2026-12-27T05:01:00Z",`+base+`,
		"webhook":"https://crewlet.example.com/webhooks/meter_eu/ada",`+said)
}

// TestOneAgentsWrongAnswerIsItsOwn holds that nothing said of one agent costs another
// its answer, and that an agent nobody spoke of is not one without an account.
func TestOneAgentsWrongAnswerIsItsOwn(t *testing.T) {
	good := `{"there":true,"on":true,"id":"r-1","name":"ada\nbot","level":"build","scope":["p1"],"credential":"good",
		"ends":"2027-03-01T00:00:00Z","retired":[{"label":"old\u200b one"}]}`
	want := &Seen{There: true, On: true, ID: "r-1", Name: "ada bot", Access: Access{Level: "build", Scope: []string{"p1"}}, Credential: Good,
		Ends: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Retired: []Retired{{Label: "old one"}}}
	for name, c := range map[string]struct{ said, why string }{
		"nothing said":            {`null`, "said nothing about its account"},
		"no id":                   {`{"there":true}`, "has no id"},
		"an id of two lines":      {`{"there":true,"id":"a\nb"}`, "has no id"},
		"a level of nobody's":     {`{"there":true,"id":"a","level":"owner"}`, `has the level "owner"`},
		"an entry that is none":   {`{"there":true,"id":"a","scope":[""]}`, "no name"},
		"a grant of nothing":      {`{"there":true,"id":"a","grants":[{"permission":""}]}`, "without a permission's name"},
		"another credential":      {`{"there":true,"id":"a","credential":"stale"}`, `its credential is "stale"`},
		"an old one with no name": {`{"there":true,"id":"a","retired":[{"label":" "}]}`, "without a label"},
		"too many other ids":      {`{"there":true,"id":"a","also":["1","2","3","4","5","6","7","8","9"]}`, "more than 8 other ids"},
		"a silent refusal":        {`{"refused":{"said":""}}`, "without a word about why"},
		"its own failure":         {`{"there":true,"id":"a","failed":"It answered\n500."}`, "It answered 500."},
	} {
		t.Run(name, func(t *testing.T) {
			b := benchOf(t, []byte(moduletest.Robots))
			b.program[string(DoAccounts)] = says(`{"agents":{"ada":`+good+`,"bob":`+c.said+`,"eve":{"there":true}}}`, nil)
			got, err := b.Accounts(t.Context(), []Member{ada(), bob()})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || !reflect.DeepEqual(got["ada"], want) {
				t.Errorf("ada has %+v among %d", got["ada"], len(got))
			}
			if s := got["bob"]; s.There || s.ID != "" || !strings.Contains(s.Failed, c.why) {
				t.Errorf("bob has %+v, want a failure with %q", s, c.why)
			}
		})
	}
	b := benchOf(t, []byte(moduletest.Robots))
	b.program[string(DoAccounts)] = says(`{"agents":{"ada":{"there":true,"id":"a","refused":{"said":"The key is read-only.","remedy":"Give it more."}},
		"bob":{"there":false,"id":"left over"}}}`, nil)
	got, err := b.Accounts(t.Context(), []Member{ada(), bob()})
	if err != nil {
		t.Fatal(err)
	}
	if s := got["ada"]; s.There || s.Refused == nil || s.Refused.Remedy != "Give it more." {
		t.Errorf("a refusal reads %+v", s)
	}
	if !reflect.DeepEqual(got["bob"], &Seen{}) {
		t.Errorf("an agent without an account has %+v", got["bob"])
	}
}

// TestAnAccountHasNothingTheDefinitionHasNot holds that a scope or a grant of a definition
// without any is that agent's failure, and never shown as what it has.
func TestAnAccountHasNothingTheDefinitionHasNot(t *testing.T) {
	levelled := strings.NewReplacer("    scope: {label: Projects, one: project, empty: every project}\n", "",
		`    grants:
      whole: every project it reaches
      account: the whole account
      permission: a permission of the robot's, such as logs.read
      refusal: 403 and the name of the permission
`, "").Replace(moduletest.Robots)
	for what, said := range map[string]string{"scope": `"scope":["p1"]`, "grants": `"grants":[{"permission":"logs"}]`} {
		b := benchOf(t, []byte(levelled))
		b.program[string(DoAccounts)] = says(`{"agents":{"bob":{"there":true,"on":true,"id":"a",`+said+`}}}`, nil)
		got, err := b.Accounts(t.Context(), []Member{bob()})
		if err != nil {
			t.Fatal(err)
		}
		if s := got["bob"]; s.There || !strings.Contains(s.Failed, "has "+what) && !strings.Contains(s.Failed, "has a "+what) {
			t.Errorf("an account with %s comes to %+v", said, s)
		}
	}
}

// TestWhatCanBeGivenIsWhatTheDefinitionHas holds an offer to its definition, since what
// an agent may do is judged by it.
func TestWhatCanBeGivenIsWhatTheDefinitionHas(t *testing.T) {
	many := strings.TrimSuffix(strings.Repeat(`"a",`, maxOf+1), ",")
	grants := func(n int) string {
		all := make([]string, n)
		for i := range all {
			all[i] = fmt.Sprintf(`{"value":"g%d"}`, i)
		}
		return strings.Join(all, ",")
	}
	full := benchOf(t, []byte(moduletest.Robots))
	full.program[string(DoOptions)] = says(`{"grants":[`+grants(maxOffered)+`]}`, nil)
	if got, err := full.Offer(t.Context()); err != nil || len(got.Grants) != maxOffered {
		t.Errorf("as many grants as are read: %d, %v", len(got.Grants), err)
	}
	for name, said := range map[string]string{
		"a level of nobody's":         `{"levels":[{"value":"owner"}]}`,
		"a level twice":               `{"levels":[{"value":"view"},{"value":"view"}]}`,
		"closed and no why":           `{"levels":[{"value":"view","closed":{"why":"","fix":"a"}}]}`,
		"an entry twice":              `{"scope":{"entries":[{"value":"p1"},{"value":"p1"}]}}`,
		"an entry without a name":     `{"scope":{"entries":[{"value":""}]}}`,
		"a grant twice":               `{"grants":[{"value":"logs"},{"value":"logs"}]}`,
		"a grant in no level":         `{"grants":[{"value":"logs","in_level":"owner"}]}`,
		"a grant for less than none":  `{"grants":[{"value":"logs","at_most_hours":-1}]}`,
		"a grant closed and no why":   `{"grants":[{"value":"logs","closed":{"why":" "}}]}`,
		"more than can be chosen":     `{"grant_scope":[` + many + `]}`,
		"more grants than are read":   `{"grants":[` + grants(maxOffered+1) + `]}`,
		"a word the engine knows not": `{"grants":[{"value":"logs","writes":true}]}`,
	} {
		b := benchOf(t, []byte(moduletest.Robots))
		b.program[string(DoOptions)] = says(said, nil)
		_, err := b.Offer(t.Context())
		if run := failed(t, err); run.Reason != host.Broke {
			t.Errorf("%s says %v", name, err)
		}
	}

	for name, said := range map[string]string{
		"a scope": `{"scope":{}}`, "grants": `{"grants":[{"value":"logs"}]}`, "levels": `{"levels":[{"value":"view"}]}`,
	} {
		b := newBench(t)
		b.program[string(DoOptions)] = says(said, nil)
		if _, err := b.Offer(t.Context()); err == nil {
			t.Errorf("%s of a definition without any is taken", name)
		}
	}

	b := benchOf(t, []byte(strings.Replace(moduletest.Robots, `    levels:
      - {value: view, label: View, note: Reads projects.}
      - {value: build, label: Build, note: Starts builds.}
      - {value: admin, label: Admin, note: Manages members., administers: true}
`, "    levels: program\n", 1)))
	b.program[string(DoOptions)] = says(`{"levels":[{"value":"r1"},{"value":"r2","label":"Second\nrole"}],
		"grants":[{"value":"logs","in_level":"r2"}],"where":"http://robots.example.com","vendor_account":"Acme\u200b Inc"}`, nil)
	offer, err := b.Offer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if offer.Levels[0].Label != "r1" || offer.Levels[1].Label != "Second role" || offer.Where != "" || offer.VendorAccount != "Acme Inc" {
		t.Errorf("the offer reads %+v", offer)
	}
	long := strings.Repeat("e", maxFact+5)
	b.program[string(DoOptions)] = says(`{"levels":[{"value":"r1"}],"scope":{"entries":[{"value":"shop","label":"Acme\nShop\u200b",
		"detail":"com.acme\n.shop","group":"`+long+`"},{"value":"blog","label":"`+long+`"}]}}`, nil)
	if offer, err = b.Offer(t.Context()); err != nil {
		t.Fatal(err)
	}
	// AS A LEVEL'S LABEL: on one line, and cut.
	if shop, blog := offer.Scope.Entries[0], offer.Scope.Entries[1]; shop.Label != "Acme Shop" || shop.Detail != "com.acme .shop" ||
		len([]rune(shop.Group)) != maxTitle || len([]rune(blog.Label)) != maxFact {
		t.Errorf("the scope reads %+v", offer.Scope)
	}
	b.program[string(DoOptions)] = says(`{"levels":[{"value":"r1"}],"grants":[{"value":"logs","in_level":"r2"}]}`, nil)
	if _, err := b.Offer(t.Context()); err == nil {
		t.Error("a grant in a level that is not listed is taken")
	}
}

// TestAProgramMayRefuseAWholeQuestion holds that what the vendor won't say of anybody is an
// error with the program's own words, and that a silent one is the program's fault.
func TestAProgramMayRefuseAWholeQuestion(t *testing.T) {
	b := benchOf(t, []byte(moduletest.Robots))
	for do, ask := range map[Do]func() error{
		DoAccounts: func() error { _, err := b.Accounts(t.Context(), []Member{ada()}); return err },
		DoOptions:  func() error { _, err := b.Offer(t.Context()); return err },
	} {
		b.program[string(do)] = says(`{"refused":{"said":"The key is\nread-only.","remedy":"Paste an owner's.","url":"http://a.example.com"}}`, nil)
		refused, ok := errors.AsType[*Refused](ask())
		if !ok || *refused != (Refused{Said: "The key is read-only.", Remedy: "Paste an owner's."}) {
			t.Errorf("%s comes to %+v", do, refused)
		}
		b.program[string(do)] = says(`{"refused":{"said":" "}}`, nil)
		if run := failed(t, ask()); run.Reason != host.Broke {
			t.Errorf("%s refused without a word is %v", do, run)
		}
	}
}

// TestAStepsAnswerSaysWhatBecameOfTheAccount holds what a step may answer, and that what
// was made before a refusal stands beside it.
func TestAStepsAnswerSaysWhatBecameOfTheAccount(t *testing.T) {
	for name, said := range map[string]string{
		"an id of two lines":        `{"id":"a\nb"}`,
		"a made one without a name": `{"made":"\u200b"}`,
		"both waiting and refused":  `{"waits":{"for":"a"},"refused":{"said":"b"}}`,
		"waiting for nothing":       `{"waits":{"for":""}}`,
		"a silent refusal":          `{"refused":{"said":""}}`,
		"a dead one of nobody's":    `{"dead":["key"]}`,
		"settled by a word":         `{"settles":"soon"}`,
		"settled before it was":     `{"settles":"-1m"}`,
		"settled tomorrow":          `{"settles":"24h"}`,
		"the secret itself":         `{"token":"a"}`,
	} {
		b := benchOf(t, []byte(moduletest.Robots))
		b.program[string(DoChange)] = says(said, nil)
		_, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 1, Agent: bob()}, new(vault).keep)
		if run := failed(t, err); run.Reason != host.Broke {
			t.Errorf("%s says %v", name, err)
		}
	}
	b := benchOf(t, []byte(moduletest.Robots))
	b.program[string(DoChange)] = says(`{"id":"r-2","name":"bob\nbot","made":"t-9","settles":"2m","dead":["token"],"refused":{"said":"No seat is left."}}`, nil)
	got, err := b.Change(t.Context(), ChangeQuestion{Change: "create", Steps: 1, Agent: bob()}, new(vault).keep)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "r-2" || got.Name != "bob bot" || got.Made != "t-9" || got.SettlesIn() != 2*time.Minute || got.Refused == nil {
		t.Errorf("the step answers %+v", got)
	}
}

// TestOnlyAChangeChangesAnAccount holds that a look and an offer send nothing that
// writes, and that a change does, signs as its agent alone and seals what it makes.
func TestOnlyAChangeChangesAnAccount(t *testing.T) {
	b, sealed := benchOf(t, []byte(moduletest.Robots)), &vault{}
	b.stored["company.key"] = "the-admin-key"
	var unkept string
	mint := func(ctx context.Context, q asktest.Question) (any, error) {
		reply, err := q.Post(ctx, robots+"/tokens", "company", nil, map[string]string{"agent.token": "value"})
		unkept = reply.Unkept
		return map[string]any{}, err
	}
	b.answer = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"value":"tok-1","id":"t-1"}`) }
	b.program[string(DoAccounts)], b.program[string(DoOptions)], b.program[string(DoChange)] = mint, mint, mint
	if _, err := b.Accounts(t.Context(), []Member{ada()}); err == nil {
		t.Error("a look changed something")
	}
	if _, err := b.Offer(t.Context()); err == nil {
		t.Error("an offer changed something")
	}
	if got := b.requests(); got != "" {
		t.Errorf("the vendor got %s", got)
	}
	if _, err := b.Change(t.Context(), ChangeQuestion{Change: "mint", Steps: 1, Agent: ada()}, sealed.keep); err != nil {
		t.Fatal(err)
	}
	if got := b.requests(); got != "POST "+robots+"/tokens the-admin-key" {
		t.Errorf("the vendor got %s", got)
	}
	if !maps.Equal(sealed.what, map[string]string{"ada/token": "tok-1"}) {
		t.Errorf("the engine kept %v", sealed.what)
	}
	sealed.fail = errors.New("the store is away")
	if _, err := b.Change(t.Context(), ChangeQuestion{Change: "mint", Steps: 1, Agent: ada()}, sealed.keep); err != nil || unkept == "" {
		t.Errorf("a program whose secret was not kept hears %q, %v", unkept, err)
	}
}

// TestACredentialTheVendorDoesNotGiveIsItsNo holds what a program hears of a request whose
// credential the vendor gives out for a while, and now says no to: one that is not taken, with
// the vendor's words but for the secrets in them, and no failure that would end its run. WHILE A CHANGE OF THE AGENT IS
// STILL BEING APPLIED the no says nothing yet: nothing of its account is written down by it, and nothing that somebody
// is back with is given up for it.
func TestACredentialTheVendorDoesNotGiveIsItsNo(t *testing.T) {
	const kept, own = "secret: true, by: program}\n", "  agent:\n    headers: {Authorization: \"Bearer {agent.token}\"}\n"
	const webhook = `
webhook:
  address: agent
  register: {by: program}
  proof: {kind: token, header: X-Token, secret: "{agent.hook}"}
  id: id
  events: [{when: {type: run}, did: A run failed, for: {addressee: true}, by: nobody, about: on}]
`
	if strings.Count(moduletest.Robots, kept) != 1 || strings.Count(moduletest.Robots, own) != 1 {
		t.Fatal("the premise: an agent's token is kept in one place and signs in one")
	}
	file := []byte(strings.NewReplacer(
		kept, kept+"    pass: {secret: true, issued: {post: "+robots+"/passes, as: app, value: pass, expires: ends}}\n"+
			"    hook: {secret: true, make: token}\n",
		own, strings.Replace(own, "agent:", "app:", 1)+strings.Replace(own, "agent.token", "agent.pass", 1),
	).Replace(moduletest.Visits()) + "answers: {says: message}\ntools: {runs: {about: What it runs now., by: program, writes: false}}\n" + webhook)
	for do, ask := range map[Do]func(b *bench) error{
		DoTool:     func(b *bench) error { return second(b.Tool(t.Context(), "ada", &b.Definition.Tools[0], nil)) },
		DoAccounts: func(b *bench) error { return second(b.Accounts(t.Context(), []Member{ada()})) },
		DoWebhook:  func(b *bench) error { return second(b.KeepWebhook(t.Context(), "ada", address, nil)) },
		DoChange: func(b *bench) error {
			return second(b.Change(t.Context(), ChangeQuestion{Change: "mint", Steps: 1, Agent: ada()}, new(vault).keep))
		},
		DoTrip: func(b *bench) error { return second(b.Trip(t.Context(), "approve", ada(), tripState)) },
		DoTripBack: func(b *bench) error {
			return second(b.TripBack(t.Context(), "approve", ada(), nil, nil, new(vault).keep))
		},
	} {
		for _, settling := range []bool{false, true} {
			b := benchOf(t, file)
			b.settling, b.stored["company.key"] = settling, "the-key-of-the-company"
			b.answer = func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, `{"message":"suspended: %s, as is the-key-of-the-company"}`, r.Header.Get("Authorization"))
			}
			var got asktest.Reply
			var none error
			b.program[string(do)] = func(ctx context.Context, q asktest.Question) (any, error) {
				got, none = q.Get(ctx, robots+"/runs", "agent")
				return nil, errors.New("seen")
			}
			failed(t, ask(b))
			if asked := b.requests(); asked != "POST "+robots+"/passes Bearer the-token-of-ada" {
				t.Errorf("%s: the vendor got %s", do, asked)
			}
			if settling && do != DoTool && do != DoTrip {
				if _, ok := errors.AsType[protocol.Failure](none); !ok {
					t.Errorf("%s: a no that says nothing yet is heard as %+v, %v", do, got, none)
				}
				continue
			}
			want := asktest.Reply{Status: http.StatusUnauthorized, Outcome: "refused", Body: `{"message":"suspended: Bearer ` + call.Withheld + `, as is ` + call.Withheld + `"}`}
			if none != nil || got != want {
				t.Errorf("%s, a change still being applied %t: the no is heard as %+v, %v", do, settling, got, none)
			}
		}
	}
}

// TestAPassKeepsTimeForItsChanges holds that a look takes no more than half of what is
// left of a pass.
func TestAPassKeepsTimeForItsChanges(t *testing.T) {
	if got := ShareOf(t.Context(), time.Minute); got != time.Minute {
		t.Errorf("without an end it has %s", got)
	}
	for left, want := range map[time.Duration]time.Duration{time.Hour: time.Minute, 40 * time.Second: 20 * time.Second, time.Second: time.Second} {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(left))
		if got := ShareOf(ctx, time.Minute); got > want || got < want-time.Second {
			t.Errorf("with %s left it has %s, want %s", left, got, want)
		}
		cancel()
	}
}

// TestAFormHasAllOfItsTime holds that the look at one agent for somebody at a form has the
// whole of what they wait, and a pass's look half of it. Mutation: ask for both alike.
func TestAFormHasAllOfItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := benchOf(t, []byte(moduletest.Robots))
		b.now = time.Now
		var asked json.RawMessage
		b.program[string(DoAccounts)] = says(`{"agents":{"ada":{"there":false}}}`, &asked)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		_, form := b.Account(ctx, ada())
		has := func() time.Duration {
			var q Question
			if err := json.Unmarshal(asked, &q); err != nil {
				t.Fatal(err)
			}
			return q.Until.Sub(q.Now)
		}
		if got := has(); form != nil || got != 10*time.Second {
			t.Errorf("a form has %s, %v", got, form)
		}
		if _, err := b.Accounts(ctx, []Member{ada()}); err != nil || has() != 5*time.Second {
			t.Errorf("a pass has %s, %v", has(), err)
		}
	})
}

// TestPermissionsAreJudgedByTheDefinition holds what an account has, and what can't be
// given, to the permissions the file has. What its vendor registered the app with beside
// those is none of the engine's business.
func TestPermissionsAreJudgedByTheDefinition(t *testing.T) {
	for said, want := range map[string]string{
		`"permissions":{"contents":"read"},"ceiling":{"contents":"write","pages":"write"}`: "",
		`"permissions":{"pages":"read"}`:     "has a permission that is none of the definition's",
		`"permissions":{"contents":"admin"}`: "has a permission that is none of the definition's",
		`"permissions":{"workflows":"read"}`: "at a level it does not have",
		`"ceiling":{"contents":"all"}`:       `is registered with "contents" at "all"`,
	} {
		b := benchOf(t, []byte(moduletest.Hub))
		b.program[string(DoAccounts)] = says(`{"agents":{"bob":{"there":true,"on":true,"id":"a",`+said+`}}}`, nil)
		got, err := b.Accounts(t.Context(), []Member{bob()})
		if err != nil {
			t.Fatal(err)
		}
		switch s := got["bob"]; {
		case want != "" && (s.There || !strings.Contains(s.Failed, want)):
			t.Errorf("an account with %s comes to %+v, want %q", said, s, want)
		case want == "" && (!s.There || len(s.Permissions) != 1 || len(s.Ceiling) != 1):
			t.Errorf("an account with %s comes to %+v", said, s)
		}
	}
	const closed = `"closed":{"why":"Your plan has none","fix":"Upgrade it"}`
	for said, good := range map[string]bool{
		`{"value":"workflows",` + closed + `}`:                                true,
		`{"value":"pages",` + closed + `}`:                                    false,
		`{"value":"workflows"}`:                                               false,
		`{"value":"issues",` + closed + `},{"value":"issues",` + closed + `}`: false,
	} {
		b := benchOf(t, []byte(moduletest.Hub))
		b.program[string(DoOptions)] = says(`{"permissions":[`+said+`]}`, nil)
		if _, err := b.Offer(t.Context()); (err == nil) != good {
			t.Errorf("an offer of %s: %v", said, err)
		}
	}
}
