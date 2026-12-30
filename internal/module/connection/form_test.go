package connection_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// asked is a connection's form by each question's field.
func asked(t *testing.T, c *connection.Connection, read connection.Lookup) map[string]setup.Requirement {
	t.Helper()
	out := map[string]setup.Requirement{}
	for _, r := range c.Requirements("", read) {
		if _, twice := out[r.Field]; twice {
			t.Errorf("the form asks %s twice", r.Field)
		}
		out[r.Field] = r
	}
	return out
}

// EVERY SETTING HAS ITS QUESTION, in the box its kind is typed in, written to
// its own place in the document. A module connected for the first time shows no
// answer and asks for what it cannot do without.
func TestTheFormAsksWhatTheModuleDoes(t *testing.T) {
	t.Parallel()
	form := asked(t, connected(t, moduletest.Desk, ""), variables{}.read)
	for field, want := range map[string]struct {
		kind              setup.Kind
		connect, required bool
	}{
		"url":       {setup.KindURL, true, true},
		"plan":      {setup.KindChoice, true, false},
		"key":       {setup.KindSecret, true, true},
		"audit_key": {setup.KindSecret, true, true},
		"country":   {setup.KindText, false, false},
		"owner":     {setup.KindEmail, false, false},
		"tags":      {setup.KindText, false, false},
		"quiet":     {setup.KindToggle, true, false},
		"triage":    {setup.KindHandle, false, false},
	} {
		r := form[field]
		if r.Kind != want.kind || r.Connect != want.connect || r.Required != want.required || r.Present ||
			r.ConfigPath != "integrations.desk.settings."+field {
			t.Errorf("%s is asked as %+v, want %+v", field, r, want)
		}
	}
	if len(form) != 10 {
		t.Errorf("the form asks %d questions, want the module's nine and which module it is", len(form))
	}

	if r := form["key"]; r.SecretName != "MODULE_DESK__KEY" || r.Label != "API key" || r.Hint.String() != "Shown once." {
		t.Errorf("the key is asked as %+v", r)
	}
	if form["key"].Blocks != integration.FindingCredentialMissing || form["plan"].Blocks != "" || form["owner"].Blocks != "" {
		t.Errorf("without its key it %q, without a plan %q, without an owner %q",
			form["key"].Blocks, form["plan"].Blocks, form["owner"].Blocks)
	}
	if r := form["url"]; r.Example != "https://desk.example.com" {
		t.Errorf("the address has the example %q", r.Example)
	}
	if r := form["audit_key"]; !reflect.DeepEqual(r.AskedWhen, &setup.Gate{Field: "plan", In: []string{"pro"}}) {
		t.Errorf("the audit key is asked when %+v", r.AskedWhen)
	}
	if r := form["quiet"]; r.Default != "false" {
		t.Errorf("a switch the module says nothing of opens as %q, which the form reads as on", r.Default)
	}
	if r := form["country"]; r.Format != "two small letters" {
		t.Errorf("the country's form is said as %q", r.Format)
	} else if r.Pattern == "" {
		t.Error("the country has no pattern, so a wrong one is first said at the save")
	}
	if r := form["tags"]; r.Shape != setup.ShapeLines {
		t.Errorf("the tags are typed as %q", r.Shape)
	}
	want := []setup.Choice{
		{Value: "team", Label: "Team", With: map[string]string{"page": "api"}},
		{Value: "pro", Label: "Pro", Hint: "Has an audit log.", With: map[string]string{"page": "api-pro"}},
	}
	if r := form["plan"]; r.Default != "team" || !reflect.DeepEqual(r.Choices, want) {
		t.Errorf("the plan offers %+v, %q unless one is chosen", r.Choices, r.Default)
	}
	// IT MAKES THE CONNECTION: a module that asks nothing has no other box to do it.
	if r := form[connection.ModuleField]; !r.Hidden || !r.Connect || r.Default != "desk" || r.Present ||
		r.ConfigPath != "integrations.desk.module" {
		t.Errorf("which module it is, is asked as %+v", r)
	}
}

