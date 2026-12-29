package module

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// message is a delivery as the engine hands one to a definition.
func message(t *testing.T, body string, header map[string]string) Doc {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	d := Doc{Header: func(name string) (string, bool) { v, ok := header[name]; return v, ok }}
	if err := dec.Decode(&d.Body); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestAPathReadsWhatStandsThere holds what a path means, and that whatever is
// not one word is no value.
func TestAPathReadsWhatStandsThere(t *testing.T) {
	d := message(t, `{
		"id": 123456789012345678,
		"open": true,
		"none": null,
		"issue": {"key": "ENG-42", "assignees": [{"id": "a1"}, {"id": "a2"}, {"name": "no id"}]},
		"tags": ["one", "two"],
		"x.y": {"a b": "spaced"},
		"header": {"from": "the body"},
		"body": "a key of that name",
		"bodyguard": "a key that begins so"
	}`, map[string]string{"X-Event": "ping"})
	for path, want := range map[string][]string{
		"issue.key":            {"ENG-42"},
		"issue.assignees[].id": {"a1", "a2"},
		"issue.assignees[1].id": {
			"a2",
		},
		"issue.assignees[7].id": nil,
		"tags[]":                {"one", "two"},
		"tags[0]":               {"one"},
		"id":                    {"123456789012345678"},
		"open":                  {"true"},
		`["x.y"]["a b"]`:        {"spaced"},
		"header.X-Event":        {"ping"},
		"header.X-Other":        nil,
		"body.header.from":      {"the body"},
		"body.body":             {"a key of that name"},
		"bodyguard":             {"a key that begins so"},
		"query.token":           nil,
		"none":                  nil,
		"issue":                 nil,
		"tags":                  nil,
		"issue.key.deeper":      nil,
		"missing":               nil,
	} {
		p, err := ParsePath(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if got := p.Values(d); !slices.Equal(got, want) {
			t.Errorf("%s reads %q, want %q", path, got, want)
		}
	}
}

func TestAPathThatIsNoneIsRefused(t *testing.T) {
	for _, path := range []string{
		"", ".", "a.", ".a", "a..b", "a b", "a[", "a[x]", "a[-1]", `a["b`, `a[""]`, "a[0]b", "body", "header.", "header.a b", "query.", "a[99999999]",
		strings.Repeat("a.", maxSteps) + "a",
	} {
		if p, err := ParsePath(path); err == nil {
			t.Errorf("%q was read as %+v", path, p)
		}
	}
}

// TestWhatFillsAPlaceIsNeverATemplate holds the rule the package rests on.
func TestWhatFillsAPlaceIsNeverATemplate(t *testing.T) {
	tpl, err := parseTemplate("say {args.body} to {{all}}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := tpl.Fill(func(string) (string, error) { return "{agent.token} }} {{", nil })
	if want := "say {agent.token} }} {{ to {all}"; err != nil || got != want {
		t.Errorf("filled to %q (%v), want %q", got, err, want)
	}
	if _, err := tpl.Fill(func(string) (string, error) { return "", errors.New("no such value") }); err == nil || !strings.Contains(err.Error(), "{args.body}") {
		t.Errorf("a place nothing fills said %v, and has to name the place", err)
	}
}

func TestATemplateThatIsNoneIsRefused(t *testing.T) {
	for _, text := range []string{"{", "}", "a } b", "{}", "{a", `{"token": "x"}`, "{a {b}}", "{a b}"} {
		if tpl, err := parseTemplate(text); err == nil {
			t.Errorf("%q was read as %+v", text, tpl)
		}
	}
}

// TestHalfANameIsNoValue holds that an event is never filed under a template
// with a part missing: every pipeline of a branch with no merge request would
// share the conversation "group/project!".
func TestHalfANameIsNoValue(t *testing.T) {
	r := &reader{}
	value := func(s string) Value {
		return at{r: r, node: &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}}.value()
	}
	full, part := message(t, `{"p": "crew", "n": 7}`, nil), message(t, `{"p": "crew"}`, nil)
	if got, ok := value("{p}!{n}").Read(full); !ok || got != "crew!7" {
		t.Errorf("read %q, %v", got, ok)
	}
	if got, ok := value("{p}!{n}").Read(part); ok {
		t.Errorf("a missing part still read as %q", got)
	}
	if got := value("{p}!{n}").All(full); !slices.Equal(got, []string{"crew!7"}) {
		t.Errorf("all of a template is %q", got)
	}
	if _, ok := (Value{}).Read(full); ok {
		t.Error("a value the file did not write read as one")
	}
	if r.problems != nil {
		t.Errorf("a good value was refused: %v", r.problems)
	}
}

func TestAConditionHoldsWhenEveryTestDoes(t *testing.T) {
	read := func(file string) Condition {
		t.Helper()
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(file), &doc); err != nil {
			t.Fatal(err)
		}
		r := &reader{}
		c := at{r: r, node: doc.Content[0]}.condition()
		if r.problems != nil {
			t.Fatalf("%s: %v", file, r.problems)
		}
		return c
	}
	d := message(t, `{"type": "issue", "draft": false, "n": 3, "labels": [{"name": "bug"}, {"name": "ui"}],
		"errors": [], "error": {}, "parent": null, "body": ""}`, map[string]string{"X-Event": "issues"})
	for file, want := range map[string]bool{
		"{type: issue}":                             true,
		"{type: [comment, issue]}":                  true,
		"{type: comment}":                           false,
		"{type: issue, header.X-Event: issues}":     true,
		"{type: issue, header.X-Event: push}":       false,
		"{draft: false}":                            true,
		"{n: 3}":                                    true,
		`{"labels[].name": bug}`:                    true,
		`{"labels[].name": {not: bug}}`:             false,
		`{"labels[].name": {not: [wontfix, docs]}}`: true,
		"{closed_at: {present: false}}":             true,
		"{closed_at: {present: true}}":              false,
		"{draft: {present: true}}":                  true,
		"{labels: {present: false}}":                false, // a list of objects has no text, and is there
		`{"labels[0]": {present: true}}`:            true,
		`{"labels[2]": {present: true}}`:            false,
		"{errors: {present: false}}":                true,
		"{error: {present: false}}":                 true,
		"{parent: {present: false}}":                true,
		"{body.body: {present: true}}":              true,
		"{header.X-Event: {present: true}}":         true,
		"{header.X-Other: {present: true}}":         false,
		"{closed_at: {not: x}}":                     true,
		"{closed_at: x}":                            false,
		`{"labels[].name": {has: UG}}`:              true,
		`{"labels[].name": {has: [docs, "b g"]}}`:   false,

		// An empty text among the values is a message with nothing there.
		`{closed_at: ""}`:                   true,
		`{closed_at: ["", x]}`:              true,
		`{parent: ""}`:                      true,
		`{errors: ""}`:                      true,
		`{body.body: ""}`:                   true,
		`{header.X-Other: ["", push]}`:      true,
		`{type: ["", comment]}`:             false,
		`{type: ["", issue]}`:               true,
		`{labels: ""}`:                      false, // a list of objects has no text, and is there
		`{header.X-Event: ["", push]}`:      false,
		`{closed_at: {not: ["", x]}}`:       false,
		`{type: {not: ""}}`:                 true,
		`{type: {not: ["", issue]}}`:        false,
		`{closed_at: "", type: [x, issue]}`: true,
	} {
		if got := read(file).Holds(d); got != want {
			t.Errorf("%s is %v, want %v", file, got, want)
		}
	}
}

// TestAnAnswerMeansWhatTheVendorSays holds that a definition's rules come
// before HTTP's, and that HTTP's stand where it has none.
func TestAnAnswerMeansWhatTheVendorSays(t *testing.T) {
	a := mustParse(t, tracker(t)).Answers
	for name, c := range map[string]struct {
		status int
		body   string
		header map[string]string
		want   Outcome
	}{
		"a yes":                     {200, `{"ok": true}`, nil, Yes},
		"a refusal inside a 200":    {200, `{"ok": false}`, nil, Wrong},
		"an expired token as a 400": {400, `{"error": {"code": "token_expired"}}`, nil, Refused},
		"another 400":               {400, `{"error": {"code": "bad_field"}}`, nil, Wrong},
		"an old token, in words":    {400, `{"error": {"message": "This token Is No Longer Valid."}}`, nil, Refused},
		"a 401":                     {401, `{}`, nil, Refused},
		"a limit sent as a 403":     {403, `{}`, map[string]string{"X-Remaining": "0"}, Busy},
		"a real 403":                {403, `{}`, map[string]string{"X-Remaining": "9"}, Forbidden},
		"a 404":                     {404, `{}`, nil, Gone},
		"a 429":                     {429, `{}`, nil, Busy},
		"a 503":                     {503, `{}`, nil, Down},
		"a redirect":                {302, `{}`, nil, Wrong},
	} {
		if got := a.Read(c.status, message(t, c.body, c.header)); got != c.want {
			t.Errorf("%s means %s, want %s", name, got, c.want)
		}
	}
	if got := (Answers{}).Read(200, Doc{}); got != Yes {
		t.Errorf("with no rules a 200 means %s", got)
	}
}

// TestNobodyIsNoValue holds that an agent chosen as nobody reads as none, so that what
// would wake it wakes nobody, and as an answer all the same: nothing is left to choose.
func TestNobodyIsNoValue(t *testing.T) {
	const triage = "triage: {kind: agent, label: Who gets an issue nobody owns, "
	d := mustParse(t, tracker(t, triage+"optional: true}", triage+`none: "None: leave it"}`))
	for answer, want := range map[string]any{"ada": "ada", NoAgent: nil, "": nil} {
		got, ok, err := d.Value("company.triage", func(string) (any, bool, error) { return answer, answer != "", nil })
		if got != want || ok != (want != nil) || err != nil {
			t.Errorf("answered with %q it is %v, %t, %v; want %v", answer, got, ok, err, want)
		}
	}
	plain := mustParse(t, tracker(t))
	if got, ok, _ := plain.Value("company.triage", func(string) (any, bool, error) { return NoAgent, true, nil }); got != NoAgent || !ok {
		t.Errorf("without a word for nobody it is %v, %t", got, ok)
	}
	if left := d.Company.Unanswered(map[string]any{}); slices.ContainsFunc(left, func(s *Setting) bool { return s.Name == "triage" }) {
		t.Error("who gets an issue is still to be answered")
	}
}

// TestAVendorsSentenceIsReadWhereverItWroteIt holds a vendor whose API has two
// generations, each with a place of its own for the sentence, and one that leaves a
// place there and empty.
func TestAVendorsSentenceIsReadWhereverItWroteIt(t *testing.T) {
	says := mustParse(t, tracker(t, "  says: error.message\n", "  says: [\"errors[0].detail\", \"errors[0].title\", \"errors[0]\"]\n")).Answers.Says
	for body, want := range map[string]string{
		`{"errors": ["The key is unknown."]}`:                                   "The key is unknown.",
		`{"errors": [{"title": "Forbidden", "detail": "It may not do that."}]}`: "It may not do that.",
		`{"errors": [{"title": "Forbidden", "detail": ""}]}`:                    "Forbidden",
		`{"errors": []}`: "",
		`{}`:             "",
	} {
		if got, ok := says.Read(message(t, body, nil)); got != want || ok != (want != "") {
			t.Errorf("%s says %q, %t, want %q", body, got, ok, want)
		}
	}
}

// TestABodyKeepsItsValuesTypes holds that a place standing alone sends what it
// holds, a number as a number, and nothing where there is nothing, and that an empty
// text the file wrote goes out as one.
func TestABodyKeepsItsValuesTypes(t *testing.T) {
	d := mustParse(t, tracker(t, "source: crewlet", `source: crewlet, n: 3, big: 12345678901234567890, half: 0.5, off: false, none: null, empty: "", both: "{args.issue}-{args.body}", list: ["{args.issue}", "{args.notify}", x]`))
	args := map[string]any{"args.issue": json.Number("42"), "args.body": "Look at {agent.token}"}
	fill := func(place string) (any, bool, error) { v, ok := args[place]; return v, ok, nil }
	got, err := d.Tools[0].Request.JSON.Fill(fill)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"body": "Look at {agent.token}",
		"options": map[string]any{
			"source": "crewlet", "n": json.Number("3"), "big": json.Number("12345678901234567890"), "half": json.Number("0.5"),
			"off": false, "none": nil, "empty": "", "both": "42-Look at {agent.token}", "list": []any{json.Number("42"), "x"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the body is\n%#v, want\n%#v", got, want)
	}
	args["args.body"] = []any{"a", "list"}
	if _, err := d.Tools[0].Request.JSON.Fill(fill); err == nil || !strings.Contains(err.Error(), "options: both:") {
		t.Errorf("a list inside other words said %v, and has to say where", err)
	}
}

// TestWordsHaveThreePartsAndNoMore holds the markup of a sentence a person
// reads, and that anything else in it is refused or drawn as it is.
func TestWordsHaveThreePartsAndNoMore(t *testing.T) {
	read := func(s string) (string, []Problem) {
		r := &reader{}
		text := at{r: r, node: &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}}.words(maxHint, companyHalf)
		var b strings.Builder
		for _, p := range text {
			b.WriteString("(" + p.Text + strings.Join(p.UI, "|") + " " + p.URL + ")")
		}
		return b.String(), r.problems
	}
	for s, want := range map[string]string{
		"Plain words.":                             "(Plain words. )",
		"Open **Settings > API keys** now":         "(Open  )(Settings|API keys )( now )",
		"See [the keys](https://example.com/k).":   "(See  )(the keys https://example.com/k)(. )",
		"[**New key**](https://example.com/k)":     "(New key https://example.com/k)",
		"Two * three, and [sic] too":               "(Two * three, and [sic] too )",
		"[one] and [two](https://example.com/two)": "([one] and  )(two https://example.com/two)",
	} {
		if got, problems := read(s); got != want || problems != nil {
			t.Errorf("%q reads as %s %v, want %s", s, got, problems, want)
		}
	}
	for _, s := range []string{"Open **Settings", "Open ****", "[x](http://example.com)", "[x](javascript:alert(1))", "[x](https://example.com", strings.Repeat("long ", 40) + "."} {
		if got, problems := read(s); problems == nil {
			t.Errorf("%q was read as %s", s, got)
		}
	}
}

// TestATextIsFilledForWhoReadsIt holds that a place with no value keeps its
// name among words, where it says what is still to come, and that a link
// holding one leads nowhere: with a hole in it, it leads somewhere else.
func TestATextIsFilledForWhoReadsIt(t *testing.T) {
	text := vendortext.Text{
		vendortext.W("In "), vendortext.W("{company.title}'s settings").At("https://acme.example.com/{company.path}/x"),
		vendortext.W(" name it "), vendortext.UI("Webhooks", "crewlet-{company.path}"),
	}
	fill := func(values map[string]string) vendortext.Text {
		return Words(text, func(place string, link bool) (string, bool) {
			v, ok := values[place]
			if link {
				v = url.PathEscape(v)
			}
			return v, ok
		})
	}
	whole := fill(map[string]string{"company.title": "Acme", "company.path": "a b"})
	if whole[1].Text != "Acme's settings" || whole[1].URL != "https://acme.example.com/a%20b/x" {
		t.Errorf("filled it is %+v", whole)
	}
	// A NAME TO GIVE THERE HOLDS PLACES TOO. Mutation: fill the words and the link alone.
	if !slices.Equal(whole[3].UI, []string{"Webhooks", "crewlet-a b"}) {
		t.Errorf("the name to give became %q", whole[3].UI)
	}
	half := fill(map[string]string{"company.title": "Acme"})
	if half[1].Text != "Acme's settings" || half[1].URL != "" {
		t.Errorf("without the path the link is %+v", half[1])
	}
	if none := fill(nil); none[1].Text != "{company.title}'s settings" || none[0].Text != "In " {
		t.Errorf("without a value it is %+v", none)
	}
	if text[1].Text != "{company.title}'s settings" || !strings.Contains(text[1].URL, "{company.path}") ||
		text[3].UI[1] != "crewlet-{company.path}" {
		t.Errorf("filling a text changed the definition's own: %+v", text)
	}
}

// TestTheClosedSetsKnowTheirOwn holds each set's Valid to its list.
func TestTheClosedSetsKnowTheirOwn(t *testing.T) {
	check := func(name string, valid bool, unknown bool) {
		if !valid || unknown {
			t.Errorf("%s: a word of the set is valid=%v, and another is valid=%v", name, valid, unknown)
		}
	}
	check("SettingKind", SettingToggle.Valid(), SettingKind("x").Valid())
	check("Make", MakeHex.Valid(), Make("x").Valid())
	check("Algorithm", ES256.Valid(), Algorithm("none").Valid())
	check("Address", AddressAgent.Valid(), Address("x").Valid())
	check("ProofKind", ProofToken.Valid(), ProofKind("x").Valid())
	check("Hash", SHA512.Valid(), Hash("md5").Valid())
	check("ArgKind", ArgList.Valid(), ArgKind("x").Valid())
	check("Category", CategoryOther.Valid(), Category("x").Valid())
	check("By", ByProgram.Valid(), By("engine").Valid())
	check("SettledState", SettledClosed.Valid(), SettledState("open").Valid())
}

// TestWhatFillsAnAddressStaysInItsPlace holds that a value chosen outside the
// definition never adds a segment, a parameter or a host to its address.
func TestWhatFillsAnAddressStaysInItsPlace(t *testing.T) {
	for _, c := range []struct{ address, value, want string }{
		{"https://api.example.com/issues/{x}/comments", "42", "https://api.example.com/issues/42/comments"},
		{"https://api.example.com/issues/{x}/comments", "42/admin?x=1#y", "https://api.example.com/issues/42%2Fadmin%3Fx=1%23y/comments"},
		{"https://api.example.com/issues/{x}/comments", ".../.a/b..", "https://api.example.com/issues/...%2F.a%2Fb../comments"},
		{"https://api.example.com/issues/{x}", "%2e%2e", "https://api.example.com/issues/%252e%252e"},
		{"https://api.example.com/search?q={x}&n=5", "a b&n=9", "https://api.example.com/search?q=a+b%26n%3D9&n=5"},
		{"https://{x}.example.com/api", "Acme-2", "https://acme-2.example.com/api"},
		{"https://{x}/api", "us5.example.com", "https://us5.example.com/api"},
		{"https://api.example.com:8443/{x}", "a", "https://api.example.com:8443/a"},
		{"{x}/api/v4", "https://git.example.com/gitlab/", "https://git.example.com/gitlab/api/v4"},
		{"{x}/api/v4", "http://10.0.0.7:8080", "http://10.0.0.7:8080/api/v4"},
		{"{x}?all=1", "https://git.example.com", "https://git.example.com?all=1"},

		{"https://api.example.com/issues/{x}", "..", ""},
		{"https://api.example.com/issues/{x}/comments", "42/../../admin", ""},
		{"https://api.example.com/issues/{x}", "./42", ""},
		{"https://api.example.com/issues/%2E%2e/{x}", "42", ""},
		{"https://api.example.com/issues/%zz/{x}", "42", ""},
		{"https://api.example.com/issues/.{x}", ".", ""},
		{"https://api.example.com/issues/{x}", "", ""},
		{"https://{x}.example.com/api", "evil.example/x#", ""},
		{"https://{x}.example.com/api", "user@evil", ""},
		{"https://{x}.example.com/api", "a..b", ""},
		{"https://{x}.example.com/api", "-", ""},
		{"{x}/api", "ftp://git.example.com", ""},
		{"{x}/api", "git.example.com", ""},
		{"{x}/api", "https://", ""},
		{"{x}/api", "https://user:pass@git.example.com", ""},
		{"{x}/api", "https://git.example.com/?a=1", ""},
		{"{x}/api", "https://git.example.com/#a", ""},
	} {
		tpl, err := parseTemplate(c.address)
		if err != nil {
			t.Fatal(err)
		}
		got, err := tpl.Address(func(string) (any, bool, error) { return c.value, true, nil })
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q in %s gives %q, %v, want %q", c.value, c.address, got, err, c.want)
		}
	}
	tpl, _ := parseTemplate("https://api.example.com/issues/{x}")
	if _, err := tpl.Address(func(string) (any, bool, error) { return nil, false, nil }); !errors.As(err, new(*Missing)) {
		t.Errorf("a place with nothing in it says %v", err)
	}
	if _, err := tpl.Address(func(string) (any, bool, error) { return []any{"a", "b"}, true, nil }); err == nil {
		t.Error("a list was put in an address")
	}
}

