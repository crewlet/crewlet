package jetstreamtest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// movesOff has the broker give every copy that the member goes keeps to another, asked through q, and waits until it has none.
// Each is asked for twice: a second ask finds the move under way or done, and changes nothing about it. NONE IS ASKED FOR BEFORE THE
// LEADERS HEAR THE MEMBER, as a removal does, which they all do of one that runs.
func movesOff(t *testing.T, c *Cluster, q *js.Queue, goes int) (moved []string) {
	t.Helper()
	peer := raftpeer.IDOf(c.Configs[goes].ServerName)
	for _, s := range awaitStreams(t, q, "every stream where it is to be", func(all []js.FleetStream) bool {
		return !slices.ContainsFunc(all, func(s js.FleetStream) bool {
			return s.Moving || s.Unread != nil || slices.Contains(s.Unheard, peer)
		})
	}) {
		if !slices.Contains(s.On, peer) {
			continue
		}
		if err := q.MoveCopy(t.Context(), s.Name, peer); err != nil {
			t.Fatal(err)
		}
		if err := q.MoveCopy(t.Context(), s.Name, peer); err != nil && !errors.Is(err, js.ErrNowhereElse) {
			t.Errorf("asked again while it moves: %v", err)
		}
		moved = append(moved, s.Name)
	}
	awaitStreams(t, q, "no copy left on the member that goes", func(all []js.FleetStream) bool {
		return !slices.ContainsFunc(all, func(s js.FleetStream) bool { return s.Moving || slices.Contains(s.On, peer) })
	})
	return moved
}

// EACH COPY OF A SERVER THAT IS TO GO MOVES TO ANOTHER WHILE THE STREAMS ARE WRITTEN, a stream's only one among them, and nothing that was
// acknowledged is lost. So the server can stop, and the group count one less, with every stream whole.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: take the server out of the group in place of moving anything, and the stream it had alone is empty.
func TestAServersCopiesMoveWhileTheyAreWritten(t *testing.T) {
	const alone, shared = "CREWLET_ALONE", "CREWLET_SHARED"
	c := StartCluster(t, 4, js.Config{Replicas: 3})
	_, api := memberAPI(t, c, 0)
	made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: alone, Subjects: []string{alone}, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	goes := slices.IndexFunc(c.Configs, func(cfg js.Config) bool { return cfg.ServerName == made.CachedInfo().Cluster.Leader })
	stays := (goes + 1) % len(c.Servers)
	q := c.Client(t, stays) // Which makes the engine's streams, three copies each.
	_, api = memberAPI(t, c, stays)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: shared, Subjects: []string{shared}, Replicas: 3}); err != nil {
		t.Fatal(err)
	}

	written := map[string]*atomic.Uint64{alone: {}, shared: {}}
	writing, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for writing.Err() == nil {
			for stream, acknowledged := range written {
				// One that is under way as the writing ends is still seen through, so that it is counted where it was kept.
				ctx, cancel := context.WithTimeout(context.WithoutCancel(writing), 5*time.Second)
				if _, err := api.Publish(ctx, stream, make([]byte, 1000), jetstream.WithRetryAttempts(20)); err == nil {
					acknowledged.Add(1)
				}
				cancel()
			}
		}
	}()
	eventually(t, time.Minute, "both streams being written", func() bool { return written[alone].Load() > 100 && written[shared].Load() > 100 })

	if moved := movesOff(t, c, q, goes); !slices.Contains(moved, alone) || len(moved) < 2 {
		t.Fatalf("%v moved, want the stream it had alone and others", moved)
	}
	c.StopMember(goes)
	peer := raftpeer.IDOf(c.Configs[goes].ServerName)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Servers[stays].RemovePeer(ctx, peer); err != nil {
		t.Fatal(err)
	}
	awaitGroup(t, c.Servers[stays], func(g js.MetaGroup) bool { return len(g.Peers) == 3 && !g.Counts(peer) })
	before := written[alone].Load()
	eventually(t, time.Minute, "the stream it had alone being written on", func() bool { return written[alone].Load() > before })
	stop()
	<-done
	for stream, acknowledged := range written {
		s, err := api.Stream(t.Context(), stream)
		if err != nil {
			t.Fatal(err)
		}
		// More than that where a write was stored whose answer was lost.
		if is, want := s.CachedInfo().State.Msgs, acknowledged.Load(); is < want {
			t.Errorf("%s holds %d messages, and %d were acknowledged", stream, is, want)
		}
	}
}