// WHAT A SECRET IS FOR DECIDES HOW IT IS ASKED: one that signs a token is a key
// file of several lines, and one the vendor signs its events with is proven by
// the first of them.
func TestTheFormKnowsWhatASecretIsFor(t *testing.T) {
	t.Parallel()
	form := asked(t, connected(t, desk(t,
		"    signing_secret: {secret: true, make: token}\n", "",
		"    key: {kind: secret, label: API key, hint: Shown once.}\n",
		"    key: {kind: secret, label: Private key}\n    hook: {kind: secret, label: Webhook secret}\n",
		"{company.signing_secret}", "{company.hook}",
		`{X-Api-Key: "{company.key}", X-Audit-Key: "{company.audit_key}"}}`,
		`{Authorization: "Bearer {jwt}", X-Audit-Key: "{company.audit_key}"}, jwt: {algorithm: ES256, key: "{company.key}", issuer: desk, lasts: 10m}}`,
	), ""), nil)
	if key, audit := form["key"].Shape, form["audit_key"].Shape; key != setup.ShapePEM || audit != "" {
		t.Errorf("the key that signs is typed as %q, one that is only sent as %q", key, audit)
	}
	if note := form["hook"].CheckNote; note != "Acme Desk proves it with the first event it sends." {
		t.Errorf("the webhook's secret says %q", note)
	}
}

// A SWITCH THE MODULE HAS ON stands on where nobody touched it, as it is read, also where it
// is folded away with the optional settings.
func TestASwitchOpensAsItIsRead(t *testing.T) {
	t.Parallel()
	for rest, front := range map[string]bool{"": true, ", optional: true": false} {
		c := connected(t, desk(t, "quiet: {kind: toggle, label: Quiet hours}", "quiet: {kind: toggle, label: Quiet hours, default: true"+rest+"}"), "")
		if r := asked(t, c, nil)["quiet"]; r.Default != "true" || r.Stored != "true" || r.Connect != front {
			t.Errorf("with %q it opens as %q, shows %q and stands in front: %v", rest, r.Default, r.Stored, r.Connect)
		}
		if got, ok, err := c.Text(variables{}.read, "", "company.quiet"); err != nil || !ok || got != "true" {
			t.Errorf("with %q a request reads it as %q (%v, %v)", rest, got, ok, err)
		}
	}
}