// TestAnEmptyPlaceIsLeftOutOrRefused holds that a place alone is left out where
// it has nothing, and that among other words it stops the request.
func TestAnEmptyPlaceIsLeftOutOrRefused(t *testing.T) {
	values := Values(func(place string) (any, bool, error) {
		v, ok := map[string]any{"one": "a", "flag": false, "list": []any{"a", json.Number("2"), true}, "deep": []any{map[string]any{}}, "broken": nil}[place]
		if place == "broken" {
			return nil, false, errors.New("the store did not answer")
		}
		return v, ok, nil
	})
	for text, want := range map[string]string{
		"{one}": "a", "{flag}": "false", "x{one}y{flag}": "xayfalse", "plain": "plain", "{none}": "left out",
		"x{none}": "missing none", "{list}": "refused", "x{list}": "refused", "{broken}": "refused", "x{broken}": "refused",
	} {
		tpl, err := parseTemplate(text)
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := tpl.Text(values)
		missing := new(Missing)
		switch {
		case errors.As(err, &missing):
			got = "missing " + missing.Place
		case err != nil:
			got = "refused"
		case !ok:
			got = "left out"
		}
		if got != want {
			t.Errorf("%q is %q, want %q", text, got, want)
		}
	}
	for text, want := range map[string]string{"{one}": "[a]", "{list}": "[a 2 true]", "{none}": "[]", "x{one}": "[xa]", "{deep}": "refused", "{broken}": "refused", "x{none}": "refused"} {
		tpl, _ := parseTemplate(text)
		all, err := Field{Name: "f", Value: tpl}.All(values)
		got := fmt.Sprint(all)
		if err != nil {
			got = "refused"
		}
		if got != want {
			t.Errorf("a field of %q is sent as %s, want %s", text, got, want)
		}
	}
}

