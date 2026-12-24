package cache_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/objstore"
)

// damagedAs fails t unless the copies c knows are damaged are want, each its
// repository's name and why no repair ended it.
func damagedAs(t *testing.T, c *cache.Cache, when string, want ...string) {
	t.Helper()
	got := []string{}
	for _, d := range c.DamagedCopies() {
		got = append(got, d.Name+" "+string(d.Why))
		if d.Repairing {
			t.Errorf("%s: %s is said to be repaired now, with no round running", when, d.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s the copies known to be damaged are %q, want %q", when, got, want)
	}
}

// failing has every open of the store answer err, nil opening them again.
func (o *countingObjects) failing(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fail = nil
	if err != nil {
		o.fail = func(context.Context, objstore.Key) error { return err }
	}
}

// DAMAGE NO REPAIR ENDED IS SAID, WITH WHY, UNTIL A CHECK SEES THE COPY WHOLE.
// A copy whose pack is gone from its disk is rebuilt, and the rebuild fails for
// what the object store answers. The copy keeps serving, no request asks a
// rebuild of it again for up to a day, and it says so with that answer. Nothing
// else is known against a second copy beside it. Once the store has the pack, a
// check that repairs ends it.
//
// Mutations: record nothing where a rebuild fails; tell every failure as one;
// keep what was recorded past a check that saw the copy whole.
func TestDamageNoRepairEndedIsSaidWithWhy(t *testing.T) {
	t.Parallel()
	down := errors.New("the object store is down")
	for name, tc := range map[string]struct {
		// spoil makes the store answer as the case says for row, whose
		// bytes were stored, and restore undoes it.
		spoil, restore func(t *testing.T, w *syncWorld, row gitlet.PackRow)
		why            cache.Unrepaired
	}{
		"the store is down": {
			func(_ *testing.T, w *syncWorld, _ gitlet.PackRow) { w.objects.failing(down) },
			func(_ *testing.T, w *syncWorld, _ gitlet.PackRow) { w.objects.failing(nil) },
			cache.UnrepairedStoreUnread,
		},
		"the store lost the pack": {
			func(t *testing.T, w *syncWorld, row gitlet.PackRow) {
				if err := w.store.Delete(t.Context(), row.Object); err != nil {
					t.Fatal(err)
				}
			},
			func(t *testing.T, w *syncWorld, row gitlet.PackRow) {
				if _, err := w.store.PutMinted(t.Context(), row.Object, bytes.NewReader(w.bundle(row.GitChecksum).Bytes),
					row.Size, objstore.PutMeta{ContentType: gitlet.BundleContentType}); err != nil {
					t.Fatal(err)
				}
			},
			cache.UnrepairedPackMissing,
		},
		"the store holds the pack damaged": {
			func(_ *testing.T, w *syncWorld, row gitlet.PackRow) {
				w.mem.Corrupt(row.Object.Name(), bytes.Repeat([]byte{0xff}, int(row.Size)))
			},
			func(_ *testing.T, w *syncWorld, row gitlet.PackRow) {
				w.mem.Corrupt(row.Object.Name(), w.bundle(row.GitChecksum).Bytes)
			},
			cache.UnrepairedPackDamaged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newSyncWorld(t, onMemory)
			repo, other := w.repo(t, 1), w.repo(t, 2)
			_, row := w.push(t, repo, "refs/heads/main", nil)
			w.push(t, other, "refs/heads/main", nil)
			c := w.open(t)
			s := w.sync(t, c, repo)
			defer s.Release()
			w.sync(t, c, other).Release()
			damagedAs(t, c, "over two whole copies")

			for _, ext := range []string{".pack", ".idx", ".rev"} {
				if err := os.Remove(filepath.Join(s.Dir, "objects", "pack", "pack-"+row.GitChecksum+ext)); err != nil {
					t.Fatal(err)
				}
			}
			tc.spoil(t, w, row)
			if _, err := cache.RebuildWhole(t.Context(), c, s, cache.Failure{Reason: cache.RebuildMissing}); err == nil {
				t.Fatal("a rebuild over a pack the store does not hand over succeeded")
			}
			damagedAs(t, c, "once the rebuild failed", "repo-1 "+string(tc.why))
			if _, err := cache.RebuildWhole(t.Context(), c, s, cache.Failure{Reason: cache.RebuildMissing}); !errors.Is(err, cache.ErrRebuildRefused) {
				t.Fatalf("a rebuild straight after the failed one = %v, want ErrRebuildRefused", err)
			}
			damagedAs(t, c, "once another was refused", "repo-1 "+string(tc.why))
			if _, err := verify(t.Context(), c, repo, true); err == nil {
				t.Fatal("a check repaired the copy from a store that does not hand its pack over")
			}
			damagedAs(t, c, "once an asked repair failed too", "repo-1 "+string(tc.why))

			tc.restore(t, w, row)
			if r, err := verify(t.Context(), c, repo, true); err != nil || !r.Rebuilt || len(r.Problems) != 0 {
				t.Fatalf("a check that repairs, with the pack in the store again = %+v, %v; want a clean rebuild", r, err)
			}
			damagedAs(t, c, "once the copy was repaired")
		})
	}
}

// A REBUILD THAT ENDED NOTHING IS SAID AS THAT, FROM THE FIRST REQUEST REFUSED
// ANOTHER. The rebuild itself succeeded, so nothing is known against its product
// until git fails in it again; the request that says so is refused a second one,
// and the copy stands damaged. A push into it, which repairs nothing, changes
// that no more than time does; a check that finds it whole ends it.
//
// Mutations: record nothing at a refusal; end it at the next round; end it only
// after a check that repaired something.
func TestARebuildThatEndedNothingIsSaidFromTheFirstRefusal(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t)
	first := w.sync(t, c, repo)
	second, err := c.Rebuild(t.Context(), first, cache.Failure{Reason: cache.RebuildCorrupt})
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	defer second.Release()
	first.Release()
	damagedAs(t, c, "after a rebuild nothing has failed in since")
	if _, err := c.Rebuild(t.Context(), second, cache.Failure{Reason: cache.RebuildCorrupt}); !errors.Is(err, cache.ErrRebuildRefused) {
		t.Fatalf("a rebuild of what the last one read = %v, want ErrRebuildRefused", err)
	}
	damagedAs(t, c, "once git failed in the rebuilt copy", "repo-1 rebuilt")
	w.push(t, repo, "refs/heads/main", nil)
	w.sync(t, c, repo).Release()
	damagedAs(t, c, "after a push into it", "repo-1 rebuilt")
	if r, err := verify(t.Context(), c, repo, false); err != nil || len(r.Problems) != 0 {
		t.Fatalf("a check of the copy = %+v, %v; want it whole", r, err)
	}
	damagedAs(t, c, "once a check saw it whole")
}

