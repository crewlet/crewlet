package shortcopy

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// toldToEnd is the context of a loop that is told to end once so.
type toldToEnd struct {
	context.Context
	so func() bool
}

func (c toldToEnd) Err() error {
	if c.so() {
		return context.Canceled
	}
	return nil
}

// twoWhole is [wholeSince] with a stream R beside S, alike in all, which each look comes to first.
func twoWhole(t *testing.T) (m *mender, own map[string]streamCopy, storeDir string) {
	t.Helper()
	m, own, storeDir, _ = wholeSince(t, nil)
	msgs := blocksAt(storeDir)("R")
	if err := errOf(os.MkdirAll(msgs, 0o700), os.WriteFile(filepath.Join(msgs, "1.blk"), []byte("one"), 0o600),
		os.WriteFile(filepath.Join(msgs, "2.blk"), []byte("two"), 0o600)); err != nil {
		t.Fatal(err)
	}
	k := &m.w.wholes
	own["R"], m.w.record.full["R"], m.ends.before["R"] = own["S"], maps.Clone(m.w.record.full["S"]), 200
	for _, said := range m.w.record.said {
		said.copies["R"], said.stood["R"] = said.copies["S"], said.stood["S"]
	}
	k.first["R"] = firstWhole{at: noon.Add(-lookEvery), runs: k.first["S"].runs}
	hears(m, noon, nil)
	m.renews(t.Context(), own, noon)
	for _, stream := range []string{"R", "S"} {
		if of, _ := k.sets.Of(stream); !of.At.Equal(noon) || of.Doubt {
			t.Fatalf("premise: the set of %s is %+v at noon", stream, of)
		}
	}
	return m, own, storeDir
}

// lastCopied is whether the last block of stream's set is no longer the server's own file.
func lastCopied(t *testing.T, storeDir, stream string) bool {
	t.Helper()
	live, err := os.Stat(filepath.Join(blocksAt(storeDir)(stream), "2.blk"))
	kept, unread := os.Stat(filepath.Join(storeDir, lastwhole.Dir, stream, blocksDir, "2.blk"))
	if err = errors.Join(err, unread); err != nil {
		t.Fatal(err)
	}
	return !os.SameFile(live, kept)
}