// TestASettingsValueIsWorkedOut holds what stands in a place where a person
// filled in something, nothing, or something the form no longer asks.
func TestASettingsValueIsWorkedOut(t *testing.T) {
	d := mustParse(t, tracker(t,
		"    triage: {kind: agent,", "    quiet: {kind: toggle, label: Quiet}\n    loud: {kind: toggle, label: Loud, default: \"true\"}\n    teams: {kind: list, label: Teams, optional: true}\n"+
			"    site: {kind: url, label: Site, default: https://Site.example.com:8443/tracker/}\n    triage: {kind: agent,",
		`headers: {X-Region: "{company.region}"}`, `headers: {X-Region: "{company.region}", X-Quiet: "{company.quiet}", X-Loud: "{company.loud}", X-Site: "{company.site.host}"}
    query: {team: "{company.teams}"}`))
	for _, c := range []struct {
		place  string
		stored map[string]any
		want   any // nil for no value
	}{
		{"company.workspace", map[string]any{"company.workspace": "acme"}, "acme"},
		{"company.workspace", nil, nil},
		{"company.workspace", map[string]any{"company.workspace": ""}, nil},
		{"company.plan", nil, "team"},
		{"company.plan", map[string]any{"company.plan": "enterprise"}, "enterprise"},
		{"company.region.files", nil, "files-eu"},
		{"company.region.files", map[string]any{"company.region": "us"}, "files"},
		{"company.region.mcp", map[string]any{"company.region": "us"}, nil},
		{"company.audit_key", map[string]any{"company.audit_key": "k"}, nil},
		{"company.audit_key", map[string]any{"company.audit_key": "k", "company.plan": "enterprise"}, "k"},
		{"company.quiet", nil, false},
		{"company.quiet", map[string]any{"company.quiet": true}, true},
		{"company.loud", nil, true},
		{"company.loud", map[string]any{"company.loud": false}, false},
		{"company.loud", map[string]any{"company.loud": "true"}, true},
		{"company.teams", map[string]any{"company.teams": []string{"a", "b"}}, []any{"a", "b"}},
		{"company.teams", map[string]any{"company.teams": []any{"a"}}, []any{"a"}},
		{"company.teams", map[string]any{"company.teams": "a"}, []any{"a"}},
		{"company.teams", map[string]any{"company.teams": []string{}}, nil},
		{"company.site", nil, "https://Site.example.com:8443/tracker/"},
		{"company.site.host", nil, "site.example.com:8443"},
		{"company.site.host", map[string]any{"company.site": "http://TRACKER.internal"}, "tracker.internal"},
		{"company.team", map[string]any{"company.team": "Kept"}, "Kept"},
		{"agent.handle", map[string]any{"agent.handle": "ada"}, "ada"},
	} {
		got, ok, err := d.Value(c.place, func(place string) (any, bool, error) { v, ok := c.stored[place]; return v, ok, nil })
		if err != nil || ok != (c.want != nil) || ok && !reflect.DeepEqual(got, c.want) {
			t.Errorf("{%s} with %v is %v, %t, %v, want %v", c.place, c.stored, got, ok, err, c.want)
		}
	}
	stale := func(place string) (any, bool, error) { return "gone", true, nil }
	if _, _, err := d.Value("company.plan", stale); err == nil || !strings.Contains(err.Error(), `Plan holds "gone", which is none of its options`) {
		t.Errorf("an answer the form no longer offers says %v", err)
	}
	if _, _, err := d.Value("company.site.host", stale); err == nil || err.Error() != "Site is no address beginning with https:// or http://" {
		t.Errorf("the host of what is no address says %v", err)
	}
	down := errors.New("the store did not answer")
	for _, place := range []string{"company.workspace", "company.audit_key", "company.team"} {
		if _, _, err := d.Value(place, func(string) (any, bool, error) { return nil, false, down }); !errors.Is(err, down) {
			t.Errorf("{%s} from a store that is down says %v", place, err)
		}
	}
	for _, c := range []struct {
		place, plan string
		want        bool
	}{
		{"company.audit_key", "team", false}, {"company.audit_key", "enterprise", true},
		{"company.workspace", "team", true}, {"company.team", "team", true}, {"agent.handle", "team", true}, {"jwt", "team", true},
	} {
		asked, err := d.Asked(c.place, func(place string) (any, bool, error) { return c.plan, place == "company.plan", nil })
		if err != nil || asked != c.want {
			t.Errorf("on the plan %s, {%s} is asked for: %t, %v, want %t", c.plan, c.place, asked, err, c.want)
		}
	}
	for place, want := range map[string]bool{"company.api_key": true, "company.signing_secret": true, "agent.token": true, "company.team": false, "company.workspace": false, "agent.handle": false, "args.issue": false} {
		if d.Secret(place) != want {
			t.Errorf("{%s} is a secret: %t, want %t", place, !want, want)
		}
	}
}