// AN OPEN FORM SHOWS WHAT IS ANSWERED, a list a line for each, and of a secret
// only the name it is kept under. A variable nobody set is said to be missing.
func TestTheFormShowsWhatIsAnswered(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, `integrations:
  desk:
    settings: {url: "https://desk.example.com", key: "${MODULE_DESK__KEY}", audit_key: "${GONE}", tags: [a, b], quiet: true}
`)
	form := asked(t, c, variables{"MODULE_DESK__KEY": "sk-very-secret"}.read)
	for field, want := range map[string]struct {
		stored    string
		satisfied bool
	}{
		"url":                  {"https://desk.example.com", true},
		"key":                  {"${MODULE_DESK__KEY}", true},
		"audit_key":            {"${GONE}", false},
		"tags":                 {"a\nb", true},
		"quiet":                {"true", true},
		"owner":                {"", false},
		connection.ModuleField: {"desk", true},
	} {
		if r := form[field]; r.Stored != want.stored || r.Satisfied() != want.satisfied {
			t.Errorf("%s is shown as %q (%v), want %q (%v)", field, r.Stored, r.Satisfied(), want.stored, want.satisfied)
		}
	}
	said, err := json.Marshal(slices.Collect(func(yield func(setup.Requirement) bool) {
		for _, r := range form {
			if !yield(r) {
				return
			}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(said), "sk-very-secret") {
		t.Errorf("the form says the key:\n%s", said)
	}
}

// NOBODY IS AN ANSWER where the module has a word for it: the form asks with the other
// connect fields, offers it above the agents, and has it chosen at first.
func TestTheFormOffersNobody(t *testing.T) {
	t.Parallel()
	const triage = "triage: {kind: agent, label: Who gets a ticket nobody owns, "
	definition := strings.Replace(moduletest.Desk, triage+"optional: true}", triage+`none: "None: leave it"}`, 1)
	r := asked(t, connected(t, definition, "roles:\n  - {name: Ada}\n"), nil)["triage"]
	if want := []setup.Choice{{Value: module.NoAgent, Label: "None: leave it"}}; !reflect.DeepEqual(r.Choices, want) ||
		r.Default != module.NoAgent || !r.Connect || r.Required {
		t.Errorf("it is asked as %+v, want the choices %+v", r, want)
	}
	for value, right := range map[string]bool{module.NoAgent: true, "ada": true, "bea": false} {
		if says := r.ValueProblem(value); (says == "") != right {
			t.Errorf("%q says %q", value, says)
		}
	}
}

// WHAT A TEXT TO RUN IS WRITTEN FROM STANDS BESIDE IT, also where it is optional: somebody
// who doesn't open the other settings would run the text without it.
func TestTheFormHasBesideATextWhatItIsWrittenFrom(t *testing.T) {
	t.Parallel()
	const own = `, shape: {pattern: "[a-z]+", says: letters}, optional: true}`
	definition := strings.NewReplacer("    anchor:\n", "    zones: {kind: list, label: Zones"+own+"\n    notes: {kind: list, label: Notes"+own+"\n    anchor:\n",
		"from: [company.slug,", "from: [company.zones, company.slug,").Replace(moduletest.Cloud)
	form := asked(t, connected(t, definition, ""), nil)
	if zones, notes := form["zones"], form["notes"]; !zones.Connect || zones.Required || notes.Connect {
		t.Errorf("the zones are asked as %+v and the notes as %+v, want the zones alone in front, and neither needed", zones, notes)
	}
}

// ONLY A SCRIPT PRINTS ANYTHING. What proves a text that is pasted at the vendor is what the
// vendor's page shows then, so the form names the boxes that it goes in.
func TestTheFormSaysWhatProvesATextToRun(t *testing.T) {
	t.Parallel()
	const written = "        language: sh\n"
	more := "    team: {kind: text, label: Team ID}\n    note: {kind: text, label: Note, optional: true}\n    loud: {kind: toggle, label: Loud, default: \"true\"}\n    anchor:\n"
	checked := strings.Replace(moduletest.Cloud, "    key: {secret: true, make: es256}\n", "    key: {secret: true, make: es256}\n  check: {by: program}\n", 1)
	in := func(language, definition string) string {
		return strings.Replace(definition, written, "        language: "+language+"\n", 1)
	}
	for name, c := range map[string]struct{ definition, note string }{
		"a script":               {checked, "It is tested with the last line that the script prints."},
		"one for a database":     {in("sql", checked), "It is tested with the last line that the script prints."},
		"a key to paste":         {in("text", checked), "It is tested with the trust anchor."},
		"one that brings three":  {in("text", strings.Replace(checked, "    anchor:\n", more, 1)), "It is tested with the team ID and the trust anchor."},
		"where nothing is asked": {moduletest.Cloud, "Nothing proves it before it is used."},
	} {
		if note := asked(t, connected(t, c.definition, ""), nil)["authority"].CheckNote; note != c.note {
			t.Errorf("%s: it says %q, want %q", name, note, c.note)
		}
	}
}

// WHAT IS TYPED IS HELD TO THE MODULE'S OWN RULE before it is saved, in the
// module's words. A name to read it from is judged when it is read.
func TestTheFormJudgesWhatIsTyped(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "roles:\n  - {name: Ada}\n  - {name: Bea, kind: human}\n")
	form := asked(t, c, nil)
	for _, tc := range []struct{ field, value, says string }{
		{"country", "de", ""},
		{"country", "Germany", "Country has to be two small letters."},
		{"country", "${COUNTRY}", ""},
		{"url", "https://desk.example.com", ""},
		{"url", "https://desk.example.com?x=1", "more than an address"},
		{"owner", "ada@example.com", ""},
		{"owner", "ada", "is no email address"},
		{"triage", "ada", ""},
		{"triage", "bea", "the company has no agent with that handle"},
		{"tags", "a\n b \n", ""},
		{"plan", "free", "team"},
		{"quiet", "true", ""},
		{connection.ModuleField, "desk", ""},
		{connection.ModuleField, "linear", "has to be desk"},
	} {
		says := form[tc.field].ValueProblem(tc.value)
		if (says == "") != (tc.says == "") || !strings.Contains(says, tc.says) {
			t.Errorf("%q typed for %s says %q, want %q", tc.value, tc.field, says, tc.says)
		}
	}
}

// pass is a token the desk issues to the company for an hour, and trade what it
// is fetched with.
const (
	pass  = "    pass: {secret: true, issued: {post: \"{company.url}/api/pass\", as: trade, value: pass, expires: ends_in}}\n"
	trade = "  trade: {headers: {X-Token: \"{company.key}\"}}\n"
)

// THERE IS ONE TEST TO PRESS, whatever is chosen: on the last secret that is
// always asked, or on each choice's own where none is, and under an answer that asks
// for no secret on the last setting that it does ask for. It names what has to be
// typed first, and every other secret of the check says what it is tested with.
//
// Mutations: give an answer without a secret no Test; offer its Test under the others too.
func TestTheFormHasOneTest(t *testing.T) {
	t.Parallel()
	const audit = "    audit_key: {kind: secret, label: Audit key, only: {plan: pro}}\n"
	const key = "    key: {kind: secret, label: API key, hint: Shown once.}\n"
	unchecked := strings.NewReplacer("  check:\n    get: \"{company.url}/api/team\"\n    expires: key.ends_at\n    keeps: {team: team.name}\n", "",
		"    team: {label: Team}\n", "").Replace(moduletest.Desk)
	for name, tc := range map[string]struct {
		definition string
		with       map[string][]string // each field with a Test, and what it needs
		notes      map[string]string
		when       map[string]setup.Gate // the answers its Test is offered under, where it is asked for under more
	}{
		"a secret that is always asked": {
			moduletest.Desk,
			map[string][]string{"key": {"url", "plan"}},
			map[string]string{"audit_key": "It is tested with the API key."},
			nil,
		},
		"two that are": {
			strings.Replace(moduletest.Desk, audit, "    audit_key: {kind: secret, label: Audit key}\n", 1),
			map[string][]string{"audit_key": {"url", "key"}},
			map[string]string{"key": "It is tested with the audit key."},
			nil,
		},
		"each choice's own": {
			strings.Replace(moduletest.Desk, key, "    key: {kind: secret, label: API key, only: {plan: team}}\n", 1),
			map[string][]string{"key": {"url", "plan"}, "audit_key": {"url", "plan"}},
			nil,
			nil,
		},
		"two of one choice's own": {
			desk(t, key, "    key: {kind: secret, label: API key, only: {plan: team}}\n",
				audit, audit+"    audit_pass: {kind: secret, label: Audit pass, only: {plan: pro}}\n",
				`"{company.audit_key}"`, `"{company.audit_key}", X-Audit-Pass: "{company.audit_pass}"`),
			map[string][]string{"key": {"url", "plan"}, "audit_pass": {"url", "plan", "audit_key"}},
			map[string]string{"audit_key": "It is tested with the audit pass."},
			nil,
		},
		"none under one of the choices": {
			desk(t, key, "    key: {kind: secret, label: API key, only: {plan: pro}}\n"),
			map[string][]string{"audit_key": {"url", "plan", "key"}, "plan": {"url"}},
			map[string]string{"key": "It is tested with the audit key."},
			map[string]setup.Gate{"plan": {Field: "plan", In: []string{"team"}}},
		},
		"none under two of three": {
			desk(t, key, "", audit, "    page: {kind: text, label: Page, only: {plan: free}}\n"+audit, `X-Api-Key: "{company.key}", `, "",
				"        - {value: pro,", "        - {value: free, label: Free, with: {page: free}}\n        - {value: open, label: Open, with: {page: open}}\n        - {value: pro,",
				"    get: \"{company.url}/api/team\"\n", "    get: \"{company.url}/api/team\"\n    query: {page: \"{company.page}\"}\n"),
			map[string][]string{"audit_key": {"url", "plan"}, "page": {"url", "plan"}, "plan": {"url"}},
			nil,
			map[string]setup.Gate{"plan": {Field: "plan", In: []string{"team", "open"}}},
		},
		"none with a switch off": {
			desk(t, key, "", audit, "    whole: {kind: toggle, label: Everything}\n    audit_key: {kind: secret, label: Audit key, only: {whole: true}}\n",
				`X-Api-Key: "{company.key}", `, ""),
			map[string][]string{"audit_key": {"url"}, "url": nil},
			nil,
			map[string]setup.Gate{"url": {Field: "whole", In: []string{"false"}}},
		},
		"one a token is fetched with": {
			desk(t, "    team: {label: Team}\n", "    team: {label: Team}\n"+pass,
				`X-Api-Key: "{company.key}"`, `X-Api-Key: "{company.pass}"`, "\nauth:\n", "\nauth:\n"+trade),
			map[string][]string{"key": {"url", "plan"}},
			map[string]string{"audit_key": "It is tested with the API key."},
			nil,
		},
		"a secret that may be left out": {
			desk(t, key, "    key: {kind: secret, label: API key, optional: true}\n", audit, "", `, X-Audit-Key: "{company.audit_key}"`, ""),
			map[string][]string{"url": nil},
			map[string]string{"key": "It is tested with the address."},
			nil,
		},
		"a second one that may be": {
			strings.Replace(moduletest.Desk, audit, "    audit_key: {kind: secret, label: Audit key, optional: true}\n", 1),
			map[string][]string{"key": {"url"}},
			map[string]string{"audit_key": "It is tested with the API key."},
			nil,
		},
		"answers that may be left out": {
			desk(t, "    get: \"{company.url}/api/team\"\n",
				"    get: \"{company.url}/api/team\"\n    query: {country: \"{company.country}\", quiet: \"{company.quiet}\"}\n"),
			map[string][]string{"key": {"url", "plan"}},
			nil,
			nil,
		},
		"none in the check": {
			strings.NewReplacer("    get: \"{company.url}/api/team\"\n", "    get: \"{company.url}/api/status\"\n    as: nobody\n").Replace(moduletest.Desk),
			map[string][]string{"url": nil},
			map[string]string{"key": "Nothing proves it before it is used."},
			nil,
		},
		"no check": {
			unchecked, map[string][]string{},
			map[string]string{"key": "Nothing proves it before it is used."},
			nil,
		},
	} {
		c := connected(t, tc.definition, "")
		form := asked(t, c, nil)
		got, when := map[string][]string{}, map[string]setup.Gate{}
		for field, r := range form {
			if r.Checkable {
				got[field] = r.CheckWith
			}
			if r.CheckWhen != nil {
				when[field] = *r.CheckWhen
			}
			// A field with no Test on the form is refused one.
			_, err := c.Probe("", variables{}.read, connection.Means{})(t.Context(), setup.Check{Field: field, Value: func(string) string { return "" }})
			if errors.Is(err, setup.ErrNotCheckable) == r.Checkable {
				t.Errorf("%s: asked to test %s (%v on the form), it answers %v", name, field, r.Checkable, err)
			}
		}
		if !reflect.DeepEqual(got, tc.with) {
			t.Errorf("%s: the tests are %q, want %q", name, got, tc.with)
		}
		if len(when)+len(tc.when) > 0 && !reflect.DeepEqual(when, tc.when) {
			t.Errorf("%s: they are offered under %v, want %v", name, when, tc.when)
		}
		for field, want := range tc.notes {
			if note := form[field].CheckNote; note != want {
				t.Errorf("%s: %s says %q, want %q", name, field, note, want)
			}
		}
	}
}

// THE FORM DOESN'T REPEAT WHAT THE MODULE IS, which stands above it on the module's page.
func TestAModulesGuideDoesNotRepeatItsSummary(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "integrations:\n  desk: {}\n")
	if c.Module.Summary == "" {
		t.Fatal("the premise: the module says what it is")
	}
	if got := c.Guide(nil).Summary; got != "" {
		t.Errorf("the form begins with %q, which the page says already", got)
	}
}

