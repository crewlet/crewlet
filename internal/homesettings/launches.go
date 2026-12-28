package homesettings

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Launch is what one launch over the settings file wrote there, and the home's own it wrote it over.
type Launch struct {
	From, Launched Text
	At             string // where that is recorded, for a [RecordError] to name
}

func (l Launch) same(o Launch) bool { return l.From.equal(o.From) && l.Launched.equal(o.Launched) }

// RecordError is a launch's record that does not read, so that nobody can tell what in the file is a
// run's. ITS WORDS SAY NO MORE, since what a launch wrote holds its run's token.
type RecordError struct {
	At string // the launch's, "" for the one the file's place names
}

func (*RecordError) Error() string { return "what a run's launch wrote there does not read" }

// laid is a launch's two texts read, f laid out as l has it ([Run.asLaid]).
type laid struct {
	Launch
	f, l map[string]any
}

// launches is every launch of t's, read, the one the file's place names first.
func (r Run) launches(t Texts) ([]laid, error) {
	all := make([]laid, 0, 1+len(t.Launches))
	for _, one := range append([]Launch{{From: t.From, Launched: t.Launched}}, t.Launches...) {
		if slices.ContainsFunc(all, func(o laid) bool { return o.same(one) }) {
			continue
		}
		f, ferr := r.once(one.From.Bytes)
		l, err := r.once(one.Launched.Bytes)
		switch {
		case err != nil && one.Launched.equal(t.Home): // no launch's: the home's own, as it does not read
			return nil, fmt.Errorf("homesettings: the file as launched: %w", err)
		case err != nil, ferr != nil && !one.From.equal(t.Home): // which the caller finds of Home itself
			return nil, &RecordError{one.At}
		}
		f, _ = r.asLaid(f, l)
		all = append(all, laid{one, f, l})
	}
	return all, nil
}

// once is what a launch's text holds, for nobody to change. EACH TEXT IS READ ONCE: most launches of a hold
// were made over the same one, and a file saved over a link is asked about beside the file.
func (r Run) once(text []byte) (map[string]any, error) {
	if values, ok := r.read[string(text)]; ok {
		return values, nil
	}
	values, err := r.Form.values(text)
	if err == nil && r.read != nil {
		r.read[string(text)] = values
	}
	return values, err
}

// wrote puts first in all the launch now was made from, n being what it holds: THE TEXT TELLS, by the
// entries that are a launch's own, and not the path it lies at. A file is moved over a link, and an
// editor open since before a launch saves what an earlier one wrote. The place, all's first, decides
// only on a tie; where nothing of any launch's stands in now, there is nothing of a run's to take out,
// whichever it is held to. A text that doesn't read goes by what it is a beginning of.
func (r Run) wrote(all []laid, now Text, n map[string]any, reads bool) []laid {
	best, most := 0, 0
	for i, one := range all {
		held := 0
		switch {
		case reads:
			held = r.held(nil, entry{one.f, true}, entry{one.l, true}, entry{n, true})
		case !now.blank() && bytes.HasPrefix(one.Launched.Bytes, now.Bytes):
			held = 1
		}
		// A LATER LAUNCH before an earlier one, as they are listed, but neither before the place.
		if held > most || held == most && held > 0 && best > 0 {
			best, most = i, held
		}
	}
	return append([]laid{all[best]}, slices.Delete(slices.Clone(all), best, best+1)...)
}

// held counts the entries of l, a launch's, that are its own, f being the home's there, and that n holds.
func (r Run) held(path []string, f, l, n entry) int {
	if !l.set || !n.set || l.equal(f) {
		return 0
	}
	if lt, ok := l.value.(map[string]any); ok {
		ft, _ := f.table()
		nt, _ := n.table()
		count := 0
		for key := range maps.Keys(lt) {
			count += r.held(append(slices.Clone(path), key), at(ft, key), at(lt, key), at(nt, key))
		}
		return count
	}
	switch {
	case r.named(r.Appended, path):
		text, _ := n.value.(string)
		if own := added(f, l); own != "" && strings.Contains(text, own) {
			return 1
		}
		return 0
	case r.named(r.Added, path):
		fl, _ := list(f)
		ll, _ := list(l)
		nl, _ := list(n)
		own := without(ll, fl)
		return len(own) - len(without(own, nl))
	case n.equal(l):
		return 1
	}
	return 0
}

// addressed reports whether n holds the address of the tool bridge, and so the token, that one's launch wrote.
func (r Run) addressed(one laid, n map[string]any) bool {
	theirs := slices.Collect(maps.Values(texts(n)))
	return slices.ContainsFunc(slices.Collect(maps.Values(texts(one.l))), func(text string) bool {
		return bridged.MatchString(text) && slices.Contains(theirs, text)
	})
}

// keeps reports whether n holds an entry of f, the home's own, as l, all's first launch, wrote it. WHAT ANY LAUNCH
// PUTS THERE ITSELF, or the harness does, is none: it is in a file another run wrote anew as well.
func (r Run) keeps(all []laid, path []string, f, l, n entry) bool {
	if !f.set || !l.set || !n.set || len(path) > 0 && r.Harness != nil && r.Harness(path, n.value) {
		return false
	}
	if lt, ok := l.value.(map[string]any); ok && !(r.Servers != "" && len(path) == 2 && path[0] == r.Servers) {
		ft, _ := f.table()
		nt, _ := n.table()
		return slices.ContainsFunc(slices.Collect(maps.Keys(lt)), func(key string) bool {
			return r.keeps(all, append(slices.Clone(path), key), at(ft, key), at(lt, key), at(nt, key))
		})
	}
	switch {
	case r.named(r.Appended, path):
		own, _ := f.value.(string)
		text, _ := n.value.(string)
		return strings.TrimSpace(own) != "" && strings.Contains(text, own)
	case r.named(r.Added, path):
		fl, _ := list(f)
		nl, _ := list(n)
		return len(without(fl, nl)) < len(fl)
	}
	return l.equal(f) && n.equal(l) && !slices.ContainsFunc(all, func(o laid) bool {
		wrote := find(o.l, path)
		return wrote.equal(n) && !wrote.equal(find(o.f, path))
	})
}

// added is the text a launch put after the home's own, f, in l.
func added(f, l entry) string {
	own, _ := l.value.(string)
	if home, ok := f.value.(string); ok && strings.TrimSpace(home) != "" {
		own = strings.TrimPrefix(own, home+"\n\n")
	}
	return own
}

// named reports whether path is among paths, a "*" there standing for any key.
func (r Run) named(paths [][]string, path []string) bool {
	return slices.ContainsFunc(paths, func(p []string) bool {
		return slices.EqualFunc(p, path, func(want, key string) bool { return want == "*" || want == key })
	})
}