// TestAMomentIsReadByItsForm holds that no definition has to say how its vendor
// writes a time, and that a length is never taken for a moment.
func TestAMomentIsReadByItsForm(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	for s, want := range map[string]string{
		"2026-12-26T12:00:00+02:00":     "2026-12-26T10:00:00Z",
		"2026-12-26T10:00:00.25Z":       "2026-12-26T10:00:00.25Z",
		"2026-12-26T10:00:00":           "2026-12-26T10:00:00Z",
		"2026-12-26 10:00:00 UTC":       "2026-12-26T10:00:00Z",
		"2026-12-26 12:00:00 +0200":     "2026-12-26T10:00:00Z",
		"2026-12-26 10:00:00":           "2026-12-26T10:00:00Z",
		"Sat, 26 Dec 2026 10:00:00 GMT": "2026-12-26T10:00:00Z",
		"2026-12-26":                    "2026-12-26T00:00:00Z",
		"1798279200":                    "2026-12-26T10:00:00Z",
		"1798279200.5":                  "2026-12-26T10:00:00.5Z",
		" 1798279200000 ":               "2026-12-26T10:00:00Z",
		"1798279200000000":              "2026-12-26T10:00:00Z",
		"3600":                          "",
		"0":                             "",
		"-1":                            "",
		"NaN":                           "",
		"tomorrow":                      "",
		"":                              "",
	} {
		got, ok := Moment(s)
		if ok != (want != "") || ok && got.Format(time.RFC3339Nano) != want {
			t.Errorf("%q is %s, %t, want %s", s, got.Format(time.RFC3339Nano), ok, want)
		}
	}
	for s, want := range map[string]time.Duration{"3600": time.Hour, "0.5": time.Second / 2, "1798279260": time.Minute, "0": -1, "-1": -1, "never": -1} {
		got, ok := Ends(s, now)
		if ok != (want >= 0) || ok && !got.Equal(now.Add(want)) {
			t.Errorf("%q ends %s, %t, want %s from now", s, got, ok, want)
		}
	}
}

