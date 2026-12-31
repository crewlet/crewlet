package module

import (
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/words"
)

// Fault is one thing wrong with an answer.
type Fault struct {
	// Setting is the setting it is about, by its name.
	Setting string

	// Says is what to do about it, to whoever answered.
	Says string
}

// Answered is what somebody answered to one half's form, by each setting's
// name, and what it takes to judge it.
type Answered struct {
	Values map[string]any

	// Agent reports whether the company has an agent with this handle.
	Agent func(handle string) bool

	// Later reports a text that says where the value is kept, as ${NAME}
	// does. It is judged when it is read.
	Later func(text string) bool

	// NoSecrets says that a secret is kept elsewhere, so none may be here.
	NoSecrets bool
}

// Judge says all that is wrong with the answers. One that is only missing is no
// fault ([Party.Unanswered]): a vendor may show a key only once it has the
// address of the connection it is for.
func (p *Party) Judge(a Answered) []Fault {
	var out []Fault
	var asked []string
	for _, s := range p.Settings {
		if s.Kind != SettingSecret || !a.NoSecrets {
			asked = append(asked, s.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(a.Values)) {
		i := slices.IndexFunc(p.Settings, func(s Setting) bool { return s.Name == name })
		switch v := a.Values[name]; {
		case i < 0 && len(asked) == 0:
			out = append(out, Fault{name, "the module asks for nothing here"})
		case i < 0:
			out = append(out, Fault{name, "the module has no such setting here: it asks for " + words.And(asked)})
		case blank(v):
		case a.NoSecrets && p.Settings[i].Kind == SettingSecret:
			out = append(out, Fault{name, p.Settings[i].Label + " is a secret, which is kept sealed and never written here"})
		default:
			if says := p.Settings[i].judge(v, a); says != "" {
				out = append(out, Fault{name, p.Settings[i].Label + " " + says})
			}
		}
	}
	return out
}

// Unanswered is every setting that needs an answer and has none, in the form's
// order: what is left to do before the module works.
func (p *Party) Unanswered(values map[string]any) []*Setting {
	stored := func(name string) (any, bool, error) {
		v, ok := values[name]
		return v, ok && !blank(v), nil
	}
	var out []*Setting
	for i := range p.Settings {
		s := &p.Settings[i]
		if asked, err := p.asked(s, stored); s.Optional || err != nil || !asked {
			continue
		}
		// An answer that is no longer offered is an error here, and Judge's
		// to say.
		if _, ok, err := p.value(s.Name, stored); err == nil && !ok {
			out = append(out, s)
		}
	}
	return out
}

// OfUnits is what s holds while nobody fills it in ([Setting.Units]), nil for nothing, and
// the names that are left out.
//
// WHAT DOES NOT FIT ITS SHAPE IS LEFT OUT: a unit's project may be one of another tracker's,
// and the whole form would be wrong for it.
func (s *Setting) OfUnits(named func(Units) []string) (held []any, not []string) {
	if s.Units == "" {
		return nil, nil
	}
	for _, name := range named(s.Units) {
		if s.Shape == nil || s.Shape.Pattern.MatchString(name) {
			held = append(held, name)
		} else {
			not = append(not, name)
		}
	}
	return held, not
}

// WithUnits is values with what the company's units name in each list that is left to them.
func (p *Party) WithUnits(values map[string]any, named func(Units) []string) map[string]any {
	left := map[string]any{}
	for i := range p.Settings {
		if s := &p.Settings[i]; blank(values[s.Name]) {
			if of, _ := s.OfUnits(named); of != nil {
				left[s.Name] = of
			}
		}
	}
	if len(left) == 0 {
		return values
	}
	out := maps.Clone(values)
	if out == nil {
		return left
	}
	maps.Copy(out, left)
	return out
}

// judge says what is wrong with an answer, empty for nothing.
func (s *Setting) judge(v any, a Answered) string {
	if s.Kind == SettingToggle {
		if _, ok := v.(bool); !ok {
			return "has to be true or false, without quotes"
		}
		return ""
	}
	if s.Kind != SettingList {
		if text, ok := v.(string); ok {
			return s.judgeText(text, a)
		}
		return "has to be a text, in quotes"
	}
	items, ok := v.([]any)
	if !ok {
		return "has to be a list"
	}
	for i, item := range items {
		text, ok := item.(string)
		if !ok || text == "" {
			return fmt.Sprintf("has to be a list of texts, each in quotes, and number %d is none", i+1)
		}
		if says := s.judgeText(text, a); says != "" {
			if n := s.together(text, a); n > 1 {
				says = fmt.Sprintf("is %d entries: give each a line of its own", n)
			}
			return fmt.Sprintf("holds %q, which %s", text, says)
		}
	}
	return ""
}

// together is how many entries stand in text with commas or blanks between them, and 0 where
// one of them is none: its form is then what is wrong.
func (s *Setting) together(text string, a Answered) int {
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
	if slices.ContainsFunc(parts, func(part string) bool { return s.judgeText(part, a) != "" }) {
		return 0
	}
	return len(parts)
}

func (s *Setting) judgeText(text string, a Answered) string {
	if a.Later != nil && a.Later(text) {
		return ""
	}
	switch {
	case text != strings.TrimSpace(text):
		return "begins or ends with a space"
	case s.Kind != SettingSecret && strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return "has more than one line"
	case s.Shape != nil && !s.Shape.Pattern.MatchString(text):
		return "has to be " + s.Shape.Says
	}
	switch s.Kind {
	case SettingURL:
		if _, err := base(text); err != nil {
			return err.Error()
		}
	case SettingEmail:
		if addr, err := mail.ParseAddress(text); err != nil || addr.Address != text {
			return "is no email address"
		}
	case SettingChoice:
		if !s.has(text) {
			offered := make([]string, len(s.Options))
			for i, o := range s.Options {
				offered[i] = o.Value
			}
			return fmt.Sprintf("has to be %s, and not %q", words.Or(offered), text)
		}
	case SettingAgent:
		nobody := s.None != "" && text == NoAgent
		if !nobody && a.Agent != nil && !a.Agent(text) {
			return fmt.Sprintf("names %q, and the company has no agent with that handle", text)
		}
	}
	return ""
}

// blank reports an answer that says nothing: an empty text or list, or none.
func blank(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	}
	return false
}
