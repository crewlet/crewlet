package jetstreamtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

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
		if _, err := kv.Put(t.Context(), fmt.Sprint("busy", i%30), incompressible(100<<10)); err != nil {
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

// WHAT A STREAM WAS EMPTIED OF IS KEPT ON NO MEMBER, though its leader crashed just before and another one has led since, after which nothing else
// that goes is accounted for: on those that run at the next look, whoever is away, and on the one that is back once its copy has let go too.
//
// NOT PARALLEL, as the cases above.
//
// Mutation: judge what the stream let go of as any other loss; or keep it for as long as a member is away.
func TestWhatAStreamWasEmptiedOfIsKeptOnNoMember(t *testing.T) {
	const bucket, stream = "emptied_claims", "KV_emptied_claims"
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	bucketOfClaims(t, api, bucket, 50)
	for member := range c.Configs {
		lastWholeOf(t, c, member, stream)
	}
	// keeps is how many bytes the member has of the stream beside its server's own files, or would have once that one lets go of them.
	keeps := func(member int) (bytes int64) {
		t.Helper()
		for _, dir := range []string{filepath.Join(lastwhole.Dir, stream), filepath.Join(shortcopy.AsideDir, stream, "*")} {
			files, err := filepath.Glob(filepath.Join(c.Configs[member].StoreDir, dir, lastwhole.BlocksDir, "*"))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				if info, err := os.Stat(file); err == nil { // Else it has just gone.
					bytes += info.Size()
				}
			}
		}
		return bytes
	}
	const little = 1 << 20 // The bucket holds some nine times as much.
	away := slices.IndexFunc(c.Servers, func(srv *js.Server) bool { return srv.LeadsStream(stream) })
	if away < 0 || keeps(away) < little {
		t.Fatalf("premise: member %d leads the stream, and keeps its whole copy", away)
	}
	crashes(t, c, away)
	left := []int{(away + 1) % 3, (away + 2) % 3}
	q := c.Client(t, left[0])
	eventually(t, time.Minute, "the stream to be emptied under another leader", func() bool {
		is, err := q.FleetStream(t.Context(), stream)
		return err == nil && q.EmptyStream(t.Context(), stream, is.Last, false) == nil
	})
	for _, member := range left {
		eventually(t, time.Minute, fmt.Sprintf("member %d to keep nothing of it while another one is away", member), func() bool { return keeps(member) < little })
	}
	c.restartServer(t, away)
	eventually(t, 2*time.Minute, "the member that is back to keep nothing of it either", func() bool { return keeps(away) < little })
	for member := range c.Configs {
		if aside, err := filepath.Glob(filepath.Join(c.Configs[member].StoreDir, shortcopy.AsideDir, stream, "*")); err != nil || len(aside) > 0 {
			t.Errorf("member %d set %q aside of what the stream was emptied of (%v), want nothing", member, aside, err)
		}
	}
}

// WHAT WAS KEPT IS READ AS THE GUIDE SAYS, with a server of its own, and that finds every letter the whole copy held as its member
// went away: stopped here, and crashed and cut off below. The short ones' readers are handed those that they have, and as the member
// is back its server removes them all: it notes that at the end of the last block, which was kept under a second name, and a server
// that reads the note removes them too.
//
// NOT PARALLEL, as the case above. A TEST FOR EACH WAY IT GOES, not a case each in one: CI deals tests over its runners, and no run
// ends before its longest (`go doc ./internal/solo/partition`).
//
// Mutation: leave the last block a link to what the server goes on writing; or copy it as long as it got.
func TestLettersAreReadFromWhatAStoppedMemberKept(t *testing.T) {
	lettersAreReadFromWhatWasKept(t, 2, func(_ *testing.T, c *Cluster, member int) { c.StopMember(member) }, restarted)
}

// As the one above, of a member that crashed.
func TestLettersAreReadFromWhatACrashedMemberKept(t *testing.T) {
	lettersAreReadFromWhatWasKept(t, 1, crashes, restarted)
}

// As the one above, of a member that was cut off from the others, and ran on.
func TestLettersAreReadFromWhatAMemberCutOffKept(t *testing.T) {
	lettersAreReadFromWhatWasKept(t, 1, func(t *testing.T, c *Cluster, member int) { c.Partition(t, member) },
		func(t *testing.T, c *Cluster, member int) { c.Heal(t, member) })
}

