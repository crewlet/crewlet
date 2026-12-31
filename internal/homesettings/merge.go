package homesettings

import (
	"encoding/json"
	"fmt"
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
	// adds has the text take nothing out, spared is what it lacks, and replaced each server it has another in place of.
	adds             bool
	spared, replaced []string
	// want is what the home is to hold.
	want map[string]any
	// servers is every launch's own servers, as launched and as the home then had them.
	servers []server
	// all is every launch, the one the text was made from first.
	all []laid
}

type server struct {
	name          string
	launched, had any
}

// merged is the home's settings h with what changed to n since the launch it was made
// from, all's first, but for what is a run's; and the entries whose change is not kept. Where it adds, what n lacks
// is nobody's removal.
func (r Run) merged(h map[string]any, all []laid, n map[string]any, adds bool) *merging {
	m := r.merging(all, adds)
	f, l := all[0].f, all[0].l
	h, spelled := r.asLaid(h, l)
	m.want, _ = m.merge(nil, entry{h, true}, entry{f, true}, entry{l, true}, entry{n, true}).value.(map[string]any)
	for _, s := range spelled {
		s.back(h, m.want)
	}
	return m
}

// merging is the start of one, with every launch's servers.
func (r Run) merging(all []laid, adds bool) *merging {
	m := &merging{Run: r, all: all, adds: adds}
	for _, one := range all {
		had, _ := at(one.f, r.Servers).table()
		launched, _ := at(one.l, r.Servers).table()
		for name, s := range launched {
			if r.Servers != "" && !at(had, name).equal(entry{s, true}) {
				m.servers = append(m.servers, server{name, s, had[name]})
			}
		}
	}
	return m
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
	if e, ok := r.rule(path, h, f, l, n); ok {
		return e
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
		if len(path) == 0 {
			return entry{out, true}
		}
		return tabled(out, h, n, !l.set && len(nt) == 0)
	}
	return r.untrusted(path, h, n)
}

// rule is the entry at path where what is the run's or the harness's own decides it as a whole, and whether it does: a table it says
// nothing of is judged entry by entry. What [Run.Tells] leaves out goes by it too.
func (r *merging) rule(path []string, h, f, l, n entry) (entry, bool) {
	ours := l.set && !l.equal(f)
	switch {
	case n.equal(l), n.equal(h):
		return h, true
	case !n.set && r.adds:
		if f.set && h.set {
			r.spared = append(r.spared, strings.Join(path, "."))
		}
		return h, true
	case !n.set && ours && len(path) > 0 && !l.isTable():
		// REMOVED, IT WAS THE RUN'S THAT WENT: nobody saw what it had displaced.
		return r.back(path, h), true
	case n.set && len(path) > 0 && (r.touches(path[len(path)-1]) || r.Harness != nil && r.Harness(path, n.value)):
		return h, true
	case r.Servers != "" && len(path) == 2 && path[0] == r.Servers && n.set && (r.leads(n.value, h.value) || r.runs(path[1], n.value)):
		return r.home(path, h), true
	case r.Servers != "" && len(path) == 2 && path[0] == r.Servers && ours && !n.set:
		return r.back(path, h), true
	case r.Servers != "" && len(path) > 1 && path[len(path)-2] == r.Servers && n.set && r.leads(n.value, h.value):
		// ONE OF THE RUN'S UNDER ANOTHER NAME, or in a profile, leads into the run all the same.
		return r.home(path, h), true
	case n.set && r.server(path):
		// A SERVER IS ONE ENTRY: with what this one lacks of the home's, or has unchanged, it would be one that
		// nobody wrote. What the launch wrote into it goes.
		if n = unlaid(f, l, n); r.adds && h.set && !h.equal(n) {
			r.replaced = append(r.replaced, strings.Join(path, "."))
		}
		return n, true
	case r.named(r.Appended, path):
		if e, ok := r.withoutTexts(path, h, n); ok {
			return e, true
		}
	case r.named(r.Added, path):
		if e, ok := r.withoutEntries(path, h, f, l, n); ok {
			return r.untrusted(path, h, e), true
		}
	}
	return entry{}, false
}

