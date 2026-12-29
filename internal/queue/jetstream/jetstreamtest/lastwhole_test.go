package jetstreamtest

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// blocksUnder is the block files in the msgs directory under each of dirs, by name.
func blocksUnder(t *testing.T, dirs ...string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, dir := range dirs {
		names, _, err := lastwhole.BlocksIn(filepath.Join(dir, lastwhole.BlocksDir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		for _, name := range names {
			body, err := os.ReadFile(filepath.Join(dir, lastwhole.BlocksDir, name)) //nolint:gosec // the test's own directory
			if err != nil {
				t.Fatal(err)
			}
			out[name] = body
		}
	}
	return out
}

// lastWholeOf waits until a member keeps the blocks of its whole copy of stream, and is where.
func lastWholeOf(t *testing.T, c *Cluster, member int, stream string) string {
	t.Helper()
	dir := filepath.Join(c.Configs[member].StoreDir, lastwhole.Dir, stream)
	eventually(t, 3*time.Minute, fmt.Sprintf("member %d to keep the blocks of %s", member, stream), func() bool {
		return len(blocksUnder(t, dir)) > 0
	})
	return dir
}

// beginsAlike is whether every block of before is in now, which holds as much and may go on.
func beginsAlike(t *testing.T, when string, before, now map[string][]byte) {
	t.Helper()
	for name, held := range before {
		if got := now[name]; !bytes.HasPrefix(got, held) {
			t.Errorf("%s, %d bytes are kept of block %s, want the %d it had and what came after", when, len(got), name, len(held))
		}
	}
}

// WHAT A WHOLE COPY HELD OUTLASTS THE SHORT ONES' LEADER, which has the whole member drop it as that comes back. Then all copies are
// alike, no alarm stands, and what the server dropped is on that member's disk all the same, byte for byte, and in its report.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: give no block a second name; renew the names while a copy is short; or let go of whatever the server dropped.
func TestWhatAWholeCopyHeldOutlastsTheShortOnes(t *testing.T) {
	const bucket, stream, whole = "outlasting_claims", "KV_outlasting_claims", 0
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, whole)
	bucketOfClaims(t, api, bucket, 50)
	dir := lastWholeOf(t, c, whole, stream)
	for _, short := range []int{2, 1} {
		restartShort(t, c, api, short, stream)
	}
	held := blocksUnder(t, dir) // As of the last look that found every copy whole.
	store := c.Configs[whole].StoreDir
	c.StopMember(whole)
	_, left := memberAPI(t, c, 1)
	eventually(t, time.Minute, "the short ones to have a leader", func() bool {
		kv, err := left.KeyValue(t.Context(), bucket)
		if err != nil {
			return false
		}
		_, err = kv.Put(t.Context(), "goes", []byte("on"))
		return err == nil
	})
	kv, err := left.KeyValue(t.Context(), bucket)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 100 { // More than 8 MiB, past which their logs no longer hold what the one away missed.
		body := make([]byte, 100<<10)
		_, _ = rand.Read(body) // Nothing that a log could keep in less.
		if _, err := kv.Put(t.Context(), fmt.Sprint("busy", i%30), body); err != nil {
			t.Fatal(err)
		}
	}
	c.restartServer(t, whole)
	settle(t, c, left, whole, stream)
	if brokertest.HasBlock(t, store, stream, 1) {
		t.Fatal("premise: the whole member still has the block that the others lack")
	}

	says := c.Client(t, whole)
	eventually(t, 5*time.Minute, "every copy to be taken for whole, and the report to tell of what was set aside", func() bool {
		kept := says.LastWholeCopies()
		return kept.Streams == 1 && kept.Bytes >= int64(len(held["1.blk"])) && !kept.Goes.IsZero()
	})
	aside, err := filepath.Glob(filepath.Join(store, shortcopy.AsideDir, stream, "*"))
	if err != nil {
		t.Fatal(err)
	}
	beginsAlike(t, "with every copy as short", held, blocksUnder(t, append([]string{dir}, aside...)...))
	if short := says.ShortCopies(); len(short) > 0 {
		t.Errorf("the copies are alike, and the alarm says %+v", short)
	}
}

// A START COPIES WHAT ITS SERVER MAY CUT, and only then: a member that stopped with nothing in its raft log goes on with
// the very files, and one that crashed keeps what the last of them had, also when it crashes again.
//
// NOT PARALLEL, as the case above.
//
// Mutation: look for the raft log elsewhere, or call one with entries empty; or copy after every stop.
func TestAMemberKeepsItsLastWholeCopyThroughACrash(t *testing.T) {
	const bucket, stream, back = "crashing_claims", "KV_crashing_claims", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	kv := bucketOfClaims(t, api, bucket, 50)
	dir := lastWholeOf(t, c, back, stream)
	store := c.Configs[back].StoreDir
	// starts starts the member, and is how many names are of another file since.
	starts := func() (copied int) {
		t.Helper()
		were := map[string]os.FileInfo{}
		for name := range blocksUnder(t, dir) {
			info, err := os.Stat(filepath.Join(dir, lastwhole.BlocksDir, name))
			if err != nil {
				t.Fatal(err)
			}
			were[name] = info
		}
		c.restartServer(t, back)
		for name, was := range were {
			if is, err := os.Stat(filepath.Join(dir, lastwhole.BlocksDir, name)); err != nil || !os.SameFile(was, is) {
				copied++
			}
		}
		return copied
	}
	stopEmptied(t, c, api, back, stream)
	if n := starts(); n > 0 {
		t.Errorf("after a clean stop %d blocks are copied, want none", n)
	}
	settle(t, c, api, back, stream)
	c.StopMember(0) // From here on no look finds every copy, and none renews the names.
	held := blocksUnder(t, dir)
	_, api = memberAPI(t, c, back)
	for crash := range 2 {
		eventually(t, time.Minute, "a write", func() bool {
			_, err := kv.Put(t.Context(), "late", []byte("in the raft log"))
			if err != nil {
				if again, unread := api.KeyValue(t.Context(), bucket); unread == nil {
					kv = again
				}
			}
			return err == nil
		})
		settle(t, c, api, back, stream)
		left := store + ".crashed"
		storeAsItStands(t, store, left)
		c.StopMember(back)
		if err := errors.Join(os.RemoveAll(store), os.Rename(left, store)); err != nil {
			t.Fatal(err)
		}
		if n := starts(); (n > 0) != (crash == 0) {
			t.Errorf("crash %d has %d blocks copied, want the last ones by the first, and none by the next", crash+1, n)
		}
		beginsAlike(t, "after a crash", held, blocksUnder(t, dir))
		_, api = memberAPI(t, c, back)
		settle(t, c, api, back, stream)
	}
}

// storeAsItStands copies a member's store directory while its server runs, which is what a crash leaves: with the names that
// are the server's own files.
func storeAsItStands(t *testing.T, from, to string) {
	t.Helper()
	copies := func(root string) {
		err := filepath.WalkDir(filepath.Join(from, root), func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			at, err := filepath.Rel(from, path)
			if err != nil || d.IsDir() {
				return errors.Join(err, os.MkdirAll(filepath.Join(to, at), 0o700))
			}
			if stream, block, is := blockKept(at); is {
				live := filepath.Join("jetstream", "$G", "streams", stream, lastwhole.BlocksDir, block)
				kept, errKept := os.Stat(path)
				own, errOwn := os.Stat(filepath.Join(from, live))
				if errKept == nil && errOwn == nil && os.SameFile(kept, own) {
					return os.Link(filepath.Join(to, live), filepath.Join(to, at))
				}
			}
			body, err := os.ReadFile(path) //nolint:gosec // the test's own directory
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			info, unread := d.Info()
			if err = errors.Join(err, unread); err != nil {
				return err
			}
			return errors.Join(os.WriteFile(filepath.Join(to, at), body, 0o600), os.Chtimes(filepath.Join(to, at), info.ModTime(), info.ModTime()))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	copies("jetstream")
	copies(lastwhole.Dir)
}

// blockKept is the stream and the name of a block that a member keeps a second name of, at that place in its store directory.
func blockKept(at string) (stream, block string, is bool) {
	block = filepath.Base(at)
	msgs := filepath.Dir(at)
	of := filepath.Dir(msgs)
	return filepath.Base(of), block, filepath.Dir(of) == lastwhole.Dir && filepath.Base(msgs) == lastwhole.BlocksDir
}
