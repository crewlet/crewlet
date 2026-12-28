package module_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
)

// A TEXT A PERSON RUNS IS WRITTEN FROM WHAT THE FILE NAMES, with one key of the engine's in
// it, and answers one setting of the company's.
func TestATextToRunIsWrittenFromWhatTheFileNames(t *testing.T) {
	t.Parallel()
	const (
		from  = "from: [company.slug, company.region, company.authority]"
		slug  = "    slug: {kind: text, label: Short name,"
		agent = "agent:\n  servers:"
		run   = "{by: program, label: Script, language: sh, from: [company.key]}"
	)
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	runs := d.Runs()
	if len(runs) != 1 || runs[0].Name != "anchor" {
		t.Fatalf("the texts are %+v", runs)
	}
	if r := runs[0].Run; r.Key != "authority" || !slices.Equal(r.From, []string{"slug", "region"}) || r.Language != module.LanguageShell || r.Label != "Setup script" {
		t.Errorf("the text is %+v", r)
	}
	if d, err = cloud(t, "language: sh", "language: text"); err != nil || d.Runs()[0].Run.Language != module.LanguageText {
		t.Errorf("a text in no language, such as a public key, is refused: %v", err)
	}
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"no key":              {[]string{from, "from: [company.slug]"}, "has a text without a key"},
		"two keys":            {[]string{from, "from: [company.key, company.authority]"}, "one text carries one"},
		"a key of another's":  {[]string{from, from + "\n    other: {kind: text, label: Other, run: " + strings.Replace(run, "key", "authority", 1) + "}"}, `which the one of "anchor" carries already`},
		"its own answer":      {[]string{from, "from: [company.anchor, company.authority]"}, "which a text answers itself"},
		"a secret":            {[]string{from, "from: [company.password, company.authority]", slug, "    password: {kind: secret, label: Password}\n" + slug}, "written from the form's open answers"},
		"nothing there is":    {[]string{from, "from: [company.team, company.authority]"}, "no setting and no key"},
		"an agent's":          {[]string{from, "from: [agent.handle, company.authority]"}, "no setting and no key"},
		"one twice":           {[]string{from, "from: [company.slug, company.slug, company.authority]"}, "twice"},
		"for a secret":        {[]string{slug, "    password: {kind: secret, label: Password, run: " + run + "}\n" + slug}, "so it is a text that is always asked for"},
		"of an agent's own":   {[]string{agent, "agent:\n  settings: {role: {kind: text, label: Role, run: " + run + "}}\n  servers:"}, "which only the company's setting is"},
		"in another language": {[]string{"language: sh", "language: basic"}, `language is "basic": choose`},
		"without a program":   {[]string{"program: {protocol: 1}\n", ""}, "the file has none: add program"},
	} {
		if _, err := cloud(t, c.replace...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s says %v, want %q", name, err, c.want)
		}
	}
}