// A COPY THAT NOBODY ELSE CAN TAKE STAYS, and whoever asks hears so: with one server each there is nobody to give it to. Of a stream that
// is gone, or that the server has no copy of, there is nothing to move.
//
// Mutation: ask the server to let go of everything, in place of the stream: its copy goes, and nobody has another.
func TestACopyThatNobodyElseCanTakeStays(t *testing.T) {
	const shared, alone = "CREWLET_SHARED", "CREWLET_ALONE"
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	q := c.Client(t, 0)
	_, api := memberAPI(t, c, 0)
	for stream, copies := range map[string]int{shared: 3, alone: 1} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: copies}); err != nil {
			t.Fatal(err)
		}
	}
	on := func(name string) []string {
		s, err := q.FleetStream(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		return s.On
	}
	peer := raftpeer.IDOf(c.Configs[1].ServerName)
	if err := q.MoveCopy(t.Context(), shared, peer); !errors.Is(err, js.ErrNowhereElse) {
		t.Errorf("moving one of three copies on three servers ends with %v", err)
	}
	if has := on(shared); len(has) != 3 || !slices.Contains(has, peer) {
		t.Errorf("it is on %v afterwards, want all three", has)
	}
	other := slices.IndexFunc(c.Configs, func(cfg js.Config) bool { return raftpeer.IDOf(cfg.ServerName) != on(alone)[0] })
	if err := q.MoveCopy(t.Context(), alone, raftpeer.IDOf(c.Configs[other].ServerName)); err != nil {
		t.Errorf("moving a copy that a server hasn't: %v", err)
	}
	if err := q.MoveCopy(t.Context(), "CREWLET_NEVER_MADE", peer); err != nil {
		t.Errorf("moving a copy of a stream that isn't there: %v", err)
	}
}

// A SERVER THAT PROMISED MORE THAN IT MAY STORE CAN STILL BE EMPTIED, though it refuses every change of its streams for itself: too small a
// disk is why somebody takes one away.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: none that this module could make: it holds what the broker does, which the removal of a node rests on (internal/engine).
func TestAServerThatPromisedTooMuchCanBeEmptied(t *testing.T) {
	const alone, shared = "CREWLET_ALONE", "CREWLET_SHARED"
	c := StartCluster(t, 4, js.Config{Replicas: 3})
	_, api := memberAPI(t, c, 0)
	made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: alone, Subjects: []string{alone}, Replicas: 1, MaxBytes: 2 << 30})
	if err != nil {
		t.Fatal(err)
	}
	goes := slices.IndexFunc(c.Configs, func(cfg js.Config) bool { return cfg.ServerName == made.CachedInfo().Cluster.Leader })
	stays := (goes + 1) % len(c.Servers)
	q := c.Client(t, stays)
	_, api = memberAPI(t, c, stays)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: shared, Subjects: []string{shared}, Replicas: 3, MaxBytes: 2 << 30}); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if _, err := api.Publish(t.Context(), alone, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
	}
	c.StopMember(goes)
	c.RestartMemberWith(t, goes, func(cfg *js.Config) { cfg.StoreMaxBytes = 1 << 30 })
	eventually(t, time.Minute, "it being back with more promised than it may store", func() bool {
		stores, err := c.Servers[stays].Stores(t.Context())
		if err != nil {
			return false
		}
		for _, m := range stores {
			if m.Node == c.Configs[goes].ServerName {
				return m.Limit == 1<<30 && m.Reserved > m.Limit
			}
		}
		return false
	})
	if moved := movesOff(t, c, q, goes); !slices.Contains(moved, alone) {
		t.Fatalf("%v moved, want the stream it had alone", moved)
	}
	s, err := api.Stream(t.Context(), alone)
	if err != nil {
		t.Fatal(err)
	}
	if is := s.CachedInfo().State.Msgs; is != 100 {
		t.Errorf("the stream it had alone holds %d messages, want the hundred", is)
	}
}