func restarted(t *testing.T, c *Cluster, member int) { c.restartServer(t, member) }

// lettersAreReadFromWhatWasKept has the member with the whole copy go away and come back, the block numbered lost missing from the
// others: the first, or one in the middle.
func lettersAreReadFromWhatWasKept(t *testing.T, lost int, away, back func(t *testing.T, c *Cluster, member int)) {
	const mail, whole, letters = "MAIL", 0, 200
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, whole)
	mailboxOf(t, api, mail, []string{"r1", "r2"}, letters)
	dir, store := lastWholeOf(t, c, whole, mail), c.Configs[whole].StoreDir
	for _, short := range []int{2, 1} {
		restartLosing(t, c, api, short, lost, func(stream string) {
			brokertest.LoseBlock(t, c.Configs[short].StoreDir, stream, lost)
		}, mail)
	}
	if got := sequencesIn(t, mail, dir); len(got) != letters {
		t.Fatalf("premise: before anything is lost the set reads as %d letters, want %d", len(got), letters)
	}
	away(t, c, whole)
	_, left := memberAPI(t, c, 1)
	theirs, waits := waitingUnderOthers(t, left, mail, c.Configs[whole].ServerName, "r1", "r2")
	if theirs == 0 || theirs == letters {
		t.Fatalf("premise: the short copies hold %d letters of %d", theirs, letters)
	}
	for _, reader := range []string{"r1", "r2"} {
		lettersFor(t, left, mail, reader, map[uint64]bool{}, waits[reader])
	}
	for range 200 { // More than 8 MiB, past which their logs no longer hold what the one away missed.
		if _, err := left.Publish(t.Context(), mail+".r1", incompressible(64<<10)); err != nil {
			t.Fatal(err)
		}
	}
	back(t, c, whole)
	settle(t, c, left, whole, mail)
	says := c.Client(t, whole)
	eventually(t, 5*time.Minute, "every copy to be taken for whole, and the report to tell of what was set aside", func() bool {
		return !says.LastWholeCopies().Goes.IsZero()
	})
	aside, err := filepath.Glob(filepath.Join(store, shortcopy.AsideDir, mail, "*"))
	if err != nil {
		t.Fatal(err)
	}
	read := map[uint64]bool{}
	for _, kept := range append([]string{dir}, aside...) {
		maps.Copy(read, sequencesIn(t, mail, kept))
	}
	for seq := range uint64(letters) {
		if !read[seq+1] {
			t.Fatalf("of the letters that only this member had, number %d can't be read from %q, which show %d", seq+1, aside, len(read))
		}
	}
}

