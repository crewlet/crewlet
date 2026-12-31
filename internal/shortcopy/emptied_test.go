package shortcopy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// keptBlocks is the blocks of S below storeDir that its set names, and those that were set aside.
func keptBlocks(t *testing.T, storeDir string) (set, aside []string) {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*", blocksDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		aside = append(aside, inside(t, dir)...)
	}
	slices.Sort(aside)
	return inside(t, filepath.Join(storeDir, lastwhole.Dir, "S", lastwhole.BlocksDir)), aside
}

// dropsAll has the server drop both blocks that msgs has, and begin another.
func dropsAll(t *testing.T, msgs string) {
	t.Helper()
	for _, name := range []string{"1.blk", "2.blk"} {
		if err := os.Remove(filepath.Join(msgs, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(msgs, "3.blk"), []byte("next"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// WHAT SOMEBODY HAD A STREAM LET GO OF IS KEPT NOWHERE, whatever may have been lost before and whoever is away: it goes at the next look and
// nothing of it is set aside, or the room that it was to make would be taken for three days. BY WHAT THE STREAM SAYS: a server that lost its only
// file says the same first message, and there what the set has may be all that is left.
//
// Mutation: go by the first message alone, or by the mark alone; judge it as any other loss; wait for whoever is away, or for the look after the one
// that finds its group with another name; or drop a set of which the stream holds something still, that nobody emptied, or that was made since.
func TestWhatSomebodyHadAStreamLetGoOfIsKeptNowhere(t *testing.T) {
	t.Parallel()
	both, none := []string{"1.blk", "2.blk"}, []string(nil)
	empty := func(c *streamCopy) { c.msgs, c.first, c.last = 0, 201, 200 }
	for name, c := range map[string]struct {
		was        func(c *streamCopy) // What each copy was as the set was made, whole where it is nil.
		is         func(c *streamCopy) // What each copy is by the look, a minute after that.
		away       bool                // Whether a member doesn't answer that look.
		short      bool                // Whether a copy was shown to lack something since the set was made.
		set, aside []string
	}{
		"emptied":                                 {is: func(c *streamCopy) { empty(c); c.emptied = 200 }, set: []string{"3.blk"}},
		"emptied, after a shown loss":             {is: func(c *streamCopy) { empty(c); c.emptied = 200 }, short: true, set: []string{"3.blk"}},
		"emptied, and a member is away":           {is: func(c *streamCopy) { empty(c); c.emptied = 200 }, away: true, set: none},
		"emptied, and written since":              {is: func(c *streamCopy) { c.msgs, c.first, c.last, c.emptied = 5, 201, 205, 200 }, set: []string{"3.blk"}},
		"as empty, and nobody had it so":          {is: empty, set: []string{"3.blk"}, aside: both},
		"emptied before all it held":              {is: func(c *streamCopy) { empty(c); c.emptied = 150 }, set: []string{"3.blk"}, aside: both},
		"this copy hasn't let go yet":             {is: func(c *streamCopy) { c.emptied = 200 }, away: true, set: both},
		"made once it was emptied":                {was: func(c *streamCopy) { empty(c); c.emptied = 200 }, is: func(*streamCopy) {}, away: true, set: both},
		"emptied, and its group has another name": {is: func(c *streamCopy) { empty(c); c.group, c.emptied = "S-9", 200 }, away: true, set: none},
		"another stream of that name": {is: func(c *streamCopy) {
			empty(c)
			c.group, c.created, c.emptied = "S-9", noon, 200
		}, away: true, set: both},
	} {
		m, own, storeDir, msgs := wholeSince(t, c.was)
		m.w.wholes.sets.Follow("S", map[string]string{}, true, c.short)
		next := noon.Add(lookEvery)
		own["S"] = with(own["S"], c.is)
		dropsAll(t, msgs)
		leads := ledBy("c", "", next.Add(-lookEvery/2))
		looks(t, m, own, func(member string, said *report) {
			if c.away && member == "c" {
				said.at = noon
				return
			}
			said.copies["S"] = with(said.copies["S"], c.is)
			leads(member, said)
		}, next)
		if set, aside := keptBlocks(t, storeDir); !slices.Equal(set, c.set) || !slices.Equal(aside, c.aside) {
			t.Errorf("%s: the set has %q and %q are set aside, want %q and %q", name, set, aside, c.set, c.aside)
		}
	}
}

// NOR DOES WHAT WAS SET ASIDE BEFORE STAY FOR THREE DAYS, as its messages were to go too. A copy that was taken anew is no such thing: what it held
// was noted as of a look, and it may have got more since.
//
// Mutation: keep it; or have it go where nobody emptied the stream, though it was noted with no message, where another stream of its name was, or with
// the blocks of a copy taken anew.
func TestWhatWasSetAsideGoesOnceItsStreamIsEmptied(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		emptied uint64
		outcome outcome
		held    func(h *counts)     // What it was noted to have had, as it was where it is nil.
		is      func(c *streamCopy) // What else is so of the copy there is now.
		stays   bool
	}{
		"emptied":                 {emptied: 200, outcome: outcomeUntold},
		"emptied, but not so far": {emptied: 199, outcome: outcomeUntold, stays: true},
		"nobody emptied it":       {outcome: outcomeUntold, stays: true},
		"noted with no message, and nobody emptied it": {outcome: outcomeUntold, held: func(h *counts) { *h = counts{At: h.At} }, stays: true},
		"another stream of that name was emptied": {emptied: 200, outcome: outcomeUntold,
			is: func(c *streamCopy) { c.group, c.created = "S-9", noon }, stays: true},
		"emptied, of one made anew":  {emptied: 200, outcome: outcomeWhole, stays: true},
		"emptied, of one on its way": {emptied: 200, outcome: outcomeOpen, stays: true},
	} {
		m, own, storeDir, _ := wholeSince(t, nil)
		a := known{Stream: "S", Group: "S-1", Created: own["S"].created, Held: own["S"].counts()}.aside(storeDir, noon)
		if a.Outcome = c.outcome; c.held != nil {
			c.held(a.Held)
		}
		if err := a.fill(blocksAt(storeDir)("S"), []string{"1.blk"}, ""); err != nil {
			t.Fatal(err)
		}
		own["S"] = with(own["S"], func(is *streamCopy) {
			if is.msgs, is.first, is.last, is.emptied = 0, 201, 200, c.emptied; c.is != nil {
				c.is(is)
			}
		})
		if _, err := m.keep(t.Context(), own, noon.Add(lookEvery)); err != nil {
			t.Fatal(err)
		}
		if _, aside := keptBlocks(t, storeDir); len(aside) > 0 != c.stays {
			t.Errorf("%s: %q are set aside, want them to stay: %v", name, aside, c.stays)
		}
	}
}