// A READER IS MADE ONCE ITS LOG ASKS FOR NO MORE COPIES THAN IT HAS SERVERS. After one of three is gone for good the broker refuses each new
// reader of a log of three copies, whoever asks and for as long as it has no other server for the third. Nothing goes with asking for two:
// the same servers keep the log, under the same leader, and it holds all it held.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: wait out none but a stream's refusal ([jsprovision.Unplaceable]), and the reader isn't made.
func TestAReaderIsMadeOnceItsLogFitsItsServers(t *testing.T) {
	const goes, wrote = 2, 200
	log := js.DomainStream{Name: "CREWLET_READ_LOG", Subjects: []string{"read.log.>"}, MaxBytes: 64 << 20, Duplicates: time.Minute}
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	q := c.Client(t, 0)
	if err := q.EnsureDomainStream(t.Context(), log); err != nil {
		t.Fatal(err)
	}
	_, api := memberAPI(t, c, 0)
	for i := range wrote {
		if _, err := api.Publish(t.Context(), "read.log.a", []byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	c.StopMember(goes)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Servers[0].RemovePeer(ctx, raftpeer.IDOf(c.Configs[goes].ServerName)); err != nil {
		t.Fatal(err)
	}
	was := awaitLog(t, q, log.Name, "it having a server fewer than its copies", func(s js.FleetStream) bool {
		return !s.Moving && s.Copies == 3 && s.Placed == 2 && s.Full == 2
	})

	before, made := q.ConsumerProposals(), make(chan error, 1)
	go func() {
		_, err := q.DomainConsumer(t.Context(), log.Name, "node-a", 0)
		made <- err
	}()
	eventually(t, time.Minute, "the reader being refused and asked for again", func() bool {
		select {
		case err := <-made:
			t.Fatalf("with a server fewer than the log's copies the reader ended with %v", err)
		default:
		}
		return q.ConsumerProposals() >= before+2
	})
	if err := q.SetStreamCopies(t.Context(), log.Name, was.Placed, false); err != nil {
		t.Fatal(err)
	}
	if err := <-made; err != nil {
		t.Errorf("once the log asked for as many copies as it has servers the reader ended with %v", err)
	}
	is := awaitLog(t, q, log.Name, "it standing with two copies", func(s js.FleetStream) bool {
		return !s.Moving && s.Copies == 2 && s.Placed == 2 && s.Full == 2
	})
	if !slices.Equal(is.On, was.On) || is.Last != was.Last || is.Bytes != was.Bytes {
		t.Errorf("asking for fewer copies, it is on %v with %d messages of %d bytes, want it as it was: on %v with %d of %d", is.On, is.Last,
			is.Bytes, was.On, was.Last, was.Bytes)
	}
	if _, err := api.Publish(t.Context(), "read.log.a", nil); err != nil {
		t.Errorf("afterwards it takes no write: %v", err)
	}
}

// awaitLog waits until the stream called name is as the text says, and answers how it is then.
func awaitLog(t *testing.T, q *js.Queue, name, as string, is func(js.FleetStream) bool) (found js.FleetStream) {
	t.Helper()
	awaitStreams(t, q, as, func(all []js.FleetStream) bool {
		at := slices.IndexFunc(all, func(s js.FleetStream) bool { return s.Name == name && s.Unread == nil })
		if at < 0 || !is(all[at]) {
			return false
		}
		found = all[at]
		return true
	})
	return found
}