// waitingUnderOthers waits until members other than gone lead mailbox and each of its readers, and what waits for those adds up to
// what it holds. It answers how many letters that is, and how many wait for each reader.
//
// NOT THE NUMBERS OF THE FIRST ANSWER THAT NAMES A NEW LEADER: a reader's names itself before it has counted, and says that nothing
// waits until then (nats-server v2.15.4, consumer.go's setLeader).
func waitingUnderOthers(t *testing.T, api jetstream.JetStream, mailbox, gone string, readers ...string) (held int, waits map[string]int) {
	t.Helper()
	moved := func(on *jetstream.ClusterInfo) bool { return on != nil && on.Leader != "" && on.Leader != gone }
	waits = map[string]int{}
	counted := func() bool {
		s, err := api.Stream(t.Context(), mailbox)
		if err != nil {
			return false
		}
		held = int(s.CachedInfo().State.Msgs)
		there, sum := moved(s.CachedInfo().Cluster), 0
		for _, reader := range readers {
			r, err := s.Consumer(t.Context(), reader)
			if err != nil {
				return false
			}
			waits[reader] = int(r.CachedInfo().NumPending)
			there, sum = there && moved(r.CachedInfo().Cluster), sum+waits[reader]
		}
		return there && sum == held
	}
	for deadline := time.Now().Add(time.Minute); !counted(); {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("a minute after %s went away the others say that %s holds %d letters, and that %v wait for its readers", gone, mailbox, held, waits)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	return held, waits
}

// A NODE STARTED ALONE KEEPS WHAT ITS FLEET HAD ITS BROKER DROP, and says so and until when: its settings may have lost the cluster by a
// slip, or the others are gone, and then those files are the last that hold it. Its fleet refuses it with that store, and leaves them.
//
// NOT PARALLEL, as the cases above.
//
// Mutation: have a start alone remove it; look after nothing on a node alone; or say nothing of it there.
func TestANodeStartedAloneKeepsWhatItsFleetDropped(t *testing.T) {
	const mail, whole, letters = "MAIL", 0, 100
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, whole)
	mailboxOf(t, api, mail, []string{"r1"}, letters)
	dir, store := lastWholeOf(t, c, whole, mail), c.Configs[whole].StoreDir
	c.StopMember(2) // So that no look finds every copy whole.
	eventually(t, time.Minute, "the two that are left to empty the mailbox", func() bool {
		s, err := api.Stream(t.Context(), mail)
		return err == nil && s.Purge(t.Context()) == nil
	})
	eventually(t, time.Minute, "the whole member's broker to drop its first block", func() bool { return !brokertest.HasBlock(t, store, mail, 1) })
	c.StopMember(whole)

	cfg := c.Configs[whole]
	cfg.ClusterName, cfg.ClusterHost, cfg.ClusterPort, cfg.ClusterURLs, cfg.Replicas = "", "", 0, nil, 1
	alone, err := js.StartServer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	q, err := alone.Client(t.Context())
	if err != nil {
		alone.Shutdown()
		t.Fatal(err)
	}
	eventually(t, time.Minute, "it to say what it keeps", func() bool { return q.LastWholeCopies().Streams == 1 })
	if kept := q.LastWholeCopies(); kept.Bytes < letters*64<<10 || !kept.Goes.After(time.Now().Add(71*time.Hour)) { //fixedwait:stated three days, less what the case takes
		t.Errorf("alone it says that it keeps %+v, want all %d letters for three days", kept, letters)
	}
	if err = q.Stop(t.Context()); err != nil {
		t.Error(err)
	}
	alone.Shutdown()
	if got := sequencesIn(t, mail, dir); len(got) != letters {
		t.Errorf("after a start alone %d letters are read from what was kept, want %d", len(got), letters)
	}
	member, err := js.StartServer(t.Context(), c.Configs[whole])
	if err == nil {
		member.Shutdown()
	}
	if !errors.Is(err, js.ErrStoreRanAlone) {
		t.Fatalf("its start in its fleet with that store says %v, want ErrStoreRanAlone", err)
	}
	if got := sequencesIn(t, mail, dir); len(got) != letters {
		t.Errorf("once its fleet refused it %d letters are read from what was kept, want %d", len(got), letters)
	}
}

