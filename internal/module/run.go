package module

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// Run is a text that a person runs at the vendor once, whose last line is the answer to a
// setting: it sets the vendor up to trust a key of the company's own. The program writes
// it from what the form holds, as it is typed.
//
// IT RUNS WITH ALL THE RIGHTS OF WHOEVER RUNS IT, which are an administrator's. So whoever
// installs the module agrees to it, the person sees all of it before they run it, and it
// holds no secret.
type Run struct {
	// Label is what the form calls it, Hint where to run it, and More what else to know.
	Label string
	Hint  vendortext.Text
	More  vendortext.Text

	Language Language

	// From are the names of the company's settings it is written from, and Key that of the
	// key ([Make.Pair]) whose public half it carries. The program is told those alone, so
	// the form always knows which change makes a text that ran out of date.
	From []string
	Key  string
}

// Language is what a text to run is written in, as the form colours it. [LanguageText] is for
// one in no language, such as a public key to paste, and has no colours.
type Language string

// The languages.
const (
	LanguageShell Language = "sh"
	LanguageJSON  Language = "json"
	LanguageYAML  Language = "yaml"
	LanguageSQL   Language = "sql"
	LanguageText  Language = "text"
)

// Languages is every one.
var Languages = []Language{LanguageShell, LanguageJSON, LanguageYAML, LanguageSQL, LanguageText}

// Valid reports whether l is one this build knows.
func (l Language) Valid() bool { return slices.Contains(Languages, l) }

// Prints reports whether a text in l is a script, which prints the answer as it runs. Any
// other is pasted at the vendor as it stands, whose pages then show the answer.
func (l Language) Prints() bool { return l == LanguageShell || l == LanguageSQL }

func (a at) run() *Run {
	r := &Run{}
	a.object(keys{
		"by": func(v at) {
			if oneOf(v, Bys) == ByProgram {
				v.asks()
			}
		},
		"label":    func(v at) { r.Label = v.phrase(maxLabel) },
		"hint":     func(v at) { r.Hint = v.words(maxHint, companyHalf) },
		"more":     func(v at) { r.More = v.words(maxMore, companyHalf) },
		"language": func(v at) { r.Language = oneOf(v, Languages) },
		"from":     func(v at) { v.list(maxOptions, func(v at) { r.From = append(r.From, v.phrase(maxLabel)) }) },
	}, "by", "label", "language", "from")
	return r
}

// Runs are the company's settings that a text a person runs answers, none for most modules.
func (d *Definition) Runs() []*Setting {
	var out []*Setting
	for i := range d.Company.Settings {
		if d.Company.Settings[i].Run != nil {
			out = append(out, &d.Company.Settings[i])
		}
	}
	return out
}

// RunsFrom reports a setting of the company's that a text to run is written from. A form has
// it beside the text even where it is optional: folded away, the text would be run without.
func (d *Definition) RunsFrom(s *Setting) bool {
	of, _ := d.Find(companyHalf.String() + "." + s.Name)
	return of == s && slices.ContainsFunc(d.Runs(), func(o *Setting) bool { return slices.Contains(o.Run.From, s.Name) })
}

// settleRuns holds what a text is written from to the definition, and takes the key out of
// it: each text carries one key, and each key is in one text.
func (r *reader) settleRuns(d *Definition, company map[string]*held) {
	if d.Agent != nil {
		for _, s := range d.Agent.Settings {
			if s.Run != nil {
				r.named[agentHalf.String()+"."+s.Name].fail("is answered by a text a person runs, which only the company's setting is")
			}
		}
	}
	carried := map[string]string{}
	for _, s := range d.Runs() {
		of, run := r.named[companyHalf.String()+"."+s.Name], s.Run
		if s.Kind != SettingText || s.Default != "" || s.Only != nil {
			of.fail("is answered by a text a person runs, so it is a text that is always asked for, without a default")
		}
		from := run.From
		run.From = nil
		for _, place := range from {
			name, ours := strings.CutPrefix(place, companyHalf.String()+".")
			v := company[name]
			switch {
			case !ours || v == nil:
				of.fail("has a text from %q, which is no setting and no key of the company's: name one as company.<name>", place)
			case v.pair() != "" && run.Key != "":
				of.fail("has a text with two keys, %q and %q: one text carries one", run.Key, name)
			case v.pair() != "" && carried[name] != "":
				of.fail("has a text with the key %q, which the one of %q carries already", name, carried[name])
			case v.pair() != "":
				run.Key, carried[name] = name, s.Name
			case v.setting == nil || v.secret():
				of.fail("has a text from {%s}, and one is written from the form's open answers and a key the engine makes", place)
			case v.setting.Run != nil:
				of.fail("has a text from {%s}, which a text answers itself", place)
			case slices.Contains(run.From, name):
				of.fail("has a text from {%s} twice", place)
			default:
				run.From = append(run.From, name)
			}
		}
		if run.Key == "" {
			of.fail("has a text without a key: list under from the one of company.keeps that the vendor is to trust, made as %s or %s",
				MakeES256, MakeAuthority)
		}
	}
}
