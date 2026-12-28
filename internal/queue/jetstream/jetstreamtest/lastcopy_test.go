package jetstreamtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A COPY THAT IS WRITTEN NO MORE IS KNOWN TO BE THE LAST WHOLE ONE where the others were found short before that, and is
// none any longer once its member has started again. What it alone holds is read from a copy of its member's store, TAKEN WHILE
// THAT RAN and the others wrote on, by the guide's own steps (docs/guides/deployment.md, The old blocks), whatever the start
// cost the member.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: say it of a copy that is still written; forget what the others lacked once it isn't; say it on after the start; or
// vouch for a copy that is short, or by a member whose own is.
func TestTheLastWholeCopyIsKnownAndReadFromItsStore(t *testing.T) {
	const stream, beside, whole = "LAST", "BESIDE", 0
	letter := func(i int) []byte { return bytes.Repeat([]byte{byte('a' + i)}, 500<<10) }
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, whole)
	// Blocks of 4 MiB, by what it may hold: eight letters each.
	for _, name := range []string{stream, beside} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 3, MaxBytes: 16 << 20}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		if _, err := api.Publish(t.Context(), stream, letter(i), jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatal(err)
		}
	}
	var others []string
	for _, member := range []int{1, 2} {
		eventually(t, time.Minute, "the whole copy leading", func() bool {
			if !c.Servers[whole].LeadsStream(stream) {
				askToLead(t, conn, stream, c.Configs[whole].ServerName)
			}
			return c.Servers[whole].LeadsStream(stream)
		})
		restartShort(t, c, api, member, stream)
		others = append(others, c.Configs[member].ServerName)
	}
	slices.Sort(others)
	broker := c.Client(t, whole)
	eventually(t, time.Minute, "both others found short", func() bool {
		got, err := broker.OthersLack(t.Context())
		return err == nil && slices.Equal(got.Lacking[stream], others)
	})
	if last := broker.LastCopies(); len(last) > 0 {
		t.Fatalf("it still writes its copy, and says that it no longer writes the last ones: %+v", last)
	}
	for i, member := range c.Servers { // Whoever gives copies up goes by this.
		stores, err := member.Stores(t.Context())
		if err != nil || len(stores) != 3 {
			t.Fatalf("member %d hears of %+v (%v), want every member", i, stores, err)
		}
		for _, s := range stores {
			if got, want := s.Copies[stream].Whole, i == whole && s.Node == c.Configs[whole].ServerName; got != want {
				t.Errorf("member %d takes the copy of %s for whole: %v, want %v", i, s.Node, got, want)
			}
		}
	}

	_, left := memberAPI(t, c, 1)
	mend := brokertest.Unopenable(t, c.Configs[whole].StoreDir, stream)
	eventually(t, time.Minute, "the member saying that it no longer writes its copy", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _ = left.Publish(ctx, stream, letter(0)) // One needs a new block, and that one goes unanswered.
		return len(broker.StoppedWrites()) == 1
	})
	mend()
	is := func(last []shortcopy.Last) bool {
		return len(last) == 1 && last[0].Stream == stream && slices.Equal(last[0].Lacking, others) && len(last[0].Untold) == 0
	}
	eventually(t, time.Minute, "its copy known to be the last whole one", func() bool { return is(broker.LastCopies()) })
	if got, err := broker.OthersLack(t.Context()); err != nil || !is(got.Last) {
		t.Errorf("once the others were asked it says %+v (%v), want its copy of %s known to be the last whole one", got.Last, err, stream)
	}

	writing, stop := context.WithCancel(t.Context())
	defer stop()
	var wrote atomic.Int64
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for n := 0; writing.Err() == nil; n++ {
			if _, err := left.Publish(writing, beside, letter(n%26)); err == nil { // Whose files come and go, for it holds 16 MiB.
				wrote.Add(1)
			}
		}
	}()
	kept := filepath.Join(brokertest.TempDir(t), "copy")
	// AGAIN WHERE NOTHING WAS KEPT MEANWHILE: a copy can be over before a busy machine has kept one letter.
	eventually(t, time.Minute, "a copy of its store beside which something was written", func() bool {
		if err := os.RemoveAll(kept); err != nil {
			t.Fatal(err)
		}
		before := wrote.Load()
		copied(t, c.Configs[whole].StoreDir, kept)
		return wrote.Load() > before
	})
	stop()
	<-ended
	c.StopMember(whole)
	again := c.RestartMember(t, whole)
	settle(t, c, left, whole, stream)
	if last, stopped := again.LastCopies(), again.StoppedWrites(); len(last)+len(stopped) > 0 {
		t.Errorf("after its start it says %+v of its copies, and that it no longer writes %+v", last, stopped)
	}

	dir := brokertest.TempDir(t)
	plain, own := plainServer(t, dir)
	if _, err := own.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
		t.Fatal(err)
	}
	plain.Shutdown()
	plain.WaitForShutdown()
	olds, err := filepath.Glob(filepath.Join(kept, "jetstream", "*", "streams", stream, "msgs"))
	if err != nil || len(olds) != 1 {
		t.Fatalf("the copied store holds %q of the stream (%v)", olds, err)
	}
	blocks := filepath.Join(dir, "jetstream", "$G", "streams", stream, "msgs")
	if err := os.RemoveAll(blocks); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(blocks, os.DirFS(olds[0])); err != nil {
		t.Fatal(err)
	}
	_, own = plainServer(t, dir)
	read, err := own.Stream(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if m, err := read.GetMsg(t.Context(), uint64(i+1)); err != nil || !bytes.Equal(m.Data, letter(i)) {
			t.Errorf("letter %d is read from the copy of its store with %v, want it as it was written", i, err)
		}
	}
}

