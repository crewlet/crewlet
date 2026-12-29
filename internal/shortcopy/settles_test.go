package shortcopy

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
)

// goesOn has the server write text behind the block at path, as it does the last one.
func goesOn(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteString(text)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
}

func contentOf(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // the test's own directory
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return string(body)
}

// A SET THAT IS RENEWED NO LONGER ENDS AT ITS LOOK: the server goes on writing its last block, and notes there what a short leader
// has it drop. One look that finds no whole group copies nothing, for the counts of a mailbox differ for a moment all the time.
//
// Mutation: end no set; end one at each look that doesn't renew it; end none while the server tells of no stream; take the end
// from the file of now; keep the copy once the set is renewed; or end a set only once.
func TestASetThatIsRenewedNoLongerEndsAtItsLook(t *testing.T) {
	t.Parallel()
	away := func(m *mender, own map[string]streamCopy, at time.Time) {
		hears(m, at, func(member string, said *report) {
			if member == "c" {
				said.at = noon
			}
		})
		m.ends.next()
		m.renews(t.Context(), own, at)
	}
	for name, look := range map[string]func(m *mender, own map[string]streamCopy, at time.Time){
		"a member is away": away,
		"its server has its streams switched off": func(m *mender, _ map[string]streamCopy, at time.Time) {
			m.w.ns = ownCopy{switchedOff}
			m.mend(t.Context(), at)
		},
		"so has that of one that refills nothing": func(m *mender, _ map[string]streamCopy, at time.Time) {
			m.w.ns = ownCopy{switchedOff}
			m.tidies(t.Context(), at)
		},
	} {
		m, own, _, msgs := wholeSince(t, nil)
		last := filepath.Join(msgs, "2.blk")
		kept := filepath.Join(m.w.wholes.sets.Blocks("S"), "2.blk")
		goesOn(t, last, " and a removal")
		look(m, own, noon.Add(lookEvery))
		if got := contentOf(t, kept); got != "two and a removal" {
			t.Errorf("%s: a minute on the set's last block is %q, want the server's own", name, got)
		}
		look(m, own, noon.Add(2*lookEvery))
		goesOn(t, last, ", and more")
		look(m, own, noon.Add(3*lookEvery))
		if got := contentOf(t, kept); got != "two" {
			t.Errorf("%s: the set ends in %q, want what the copy had at the look", name, got)
		}
		if got := m.w.Kept(); got.Streams != 1 || got.Bytes != 3 {
			t.Errorf("%s: the report has %+v, want the copy in it", name, got)
		}
	}
	m, own, _, msgs := wholeSince(t, nil)
	away(m, own, noon.Add(2*lookEvery))
	at := noon.Add(3 * lookEvery)
	hears(m, at, nil)
	m.ends.next()
	m.renews(t.Context(), own, at)
	live, errLive := os.Stat(filepath.Join(msgs, "2.blk"))
	kept, errKept := os.Stat(filepath.Join(m.w.wholes.sets.Blocks("S"), "2.blk"))
	if errLive != nil || errKept != nil || !os.SameFile(live, kept) {
		t.Errorf("whole again, the set still has a copy of its last block (%v, %v)", errLive, errKept)
	}
	goesOn(t, filepath.Join(msgs, "2.blk"), " and a removal")
	away(m, own, at.Add(2*lookEvery))
	if got := contentOf(t, filepath.Join(m.w.wholes.sets.Blocks("S"), "2.blk")); got != "two" {
		t.Errorf("a member that is away once more leaves the set ending in %q, want what the copy had at the last look", got)
	}
}

// WHAT IS SET ASIDE ENDS AT THE LOOK TOO, where the server wrote on in the last block and dropped it before anybody looked again.
//
// Mutation: set the kept names aside as they are.
func TestWhatIsSetAsideEndsAtTheLook(t *testing.T) {
	t.Parallel()
	m, own, storeDir, msgs := wholeSince(t, nil)
	goesOn(t, filepath.Join(msgs, "2.blk"), " and a removal")
	if err := os.Remove(filepath.Join(msgs, "2.blk")); err != nil {
		t.Fatal(err)
	}
	next := noon.Add(lookEvery)
	looks(t, m, own, ledBy("c", "", next.Add(-time.Second)), next)
	aside, err := setAsideIn(storeDir, never, next)
	if err != nil || len(aside) != 1 {
		t.Fatalf("set aside are %+v (%v), want the block that another leader had the server drop", aside, err)
	}
	if got := contentOf(t, filepath.Join(aside[0].dir, blocksDir, "2.blk")); got != "two" {
		t.Errorf("the last block is set aside as %q, want what the copy had at the look", got)
	}
}

