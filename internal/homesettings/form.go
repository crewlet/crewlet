package homesettings

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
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
var bridged = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`/mcp/crewlet_rt[0-9]+\.`)
})

// ownPath is a path in the directory a box keeps the engine's own files in (sandbox.WorkDirName), at the
// start of a text or of one of a command line's words.
var ownPath = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\s'"=])/(?:[^\s'"]*/)?\.crewlet/`)
})

// serverFile is a run's own file for one of its MCP servers (the executor's Paths.MCPServers), whichever box's.
var serverFile = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^/(?:.*/)?\.crewlet/mcp-servers/mcp-[^/]+$`)
})

// formed reports whether v, a server, has the address of a run's tool bridge, whatever its name, or is started from a run's own file.
func formed(v any) bool {
	for at, text := range texts(v) {
		if field, _, _ := strings.Cut(at, "\x00"); bridged().MatchString(text) || field == "args" && serverFile().MatchString(text) {
			return true
		}
	}
	return false
}

// engines reports whether v, an entry of a list, names a file of the engine's.
func engines(v any) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(texts(v))), ownPath().MatchString)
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
// bridge's address or started from a run's file, instructions between their two lines, and an entry of the run's lists that names a file of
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
			m := r.merged(all[0].f, all, n, false)
			want, left.Dropped = m.want, m.dropped
		}
	}
	cleaned, gone := r.formless(nil, want)
	want, _ = cleaned.(map[string]any)
	for _, one := range gone {
		left.Dropped = append(left.Dropped, one.at)
	}
	if !same(want, n) {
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

// Untold is those of dropped, paths of entries taken out of now, that told, a text whose entries were named before,
// doesn't have with the same thing of a run's in it. A told that doesn't read has none.
func (r Run) Untold(dropped []string, now, told Text) []string {
	of := func(t Text) map[string]any {
		n, err := r.Form.values(t.Bytes)
		if err != nil {
			return nil
		}
		_, gone := r.formless(nil, n)
		by := make(map[string]any, len(gone))
		for _, one := range gone {
			by[one.at] = one.was
		}
		return by
	}
	held, named := of(now), of(told)
	return slices.DeleteFunc(slices.Clone(dropped), func(at string) bool {
		is, held := held[at]
		was, named := named[at]
		return held && named && same(is, was)
	})
}

// taken is a thing of a run's taken out of a text: the path it stood at, and what it was.
type taken struct {
	at  string
	was any
}

// formless is v, what stands at path, without what has the form of a run's, and each thing of that; a table or
// list left empty by it goes too.
func (r Run) formless(path []string, v any) (any, []taken) {
	switch t := plain(v).(type) {
	case string:
		if !r.named(r.Appended, path) {
			return v, nil
		}
		rest, parts := unmarked(t)
		if len(parts) == 0 {
			return v, nil
		}
		gone := []taken{{strings.Join(path, "."), strings.Join(parts, "\n")}}
		if strings.TrimSpace(rest) == "" {
			return nil, gone
		}
		return rest, gone
	case []any:
		if !r.named(r.Added, path) {
			return v, nil
		}
		rest := slices.DeleteFunc(slices.Clone(t), engines)
		if len(rest) == len(t) {
			return v, nil
		}
		gone := []taken{{strings.Join(path, "."), slices.DeleteFunc(slices.Clone(t), func(e any) bool { return !engines(e) })}}
		if len(rest) == 0 {
			return nil, gone
		}
		return rest, gone
	case map[string]any:
		out, dropped := maps.Clone(t), []taken(nil)
		for _, key := range slices.Sorted(maps.Keys(t)) {
			at := append(slices.Clone(path), key)
			if r.Servers != "" && len(path) == 1 && path[0] == r.Servers && formed(t[key]) {
				delete(out, key)
				dropped = append(dropped, taken{strings.Join(at, "."), t[key]})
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