// A LOOK WHOSE LOOP IS TOLD TO END FINISHES THE STREAM IT IS AT AND BEGINS NO OTHER, since the engine's start and a node's stop wait for
// it. THE OTHER ONE COUNTS AS NOT DONE: its set, its doubt and what it holds stay as they were, and the next loop renews it, by a second
// look as ever. What a member notes at its stop it notes of every stream.
//
// Mutation: ask nowhere while the sets are renewed; ask between the setting aside and the renewal of one; note of each stream before
// that is asked that it was renewed; or note at a stop only what the look came to.
func TestALookThatIsToEndRenewsNoFurtherSet(t *testing.T) {
	t.Parallel()
	for name, stops := range map[string]bool{"another loop takes its place": false, "the node stops": true} {
		m, own, storeDir := twoWhole(t)
		k, r := &m.w.wholes, m.w.record
		for _, stream := range []string{"R", "S"} { // Each lost a block, and a look showed that.
			r.strayed[stream] = noon.Add(time.Second)
			if err := os.Remove(filepath.Join(blocksAt(storeDir)(stream), "2.blk")); err != nil {
				t.Fatal(err)
			}
		}
		asideOf := func(stream string) []string {
			found, err := filepath.Glob(filepath.Join(storeDir, AsideDir, stream, "*", blocksDir, "*.blk"))
			if err != nil {
				t.Fatal(err)
			}
			for i := range found {
				found[i] = filepath.Base(found[i])
			}
			return found
		}
		noted := func() map[string]lastwhole.Copy {
			sets, err := lastwhole.Open(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			r, _ := sets.Of("R")
			s, _ := sets.Of("S")
			return map[string]lastwhole.Copy{"R": r, "S": s}
		}
		looks(t, m, own, nil, noon.Add(lookEvery))
		at := noon.Add(2 * lookEvery)
		hears(m, at, nil)
		m.ends.next()
		m.renews(toldToEnd{t.Context(), func() bool { return len(asideOf("R")) > 0 }}, own, at)
		if got := noted()["R"]; !got.At.Equal(at) || got.Doubt || !slices.Equal(inside(t, k.sets.Blocks("R")), []string{"1.blk"}) || !slices.Equal(asideOf("R"), []string{"2.blk"}) {
			t.Errorf("%s: the stream it was at has the set %+v with %q, and %q set aside, want it renewed", name, got, inside(t, k.sets.Blocks("R")), asideOf("R"))
		}
		untouched := func(when string) {
			if got := noted()["S"]; !got.At.Equal(noon) || !got.Doubt || !got.Short || !slices.Equal(inside(t, k.sets.Blocks("S")), []string{"1.blk", "2.blk"}) || len(asideOf("S")) > 0 {
				t.Errorf("%s, %s: the other one has the set %+v with %q, and %q set aside, want all as it was", name, when, got, inside(t, k.sets.Blocks("S")), asideOf("S"))
			}
		}
		untouched("told to end")
		if stops {
			r.strayed["R"] = at.Add(time.Second)
			m.w.marksLast()
			if got := noted()["R"]; !got.Doubt || !got.Short {
				t.Errorf("%s: a loss shown since is noted as %+v, want in doubt and short", name, got)
			}
			untouched("stopped")
			continue
		}
		next := newMender(m.w)
		looks(t, next, own, nil, at.Add(relookEvery))
		untouched("at the next loop's first look")
		again := at.Add(2 * relookEvery)
		looks(t, next, own, nil, again)
		if got := noted(); !got["S"].At.Equal(again) || got["S"].Doubt || !got["R"].At.Equal(at) || !slices.Equal(asideOf("S"), []string{"2.blk"}) {
			t.Errorf("%s: at its second look the sets are %+v, and %q set aside, want the other one renewed, and it alone", name, got, asideOf("S"))
		}
	}
}

// SO IT IS WHERE SETS END AT THEIR LOOK, whose last blocks are copied then: that of the stream it is at is, and the next look copies the
// others, up to what they held at their own.
//
// Mutation: ask nowhere there; or note of each set before that is asked that it has ended.
func TestALookThatIsToEndEndsNoFurtherSet(t *testing.T) {
	t.Parallel()
	for name, look := range map[string]func(ctx context.Context, m *mender, own map[string]streamCopy, at time.Time){
		"a member is away": func(ctx context.Context, m *mender, own map[string]streamCopy, at time.Time) {
			hears(m, at, func(member string, said *report) {
				if member == "c" {
					said.at = noon
				}
			})
			m.ends.next()
			m.renews(ctx, own, at)
		},
		"its server has its streams switched off": func(ctx context.Context, m *mender, _ map[string]streamCopy, at time.Time) {
			m.w.ns = ownCopy{switchedOff}
			m.heard = at // So it asks nobody, whose answers would have another time.
			m.mend(ctx, at)
		},
		"it runs alone": func(ctx context.Context, m *mender, _ map[string]streamCopy, at time.Time) { m.looksAlone(ctx, at) },
	} {
		m, own, storeDir := twoWhole(t)
		copied := func(stream string) bool { return lastCopied(t, storeDir, stream) }
		at := noon.Add(settleAfter)
		look(toldToEnd{t.Context(), func() bool { return copied("R") }}, m, own, at)
		if !copied("R") || copied("S") {
			t.Errorf("%s: the last block of the stream it was at is copied %t, and that of the other one %t, want the first alone", name, copied("R"), copied("S"))
		}
		goesOn(t, filepath.Join(blocksAt(storeDir)("S"), "2.blk"), " and a removal")
		look(t.Context(), newMender(m.w), own, at.Add(relookEvery))
		if got := contentOf(t, filepath.Join(m.w.wholes.sets.Blocks("S"), "2.blk")); got != "two" {
			t.Errorf("%s: after the next loop's look the other one ends in %q, want what the copy had at its last look", name, got)
		}
	}
}

// THE LOOP HANDS EACH LOOK THE CONTEXT THAT IT ENDS BY ITSELF, or the look asks one that nobody ends. Here it is told to end in the middle
// of the look that would make the first set.
//
// Mutation: hand [mender.mend] another one, or have that hand another one to where the sets are renewed.
func TestALoopEndsTheLookItIsAt(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
		synctest.Test(t, func(t *testing.T) {
			w := wholeOnThree(t, storeDir)
			var asked atomic.Int32
			w.LeaveFree(func() (int64, error) { // Asked in the middle of a look, before any set is renewed.
				if asked.Add(1) == 2 && told {
					w.stopMending()
				}
				return 0, nil
			})
			defer func() { w.stopMending(); w.mending.Wait() }()
			w.mends(t.Context(), false)
			for asked.Load() < 2 {
				w.askEveryone() // As the watch does by itself, which doesn't run here.
				time.Sleep(relookEvery)
			}
			synctest.Wait()
		})
		if made := len(inside(t, filepath.Join(storeDir, lastwhole.Dir, "S", blocksDir))) > 0; made == told {
			t.Errorf("told to end in its look %t, it made a set %t", told, made)
		}
	}
}

// SO DOES THAT OF A NODE ALONE. Its first look ends every set, so both are renewed behind its back before the next one.
//
// Mutation: hand [mender.looksAlone] another one.
func TestALoopOfANodeAloneEndsTheLookItIsAt(t *testing.T) {
	t.Parallel()
	_, _, storeDir := twoWhole(t)
	synctest.Test(t, func(t *testing.T) {
		a := StartAlone(t.Context(), storeDir)
		defer a.Close()
		synctest.Wait()
		for _, stream := range []string{"R", "S"} {
			if !lastCopied(t, storeDir, stream) {
				t.Fatalf("premise: the first look left the last block of %s the server's own", stream)
			}
			kept := filepath.Join(a.w.wholes.sets.Blocks(stream), "2.blk")
			if err := errOf(os.Remove(kept), os.Link(filepath.Join(blocksAt(storeDir)(stream), "2.blk"), kept)); err != nil {
				t.Fatal(err)
			}
		}
		clear(a.w.wholes.settled)
		var asked atomic.Bool
		a.LeaveFree(func() (int64, error) { // As above. [Alone.Close] would end the loop before the look.
			asked.Store(true)
			a.stop()
			return 0, nil
		})
		synctest.Wait()
		if !asked.Load() {
			t.Fatal("premise: no look asked for the room")
		}
		for _, stream := range []string{"R", "S"} {
			if lastCopied(t, storeDir, stream) {
				t.Errorf("the look went on to %s though its loop was told to end", stream)
			}
		}
	})
}
