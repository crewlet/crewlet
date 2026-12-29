package module

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Template is text with named places in braces: `Bearer {agent.token}`. Two
// braces stand for one that is meant as itself.
//
// WHAT FILLS A PLACE IS NEVER READ AS A TEMPLATE. A comment that says
// `{agent.token}` is sent as those thirteen characters, so nobody outside
// can have a value written into a request by asking for it by name.
type Template struct {
	text  string
	parts []part
}

// part is one run of a template: a place's name, or words as they are.
type part struct {
	words string
	place string
}

// IsZero reports a template the file did not write.
func (t Template) IsZero() bool { return len(t.parts) == 0 }

// String is the template as the file wrote it.
func (t Template) String() string { return t.text }

// Places is every place the template names, in order, a repeat included.
func (t Template) Places() []string {
	var out []string
	for _, p := range t.parts {
		if p.place != "" {
			out = append(out, p.place)
		}
	}
	return out
}

// Only is the one place a template is made of, and false for any other. A
// JSON body gives such a place the value's own type: `"{args.count}"` sends a
// number, and nothing at all where the value is absent.
func (t Template) Only() (string, bool) {
	if len(t.parts) == 1 && t.parts[0].place != "" {
		return t.parts[0].place, true
	}
	return "", false
}

// Fill is the template with every place filled by value, which refuses a
// place it has nothing for.
func (t Template) Fill(value func(place string) (string, error)) (string, error) {
	var b strings.Builder
	for _, p := range t.parts {
		if p.place == "" {
			b.WriteString(p.words)
			continue
		}
		v, err := value(p.place)
		if err != nil {
			return "", fmt.Errorf("filling {%s}: %w", p.place, err)
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

// twiceOpened is a place in two braces, as other template languages write one. Two braces are
// one that is meant as itself here, so it would go out as text.
var twiceOpened = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\{\{(company|agent|base|args)\.[A-Za-z0-9_.]+\}\}`)
})

// parseTemplate takes text apart. It accepts any place: which ones may stand
// there is the reader's to say, since only it knows where the text is.
func parseTemplate(s string) (Template, error) {
	t := Template{text: s}
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			t.parts = append(t.parts, part{words: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); {
		if m := twiceOpened().FindString(s[i:]); m != "" {
			return Template{}, fmt.Errorf("has %s, which would be sent as it is written: a place has one brace on each side", m)
		}
		switch c := s[i]; {
		case (c == '{' || c == '}') && i+1 < len(s) && s[i+1] == c:
			lit.WriteByte(c)
			i += 2
		case c == '}':
			return Template{}, errors.New("closes a brace it did not open: write }} for a brace that is meant as itself")
		case c == '{':
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return Template{}, errors.New("opens a brace it does not close: write {{ for a brace that is meant as itself")
			}
			place := s[i+1 : i+end]
			if place == "" || strings.ContainsAny(place, "{ \t\n\"") {
				return Template{}, fmt.Errorf("has {%s}, which names no place: write {{ for a brace that is meant as itself", place)
			}
			flush()
			t.parts = append(t.parts, part{place: place})
			i += end + 1
		default:
			lit.WriteByte(c)
			i++
		}
	}
	flush()
	return t, nil
}
