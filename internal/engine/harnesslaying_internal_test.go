package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// launchReads is the log a launch reads its set from: one file, stored.md, written
// again at each read of the set the first moves of them, and its instants.
type launchReads struct {
	moves     int
	fails     int   // which read of the set does, 0 for none
	unknown   error // answers the instants, or nil
	partial   bool  // the instants may miss a record
	sets      int
	asked     int
	writtenAt time.Time
}

func (r *launchReads) HarnessSet(_ context.Context, handle, harness string, _ statelog.Freshness) (
	executordomain.HarnessRead, error) {
	if r.sets++; r.sets == r.fails {
		return executordomain.HarnessRead{}, errNoNodeServes
	}
	set := executordomain.HarnessSet{Handle: handle, Harness: harness, Version: r.writtenAt.String(),
		Files: []executordomain.HarnessFile{{Handle: handle, Harness: harness, Path: "stored.md",
			Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest("stored"), Size: 6, KeptBytes: 6, Inline: true, Content: "stored",
			WrittenAt: r.writtenAt, Entries: []executordomain.HarnessEntry{{Turn: "t0"}}}}}
	if r.sets <= r.moves {
		r.writtenAt = r.writtenAt.Add(time.Second) // after this read, before the instants'
	}
	return executordomain.HarnessRead{Set: set, Complete: true}, nil
}

func (r *launchReads) HarnessInstants(ctx context.Context, _, _ string, _ statelog.Freshness) (
	executordomain.HarnessInstants, error) {
	r.asked++
	return executordomain.HarnessInstants{Version: r.writtenAt.String(),
		Files: map[string]time.Time{"stored.md": r.writtenAt}, Turns: map[string]time.Time{"t0": r.writtenAt},
		Complete: !r.partial}, errors.Join(r.unknown, ctx.Err())
}

// launch is what a launch of swe's hands its box, by path.
func (r *pendingRig) launch(reads *launchReads) map[string]string {
	r.t.Helper()
	reads.writtenAt = r.now.Add(-time.Hour)
	mem, err := r.beforeLaunch(r.t.Context(), "swe", "claude-code").memory(r.t.Context(), reads, r.seals, "swe",
		"claude-code", memoryWork{})
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range mem.Files {
		out[f.Path] = f.Content
	}
	return out
}

// under has this node hold the key id alone.
func (r *pendingRig) under(id string) {
	r.cipher = func() secrets.Cipher { return valueRing(r.t, id) }
}

// A LAUNCH IS GIVEN WHAT STILL WAITS, over the stored set and in the order it was
// taken, a later turn's change of an earlier one's file with it; each goes on
// waiting. What does not open is passed and the rest laid, whichever it is: one
// under a key this node lacks, a newer build's, one whose database is not held.
//
// Mutations, each red: lay nothing; stop at the first that does not open; lay the
// newest first; end what was laid.
func TestALaunchIsGivenWhatStillWaits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spoil func(r *pendingRig, c *sandbox.MemoryCapture) // the first of three
		want  []string
	}{
		"all open": {func(*pendingRig, *sandbox.MemoryCapture) {}, []string{"stored.md", "t1.md", "t2.md", "t3.md"}},
		"the first is under a key gone": {func(r *pendingRig, _ *sandbox.MemoryCapture) { r.under("k9") },
			[]string{"stored.md", "t2.md", "t3.md"}},
		"the first's database is not held": {func(_ *pendingRig, c *sandbox.MemoryCapture) {
			c.Changes = append(c.Changes, executorkeep.FileChange{Path: "db.sqlite", Kind: executorkeep.FileMemory,
				Format: executorkeep.WholeFile.Name(), Binary: true, Size: 4, Digest: executorkeep.FileDigest("lost"),
				Object: &executorkeep.SealedObject{ContentKey: "k1", Object: objstore.Object{
					Key: objstore.KeyAt(time.Now()), Hash: objstore.HashOf([]byte("lost")), Size: 4}}})
		}, []string{"stored.md", "t2.md", "t3.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			first, second, third := r.run("t1"), r.run("t2"), r.run("t3")
			third.Changes = append(third.Changes, second.Changes[0])
			base := executorkeep.FileBase{Digest: second.Changes[0].Digest}
			again := "the third's"
			third.Changes[1].Base, third.Changes[1].Captured = &base, &again
			third.Changes[1].Digest, third.Changes[1].Size = executorkeep.FileDigest(again), int64(len(again))
			c.spoil(r, &first)
			for _, capture := range []sandbox.MemoryCapture{first, second, third} {
				if err := r.file(t.Context(), r.writes.OpID(capture), capture); err != nil {
					t.Fatal(err)
				}
				r.under("k1")
			}
			if c.want[1] != "t1.md" {
				r.seals.unheld = true
			}
			reads := &launchReads{}
			given := r.launch(reads)
			paths := make([]string, 0, len(given))
			for path := range given {
				paths = append(paths, path)
			}
			slices.Sort(paths)
			if !slices.Equal(paths, c.want) || given["t2.md"] != again || given["stored.md"] != "stored" {
				t.Errorf("the box is given %v, want %v with t2.md as the third turn left it", given, c.want)
			}
			if len(r.heads()) != 3 {
				t.Errorf("%d wait after the launch, want all three", len(r.heads()))
			}
		})
	}
}

