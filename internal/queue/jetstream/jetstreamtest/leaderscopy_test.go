package jetstreamtest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// letterOf is the event id as a dead letter's body, with as much text beside it.
func letterOf(t *testing.T, id string, text int) []byte {
	t.Helper()
	body, err := json.Marshal(&events.Event{Type: id, Payload: map[string]any{"text": strings.Repeat("x", text)}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// typesOf is the type of each of evs.
func typesOf(evs []*events.Event) []string {
	var types []string
	for _, ev := range evs {
		types = append(types, ev.Type)
	}
	return types
}

// DEAD LETTERS ARE READ FROM THE COPY THAT IS WRITTEN, through whichever member they are asked for,
// where one member's copy has stopped, though that one led: all that a subject holds, or an error. An
// ordinary consumer lands on the stopped copy one time in three, and reads as if there were less. And
// no reading writes to the list of consumers that all members keep.
//
// Mutation: read through an ordinary consumer.
func TestDeadLettersAreReadFromTheCopyThatIsWritten(t *testing.T) {
	for _, led := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stopped copy led %t", led), func(t *testing.T) {
			ctx := t.Context()
			c := StartCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
			_, api := memberAPI(t, c, 0)
			clients := make([]*js.Queue, len(c.Servers))
			for i := range clients {
				clients[i] = c.Client(t, i)
			}
			const topic, group = "seat.whole", "grp"
			letters := topics.DeadLetter(topic, group)
			// before is held by every copy, after by those still written.
			keep := func(id string) {
				t.Helper()
				if _, err := clients[0].KeepDeadLetter(ctx, letters, id, []byte(id), letterOf(t, id, 1)); err != nil {
					t.Fatalf("keep %s: %v", id, err)
				}
			}
			keep("before")
			stream, err := api.StreamNameBySubject(ctx, letters)
			if err != nil {
				t.Fatalf("find the stream of %s: %v", letters, err)
			}
			stopped := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) == led })
			if stopped < 0 {
				t.Fatalf("premise: no member's copy of %s leads it %t", stream, led)
			}
			stopWriting(t, c, stopped, stream, topics.DeadLetterPrefix+"filler")
			keep("after")

			made := make([]int, len(clients))
			for i, q := range clients {
				made[i] = q.ConsumerProposals()
			}
			var reads sync.WaitGroup
			for i, q := range clients {
				reads.Go(func() {
					// ENOUGH THAT AN ORDINARY CONSUMER WOULD LAND ON THE STOPPED COPY.
					for range 14 {
						ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
						kept, listErr := q.DeadLettersOn(ctx, letters)
						dead, readErr := q.DeadLetters(ctx, topic, group)
						cancel()
						var listed []string
						for _, k := range kept {
							listed = append(listed, string(k.Header))
						}
						for what, got := range map[string]struct {
							read []string
							err  error
						}{"listed": {listed, listErr}, "read": {typesOf(dead), readErr}} {
							if want := []string{"before", "after"}; got.err != nil || !slices.Equal(got.read, want) {
								t.Errorf("the dead letters %s through member %d are %q, %v; want %q", what, i, got.read, got.err, want)
								return
							}
						}
					}
				})
			}
			reads.Wait()
			for i, q := range clients {
				if n := q.ConsumerProposals() - made[i]; n != 0 {
					t.Errorf("reading through member %d asked for %d consumers of the members' own list, want none", i, n)
				}
			}
		})
	}
}

// A READING WHOSE LEADER GOES DOWN IN ITS MIDDLE IS WHOLE, read from the next leader's copy, and
// nothing of the first is left: no member goes on reading for it, none was asked to put it on the list
// that all of them keep, and the one that went down comes back without it.
//
// Mutations: take what was delivered until then for all, or keep it for the next pass; make the
// consumer one that every member keeps.
func TestAReadingOutlivesTheLeaderItBeganOn(t *testing.T) {
	ctx := t.Context()
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	// THREE MEGABYTES, LOST FROM THE FORTIETH ON: the leader sends two before it hears that the reader
	// took some, so by then the reading holds a part of them.
	const topic, group, kept, middle = "seat.moved", "grp", 48, 40
	r := readLetters(t, c, topics.DeadLetter(topic, group), kept, 64<<10)
	holds := func(member int) bool {
		through, err := c.Servers[member].StoredThrough(r.stream)
		return err == nil && through >= kept
	}
	// THE READER'S MEMBER HOLDS THEM ALL, so the next the leader sends it of one is the reading's.
	eventually(t, time.Minute, "the reader's member to hold them all", func() bool { return holds(r.reader) })
	q := c.Client(t, r.reader)
	made := q.ConsumerProposals()

	lost := c.LoseFrom(t, r.leader, r.reader, r.ids[middle], 1)
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	type reading struct {
		dead []*events.Event
		err  error
	}
	read := make(chan reading, 1)
	go func() {
		dead, err := q.DeadLetters(bounded, topic, group)
		read <- reading{dead, err}
	}()
	eventually(t, time.Minute, "the reading to be under way", func() bool { return lost(r.ids[middle]) })
	if n := r.passes(r.leader); n != 1 {
		t.Fatalf("premise: the leader reads for %d, want this one", n)
	}
	c.StopMember(r.leader)

	if got := <-read; got.err != nil || !slices.Equal(typesOf(got.dead), r.ids) {
		t.Errorf("the reading = %q, %v; want all of them, once", typesOf(got.dead), got.err)
	}
	if n := q.ConsumerProposals() - made; n != 0 {
		t.Errorf("the reading asked for %d consumers of the members' own list, want none", n)
	}
	c.Reconnect(t, r.leader, r.reader)
	c.RestartMember(t, r.leader)
	eventually(t, time.Minute, "the member that went down to hold them again", func() bool { return holds(r.leader) })
	for i := range c.Servers {
		eventually(t, time.Minute, fmt.Sprintf("member %d to read for nobody", i), func() bool { return r.passes(i) == 0 })
	}
}

