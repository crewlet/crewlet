package module

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// words reads a sentence a person follows: plain words, a name on the
// vendor's screen (**API keys**, a menu path **Settings > API keys**), and
// [words](https://…) linked to a page, whose words may be such a name.
//
// The three are all there is. The dashboard draws each part itself, so no
// markup reaches it and a module cannot draw anything else.
func (a at) words(limit int, half half) vendortext.Text {
	raw := a.phrase(limit + maxURL)
	if raw == "" {
		return nil
	}
	var out vendortext.Text
	shown := 0
	add := func(p vendortext.Part) {
		if n := len(out); p.URL == "" && p.UI == nil && n > 0 && out[n-1].URL == "" && out[n-1].UI == nil {
			out[n-1].Text += p.Text
		} else {
			out = append(out, p)
		}
		shown += utf8.RuneCountInString(p.Text)
		for _, name := range p.UI {
			shown += utf8.RuneCountInString(name)
		}
	}
	for rest := raw; rest != ""; {
		i := strings.IndexAny(rest, "*[")
		if i < 0 {
			add(vendortext.W(rest))
			break
		}
		if i > 0 {
			add(vendortext.W(rest[:i]))
			rest = rest[i:]
		}
		switch {
		case strings.HasPrefix(rest, "**"):
			name, after, ok := strings.Cut(rest[2:], "**")
			if !ok || strings.TrimSpace(name) == "" {
				a.fail("opens ** and does not close it around a name")
				return nil
			}
			add(vendortext.UI(menuPath(name)...))
			rest = after
		case rest[0] == '[':
			said, after, ok := strings.Cut(rest[1:], "](")
			if !ok || strings.Contains(said, "[") {
				add(vendortext.W("["))
				rest = rest[1:]
				continue
			}
			url, after, ok := strings.Cut(after, ")")
			if !ok || !strings.HasPrefix(url, "https://") {
				a.fail("has a link that is not [words](https://…)")
				return nil
			}
			part := vendortext.W(said)
			if name, ok := strings.CutPrefix(said, "**"); ok && strings.HasSuffix(name, "**") {
				part = vendortext.UI(menuPath(strings.TrimSuffix(name, "**"))...)
			}
			add(part.At(url))
			rest = after
		default:
			add(vendortext.W("*"))
			rest = rest[1:]
		}
	}
	if shown > limit {
		a.fail("shows %d characters, and %d is the most", shown, limit)
		return nil
	}
	for _, p := range out {
		for _, s := range append([]string{p.Text, p.URL}, p.UI...) {
			t, err := parseTemplate(s)
			if err != nil {
				a.fail("%s", err)
				return nil
			}
			for _, place := range t.Places() {
				a.r.uses = append(a.r.uses, use{at: a, place: place, spot: spot{half: half, shown: true}})
			}
		}
	}
	return out
}

// menuPath is a name on a screen, or the menus that lead to it.
func menuPath(s string) []string {
	names := strings.Split(s, " > ")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	return names
}

// Words is one of a definition's texts with its places filled by value, which
// is told whether the place stands in a link. A place it has nothing for keeps
// its name among other words, and a link holding one is left out: with a hole in
// it, it leads somewhere else.
func Words(text vendortext.Text, value func(place string, link bool) (string, bool)) vendortext.Text {
	fill := func(s string, link bool) (string, bool) {
		t, err := parseTemplate(s)
		if err != nil {
			return s, false
		}
		whole := true
		filled, _ := t.Fill(func(place string) (string, error) {
			v, ok := value(place, link)
			if !ok {
				whole, v = false, "{"+place+"}"
			}
			return v, nil
		})
		return filled, whole
	}
	out := slices.Clone(text)
	for i := range out {
		out[i].Text, _ = fill(out[i].Text, false)
		// A NAME TO GIVE AT THE VENDOR HOLDS PLACES TOO: "Name it **crewlet-{agent.handle}**".
		out[i].UI = slices.Clone(out[i].UI)
		for at := range out[i].UI {
			out[i].UI[at], _ = fill(out[i].UI[at], false)
		}
		var whole bool
		if out[i].URL, whole = fill(out[i].URL, true); !whole {
			out[i].URL = ""
		}
	}
	return out
}