// WHERE NOTHING CAN BE LAID THE RUN STARTS FROM THE STORED SET, never from none: a
// data node that does not say when its files were changed, or may miss a record of
// it, a set written twice as it is read, or once and not read again, and no time left.
// Written once, both are read again and what waits is laid. A launch nothing waits
// for asks no instant.
//
// Mutations, each red: fail the launch with the instants, or with the set's second
// read; never read again; read again without end.
func TestALaunchThatCannotLayStartsFromTheStoredSet(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reads *launchReads
		late  bool
		idle  bool
		laid  bool
		sets  int
		asked int
	}{
		"nothing waits":               {reads: &launchReads{}, idle: true, sets: 1},
		"written once as it reads":    {reads: &launchReads{moves: 1}, laid: true, sets: 2, asked: 2},
		"written once, then not read": {reads: &launchReads{moves: 1, fails: 2}, sets: 2, asked: 1},
		"written twice as it reads":   {reads: &launchReads{moves: 2}, sets: 2, asked: 2},
		"an older data node":          {reads: &launchReads{unknown: errNoNodeServes}, sets: 1, asked: 1},
		"a record it cannot read":     {reads: &launchReads{partial: true}, sets: 1, asked: 1},
		"no time left":                {reads: &launchReads{}, late: true, sets: 1, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			if !c.idle {
				r.take(r.run("t1"))
			}
			c.reads.writtenAt = r.now.Add(-time.Hour)
			laying := r.beforeLaunch(t.Context(), "swe", "claude-code")
			if c.late {
				laying.until = time.Now().Add(-time.Second)
			}
			mem, err := laying.memory(t.Context(), c.reads, r.seals, "swe", "claude-code", memoryWork{})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"stored.md"}
			if c.laid {
				want = append(want, "t1.md")
			}
			var got []string
			for _, f := range mem.Files {
				got = append(got, f.Path)
			}
			if !slices.Equal(got, want) || c.reads.sets != c.sets || c.reads.asked != c.asked {
				t.Errorf("the box is given %v after %d reads of the set and %d of its instants, want %v after %d and %d",
					got, c.reads.sets, c.reads.asked, want, c.sets, c.asked)
			}
		})
	}
}

// ONE PAST THE LEDGER'S HORIZON IS NOT LAID, since it never will be applied, and a
// newer build's is passed. Mutation: lay every one that opens.
func TestWhatWillNotBeAppliedIsNotLaid(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	r.now = r.now.Add(statelog.MintHorizon + time.Hour)
	r.take(r.run("t2"))
	laying := r.beforeLaunch(t.Context(), "swe", "claude-code")
	if len(laying.captures) != 1 || laying.captures[0].turn.Provenance.Turn != "t2" {
		t.Errorf("a launch would lay %+v, want the second alone", laying.captures)
	}
	newer := r.heads()[0]
	newer.V = coord.HarnessPendingVersion + 1
	if err := opensHere(r.cipher(), newer); !errors.Is(err, errPendingNotHere) {
		t.Errorf("a newer build's opens here: %v", err)
	}
}