// lettersRead is a subject's dead letters, by ids, in a stream that leader leads, for a reading through
// reader, which doesn't.
type lettersRead struct {
	stream         string
	ids            []string
	leader, reader int
	// passes is how many passes a member reads its own copy for by now.
	passes func(member int) int
}

// readLetters keeps count dead letters on subject, each with text beside it.
func readLetters(t *testing.T, c *Cluster, subject string, count, text int) lettersRead {
	t.Helper()
	var r lettersRead
	keeper := c.Client(t, 0)
	for i := range count {
		r.ids = append(r.ids, fmt.Sprintf("letter-%02d", i))
		if _, err := keeper.KeepDeadLetter(t.Context(), subject, r.ids[i], nil, letterOf(t, r.ids[i], text)); err != nil {
			t.Fatalf("keep %s: %v", r.ids[i], err)
		}
	}
	_, api := memberAPI(t, c, 0)
	var err error
	if r.stream, err = api.StreamNameBySubject(t.Context(), subject); err != nil {
		t.Fatalf("find the stream of %s: %v", subject, err)
	}
	r.leader = slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(r.stream) })
	if r.leader < 0 {
		t.Fatalf("premise: nobody leads %s", r.stream)
	}
	r.reader = (r.leader + 1) % len(c.Servers)
	r.passes = func(member int) int {
		n, err := c.Servers[member].PassesOver(r.stream)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return r
}