// WHAT A CHECK FOUND AND WAS NOT ASKED TO REPAIR STANDS, AND A SWAP CARRIES IT.
// The files a compaction keeps are linked into the next incarnation as the same
// inodes, the damaged one among them. A copy too large for this node to check is
// known by that instead once a repair was asked, since it is what stops the
// repair now; the node's memory alone says nothing of a copy that is whole.
//
// Mutations: record nothing of a check that repairs nothing; carry nothing over
// the swap; say it of a whole copy the memory refuses; record nothing where the
// memory refuses a repair it had admitted.
func TestWhatACheckLeftStandsAcrossASwap(t *testing.T) {
	t.Parallel()
	k := newCompactable(t, true)
	w, c, repo := k.w, k.c, k.repo
	fsck := cache.FsckCharge(c, repo)
	cache.SetMaintenanceBudget(c, fsck-1)
	if _, err := verify(t.Context(), c, repo, true); !errors.Is(err, cache.ErrNoMemory) {
		t.Fatalf("a check on a budget a byte short of it = %v, want ErrNoMemory", err)
	}
	damagedAs(t, c, "of a whole copy this node's memory cannot check")
	cache.SetMaintenanceBudget(c, 1<<40)

	kept := k.rows[len(k.rows)-1]
	damage(t, filepath.Join(w.dir(t, c, repo), "objects", "pack", "pack-"+kept.GitChecksum+".pack"), 28,
		[]byte{0xff, 0xff, 0xff, 0xff})
	if r, err := verify(t.Context(), c, repo, false); err != nil || len(r.Problems) == 0 {
		t.Fatalf("a check of the damaged copy = %+v, %v; want what it found", r, err)
	}
	name := c.DamagedCopies()[0].Name
	damagedAs(t, c, "after a check that repairs nothing", name+" checked")
	was := w.dir(t, c, repo)
	k.compact(t)
	w.sync(t, c, repo).Release()
	if now := w.dir(t, c, repo); now == was {
		t.Fatalf("the round answered the incarnation a reader holds, %s: no swap", now)
	}
	damagedAs(t, c, "after a swap that linked the damaged pack", name+" checked")

	// The memory refuses a repair as it is admitted, and again once its sync has
	// told what there is to check.
	cache.SetMaintenanceBudget(c, 1)
	if _, err := verify(t.Context(), c, repo, true); !errors.Is(err, cache.ErrNoMemory) {
		t.Fatalf("a repair on a budget of a byte = %v, want ErrNoMemory", err)
	}
	damagedAs(t, c, "once this node's memory refused the repair", name+" no_memory")
	cache.SetMaintenanceBudget(c, 1<<40)
	if _, err := verify(t.Context(), c, repo, false); err != nil {
		t.Fatal(err)
	}
	damagedAs(t, c, "after another check that repairs nothing", name+" checked")
	v, err := c.AdmitVerify(repo)
	if err != nil {
		t.Fatal(err)
	}
	cache.SetMaintenanceBudget(c, 1)
	_, err = v.Run(t.Context(), cache.VerifyRun{Repair: true})
	v.Release()
	if !errors.Is(err, cache.ErrNoMemory) {
		t.Fatalf("a repair whose budget fell to a byte once it was admitted = %v, want ErrNoMemory", err)
	}
	damagedAs(t, c, "once this node's memory refused a repair it had admitted", name+" no_memory")
}