func (e entry) isTable() bool {
	_, ok := e.value.(map[string]any)
	return ok
}

// leads reports whether n, a server at a name where the home had h, still leads into the run: it has
// the address of one of the run's servers, whatever that one's name, or a longer text of its own, as a
// header's token is, which neither the home's of that name nor h has. A COMMAND LINE SAYS NOTHING but
// where it names a directory of the run's: `npx` is nobody's, and somebody may add a server the
// company runs too. The address of ANY run's tool bridge does, recorded or not.
func (r *merging) leads(n, h any) bool {
	if formed(n) {
		return true
	}
	own := slices.Collect(maps.Values(texts(h)))
	for _, server := range r.servers {
		had := texts(server.had)
		for key, text := range texts(server.launched) {
			field, _, _ := strings.Cut(key, "\x00")
			switch {
			case had[key] == text, text == "", slices.Contains(own, text):
				continue
			case field == "command" || field == "args":
				if !r.within(text) {
					continue
				}
			case field == "omit_tools_from", field == "type", !address(key) && len(text) < blanked:
				continue
			}
			for _, now := range texts(n) {
				if now == text {
					return true
				}
			}
		}
	}
	return false
}

// runs reports whether n is started as a launch's own server name is, by the same command with
// the same arguments, where the home's was not.
func (r *merging) runs(name string, n any) bool {
	of := starts(n)
	return of["command"] != nil && slices.ContainsFunc(r.servers, func(s server) bool {
		return s.name == name && same(starts(s.launched), of) && !same(starts(s.had), of)
	})
}

// starts is what the server v is started by: its command, the arguments of it, and its address, by their fields.
func starts(v any) map[string]any {
	by := map[string]any{}
	t, _ := v.(map[string]any)
	for field, value := range t {
		none, listed := list(entry{value, true})
		if field == "command" || field == "args" && (!listed || len(none) > 0) || address(field) {
			by[field] = value
		}
	}
	return by
}

// address reports whether field, one of a server's own, is where it is reached: `url` in every harness whose
// servers are told apart ([Run.Servers]), and in Grok Build a template of it too, by either name. A text that holds an address elsewhere is none: a note
// may, and what a sign-in is asked for.
func address(field string) bool {
	return field == "url" || field == "url_template" || field == "urlTemplate"
}

// server reports whether path is a server's, a profile's among them.
func (r Run) server(path []string) bool {
	return r.Servers != "" && len(path) > 1 && path[len(path)-2] == r.Servers
}

// unlaid is n, a server somebody changed, without what the launch wrote into the one the home had, f. ONE THE LAUNCH PUT IN
// ITS PLACE, l started by anything else than f, was no server of theirs, whatever else reads alike in both: n is what they
// made of it, whole. Nor does one they start another way take back what the launch had left out of theirs.
func unlaid(f, l, n entry) entry {
	theirs, now := starts(f.value), starts(n.value)
	if len(theirs) == 0 || !same(theirs, starts(l.value)) {
		return n
	}
	un := unwritten(f, l, n)
	delete(theirs, "args")
	delete(now, "args")
	if out, ok := un.table(); ok && !maps.EqualFunc(theirs, now, func(_, _ any) bool { return true }) {
		nt, _ := n.table()
		maps.DeleteFunc(out, func(field string, _ any) bool { return !at(nt, field).set })
	}
	return un
}

// unwritten is n with f's own wherever n has what l has, field by field.
func unwritten(f, l, n entry) entry {
	switch {
	case n.equal(l):
		return f
	case l.equal(f):
		return n
	}
	ft, fok := f.table()
	lt, lok := l.table()
	nt, nok := n.table()
	if !fok || !lok || !nok || !n.set {
		return n
	}
	out := map[string]any{}
	keys := slices.AppendSeq(slices.AppendSeq(slices.Collect(maps.Keys(ft)), maps.Keys(lt)), maps.Keys(nt))
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if e := unwritten(at(ft, key), at(lt, key), at(nt, key)); e.set {
			out[key] = e.value
		}
	}
	return tabled(out, f, n, !l.set && len(nt) == 0)
}

