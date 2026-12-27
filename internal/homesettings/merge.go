package homesettings

import (
	"encoding/json"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// entry is one setting of a file, or that the file has none.
type entry struct {
	value any
	set   bool
}

func at(table map[string]any, key string) entry {
	v, ok := table[key]
	return entry{value: v, set: ok}
}

// table is the entry as a table, none counting as one with nothing in it.
func (e entry) table() (map[string]any, bool) {
	if !e.set {
		return nil, true
	}
	t, ok := e.value.(map[string]any)
	return t, ok
}

func (e entry) equal(o entry) bool { return e.set == o.set && (!e.set || same(e.value, o.value)) }

// merging is one [Back] at work on a run's file.
type merging struct {
	Run
	dropped []string
}

// merged is the home's settings h with what changed from l to n, but for the
// run's own, f the home's as l was laid over it; and the entries whose change
// is not kept.
func (r Run) merged(h, f, l, n map[string]any) (map[string]any, []string) {
	m := &merging{Run: r}
	h, spelled := r.asLaid(h, l)
	f, _ = r.asLaid(f, l)
	out, _ := m.merge(nil, entry{h, true}, entry{f, true}, entry{l, true}, entry{n, true}).value.(map[string]any)
	for _, s := range spelled {
		s.back(h, out)
	}
	return out, m.dropped
}

// home is the home's own entry h in place of a change to the run's at path, named.
func (r *merging) home(path []string, h entry) entry {
	r.dropped = append(r.dropped, strings.Join(path, "."))
	return h
}

// back is the home's own entry h where the run's in its place was removed, named
// where there is one.
func (r *merging) back(path []string, h entry) entry {
	if !h.set {
		return h
	}
	return r.home(path, h)
}

// merge is the entry at path, h as the home has it, f as it had it when the
// launch wrote l, and n as it stands now. The file's own, at no path, is always a
// table.
func (r *merging) merge(path []string, h, f, l, n entry) entry {
	named := func(paths [][]string) bool {
		return slices.ContainsFunc(paths, func(p []string) bool {
			return slices.EqualFunc(p, path, func(want, key string) bool { return want == "*" || want == key })
		})
	}
	ours := l.set && !l.equal(f)
	switch {
	case n.equal(l), n.equal(h):
		return h
	case !n.set && ours && len(path) > 0 && !l.isTable():
		// REMOVED, IT WAS THE RUN'S THAT WENT: nobody saw what it had displaced.
		return r.back(path, h)
	case n.set && len(path) > 0 && (r.touches(path[len(path)-1]) || r.Harness != nil && r.Harness(path, n.value)):
		return h
	case r.Servers != "" && len(path) == 2 && path[0] == r.Servers && ours:
		switch {
		case !n.set:
			return r.back(path, h)
		case leads(n.value, l.value, f.value):
			return r.home(path, h)
		}
		return n
	case named(r.Appended) && ours:
		if e, ok := r.withoutText(path, h, f, l, n); ok {
			return e
		}
	case named(r.Added):
		if e, ok := r.withoutEntries(path, h, f, l, n); ok {
			return r.untrusted(path, h, e)
		}
	}
	ht, hok := h.table()
	ft, _ := f.table()
	lt, lok := l.table()
	nt, nok := n.table()
	if hok && lok && nok {
		// NO TABLE AT ALL COUNTS AS AN EMPTY ONE: one somebody removed is each of its
		// entries removed, the run's with them, and one they made is judged entry by entry.
		out := map[string]any{}
		keys := slices.Collect(maps.Keys(ht))
		keys = slices.AppendSeq(slices.AppendSeq(keys, maps.Keys(lt)), maps.Keys(nt))
		for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
			if e := r.merge(append(slices.Clone(path), key), at(ht, key), at(ft, key), at(lt, key), at(nt, key)); e.set {
				out[key] = e.value
			}
		}
		// EMPTY, it stands where the home had one, or where somebody made it so.
		if len(path) == 0 || len(out) > 0 || n.set && (h.set || !l.set && len(nt) == 0) {
			return entry{out, true}
		}
		return entry{}
	}
	return r.untrusted(path, h, n)
}

func (e entry) isTable() bool {
	_, ok := e.value.(map[string]any)
	return ok
}

// leads reports whether n, a server where the run's l stood, still leads into the
// run: it has its address or its command, or any longer text of its own, as a
// header's token is, which f, what the home had there, does not.
func leads(n, l, f any) bool {
	had := texts(f)
	for key, text := range texts(l) {
		if had[key] == text || text == "" {
			continue
		}
		if len(text) >= blanked || key == "url" || key == "command" {
			for _, now := range texts(n) {
				if now == text {
					return true
				}
			}
		}
	}
	return false
}

