package homesettings

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The lines a launch puts around its run's instructions in a text setting that may hold the person's
// own too ([Instructions]): the same for every run, so a vendor's prompt cache keeps what follows.
const (
	opening = "<crewlet-seat-instructions>"
	closing = "</crewlet-seat-instructions>"
)

// Instructions is text, what Crewlet tells a seat, between the two lines it is known by in a settings file;
// none for none.
func Instructions(text string) string {
	if text == "" {
		return ""
	}
	return opening + "\n" + text + "\n" + closing
}

// bridged is the address of a run's tool bridge, by its route and its token's beginning
// (mcpbridge.PathPrefix, and runtoken's version), whichever node serves it.
var bridged = regexp.MustCompile(`/mcp/crewlet_rt[0-9]+\.`)

// ownPath is a path in the directory a box keeps the engine's own files in (sandbox.WorkDirName), at the
// start of a text or of one of a command line's words.
var ownPath = regexp.MustCompile(`(?:^|[\s'"=])/(?:[^\s'"]*/)?\.crewlet/`)

// formed reports whether v, a server, has the address of a run's tool bridge, whatever its name.
func formed(v any) bool {
	for _, text := range texts(v) {
		if bridged.MatchString(text) {
			return true
		}
	}
	return false
}

// engines reports whether v, an entry of a list, names a file of the engine's.
func engines(v any) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(texts(v))), ownPath.MatchString)
}

// unmarked is text without the instructions between the two lines, the empty line before them with
// them, and each part taken out. ONLY A COMPLETE PAIR COUNTS, from the last opening line to its closing
// one: one of the two alone is somebody's own.
func unmarked(text string) (rest string, parts []string) {
	for {
		start := lineAt(text, opening)
		for start >= 0 && firstLine(text[start:], closing) < 0 {
			start = lineAt(text[:start], opening)
		}
		if start < 0 {
			return text, parts
		}
		end := start + firstLine(text[start:], closing) + len(closing)
		parts = append(parts, text[start:end])
		before, after := strings.TrimSuffix(text[:start], "\n\n"), text[end:]
		if strings.TrimSpace(before) == "" {
			before, after = "", strings.TrimLeft(after, "\r\n")
		}
		text = before + after
	}
}

// lineAt is where the last line of text that reads line begins, -1 for none.
func lineAt(text, line string) int {
	for to := len(text); ; {
		at := strings.LastIndex(text[:to], line)
		if at < 0 || whole(text, at, len(line)) {
			return at
		}
		to = at
	}
}

// firstLine is where the first one begins.
func firstLine(text, line string) int {
	for from := 0; ; {
		at := strings.Index(text[from:], line)
		if at < 0 {
			return -1
		}
		if at += from; whole(text, at, len(line)) {
			return at
		}
		from = at + len(line)
	}
}

// whole reports whether the n bytes of text at at are a line.
func whole(text string, at, n int) bool {
	return (at == 0 || text[at-1] == '\n') && (at+n == len(text) || text[at+n] == '\n' || text[at+n] == '\r')
}

// Left is what a file nobody holds is to read, as a run that is over may have left something in it: Text as it
// is to stand, Dropped the entries taken out, by path, and Strange each that neither the home nor a launch's own
// has and a launch might have written, which only the person can tell.
type Left struct {
	Text
	Dropped, Strange []string
}