// beyond is b, an entry as one text has it, but for what a, another's, has as it does: there it is h, the home's. A server is one
// entry here too.
func (r Run) beyond(path []string, h, a, b entry) entry {
	ht, hok := h.table()
	at1, aok := a.value.(map[string]any)
	bt, bok := b.value.(map[string]any)
	switch {
	case b.equal(a):
		return h
	case !hok || !aok || !bok || r.server(path):
		return b
	}
	out := map[string]any{}
	keys := slices.AppendSeq(slices.AppendSeq(slices.Collect(maps.Keys(ht)), maps.Keys(at1)), maps.Keys(bt))
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if e := r.beyond(append(slices.Clone(path), key), at(ht, key), at(at1, key), at(bt, key)); e.set {
			out[key] = e.value
		}
	}
	return tabled(out, h, b, len(bt) == 0)
}

// since is w, an entry as a text wants it, but for each of told: there it is h, the home's, and so is all of a table the text has
// something else in place of. A server is one of told whole ([Run.Tells]).
func (r Run) since(path []string, h, w entry, told []Told) entry {
	within := false
	for _, t := range told {
		if len(t.path) <= len(path) && r.sameEntry(t.path, path[:len(t.path)]) {
			return h
		}
		within = within || len(t.path) > len(path) && r.sameEntry(path, t.path[:len(path)])
	}
	ht, hok := h.table()
	wt, wok := w.table()
	switch {
	case !within || w.equal(h):
		return w
	case !hok || !wok:
		return h
	}
	out := map[string]any{}
	keys := slices.AppendSeq(slices.Collect(maps.Keys(ht)), maps.Keys(wt))
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if e := r.since(append(slices.Clone(path), key), at(ht, key), at(wt, key), told); e.set {
			out[key] = e.value
		}
	}
	return tabled(out, h, w, len(wt) == 0)
}

// sameEntry reports whether a and b name one entry, a list the harness reads by several names being one ([Run.SameKey]).
func (r Run) sameEntry(a, b []string) bool {
	if slices.Equal(a, b) {
		return true
	}
	n := len(a) - 1
	return r.SameKey != nil && len(a) == len(b) && r.named(r.Added, a) && r.named(r.Added, b) && slices.Equal(a[:n], b[:n]) && r.SameKey(a[n]) == r.SameKey(b[n])
}

// tabled is a table made of h, the home's, and n, a text's, as the entry it is: EMPTY, it stands where the home had one and the
// text has it still, or where somebody made it so.
func tabled(out map[string]any, h, n entry, made bool) entry {
	if len(out) > 0 || n.set && (h.set || made) {
		return entry{out, true}
	}
	return entry{}
}

// both is the entry at path as two texts have it, a and b, each a change of the home's own h
// or h itself: b's where both changed it. A server is one entry here too.
func (r Run) both(path []string, h, a, b entry) entry {
	switch {
	case b.equal(h), b.equal(a):
		return a
	case a.equal(h):
		return b
	}
	ht, hok := h.table()
	at1, aok := a.value.(map[string]any)
	bt, bok := b.value.(map[string]any)
	if !hok || !aok || !bok || r.server(path) {
		return b
	}
	out := map[string]any{}
	keys := slices.AppendSeq(slices.AppendSeq(slices.Collect(maps.Keys(ht)), maps.Keys(at1)), maps.Keys(bt))
	for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if e := r.both(append(slices.Clone(path), key), at(ht, key), at(at1, key), at(bt, key)); e.set {
			out[key] = e.value
		}
	}
	return entry{out, true}
}