// texts is every text in v by its path in it.
func texts(v any) map[string]string {
	all := map[string]string{}
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch v := plain(v).(type) {
		case string:
			all[strings.TrimPrefix(at, "\x00")] = v
		case map[string]any:
			for key, inner := range v {
				walk(at+"\x00"+key, inner)
			}
		case []any:
			for i, inner := range v {
				walk(at+"\x00"+strconv.Itoa(i), inner)
			}
		}
	}
	walk("", v)
	return all
}

// withoutText is the text setting n at path less the run's own, which the launch put
// after the home's and an empty line; false where there is none of the run's in
// it. Where the run's stands in it no longer whole, the home's comes back, named.
func (r *merging) withoutText(path []string, h, f, l, n entry) (entry, bool) {
	own, ok := l.value.(string)
	text, isText := n.value.(string)
	if !ok || !isText {
		return entry{}, false
	}
	if home, ok := f.value.(string); ok && strings.TrimSpace(home) != "" {
		own = strings.TrimPrefix(own, home+"\n\n")
	}
	i := strings.LastIndex(text, own)
	if own == "" || i < 0 {
		if !partly(text, own) {
			return entry{}, false
		}
		return r.home(path, h), true
	}
	before, after := strings.TrimSuffix(text[:i], "\n\n"), text[i+len(own):]
	if strings.TrimSpace(before) == "" {
		before, after = "", strings.TrimLeft(after, "\r\n")
	}
	switch rest := before + after; {
	case f.set && rest == f.value, h.set && rest == h.value:
		return h, true
	case strings.TrimSpace(rest) == "":
		return entry{}, true
	default:
		return entry{rest, true}, true
	}
}

// partly reports whether text holds a line of own, or own has none long enough to tell.
func partly(text, own string) bool {
	told := false
	for line := range strings.Lines(own) {
		if line = strings.TrimSpace(line); len(line) >= blanked {
			told = true
			if strings.Contains(text, line) {
				return true
			}
		}
	}
	return !told && own != ""
}

// withoutEntries is the list n at path less the entries the launch added to the home's
// own, and less one changed that still names a directory of the run's, which is named;
// false where one of the texts has no list there.
func (r *merging) withoutEntries(path []string, h, f, l, n entry) (entry, bool) {
	hl, hok := list(h)
	fl, fok := list(f)
	ll, lok := list(l)
	nl, nok := list(n)
	if !hok || !fok || !lok || !nok {
		return entry{}, false
	}
	own := without(ll, fl)
	if len(own) == 0 {
		return n, true
	}
	rest := without(nl, own)
	kept := slices.DeleteFunc(slices.Clone(rest), func(v any) bool {
		return r.within(v) && !slices.ContainsFunc(hl, func(t any) bool { return same(t, v) })
	})
	if len(kept) < len(rest) {
		r.dropped = append(r.dropped, strings.Join(path, "."))
	}
	switch {
	case same(kept, fl), same(kept, hl):
		return h, true
	case len(kept) == 0:
		return entry{}, true
	default:
		return entry{kept, true}, true
	}
}

// within reports whether any text in v names a directory of the run's or what is in it.
func (r Run) within(v any) bool {
	for _, text := range texts(v) {
		for _, dir := range r.Dirs {
			if dir = strings.TrimSuffix(dir, "/"); dir != "" && strings.Contains(text, dir) {
				return true
			}
		}
	}
	return false
}

// list is the entry as a list, none counting as an empty one.
func list(e entry) ([]any, bool) {
	if !e.set {
		return []any{}, true
	}
	l, ok := plain(e.value).([]any)
	return l, ok
}

// without is from less one entry for each of drop.
func without(from, drop []any) []any {
	drop = slices.Clone(drop)
	rest := []any{}
	for _, v := range from {
		if i := slices.IndexFunc(drop, func(d any) bool { return same(d, v) }); i >= 0 {
			drop = slices.Delete(drop, i, i+1)
			continue
		}
		rest = append(rest, v)
	}
	return rest
}

// untrusted is what somebody left at path, e, but for a directory of the run's
// that a setting named for trust names, and the home's own, h, doesn't.
func (r Run) untrusted(path []string, h, e entry) entry {
	if !e.set || len(path) == 0 || !strings.Contains(strings.ToLower(path[len(path)-1]), "trust") {
		return e
	}
	if text, ok := e.value.(string); ok && r.touches(text) {
		return h
	}
	entries, ok := list(e)
	if !ok {
		return e
	}
	theirs, _ := list(h)
	kept := slices.DeleteFunc(slices.Clone(entries), func(v any) bool {
		return r.names(v) && !slices.ContainsFunc(theirs, func(t any) bool { return same(t, v) })
	})
	switch {
	case len(kept) == len(entries):
		return e
	case len(kept) == 0:
		return h
	default:
		return entry{kept, true}
	}
}