// THE STEPS NAME WHAT THE FORM ASKS, for the form to fill as it is typed.
func TestTheStepsAreFilledByTheForm(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "integrations:\n  desk: {settings: {url: \"https://desk.example.com\"}}\n")
	guide := c.Guide(nil)
	if len(guide.Prepare) != 1 || len(c.Announce("", nil)) != 1 {
		t.Fatalf("the form begins with %+v and ends with %+v", guide, c.Announce("", nil))
	}
	var links []string
	for _, part := range guide.Prepare[0].Text {
		if part.URL != "" {
			links = append(links, part.URL)
		}
	}
	if !slices.Equal(links, []string{"https://desk.example.com/{country}/{plan.page}"}) {
		t.Errorf("the step leads to %q", links)
	}
}

// WHAT THE ENGINE KEEPS IS SHOWN BESIDE THE STEPS, and a secret by its name
// alone: showing one is an act of its own, held to more than reading a page.
func TestAKeptSecretIsNeverSaid(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "integrations:\n  desk: {}\n")
	got := c.Kept("", variables{"MODULE_DESK__SIGNING_SECRET": "signs-everything", "MODULE_DESK__TEAM": "Acme"}.read)
	want := []connection.Kept{
		{Label: "Team", Value: "Acme", SecretName: "MODULE_DESK__TEAM", Present: true},
		{Label: "Signing secret", Made: true, SecretName: "MODULE_DESK__SIGNING_SECRET", Present: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("it keeps\n%+v\nwant\n%+v", got, want)
	}
	for _, k := range c.Kept("", variables{}.read) {
		if k.Present || k.Value != "" {
			t.Errorf("before there is one, it says %+v", k)
		}
	}

	// ONE THE VENDOR SENT is as little said, and one it issues for an hour is
	// kept nowhere.
	c = connected(t, desk(t, "signing_secret: {secret: true, make: token}\n", "signing_secret: {secret: true}\n"+pass,
		"  id: header.X-Desk-Delivery\n", "  handshakes: {when: {type: ping}, echo: secret, unsigned: true, keep: signing_secret}\n  id: header.X-Desk-Delivery\n",
		`X-Api-Key: "{company.key}"`, `X-Api-Key: "{company.pass}"`, "\nauth:\n", "\nauth:\n"+trade), "")
	got = c.Kept("", variables{"MODULE_DESK__SIGNING_SECRET": "signs-everything", "MODULE_DESK__PASS": "passes"}.read)
	want = []connection.Kept{
		{Label: "Team", SecretName: "MODULE_DESK__TEAM"},
		{Label: "Signing secret", SecretName: "MODULE_DESK__SIGNING_SECRET", Present: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("of what the vendor sent it keeps\n%+v\nwant\n%+v", got, want)
	}
}