// TestACredentialIsReadWhole holds that every value of a credential comes from
// one answer: one that lacks any brings none, and a part is read out of the text
// all of them are held as.
func TestACredentialIsReadWhole(t *testing.T) {
	at := func(path string) Path {
		p, err := ParsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	session := &Issued{Parts: []Kept{{Name: "key", From: at("out.id")}, {Name: "secret", From: at("out.secret")}, {Name: "token", From: at("header.X-Token")}}}
	answer := func(body, token string) Doc {
		return Doc{Body: Decode(body), Header: func(string) (string, bool) { return token, token != "" }}
	}
	text, lacks := session.Read(answer(`{"out": {"id": 12345678901234567890, "secret": "a\"b<c>&"}}`, "t"))
	if !lacks.IsZero() {
		t.Fatalf("a whole answer lacks %s", lacks)
	}
	for part, want := range map[string]string{"key": "12345678901234567890", "secret": `a"b<c>&`, "token": "t"} {
		if got, ok := session.Part(text, part); !ok || got != want {
			t.Errorf("the part %s is %q, %t: the answer had %q", part, got, ok, want)
		}
	}
	for _, none := range []string{"", "id", "Key"} {
		if got, ok := session.Part(text, none); ok {
			t.Errorf("a credential without the part %q gave %q for it", none, got)
		}
	}
	if got, ok := session.Part("no such text", "key"); ok {
		t.Errorf("a text that holds no parts gave %q", got)
	}
	for body, want := range map[string]string{`{"out": {"id": "a"}}`: "out.secret", `{"out": {"id": "a", "secret": ""}}`: "out.secret", `{}`: "out.id"} {
		if text, lacks := session.Read(answer(body, "t")); text != "" || lacks.String() != want {
			t.Errorf("%s brought %q and lacks %q: it has nothing at %s", body, text, lacks, want)
		}
	}
	one := &Issued{Value: at("out.token")}
	if text, lacks := one.Read(answer(`{"out": {"token": "abc"}}`, "")); text != "abc" || !lacks.IsZero() {
		t.Errorf("one value was read as %q, and lacks %q", text, lacks)
	}
	if text, lacks := one.Read(answer(`{"out": {}}`, "")); text != "" || lacks.String() != "out.token" {
		t.Errorf("an answer without it brought %q and lacks %q", text, lacks)
	}
	if got, ok := one.Part("abc", ""); !ok || got != "abc" {
		t.Errorf("one value is its own text, and was read as %q, %t", got, ok)
	}
	if _, ok := one.Part("abc", "key"); ok {
		t.Error("one value has no parts, and one of them was read")
	}
}

// TestABodyIsReadForWhatStandsInIt holds that what an answer comes to waits for its body
// where the file looks at something in there, the wait of a busy one included.
func TestABodyIsReadForWhatStandsInIt(t *testing.T) {
	on := func(path string) Condition {
		p, err := ParsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		return Condition{{Path: p, Is: []string{"0"}}}
	}
	left := on("header.X-Left")
	for name, c := range map[string]struct {
		answers Answers
		want    bool
	}{
		"nothing": {Answers{}, false},
		"headers": {Answers{OK: left, Rules: []Rule{{Means: Busy, When: left}}, Waits: []WaitIn{{Header: "X-Reset", When: left}}}, false},
		"a yes":   {Answers{OK: on("error.code")}, true},
		"a rule":  {Answers{Rules: []Rule{{Means: Busy, When: left}, {Means: Gone, When: on("error.code")}}}, true},
		"a wait":  {Answers{Waits: []WaitIn{{Header: "X-Reset"}, {Header: "X-Month", When: on("error.code")}}}, true},
	} {
		if got := c.answers.ReadsBody(); got != c.want {
			t.Errorf("%s: the body is read: %v", name, got)
		}
	}
}

// TestABusyAnswerSaysHowLong holds which header counts: the standard one, then
// the vendor's own in the definition's order.
func TestABusyAnswerSaysHowLong(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	left, err := ParsePath("header.X-Left")
	if err != nil {
		t.Fatal(err)
	}
	spent := Condition{{Path: left, Is: []string{"0"}}}
	a := Answers{Waits: []WaitIn{{Header: "X-Month", When: spent}, {Header: "X-Reset"}, {Header: "X-After"}}}
	for name, c := range map[string]struct {
		header map[string]string
		want   time.Duration
	}{
		"the standard first":      {map[string]string{"Retry-After": "5", "X-Reset": "1798279260"}, 5 * time.Second},
		"the vendor's moment":     {map[string]string{"X-Reset": "1798279260", "X-After": "3"}, time.Minute},
		"the vendor's next":       {map[string]string{"X-After": "3"}, 3 * time.Second},
		"a moment already past":   {map[string]string{"X-Reset": "1798279100"}, 0},
		"a header that says none": {map[string]string{"Retry-After": "soon", "X-After": "3"}, 3 * time.Second},
		"one meant for this no":   {map[string]string{"X-Month": "7", "X-Left": "0", "X-After": "3"}, 7 * time.Second},
		"one meant for another":   {map[string]string{"X-Month": "7", "X-Left": "12", "X-After": "3"}, 3 * time.Second},
		"nothing":                 {nil, -1},
	} {
		got, ok := a.Wait(message(t, `{}`, c.header), now)
		if ok != (c.want >= 0) || ok && got != c.want {
			t.Errorf("%s: it waits %s, %t, want %s", name, got, ok, c.want)
		}
	}
	if _, ok := a.Wait(Doc{}, now); ok {
		t.Error("an answer without headers said how long")
	}
}