// Leave is now, such a file, without what is a run's there. It is held to that of launches it was made from, if
// any ([Run.wrote]), and WHAT STILL HAS THE FORM of a run's goes whatever is recorded: a server at a tool
// bridge's address, instructions between their two lines, and an entry of the run's lists that names a file of
// the engine's. Those go whole, and what they had displaced is not looked for. home is the person's own
// elsewhere, none to name nothing strange. A text that doesn't read is [ErrUnread], and stays.
func (r Run) Leave(now, home Text, launches []Launch) (Left, error) {
	left := Left{Text: now}
	n, err := r.Form.values(now.Bytes)
	if err != nil {
		return left, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	want := n
	if len(launches) > 0 {
		all, err := r.launches(Texts{Home: home, From: launches[0].From, Launched: launches[0].Launched, Launches: launches})
		if err != nil {
			return left, err
		}
		all = r.wrote(all, now, n, true)
		if r.held(nil, entry{all[0].f, true}, entry{all[0].l, true}, entry{n, true}) > 0 {
			m := r.merged(all[0].f, all, n, false, false)
			want, left.Dropped = m.want, m.dropped
		}
	}
	cleaned, dropped := r.formless(nil, want)
	want, _ = cleaned.(map[string]any)
	if left.Dropped = append(left.Dropped, dropped...); !same(want, n) {
		edit := editJSON
		if r.Form == TOML {
			edit = editTOML
		}
		written, err := r.Form.written(now.Bytes, want, edit)
		if err != nil {
			return Left{Text: now}, err
		}
		left.Text = written.Text
	}
	left.Strange = r.strange(want, home, launches)
	return left, nil
}

// formless is v, what stands at path, without what has the form of a run's, and the paths of that; a table or
// list left empty by it goes too.
func (r Run) formless(path []string, v any) (any, []string) {
	switch t := plain(v).(type) {
	case string:
		if r.named(r.Appended, path) {
			switch rest, parts := unmarked(t); {
			case len(parts) == 0:
			case strings.TrimSpace(rest) == "":
				return nil, []string{strings.Join(path, ".")}
			default:
				return rest, []string{strings.Join(path, ".")}
			}
		}
	case []any:
		if !r.named(r.Added, path) {
			return v, nil
		}
		rest := slices.DeleteFunc(slices.Clone(t), engines)
		switch {
		case len(rest) == len(t):
			return v, nil
		case len(rest) == 0:
			return nil, []string{strings.Join(path, ".")}
		}
		return rest, []string{strings.Join(path, ".")}
	case map[string]any:
		out, dropped := maps.Clone(t), []string(nil)
		for _, key := range slices.Sorted(maps.Keys(t)) {
			at := append(slices.Clone(path), key)
			if r.Servers != "" && len(path) == 1 && path[0] == r.Servers && formed(t[key]) {
				delete(out, key)
				dropped = append(dropped, strings.Join(at, "."))
				continue
			}
			rest, gone := r.formless(at, t[key])
			if dropped = append(dropped, gone...); rest == nil && len(gone) > 0 {
				delete(out, key)
			} else if len(gone) > 0 {
				out[key] = rest
			}
		}
		switch {
		case len(dropped) == 0:
			return v, nil
		case len(out) == 0 && len(path) > 0:
			return nil, dropped
		}
		return out, dropped
	}
	return v, nil
}

// strange is each server of n, and each entry of a list a launch adds to, by path, that home doesn't have as it
// is, nor any of launches' own homes.
func (r Run) strange(n map[string]any, home Text, launches []Launch) (named []string) {
	if !home.Exists {
		return nil
	}
	var homes []map[string]any
	for _, text := range append([]Text{home}, froms(launches)...) {
		if h, err := r.once(text.Bytes); err == nil {
			homes = append(homes, h)
		}
	}
	var walk func(path []string, v any)
	walk = func(path []string, v any) {
		known := slices.ContainsFunc(homes, func(h map[string]any) bool { return find(h, path).equal(entry{v, true}) })
		switch t := plain(v).(type) {
		case map[string]any:
			if r.Servers != "" && len(path) == 2 && path[0] == r.Servers {
				if !known {
					named = append(named, strings.Join(path, "."))
				}
				return
			}
			for _, key := range slices.Sorted(maps.Keys(t)) {
				walk(append(slices.Clone(path), key), t[key])
			}
		case []any:
			if !known && r.named(r.Added, path) {
				named = append(named, strings.Join(path, "."))
			}
		}
	}
	walk(nil, n)
	return named
}

func froms(launches []Launch) []Text {
	all := make([]Text, len(launches))
	for i, one := range launches {
		all[i] = one.From
	}
	return all
}