// A SLOW ROUTE LOSES NO READING, through a member that doesn't lead. Each pair of members keeps
// several connections, and what one of them holds up the others overtake: word of the reader's inbox
// may come to the leader long after the request for its consumer, and a large letter to the reader long
// after whatever the leader answers meanwhile. The reading waits for both, and none is begun again,
// which would send the letters once more behind the first. Nor is a consumer that somebody follows the
// stream by.
//
// Mutations: in jsapi keep a consumer that nobody listens to for a quarter of a second (the first
// case); take a pass for lost after its five seconds, or once an answer of the API has overtaken the
// letter (the second); ask for the leader's word once in a pass (its second letter); take a follower's
// consumer for lost once an answer of the API is here (the third).
func TestASlowRouteLosesNoReading(t *testing.T) {
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	const topic, group = "seat.slow", "grp"
	r := readLetters(t, c, topics.DeadLetter(topic, group), 2, 64<<10)
	q := c.Client(t, r.reader)
	// Read once before, so that what the client asks for once is through, and the reader's member has
	// its copy: the next the leader sends of a letter is the reading's.
	if dead, err := q.DeadLetters(t.Context(), topic, group); err != nil || len(dead) != len(r.ids) {
		t.Fatalf("premise: %d dead letters, %v", len(dead), err)
	}
	eventually(t, time.Minute, "the reader's member to hold the letters", func() bool {
		through, err := c.Servers[r.reader].StoredThrough(r.stream)
		return err == nil && through >= uint64(len(r.ids))
	})
	conn, _ := memberAPI(t, c, r.reader)
	asked, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE." + r.stream + ".>")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	// next is what the next consumer asked for is to deliver: a reading's all, and the leader's word
	// the newest.
	next := func() server.DeliverPolicy {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		msg, err := asked.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("no consumer was asked for: %v", err)
		}
		var create server.CreateConsumerRequest
		if err := json.Unmarshal(msg.Data, &create); err != nil {
			t.Fatal(err)
		}
		return create.Config.DeliverPolicy
	}
	// begin has the letters read, and whole says that it was, by the one pass begun.
	begin := func() (whole func()) {
		t.Helper()
		type reading struct {
			dead []*events.Event
			err  error
		}
		read := make(chan reading, 1)
		go func() {
			dead, err := q.DeadLetters(t.Context(), topic, group)
			read <- reading{dead, err}
		}()
		return func() {
			t.Helper()
			if got := <-read; got.err != nil || !slices.Equal(typesOf(got.dead), r.ids) {
				t.Errorf("read %q, %v; want %q", typesOf(got.dead), got.err, r.ids)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			for waiting, _, _ := asked.Pending(); waiting > 0; waiting-- {
				if policy := next(); policy == server.DeliverAll {
					t.Error("the reading was begun again")
				}
			}
		}
	}

	t.Run("the inbox is heard of late", func(t *testing.T) {
		// ONCE MORE WHERE THE BOX WAS TOO SLOW to stage less than the second a consumer is kept.
		for {
			eventually(t, time.Minute, "the leader to read for nobody", func() bool { return r.passes(r.leader) == 0 })
			held, release := c.HoldFrom(t, r.reader, r.leader, "$G _INBOX.")
			began := time.Now()
			whole := begin()
			<-held
			if policy := next(); policy != server.DeliverAll {
				t.Fatalf("premise: the first consumer delivers %v, want the reading's", policy)
			}
			eventually(t, time.Minute, "the leader to have made it", func() bool { return r.passes(r.leader) > 0 })
			time.Sleep(500 * time.Millisecond) //fixedwait:simulated a route that carries an upload first
			release()
			if took := time.Since(began); took > 900*time.Millisecond { //fixedwait:measure whether the case was staged, never what it shows
				t.Logf("staged in %v, once more", took)
				for waiting, _, _ := asked.Pending(); waiting > 0; waiting-- {
					next()
				}
				continue
			}
			whole()
			return
		}
	})
	t.Run("each letter takes its time", func(t *testing.T) {
		held, release := c.HoldFrom(t, r.leader, r.reader, r.ids[0])
		whole := begin()
		<-held
		if policy := next(); policy != server.DeliverAll {
			t.Fatalf("premise: the first consumer delivers %v, want the reading's", policy)
		}
		for i := range r.ids {
			// UNTIL AFTER THE READER HAS ASKED for the leader's word, which is held up behind the letter, and
			// for longer than it goes on once that has come.
			if policy := next(); policy != server.DeliverLast {
				t.Errorf("the reading is begun again while %s is on its way (a consumer that delivers %v)", r.ids[i], policy)
			}
			time.Sleep(2 * jsprovision.ReadTerm) //fixedwait:simulated a route that takes seconds for the letter
			let := release
			if i+1 < len(r.ids) { // Before this one goes on, or the next may be past.
				held, release = c.HoldFrom(t, r.leader, r.reader, r.ids[i+1])
			}
			let()
			<-held
		}
		whole()
	})
	t.Run("a follower's letter takes its time", func(t *testing.T) {
		leader, err := jsapi.NewLeader(q.JetStream(), r.stream)
		if err != nil {
			t.Fatal(err)
		}
		held, release := c.HoldFrom(t, r.leader, r.reader, r.ids[0])
		on, err := leader.Follow(t.Context(), jsprovision.Clustered(true).Timing(), jsapi.Follow{From: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(on.Stop)
		read, over := make(chan uint64, len(r.ids)), make(chan error, 1)
		go func() { over <- on.Each(t.Context(), func(d jsapi.Delivery) { read <- d.Sequence }) }()
		<-held
		for _, want := range []server.DeliverPolicy{server.DeliverByStartSequence, server.DeliverLast} { // Its own, and for the leader's word.
			if policy := next(); policy != want {
				t.Fatalf("a consumer was asked for that delivers %v, want %v", policy, want)
			}
		}
		time.Sleep(2 * jsprovision.ReadTerm) //fixedwait:simulated a route that takes seconds for the letter
		release()
		for i := range r.ids {
			select {
			case at := <-read:
				if at != uint64(i+1) {
					t.Errorf("the follower was handed the message %d, want %d", at, i+1)
				}
			case err := <-over:
				t.Fatalf("the follower is over before letter %d: %v", i, err)
			}
		}
	})
}

// stopWriting leaves member with a copy of stream that it no longer writes, as a volume that
// failed once does, by writes to subject until its broker says so.
func stopWriting(t *testing.T, c *Cluster, member int, stream, subject string) {
	t.Helper()
	broker := c.Client(t, member)
	mend := brokertest.Unopenable(t, c.Configs[member].StoreDir, stream)
	defer mend()
	_, api := memberAPI(t, c, (member+1)%len(c.Servers))
	eventually(t, time.Minute, fmt.Sprintf("member %d no longer writing its copy of %s", member, stream), func() bool {
		// A new file is due every few MiB, and a leader that can't make one doesn't answer.
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		_, _ = api.Publish(ctx, subject, make([]byte, 1<<20))
		return slices.ContainsFunc(broker.StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Stream == stream })
	})
}
