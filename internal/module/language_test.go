package module

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
		p, err := parsePath(path)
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
		if p, err := parsePath(path); err == nil {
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
	d := message(t, `{"type": "issue", "draft": false, "n": 3, "labels": [{"name": "bug"}, {"name": "ui"}]}`, map[string]string{"X-Event": "issues"})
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
		"{closed_at: {not: x}}":                     true,
		"{closed_at: x}":                            false,
		`{"labels[].name": {has: UG}}`:              true,
		`{"labels[].name": {has: [docs, "b g"]}}`:   false,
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

// TestABodyKeepsItsValuesTypes holds that a place standing alone sends what it
// holds, a number as a number, and nothing where there is nothing.
func TestABodyKeepsItsValuesTypes(t *testing.T) {
	d := mustParse(t, tracker(t, "source: crewlet", `source: crewlet, n: 3, big: 12345678901234567890, half: 0.5, off: false, none: null, both: "{args.issue}-{args.body}", list: ["{args.issue}", "{args.notify}", x]`))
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
			"off": false, "none": nil, "both": "42-Look at {agent.token}", "list": []any{json.Number("42"), "x"},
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
	check("WaitUnit", WaitUnix.Valid(), WaitUnit("x").Valid())
	check("Address", AddressAgent.Valid(), Address("x").Valid())
	check("ProofKind", ProofToken.Valid(), ProofKind("x").Valid())
	check("Hash", SHA512.Valid(), Hash("md5").Valid())
	check("InstantUnit", InstantUnixMS.Valid(), InstantUnit("x").Valid())
	check("ArgKind", ArgList.Valid(), ArgKind("x").Valid())
	check("Category", CategoryOther.Valid(), Category("x").Valid())
}