// names reports whether v, an entry of a list, is a directory of the run's or a
// table naming one.
func (r Run) names(v any) bool {
	switch v := v.(type) {
	case string:
		return r.touches(v)
	case map[string]any:
		for key, inner := range v {
			if text, ok := inner.(string); r.touches(key) || ok && r.touches(text) {
				return true
			}
		}
	}
	return false
}

// touches reports whether name is a path at, below or above a directory of the
// run's, as written or through its links: trust in a directory covers those
// below it. What follows a path after a colon, as Codex names a hook of a file, is
// not the path's.
func (r Run) touches(name string) bool {
	if len(r.Dirs) == 0 {
		return false
	}
	if rest, ok := strings.CutPrefix(name, "~"); ok && (rest == "" || rest[0] == '/') {
		name = r.Dirs[0] + rest
	}
	if !filepath.IsAbs(name) {
		return false
	}
	resolve := r.Resolve
	if resolve == nil {
		resolve = filepath.Clean
	}
	file, _, _ := strings.Cut(name, ":")
	for _, p := range []string{filepath.Clean(name), resolve(name), filepath.Clean(file), resolve(file)} {
		for _, dir := range r.Dirs {
			for _, d := range []string{filepath.Clean(dir), resolve(dir)} {
				if within(p, d) || within(d, p) {
					return true
				}
			}
		}
	}
	return false
}

// within reports whether p is dir or below it, both clean.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// spelling is a list the launch laid the home's own together in, which stood
// there under several keys: own holds them as they were.
type spelling struct {
	under []string
	key   string
	own   map[string]any
}

// asLaid is the home's settings with each such list as the launch laid it, l
// being what it left ([Run.SameKey]).
func (r Run) asLaid(h, l map[string]any) (map[string]any, []spelling) {
	var all []spelling
	for _, path := range r.Added {
		if r.SameKey == nil || path[len(path)-1] != "*" {
			continue
		}
		under := path[:len(path)-1]
		ht, lt := inside(h, under), inside(l, under)
		for _, key := range slices.Sorted(maps.Keys(lt)) {
			s := spelling{under: under, key: key, own: map[string]any{}}
			laid, gone := []any{}, false
			for _, k := range slices.Sorted(maps.Keys(ht)) {
				entries, ok := list(at(ht, k))
				if !ok || r.SameKey(k) != r.SameKey(key) {
					continue
				}
				laid, s.own[k] = append(laid, entries...), ht[k]
				gone = gone || k != key && !at(lt, k).set
			}
			if !gone {
				continue
			}
			h = replaced(h, under, func(t map[string]any) {
				for k := range s.own {
					delete(t, k)
				}
				t[key] = laid
			})
			ht = inside(h, under)
			all = append(all, s)
		}
	}
	return h, all
}

// back puts the home's own spellings back in out where the list stands there as
// the launch laid it from h.
func (s spelling) back(h, out map[string]any) {
	t := inside(out, s.under)
	if v := at(t, s.key); v.set && v.equal(at(inside(h, s.under), s.key)) {
		delete(t, s.key)
		maps.Copy(t, s.own)
	}
}

// inside is the table at path in t, nil for none.
func inside(t map[string]any, path []string) map[string]any {
	for _, key := range path {
		t, _ = t[key].(map[string]any)
	}
	return t
}

// replaced is t with the table at path a copy that change has changed, t itself
// left as it is.
func replaced(t map[string]any, path []string, change func(map[string]any)) map[string]any {
	t = maps.Clone(t)
	if len(path) == 0 {
		change(t)
		return t
	}
	inner, _ := t[path[0]].(map[string]any)
	t[path[0]] = replaced(inner, path[1:], change)
	return t
}

// same reports whether a and b are the same setting, however each was written.
func same(a, b any) bool {
	a, b = plain(a), plain(b)
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && maps.EqualFunc(x, y, same)
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, same)
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || math.IsNaN(x) && math.IsNaN(y))
	case json.Number:
		y, ok := b.(json.Number)
		return ok && sameNumber(x.String(), y.String())
	case time.Time:
		y, ok := b.(time.Time)
		return ok && x.Equal(y) && x.Location().String() == y.Location().String()
	}
	return reflect.DeepEqual(a, b)
}

// sameNumber compares two JSON numbers: whole ones by their digits, since a
// float64 runs two large ones together.
func sameNumber(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.ContainsAny(a+b, ".eE") {
		return false
	}
	x, errA := strconv.ParseFloat(a, 64)
	y, errB := strconv.ParseFloat(b, 64)
	return errA == nil && errB == nil && x == y
}

// plain is v with a list of tables as any other list.
func plain(v any) any {
	tables, ok := v.([]map[string]any)
	if !ok {
		return v
	}
	out := make([]any, len(tables))
	for i, t := range tables {
		out[i] = t
	}
	return out
}