// SETS GIVE WAY WHATEVER IS KNOWN OF THE COPIES, for what others lack of the volume is told by the files alone, and none is made
// where there is no room for it. One that went is made again once there is, no sooner than a refill that lacked room is tried
// again.
//
// Mutation: weigh the room only at a look that the server answers, or only once it dropped a block; make a set before that; or
// make it again at the next look.
func TestSetsGiveWayAtEveryLook(t *testing.T) {
	t.Parallel()
	needs := func(m *mender, bytes int64) { m.w.LeaveFree(func() (int64, error) { return bytes, nil }) }
	whole := func(m *mender, own map[string]streamCopy, at time.Time) {
		hears(m, at, nil)
		m.ends.next()
		m.renews(t.Context(), own, at)
	}
	for name, look := range map[string]func(m *mender, own map[string]streamCopy, at time.Time){
		"every copy is whole": whole,
		"a member is away": func(m *mender, own map[string]streamCopy, at time.Time) {
			m.ends.next()
			m.renews(t.Context(), own, at)
		},
		"its server has its streams switched off": func(m *mender, _ map[string]streamCopy, at time.Time) {
			was := m.w.ns
			m.w.ns = ownCopy{switchedOff}
			m.mend(t.Context(), at)
			m.w.ns = was
		},
	} {
		m, own, _, _ := wholeSince(t, nil)
		needs(m, 1<<62)
		at := noon.Add(lookEvery)
		look(m, own, at)
		if got := inside(t, m.w.wholes.sets.Blocks("S")); len(got) > 0 || m.w.Kept().GivenUp != 1 {
			t.Errorf("%s: with no room for others the set has %q, and the report %+v", name, got, m.w.Kept())
		}
		needs(m, 0)
		for _, again := range []struct {
			after time.Duration
			has   bool
		}{{againAfter - relookEvery, false}, {againAfter, true}} {
			whole(m, own, at.Add(again.after-relookEvery)) // The look before, which the counts are held against.
			whole(m, own, at.Add(again.after))
			if got := inside(t, m.w.wholes.sets.Blocks("S")); slices.Equal(got, []string{"1.blk", "2.blk"}) != again.has {
				t.Errorf("%s: with room again, %s later the set has %q, want it made: %v", name, again.after, got, again.has)
			}
		}
	}
}

// A START GIVES ITS SERVER THE ROOM that the sets take, and what was set aside of blocks that nobody can tell why they went.
//
// Mutation: leave either for the first look; or take the old blocks of a refilled copy too, which only a person may.
func TestAStartLeavesOthersTheirRoom(t *testing.T) {
	t.Parallel()
	m, _, storeDir, _ := wholeSince(t, nil)
	for stream, became := range map[string]outcome{"S": outcomeUntold, "T": outcomeWhole} {
		asideAs(t, storeDir, stream, became, nil)
	}
	for _, c := range []struct {
		leave int64
		sets  []string
		aside int
	}{{0, []string{"1.blk", "2.blk"}, 2}, {1 << 62, nil, 1}} {
		copiesBlocks(storeDir, c.leave)
		left, err := setAsideIn(storeDir, never, noon)
		if got := inside(t, m.w.wholes.sets.Blocks("S")); err != nil || !slices.Equal(got, c.sets) || len(left) != c.aside {
			t.Errorf("where others need %d bytes a start leaves the set %q, and %+v aside (%v), want %q and %d", c.leave, got, left, err, c.sets, c.aside)
		}
		if len(left) == 1 && left[0].Stream != "T" {
			t.Errorf("left aside is what nobody can tell of, not the old blocks of %q", "T")
		}
	}
}

// NO SET OF A STREAM THAT NOBODY ELSE HAS A COPY OF is weighed, as none is made.
//
// Mutation: weigh every whole copy.
func TestOnlySetsThatAreMadeAreWeighed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		is   wholeCopy
		want bool
	}{
		"held by three":         {is: wholeCopy{held: true, members: []peerID{"a", "b", "c"}}, want: true},
		"held by this one only": {is: wholeCopy{held: true, members: []peerID{"a"}}},
		"held by others":        {is: wholeCopy{members: []peerID{"b", "c"}}},
	} {
		storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one"})
		m := menderOf(recordOf("a"), storeDir)
		m.w.wholes.open(storeDir)
		m.w.LeaveFree(func() (int64, error) { return 1 << 62, nil })
		all := map[string]wholeCopy{"S": c.is}
		if err := m.makesRoom(all, nil, noon); err != nil {
			t.Fatal(err)
		}
		if _, left := all["S"]; left == c.want {
			t.Errorf("%s: with no room the set is still to be made: %v, want it weighed: %v", name, left, c.want)
		}
	}
}

// THAT THERE IS NO ROOM IS SAID ONCE for a stream, though its set is tried again every ten minutes: a small volume would fill the
// log with it.
//
// Mutation: say it at every try; or at none.
//
//nolint:paralleltest // It reads the log, which is one for the whole process.
func TestThatASetHasNoRoomIsSaidOnce(t *testing.T) {
	lines := &logLines{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	m, own, _, _ := wholeSince(t, nil)
	m.w.LeaveFree(func() (int64, error) { return 1 << 62, nil })
	for try := range 3 {
		at := noon.Add(lookEvery + time.Duration(try)*againAfter)
		for _, look := range []time.Time{at.Add(-relookEvery), at} { // The one before is what the counts are held against.
			hears(m, look, nil)
			m.ends.next()
			m.renews(t.Context(), own, look)
		}
	}
	if said := strings.Count(lines.buf.String(), `"whole_copies_given_up"`); said != 1 {
		t.Errorf("three tries say %d times that the set has no room, want once", said)
	}
}

// A SET LEAVES ROOM FOR WHAT ITS STREAM GREW BY while this member was away: the server is sent that whole, sooner than the next look.
//
// Mutation: go by what the copy held at the last look alone.
func TestASetLeavesRoomForWhatTheLeaderHolds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		bytes uint64
		kept  bool
	}{"as much as here": {bytes: 6, kept: true}, "more than the volume has": {bytes: 1 << 62}} {
		m, own, _, _ := wholeSince(t, nil)
		looks(t, m, own, func(member string, said *report) {
			said.copies = copies(with(said.copies["S"], func(x *streamCopy) { x.msgs, x.bytes = 200+c.bytes, c.bytes }), member == "b")
		}, noon.Add(lookEvery))
		if got := len(inside(t, m.w.wholes.sets.Blocks("S"))) > 0; got != c.kept {
			t.Errorf("%s: the leader holds %d bytes, and the set stays: %v, want %v", name, c.bytes, got, c.kept)
		}
	}
}
