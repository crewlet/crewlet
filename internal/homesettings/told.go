package homesettings

import (
	"errors"
	"maps"
	"slices"
	"strings"
)

// Told is one change a text makes of the one it was made from: the entry at Path, a server being one, and whether the
// text has something there or took it out (Out).
type Told struct {
	Path string
	Out  bool

	path []string
	// as is what the text has there, less that without what is the run's, and was what the home had there as the text was made.
	as, less, was entry
}

// Touches reports that o changes the entry t does, one in it, or one it is in.
func (t Told) Touches(o Told) bool {
	n := min(len(t.path), len(o.path))
	return slices.Equal(t.path[:n], o.path[:n])
}

// Tells is every change t.Now makes of the text it was made from, but for what is the run's or the harness's own: READ OFF THE
// TWO TEXTS, not off what [Run.Changed] makes of them, so that what a merge lost on the way is found ([Run.Missing]). None where
// one of them does not read, which [Run.Changed] says, nor any where the file was changed since (t.Since).
func (r Run) Tells(t Texts) []Told {
	n, err := r.Form.values(t.Now.Bytes)
	all, lerr := r.launches(t)
	if errors.Join(err, lerr) != nil || !t.Now.Exists {
		return nil
	}
	if made := r.wrote(all, t.Now, n, true); !t.Seen || !r.wrote(all, t.Launched, all[0].l, true)[0].same(made[0].Launch) {
		all = made
	}
	f, _ := r.asLaid(all[0].f, all[0].l)
	return slices.DeleteFunc(r.merging(all, false).tells(nil, entry{f, true}, entry{all[0].l, true}, entry{n, true}), func(told Told) bool {
		return slices.ContainsFunc(t.Since, told.Touches)
	})
}

// tells is that below path: f the home's own as the launch had it, l as that wrote it, and n the text.
func (r *merging) tells(path []string, f, l, n entry) []Told {
	if n.equal(l) || n.equal(f) {
		return nil
	}
	less, ruled := r.rule(path, f, f, l, n)
	ft, fok := f.table()
	lt, lok := l.table()
	nt, nok := n.table()
	if !ruled && nok && (fok || lok) && len(ft)+len(lt)+len(nt) > 0 && !r.server(path) {
		var all []Told
		keys := slices.AppendSeq(slices.AppendSeq(slices.Collect(maps.Keys(ft)), maps.Keys(lt)), maps.Keys(nt))
		for _, key := range slices.Compact(slices.Sorted(slices.Values(keys))) {
			all = append(all, r.tells(append(slices.Clone(path), key), at(ft, key), at(lt, key), at(nt, key))...)
		}
		return all
	}
	if !ruled {
		less = r.untrusted(path, f, n)
	}
	told := Told{Path: strings.Join(path, "."), Out: !n.set, path: path, as: n, less: less, was: f}
	switch {
	case !n.set && !l.equal(f): // the run's went
		return nil
	case n.set && less.equal(f): // the run's, or the harness's
		return nil
	}
	return []Told{told}
}

// Missing is each of told that none of texts has so: the file as it is to stand, and what stood there as the text was taken up
// before, a change in it since being the file's own to say.
func (r Run) Missing(told []Told, texts ...Text) []Told {
	var have []map[string]any
	for _, t := range texts {
		if v, err := r.Form.values(t.Bytes); err == nil && t.Exists {
			have = append(have, v)
		}
	}
	return slices.DeleteFunc(slices.Clone(told), func(t Told) bool {
		return slices.ContainsFunc(have, func(v map[string]any) bool {
			e := r.entryAt(v, t.path)
			return e.equal(t.as) || e.equal(t.less) || t.Out && !e.set
		})
	})
}

// Differ is each of told whose entry a has otherwise than b; all of them where one does not read.
func (r Run) Differ(told []Told, a, b Text) []Told {
	av, aerr := r.Form.values(a.Bytes)
	bv, berr := r.Form.values(b.Bytes)
	if errors.Join(aerr, berr) != nil {
		return told
	}
	return slices.DeleteFunc(slices.Clone(told), func(t Told) bool { return r.entryAt(av, t.path).equal(r.entryAt(bv, t.path)) })
}

// Overtaken is each of told that a text made from an older one than home changes, home having been changed there since, and that back
// has not as home had it: what somebody changed first goes by it.
func (r Run) Overtaken(told []Told, home, back Text) []Told {
	h, herr := r.Form.values(home.Bytes)
	b, berr := r.Form.values(back.Bytes)
	if errors.Join(herr, berr) != nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(told), func(t Told) bool {
		had := r.entryAt(h, t.path)
		return had.equal(t.was) || had.equal(r.entryAt(b, t.path))
	})
}

// entryAt is the entry at path in v, a list the harness reads by several names as the launch lays it together ([Run.asLaid]).
func (r Run) entryAt(v map[string]any, path []string) entry {
	if len(path) == 0 {
		return entry{v, true}
	}
	key := path[len(path)-1]
	under := inside(v, path[:len(path)-1])
	if r.SameKey == nil || !r.named(r.Added, path) {
		return at(under, key)
	}
	var found []entry
	var laid []any
	for _, k := range slices.Sorted(maps.Keys(under)) {
		if entries, ok := list(at(under, k)); ok && r.SameKey(k) == r.SameKey(key) {
			found, laid = append(found, at(under, k)), append(laid, entries...)
		}
	}
	switch len(found) {
	case 0:
		return at(under, key)
	case 1:
		return found[0]
	}
	return entry{laid, true}
}