// WHAT THE DRAIN BEFORE IT ENDED A LAUNCH NEVER LAYS, though it stays filed until its
// run is told: the set has it, and what a person deleted of it since stays deleted.
// Mutation: lay whatever is filed.
func TestWhatItsDrainEndedALaunchDoesNotLay(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	for _, c := range []struct{ turn, key string }{{"t1", "k1"}, {"t2", "k9"}, {"t3", "k1"}} {
		r.under(c.key)
		capture := r.run(c.turn)
		if err := r.file(t.Context(), r.writes.OpID(capture), capture); err != nil {
			t.Fatal(err)
		}
	}
	r.under("k1")
	given := r.launch(&launchReads{})
	if _, laid := given["t3.md"]; len(r.log.ops) != 1 || len(r.heads()) != 3 || !laid || len(given) != 2 {
		t.Errorf("%d applied and %d wait, and the box is given %v, want one, three, and stored.md with t3.md alone",
			len(r.log.ops), len(r.heads()), given)
	}
}

// listsTimes answers the first n listings of what waits, and then none.
type listsTimes struct {
	coord.HarnessPendings
	n int
}

func (s *listsTimes) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	if s.n--; s.n < 0 {
		return coord.HarnessPendingListing{}, errors.New("no store answers")
	}
	return s.HarnessPendings.ListHarnessPending(ctx, handle)
}

// A LAUNCH SAYS WHAT IT LAID AND NO MORE: a capture left out whole is not laid, the
// files left out of another are counted, and where what waits could not be listed no
// count of it is given.
//
// Mutations, each red: count whatever was tried as laid; count what the take itself
// left out; count a failed listing as one.
func TestALaunchSaysWhatItLaid(t *testing.T) {
	stale := func(c *sandbox.MemoryCapture) {
		mine, base := "mine", executorkeep.FileBase{Digest: executorkeep.FileDigest("another's")}
		c.Changes = append(c.Changes, executorkeep.FileChange{Path: "stored.md", Kind: executorkeep.FileMemory,
			Format: executorkeep.WholeFile.Name(), Base: &base, Captured: &mine, Size: int64(len(mine)),
			Digest: executorkeep.FileDigest(mine)})
		c.LeftOut.AddSized("large.md", executorkeep.LeftTooLarge, 1<<30)
	}
	for name, c := range map[string]struct {
		capture func(*sandbox.MemoryCapture)
		lists   int
		msg     string
		want    map[string]any
	}{
		"laid whole": {func(*sandbox.MemoryCapture) {}, 9, "harness_memory_laid",
			map[string]any{"laid": 1.0, "files_left_out": 0.0, "not_laid": 0.0}},
		"a file left out": {stale, 9, "harness_memory_laid",
			map[string]any{"laid": 1.0, "files_left_out": 1.0, "not_laid": 0.0}},
		"every file left out": {func(c *sandbox.MemoryCapture) {
			c.Changes = nil
			stale(c)
		}, 9, "harness_memory_not_all_laid", map[string]any{"laid": 0.0, "files_left_out": 0.0, "not_laid": 1.0}},
		"not listed": {func(*sandbox.MemoryCapture) {}, 1, "harness_memory_not_all_laid",
			map[string]any{"laid": 0.0, "files_left_out": 0.0, "not_laid": nil}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			capture := r.run("t1")
			c.capture(&capture)
			if err := r.file(t.Context(), r.writes.OpID(capture), capture); err != nil {
				t.Fatal(err)
			}
			r.store = &listsTimes{r.store, c.lists}
			logs := captureLogs(t)
			r.launch(&launchReads{})
			var said []map[string]any
			for _, line := range logs.records(t) {
				if line["msg"] == "harness_memory_laid" || line["msg"] == "harness_memory_not_all_laid" {
					said = append(said, line)
				}
			}
			if len(said) != 1 || said[0]["msg"] != c.msg {
				t.Fatalf("the launch said %v, want one %s", said, c.msg)
			}
			for key, want := range c.want {
				if said[0][key] != want {
					t.Errorf("it says %s=%v, want %v", key, said[0][key], want)
				}
			}
		})
	}
}
