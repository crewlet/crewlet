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
			m.heard = at // So it asks nobody, whose answers would have another time.
			m.mend(t.Context(), at)
		},
		"so has that of one that refills nothing": func(m *mender, _ map[string]streamCopy, at time.Time) {
			m.w.ns = ownCopy{switchedOff}
			m.heard = at // So it asks nobody, whose answers would have another time.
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
	inDoubt(t, m)
	goesOn(t, filepath.Join(msgs, "2.blk"), " and a removal")
	if err := os.Remove(filepath.Join(msgs, "2.blk")); err != nil {
		t.Fatal(err)
	}
	next := noon.Add(lookEvery)
	looks(t, m, own, ledBy("c", "", next.Add(-time.Second)), next)
	aside, err := setAsideIn(storeDir, nil, never, next)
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
			m.heard = at // So it asks nobody, whose answers would have another time.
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
		left, err := setAsideIn(storeDir, nil, never, noon)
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

// AND FOR A COPY THAT HAS NO SET YET, as one that is filled for the first time: what it is still to be sent comes before any set.
//
// Mutation: leave it out; or count all that its leader holds, which the volume has already.
func TestASetLeavesRoomForACopyWithoutOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		here, leads uint64
		kept        bool
	}{
		"it has all": {here: 1 << 61, leads: 1 << 61, kept: true},
		"it is sent more than the volume has yet": {here: 6, leads: 1 << 61},
	} {
		m, own, _, _ := wholeSince(t, nil)
		of := func(member string, bytes uint64) streamCopy {
			return with(own["S"], func(x *streamCopy) {
				x.group, x.server, x.bytes, x.msgs, x.last = "T-1", member+"1", bytes, 200+bytes, 200+bytes
			})
		}
		own["T"] = of("a", c.here)
		looks(t, m, own, func(member string, said *report) {
			said.copies["T"] = with(of(member, c.leads), func(x *streamCopy) { x.leads = member == "b" })
		}, noon.Add(relookEvery))
		if got := len(inside(t, m.w.wholes.sets.Blocks("S"))) > 0; got != c.kept {
			t.Errorf("%s: the set of the other stream stays: %v, want %v", name, got, c.kept)
		}
	}
}