// A WHOLE COPY WHOSE MEMBER WAS AWAY COUNTS FOR NOTHING ONCE IT IS BACK, where a short one leads by then: it took on what was
// written without it, and with that the leader's gaps. So the copy that stands still goes on being the last whole one, and
// nobody is told to have the other member started first, which would cost that one what it still holds.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: go on counting a copy as whole after its member's clean start; or name that member for its start.
func TestAWholeCopyCutDownByItsStartLeavesAnotherTheLast(t *testing.T) {
	const stream, whole, short, away = "CUT", 0, 1, 2
	for name, tc := range map[string]struct {
		retention jetstream.RetentionPolicy
		known     bool // The short copy was seen to lack messages, as is the one cut down to it.
	}{
		"a log, whose short copy is known":                {retention: jetstream.LimitsPolicy, known: true},
		"a mailbox, of whose short copy it can't be told": {retention: jetstream.WorkQueuePolicy},
	} {
		t.Run(name, func(t *testing.T) {
			c := StartCluster(t, 3, js.Config{SyncAlways: true})
			_, api := memberAPI(t, c, whole)
			names := []string{c.Configs[short].ServerName, c.Configs[away].ServerName}
			// Blocks of 8 MiB: sixteen letters each.
			if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: 3,
				MaxBytes: 64 << 20, Retention: tc.retention}); err != nil {
				t.Fatal(err)
			}
			letters := func(through jetstream.JetStream, n int) {
				t.Helper()
				for range n {
					letter := make([]byte, 500<<10)
					_, _ = rand.Read(letter) // Nothing that a log could keep in less.
					// Its answer is lost where the short copy gives up the lead meanwhile. Sent again under its id, it is kept once.
					id := jetstream.WithMsgID(rand.Text())
					eventually(t, time.Minute, "a letter kept", func() bool {
						ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
						defer cancel()
						_, err := through.Publish(ctx, stream, letter, id, jetstream.WithRetryAttempts(50))
						return err == nil
					})
				}
			}
			letters(api, 20)
			broker := c.Client(t, whole)
			eventually(t, time.Minute, "both others found whole", func() bool {
				got, err := broker.OthersLack(t.Context())
				return err == nil && len(got.Heard) == 2 && len(got.Lacking)+len(got.Uncompared) == 0
			})
			restartShort(t, c, api, short, stream)
			c.StopMember(away)
			_, left := memberAPI(t, c, short)
			letters(left, 20) // More than 8 MiB, past which the others' logs no longer hold what the one away missed.
			if tc.known {
				eventually(t, time.Minute, "the short copy found", func() bool {
					got, err := broker.OthersLack(t.Context())
					return err == nil && slices.Equal(got.Lacking[stream], names[:1])
				})
			}
			brokertest.Unopenable(t, c.Configs[whole].StoreDir, stream)
			eventually(t, time.Minute, "the member saying that it no longer writes its copy", func() bool {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				_, _ = left.Publish(ctx, stream, make([]byte, 500<<10))
				return len(broker.StoppedWrites()) == 1
			})
			eventually(t, time.Minute, "its copy to be one of the last", func() bool { return len(broker.LastCopies()) == 1 })
			said := func() shortcopy.Last {
				t.Helper()
				last := broker.LastCopies()
				if len(last) != 1 || last[0].Stream != stream {
					t.Fatalf("it says %+v, want its copy of %s to be the last whole one, or that it may be, if member %d's was cut down", last, stream, away)
				}
				return last[0]
			}
			if last := said(); len(last.Down) > 0 || !slices.Contains(last.Untold, names[1]) {
				t.Errorf("while member %d is down it says %+v, want that of its copy it can't be told, and its start not to be asked for", away, last)
			}
			c.RestartMember(t, away)
			settle(t, c, left, away, stream)
			eventually(t, time.Minute, "what the member's start made of its copy", func() bool {
				last := said()
				if tc.known {
					return slices.Equal(last.Lacking, names)
				}
				return slices.Equal(last.Untold, names) && len(last.New) == 0
			})
		})
	}
}

// copied copies the directory from to one named to, and passes by what goes while it does so, as cp does.
func copied(t *testing.T, from, to string) {
	t.Helper()
	if err := filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		within, _ := filepath.Rel(from, name)
		if at := filepath.Join(to, within); err == nil && d.IsDir() {
			return os.MkdirAll(at, 0o700)
		} else if raw, unread := os.ReadFile(name); unread == nil {
			return os.WriteFile(at, raw, 0o600)
		} else if !errors.Is(unread, fs.ErrNotExist) {
			return unread
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// plainServer is a server of nobody's cluster over dir, until the test ends, and a client of it.
func plainServer(t *testing.T, dir string) (*server.Server, jetstream.JetStream) {
	t.Helper()
	plain, err := server.NewServer(&server.Options{JetStream: true, StoreDir: dir, JetStreamMaxStore: brokertest.StoreMaxBytes,
		Host: "127.0.0.1", Port: -1, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	plain.Start()
	t.Cleanup(func() {
		plain.Shutdown()
		plain.WaitForShutdown()
	})
	if !plain.ReadyForConnections(time.Minute) {
		t.Fatal("the plain server doesn't come up")
	}
	conn, err := nats.Connect(plain.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	api, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return plain, api
}