// WHAT A NODE ALONE KEEPS GIVES WAY TO WHAT ITS ENGINE SAYS THAT OTHERS NEED, at once, not at its next look a minute later. The old
// blocks of a copy that it took anew don't, and are named with nothing left to look after.
//
// Mutation: tell nobody on a node alone what others need; wait for the next look; or ask what compares copies for the old blocks.
func TestWhatANodeAloneKeepsGivesWayToOthers(t *testing.T) {
	t.Parallel()
	store := brokertest.TempDir(t)
	msgs := filepath.Join(store, lastwhole.Dir, "MAIL", lastwhole.BlocksDir)
	old := filepath.Join(store, shortcopy.AsideDir, "MAIL", "20261230T000000.000Z")
	if err := errors.Join(os.MkdirAll(msgs, 0o700), os.WriteFile(filepath.Join(msgs, "1.blk"), []byte("letters"), 0o600), os.MkdirAll(old, 0o700)); err != nil {
		t.Fatal(err)
	}
	alone, err := js.StartServer(t.Context(), js.Config{ServerName: "alone", StoreDir: store, StoreMaxBytes: brokertest.StoreMaxBytes, SyncAlways: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(alone.Shutdown)
	q, err := alone.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	eventually(t, 30*time.Second, "it to say what it keeps", func() bool { return q.LastWholeCopies().Bytes == int64(len("letters")) })
	q.LeaveFree(func() (int64, error) { return 1 << 62, nil })
	eventually(t, 30*time.Second, "that to give way", func() bool { return q.LastWholeCopies().GivenUp == 1 })
	if left := blocksUnder(t, filepath.Dir(msgs)); len(left) > 0 {
		t.Errorf("it says that nothing is kept, and has %d files still", len(left))
	}
	if named := q.CopiesSetAside(); len(named) != 1 || named[0].Dir != old {
		t.Errorf("of the old blocks of a copy it took anew it names %+v, want %s", named, old)
	}
}

// incompressible is a body that a raft log can't keep in less.
func incompressible(bytes int) []byte {
	body := make([]byte, bytes)
	_, _ = rand.Read(body)
	return body
}

// crashes stops a member as a kill does, whose store is what was on the disk just before.
func crashes(t *testing.T, c *Cluster, member int) {
	t.Helper()
	store := c.Configs[member].StoreDir
	left := store + ".crashed"
	storeAsItStands(t, store, left)
	c.StopMember(member)
	if err := errors.Join(os.RemoveAll(store), os.Rename(left, store)); err != nil {
		t.Fatal(err)
	}
}

// sequencesIn is what a server of its own reads from the blocks of stream that dir keeps, by number, as the guide has it done.
func sequencesIn(t *testing.T, stream, dir string) map[uint64]bool {
	t.Helper()
	store := t.TempDir()
	plain, api := plainServer(t, store)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"}}); err != nil {
		t.Fatal(err)
	}
	plain.Shutdown()
	plain.WaitForShutdown()
	msgs := filepath.Join(store, "jetstream", "$G", "streams", stream, lastwhole.BlocksDir)
	if err := os.RemoveAll(msgs); err != nil {
		t.Fatal(err)
	}
	copied(t, filepath.Join(dir, lastwhole.BlocksDir), msgs)
	_, api = plainServer(t, store)
	s, err := api.Stream(t.Context(), stream)
	if err != nil {
		t.Fatalf("open what %s keeps: %v", dir, err)
	}
	out := map[uint64]bool{}
	for seq := s.CachedInfo().State.FirstSeq; seq <= s.CachedInfo().State.LastSeq; seq++ {
		if _, err := s.GetMsg(t.Context(), seq); err == nil {
			out[seq] = true
		} else if !errors.Is(err, jetstream.ErrMsgNotFound) {
			t.Fatal(err)
		}
	}
	return out
}

// A START COPIES WHAT ITS SERVER GOES ON WRITING, the last block, and what it may cut where that is so: of a member that stopped with
// nothing in its raft log the others stay the very files, and one that crashed keeps what they had, also when it crashes again.
//
// NOT PARALLEL, as the case above.
//
// Mutation: copy nothing at a start; or copy again what is a copy already.
func TestAMemberKeepsItsLastWholeCopyThroughACrash(t *testing.T) {
	const bucket, stream, back = "crashing_claims", "KV_crashing_claims", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	kv := bucketOfClaims(t, api, bucket, 50)
	dir := lastWholeOf(t, c, back, stream)
	live := filepath.Join(c.Configs[back].StoreDir, "jetstream", "$G", "streams", stream, lastwhole.BlocksDir)
	// linked is whether every block that is kept is the server's own file.
	linked := func() bool {
		held := blocksUnder(t, dir)
		for name := range held {
			is, errKept := os.Stat(filepath.Join(dir, lastwhole.BlocksDir, name))
			own, errOwn := os.Stat(filepath.Join(live, name))
			if errKept != nil || errOwn != nil || !os.SameFile(is, own) {
				return false
			}
		}
		return len(held) > 0
	}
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
	put := func() {
		t.Helper()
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
	}
	stopEmptied(t, c, api, back, stream)
	started := time.Now()
	if n := starts(); n > 1 { // None, where the set was renewed since.
		t.Errorf("after a clean stop %d blocks are copied, want the last one alone", n)
	}
	settle(t, c, api, back, stream)
	put()
	eventually(t, 3*time.Minute, "a renewal since that start, as every copy is whole", func() bool {
		sets, err := lastwhole.Open(c.Configs[back].StoreDir)
		of, _ := sets.Of(stream)
		return err == nil && of.At.After(started) && linked() //fixedwait:stated the start and the look, both by this machine's clock
	})
	c.StopMember(0) // From here on no look finds every copy, and none renews the names.
	held := blocksUnder(t, dir)
	if !linked() {
		t.Fatal("premise: the kept blocks are the server's own files right after a renewal")
	}
	for crash := range 2 {
		crashes(t, c, back)
		if n := starts(); crash == 0 && n == 0 || crash > 0 && n > 0 {
			t.Errorf("crash %d has %d blocks copied, want the last ones by the first, and none by the next", crash+1, n)
		}
		beginsAlike(t, "after a crash", held, blocksUnder(t, dir))
		_, api = memberAPI(t, c, back)
		settle(t, c, api, back, stream)
		put()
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