// A MESSAGE CAN GO WITHOUT ITS BLOCK, and the renewed set would show the block without it. So where nobody can tell why a copy has
// fewer than it had and was given, the blocks that may have held them are set aside as they were, and nobody is alarmed: it is one
// line in the log and counts in the report.
//
// Mutation: look at the blocks alone; take each value that a bucket replaced for missed; set a whole log aside for its first
// messages; set some aside where the same member led; or set the names aside with what the server wrote since.
func TestMessagesThatWentWithoutTheirBlockAreKept(t *testing.T) {
	t.Parallel()
	next := noon.Add(lookEvery)
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	bucket := func(c *streamCopy) { c.replaces, c.msgs = true, 40 }
	all := []string{"1.blk", "2.blk", "3.blk"}
	for name, c := range map[string]struct {
		is                func(c *streamCopy)
		msgs, first, last uint64
		by                string // Who leads the stream and its reader now.
		kept              []string
	}{
		"a mailbox, letters from its middle":         {is: mailbox, msgs: 192, first: 1, last: 200, by: "c", kept: all},
		"and new ones hide none of them":             {is: mailbox, msgs: 200, first: 1, last: 208, by: "c", kept: all},
		"but a count that is too high does":          {is: mailbox, msgs: 200, first: 1, last: 200, by: "c"},
		"a mailbox that the same members led":        {is: mailbox, msgs: 192, first: 1, last: 200, by: "b"},
		"a log, its first messages":                  {msgs: 192, first: 9, last: 200, by: "c", kept: []string{"1.blk"}},
		"a log, from its middle":                     {msgs: 192, first: 1, last: 200, by: "c", kept: all},
		"a bucket, values that others replaced":      {is: bucket, msgs: 40, first: 7, last: 230, by: "c"},
		"a bucket, a key":                            {is: bucket, msgs: 39, first: 7, last: 230, by: "c", kept: all},
		"a bucket, a key, and the same member leads": {is: bucket, msgs: 39, first: 7, last: 230, by: "b"},
	} {
		m, own, storeDir, msgs := wholeSince(t, c.is)
		if err := errors.Join(os.Rename(filepath.Join(msgs, "2.blk"), filepath.Join(msgs, "3.blk")), os.WriteFile(filepath.Join(msgs, "2.blk"), []byte("mid"), 0o600)); err != nil {
			t.Fatal(err)
		}
		looks(t, m, own, nil, next) // By now the set has three.
		inDoubt(t, m)
		goesOn(t, filepath.Join(msgs, "3.blk"), " and a removal")
		at := next.Add(lookEvery)
		now := func(x *streamCopy) { x.msgs, x.first, x.last = c.msgs, c.first, c.last }
		own["S"] = with(own["S"], now)
		m.ends = before(c.last)
		if m.w.ns = (reads{leaders: map[string]string{"r": "b"}}); c.by == "c" && own["S"].dropsOnAcks {
			m.w.ns = reads{leaders: map[string]string{"r": "c"}}
		}
		looks(t, m, own, func(member string, said *report) {
			said.copies = copies(with(said.copies["S"], func(x *streamCopy) {
				if now(x); c.by == "c" {
					x.ledSince = at.Add(-time.Second)
				}
			}), member == c.by)
		}, at)
		if of, _ := m.w.wholes.sets.Of("S"); !of.At.Equal(at) {
			t.Fatalf("%s: premise: the set is of %s, want it renewed at %s", name, of.At, at)
		}
		aside, err := setAsideIn(storeDir, nil, never, at)
		if err != nil || len(aside) != min(len(c.kept), 1) {
			t.Errorf("%s: set aside are %+v (%v), want %q", name, aside, err, c.kept)
			continue
		}
		if len(aside) == 0 {
			continue
		}
		dir := filepath.Join(aside[0].dir, blocksDir)
		if got := inside(t, dir); !slices.Equal(got, c.kept) || !aside[0].Gap {
			t.Errorf("%s: set aside is %q, as a gap %v, want %q", name, got, aside[0].Gap, c.kept)
		}
		if got := contentOf(t, filepath.Join(dir, "3.blk")); slices.Contains(c.kept, "3.blk") && got != "two" {
			t.Errorf("%s: its last block is %q, want it as at the look", name, got)
		}
		if got := m.w.Kept().Streams; got != 1 {
			t.Errorf("%s: the look that set it aside has %d streams in the report, want it at once", name, got)
		}
		if _, err := m.keep(t.Context(), own, at); err != nil {
			t.Fatal(err)
		}
		m.counts(at.Add(lookEvery))
		if kept, short := m.w.Kept(), m.w.Short(); kept.Streams != 1 || len(short)+len(m.w.SetAside()) > 0 {
			t.Errorf("%s: the report has %+v, and the alarm %+v", name, kept, short)
		}
	}
}

// gapOf sets blocks of stream S aside that its server has too, as of at.
func gapOf(t *testing.T, storeDir string, at time.Time, blocks ...string) *aside {
	t.Helper()
	a := known{Stream: "S", Group: "S-1"}.aside(storeDir, at)
	a.Outcome, a.Gap = outcomeUntold, true
	if err := a.fill(blocksAt(storeDir)("S"), blocks, ""); err != nil {
		t.Fatal(err)
	}
	return a
}