// A REPAIR CUT SHORT IS SAID TO HAVE FAILED, never to be a check nobody asked to
// repair anything: the check it begins with found the damage and ended before
// anything was repaired, as one past its bound over a large repository does.
//
// Mutation: tell what every first check left alike.
func TestARepairCutShortIsSaidToHaveFailed(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	repo := w.repo(t, 1)
	_, row := w.push(t, repo, "refs/heads/main", nil)
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	c := w.open(t, func(o *cache.Options) { cache.BeforeVerifyFsck(o, func(string) { cut() }) })
	w.sync(t, c, repo).Release()
	damage(t, filepath.Join(w.dir(t, c, repo), "objects", "pack", "pack-"+row.GitChecksum+".pack"), 28,
		[]byte{0xff, 0xff, 0xff, 0xff})
	if r, err := verify(ctx, c, repo, true); !errors.Is(err, context.Canceled) || len(r.Problems) == 0 {
		t.Fatalf("a repair cut short once its check had read the packs = %+v, %v; want what it found and the cut", r, err)
	}
	damagedAs(t, c, "once the repair was cut short", "repo-1 failed")
}

// A DAMAGED PACK THE STORE DID NOT HAND OVER STANDS UNTIL IT IS INSTALLED, and a
// repair written into the copy ends what was found before it: what was wrong may
// have been what it replaced, and git's next failure says so again.
//
// Mutations: read only what a rebuild or a check recorded; let a repair written
// since end nothing.
func TestAPackHeldOffStandsUntilItIsInstalled(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	h := w.measured(t)
	c := w.open(t, clk.on)
	s := w.sync(t, c, h.repo)
	gittest.DamageInPlace(t, s.Dir, gittest.RevTrailer, h.commits[3])
	if r, err := verify(t.Context(), c, h.repo, false); err != nil || len(r.Problems) == 0 {
		t.Fatalf("a check of the damaged copy = %+v, %v; want what it found", r, err)
	}
	name := c.DamagedCopies()[0].Name
	damagedAs(t, c, "after a check that repairs nothing", name+" checked")

	w.objects.failing(errors.New("the object store is down"))
	cache.Report(c, gitproc.Ran{Dir: s.Dir, Result: gitproc.Result{Crashed: true}})
	s.Release()
	if done := cache.ScrubPass(c); len(done) != 1 {
		t.Fatalf("the crash's scrub ran for %v", done)
	}
	eventually(t, "the refused download", func() bool { return cache.HeldOff(c, h.repo) })
	w.objects.failing(nil)
	clk.Add(cache.RebuildCooldown)
	w.sync(t, c, h.repo).Release()
	eventually(t, "the pack installed again", func() bool {
		return cache.Settled(c, h.repo) && len(cache.Findings(c, h.repo)) == 0
	})
	damagedAs(t, c, "once the pack was installed again")

	// Found again and held off, with nothing a check or a rebuild recorded.
	again := w.sync(t, c, h.repo)
	gittest.DamageInPlace(t, again.Dir, gittest.RevTrailer, h.commits[3])
	w.objects.failing(errors.New("the object store is down"))
	cache.Report(c, gitproc.Ran{Dir: again.Dir, Result: gitproc.Result{Crashed: true}})
	again.Release()
	clk.Add(cache.ScrubCooldown)
	cache.ScrubPass(c)
	eventually(t, "the download refused again", func() bool { return cache.HeldOff(c, h.repo) })
	damagedAs(t, c, "while the store does not hand the pack over", name+" store_unread")
}

// EVERY REASON IS SAID IN WORDS OF ITS OWN: an alarm that gave two of them one
// sentence would tell a person, and the Advisor's model, less than the node knows.
//
// Mutation: declare a reason and give it no sentence.
func TestEveryUnrepairedReasonIsSaidInItsOwnWords(t *testing.T) {
	t.Parallel()
	said := map[string]cache.Unrepaired{}
	for _, u := range cache.UnrepairedReasons {
		words := u.Said()
		if other, taken := said[words]; taken || words == "" || !u.Valid() {
			t.Errorf("%s is said as %q, as %s is (valid: %t)", u, words, other, u.Valid())
		}
		said[words] = u
	}
	if cache.Unrepaired("some_day").Valid() {
		t.Error("a reason this build does not know is valid")
	}
}
