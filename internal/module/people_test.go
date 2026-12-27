package module

import (
	"slices"
	"strings"
	"testing"
)

// TestADefinitionSaysHowItsVendorKnowsAPerson holds that what a form asks a person,
// and how an agent names them, are the module's own words.
func TestADefinitionSaysHowItsVendorKnowsAPerson(t *testing.T) {
	p := mustParse(t, tracker(t)).People
	if p == nil || p.Label != "Tracker user ID" || !p.IgnoreCase || p.Shape == nil || p.Shape.Says != "u- and small letters or digits" {
		t.Fatalf("a person is known as %+v", p)
	}
	if len(p.Hint) != 3 || !slices.Equal(p.Hint[1].UI, []string{"Profile"}) {
		t.Errorf("the hint is %+v, and its middle part is a name on the vendor's screen", p.Hint)
	}
	for mention, want := range map[string]string{
		"@[{id}]": "@[u-9]", "<@{id}>": "<@u-9>", "{id}": "u-9", "{{{id}}} or {id}": "{u-9} or u-9",
	} {
		p := mustParse(t, tracker(t, `mention: "@[{id}]"`, `mention: "`+mention+`"`)).People
		if got := strings.Join(p.MentionAround(), "u-9"); got != want {
			t.Errorf("%s names a person as %q, want %q", mention, got, want)
		}
	}
	silent := mustParse(t, tracker(t, `  mention: "@[{id}]"`+"\n", "")).People
	if around := silent.MentionAround(); around != nil {
		t.Errorf("a vendor with no way to name a person has %q", around)
	}
	if none := mustParse(t, meter(t)).People; none != nil {
		t.Errorf("a module that says nothing of people has %+v", none)
	}
}

// TestAShapeIgnoresCaseWhereAccountsDo holds that a login typed with a capital is not
// refused by a pattern in small letters, wherever the file has the flag, and that one
// is where case tells two accounts apart.
func TestAShapeIgnoresCaseWhereAccountsDo(t *testing.T) {
	const flag = "  ignore_case: true\n"
	for name, c := range map[string]struct {
		file []byte
		want bool
	}{
		"the flag after the shape":  {tracker(t), true},
		"the flag before the shape": {tracker(t, flag, "", "  label: Tracker user ID\n", flag+"  label: Tracker user ID\n"), true},
		"no flag":                   {tracker(t, flag, ""), false},
	} {
		shape := mustParse(t, c.file).People.Shape
		if got := shape.Pattern.MatchString("U-Ada"); got != c.want {
			t.Errorf("%s: U-Ada fits is %v, want %v", name, got, c.want)
		}
		if !shape.Pattern.MatchString("u-ada") || shape.Pattern.MatchString("say u-ada") {
			t.Errorf("%s: the shape is not held whole", name)
		}
	}
}

// TestAccountsNothingUsesAreRefused holds that a company's people are never asked for
// an account that no event names and no agent could write.
func TestAccountsNothingUsesAreRefused(t *testing.T) {
	const (
		agent  = "\nagent:\n"
		people = "\npeople: {label: Meter ID}\nagent:\n"
		by     = "      about: month\n"
	)
	_, err := Parse(meter(t, agent, people))
	if err == nil || !strings.Contains(err.Error(), "people asks each person for an account, and nothing uses it") {
		t.Errorf("accounts nobody uses: %v", err)
	}
	for name, file := range map[string][]byte{
		"an agent names them":     meter(t, agent, "\npeople: {label: Meter ID, mention: \"@{id}\"}\nagent:\n"),
		"an event says who wrote": meter(t, agent, people, by, by+"      text: note.body\n      writer: note.author\n"),
		"an event says who acted": tracker(t, `  mention: "@[{id}]"`+"\n", "",
			"      writer: comment.user.id\n", "", "      writer: issue.author.id\n", ""),
	} {
		if _, err := Parse(file); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