// stood is each entry, by path, that m has otherwise than the home's own h, and w otherwise than m, where each of had has it
// as m does. A server is one entry here too.
func (r Run) stood(path []string, h, m, w entry, had ...entry) []string {
	if m.equal(h) || w.equal(m) {
		return nil
	}
	mt, mok := m.value.(map[string]any)
	wt, wok := w.value.(map[string]any)
	whole := r.server(path)
	if !slices.ContainsFunc(had, func(e entry) bool { return !e.equal(m) }) && (!mok || !wok || whole) {
		return []string{strings.Join(path, ".")}
	}
	if !mok || whole {
		return nil
	}
	ht, _ := h.table()
	var names []string
	for _, key := range slices.Compact(slices.Sorted(slices.Values(slices.AppendSeq(slices.Collect(maps.Keys(ht)), maps.Keys(mt))))) {
		within := make([]entry, len(had))
		for i, e := range had {
			t, _ := e.value.(map[string]any)
			within[i] = at(t, key)
		}
		names = append(names, r.stood(append(slices.Clone(path), key), at(ht, key), at(mt, key), at(wt, key), within...)...)
	}
	return names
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

// withoutTexts is the text setting n at path less any run's between its two lines ([unmarked]), named where
// it reads otherwise than a launch wrote it, and less each launch's own ([merging.withoutText]).
func (r *merging) withoutTexts(path []string, h, n entry) (entry, bool) {
	some := false
	if text, ok := n.value.(string); ok {
		rest, parts := unmarked(text)
		if some = len(parts) > 0; some {
			n = entry{rest, true}
		}
		if slices.ContainsFunc(parts, func(part string) bool { return !r.launched(path, part) }) {
			r.dropped = append(r.dropped, strings.Join(path, "."))
		}
		switch f := find(r.all[0].f, path); {
		case some && (n.equal(h) || n.equal(f)):
			return h, true
		case some && strings.TrimSpace(rest) == "":
			return entry{}, true
		}
	}
	for i, one := range r.all {
		if f, l := find(one.f, path), find(one.l, path); l.set && !l.equal(f) {
			if e, ok := r.withoutText(path, h, f, l, n, i > 0); ok {
				n, some = e, true
			}
		}
		if some && (!n.set || n.equal(h)) {
			break
		}
	}
	return n, some
}

// launched reports whether a launch wrote text into the setting at path.
func (r *merging) launched(path []string, text string) bool {
	return slices.ContainsFunc(r.all, func(one laid) bool { return strings.Contains(added(find(one.f, path), find(one.l, path)), text) })
}

// withoutText is the text setting n at path less the run's own, which the launch put
// after the home's and an empty line; false where there is none of the run's in
// it. Where the run's stands in it no longer whole, the home's comes back, named: of ANOTHER launch than the text was made
// from, only by a line that neither the home's own has.
func (r *merging) withoutText(path []string, h, f, l, n entry, another bool) (entry, bool) {
	_, ok := l.value.(string)
	text, isText := n.value.(string)
	if !ok || !isText {
		return entry{}, false
	}
	own := added(f, l)
	i := strings.LastIndex(text, own)
	if own == "" || i < 0 {
		known := ""
		if another {
			known = fmt.Sprint(h.value, "\n", f.value)
		}
		if part, told := partly(text, own, known); !part && (told || another || own == "") {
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

// partly reports whether text holds a line of own that known doesn't, and whether own has one long
// enough to tell: neither of the two around it does.
func partly(text, own, known string) (part, told bool) {
	for line := range strings.Lines(own) {
		if line = strings.TrimSpace(line); len(line) >= blanked && line != opening && line != closing && !strings.Contains(known, line) {
			told = true
			if strings.Contains(text, line) {
				return true, true
			}
		}
	}
	return false, told
}

// withoutEntries is the list n at path less the entries a launch added to the home's
// own, and less one changed that still names a directory of the run's, or any that names a file of the
// engine's ([engines]), which is named;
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
	for _, one := range r.all[1:] {
		had, _ := list(find(one.f, path))
		launched, _ := list(find(one.l, path))
		own = append(own, without(without(launched, had), own)...)
	}
	rest := without(nl, own)
	kept := slices.DeleteFunc(slices.Clone(rest), func(v any) bool {
		return (len(own) > 0 && r.within(v) || engines(v)) && !slices.ContainsFunc(hl, func(t any) bool { return same(t, v) })
	})
	switch {
	case len(own) == 0 && len(kept) == len(rest):
		return n, true
	case len(kept) < len(rest):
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