// WHAT IS KEPT OF MESSAGES THAT WENT WITHOUT THEIR BLOCK GOES BEFORE ANY SET where the volume lacks room, the oldest first, for it is
// the least likely to hold what somebody misses. It costs the size of its blocks while the server has them, like a set, and a
// file that another has too is nobody's twice.
//
// Mutation: give a set up first; give all of them up; count a block for each that names it; or owe them nothing between two counts.
func TestWhatWentWithoutItsBlockGivesWayFirst(t *testing.T) {
	t.Parallel()
	m, own, storeDir, msgs := wholeSince(t, nil)
	older, newer := gapOf(t, storeDir, noon, "1.blk", "2.blk"), gapOf(t, storeDir, noon.Add(time.Second), "1.blk")
	says := func(when string, want int64) {
		t.Helper()
		if got, err := KeptBeside(storeDir); err != nil || got != want {
			t.Errorf("%s, what gives way takes %d bytes (%v), want %d", when, got, err, want)
		}
	}
	says("while the server has all of it", 0)
	is, err := roomOn(storeDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := is.First()
	if err != nil {
		t.Fatal(err)
	}
	var owed []int64
	for _, gap := range gaps {
		owed = append(owed, gap.Owed)
	}
	if !slices.Equal(owed, []int64{6, 3}) {
		t.Errorf("the volume owes them %d, want the size of the blocks, the oldest first", owed)
	}
	if _, err := m.keep(t.Context(), own, noon.Add(lookEvery)); err != nil {
		t.Fatal(err)
	}
	if m.counts(noon.Add(lookEvery)); m.w.wholes.owes != 9 {
		t.Errorf("the looks until the next count go by %d bytes owed to them, want 9", m.w.wholes.owes)
	}
	if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
		t.Fatal(err)
	}
	says("once the server dropped a block that three name", 3)
	sets := m.w.wholes.sets
	if err := os.Remove(filepath.Join(sets.Blocks("S"), "1.blk")); err != nil { // As a renewal does.
		t.Fatal(err)
	}
	says("once the set names it no more", 3)
	there := func() (out []string) {
		for _, a := range []*aside{older, newer} {
			if _, err := os.Stat(a.dir); err == nil {
				out = append(out, filepath.Base(a.dir))
			}
		}
		return out
	}
	is.Leave = 100
	is.Free = is.Leave + 6 - 1 // The set and the older one each name a block of three bytes that the server has.
	if given, err := sets.GiveWay(is); err != nil || given.First != 1 || len(given.Streams) > 0 || !slices.Equal(there(), []string{filepath.Base(newer.dir)}) {
		t.Errorf("short of the room for one, %+v goes (%v), and %q stay, want the older one gone alone", given, err, there())
	}
	m.w.LeaveFree(func() (int64, error) { return 1 << 62, nil })
	looks(t, m, own, nil, noon.Add(2*lookEvery))
	if left := there(); len(left) > 0 || len(inside(t, sets.Blocks("S"))) > 0 {
		t.Errorf("with no room at all %q stay, and the set has %q", left, inside(t, sets.Blocks("S")))
	}
}

// AND IT OUTLASTS A START, whose server cuts blocks in place as it plays its log again, like the sets do.
//
// Mutation: leave its names to the server; or copy those of blocks that aren't the server's any more.
func TestWhatWentWithoutItsBlockOutlastsAStart(t *testing.T) {
	t.Parallel()
	_, _, storeDir, msgs := wholeSince(t, nil)
	a := gapOf(t, storeDir, noon, "1.blk", "2.blk")
	if err := os.Remove(filepath.Join(msgs, "2.blk")); err != nil {
		t.Fatal(err)
	}
	copiesBlocks(storeDir, 0) // Its raft log isn't there, so nobody knows what the server will cut.
	if err := os.Truncate(filepath.Join(msgs, "1.blk"), 1); err != nil {
		t.Fatal(err)
	}
	for block, want := range map[string]string{"1.blk": "one", "2.blk": "two"} {
		if got := contentOf(t, filepath.Join(a.dir, blocksDir, block)); got != want {
			t.Errorf("%s set aside is %q after a start, want %q", block, got, want)
		}
	}
}
