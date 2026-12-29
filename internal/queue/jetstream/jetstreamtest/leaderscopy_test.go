package jetstreamtest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// WHAT A STREAM HOLDS IS READ FROM THE COPY THAT IS WRITTEN, through whichever member it is asked,
// where one member's copy has stopped, though that one led: the dead letters of a subject and the
// mail of a seat, whole or not at all. An ordinary consumer lands on the stopped copy one time in
// three, and reads as if there were less. And none of these reads writes to the list of consumers
// that all members keep.
//
// Mutation: read through an ordinary consumer, or ask for one replica, which a stream kept by
// interest refuses.
func TestWhatAStreamHoldsIsReadFromTheCopyThatIsWritten(t *testing.T) {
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
			// The filler's own mailbox, since mail that nobody waits for is not stored.
			for _, topic := range []string{topic, "seat.filler"} {
				if _, err := clients[0].EnsureSubscription(ctx, topic, group); err != nil {
					t.Fatalf("make the mailbox: %v", err)
				}
			}
			// before is held by every copy, after by those still written.
			keep := func(by *js.Queue, id string) {
				t.Helper()
				if err := by.Publish(ctx, topic, &events.Event{Type: id}); err != nil {
					t.Fatalf("send %s: %v", id, err)
				}
				if _, err := by.KeepDeadLetter(ctx, letters, id, []byte(id), nil); err != nil {
					t.Fatalf("keep %s: %v", id, err)
				}
			}
			keep(clients[0], "before")
			for _, filler := range []string{"seat.filler", topics.DeadLetterPrefix + "filler"} {
				stream, err := api.StreamNameBySubject(ctx, filler)
				if err != nil {
					t.Fatalf("find the stream of %s: %v", filler, err)
				}
				stopped := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) == led })
				if stopped < 0 {
					t.Fatalf("premise: no member's copy of %s leads it %t", stream, led)
				}
				stopWriting(t, c, stopped, stream, filler)
			}
			keep(clients[0], "after")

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
						mail, mailErr := q.Backlog(ctx, topic, group, 1<<10)
						cancel()
						var listed, held []string
						for _, k := range kept {
							listed = append(listed, string(k.Header))
						}
						for _, ev := range mail {
							held = append(held, ev.Type)
						}
						for what, got := range map[string]struct {
							read []string
							err  error
						}{"dead letters": {listed, listErr}, "mail": {held, mailErr}} {
							if want := []string{"before", "after"}; got.err != nil || !slices.Equal(got.read, want) {
								t.Errorf("the %s through member %d are %q, %v; want %q", what, i, got.read, got.err, want)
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

// A LOOK WHOSE LEADER GOES DOWN IN ITS MIDDLE IS WHOLE, read from the next leader's copy, and nothing
// of the first is left: no member goes on reading for it, none was asked to put it on the list that
// all of them keep, and the one that went down comes back without it.
//
// Mutations: take what was delivered until then for the mail, or keep it for the next look; make the
// consumer one that every member keeps.
func TestALookOutlivesTheLeaderItBeganOn(t *testing.T) {
	ctx := t.Context()
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	_, api := memberAPI(t, c, 0)
	// THREE MEGABYTES, LOST FROM THE FORTIETH ON: the leader sends two before it hears that the reader
	// took some, so by then the look holds a part of the mail.
	const topic, group, mail, middle = "seat.moved", "grp", 48, 40
	publisher := c.Client(t, 0)
	if _, err := publisher.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("make the mailbox: %v", err)
	}
	var want []string
	for i := range mail {
		want = append(want, fmt.Sprintf("mail-%02d", i))
		if err := publisher.Publish(ctx, topic, &events.Event{Type: want[i],
			Payload: map[string]any{"text": strings.Repeat("x", 64<<10)}}); err != nil {
			t.Fatalf("send %s: %v", want[i], err)
		}
	}
	stream, err := api.StreamNameBySubject(ctx, topic)
	if err != nil {
		t.Fatalf("find the stream of %s: %v", topic, err)
	}
	leader := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) })
	if leader < 0 {
		t.Fatalf("premise: nobody leads %s", stream)
	}
	passes := func(member int) int {
		n, err := c.Servers[member].PassesOver(stream)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	holds := func(member int) bool {
		through, err := c.Servers[member].StoredThrough(stream)
		return err == nil && through >= mail
	}
	// THE READER'S MEMBER HOLDS IT ALL, so the next the leader sends it of a message is the look's.
	reader := (leader + 1) % len(c.Servers)
	eventually(t, time.Minute, "the reader's member to hold the mail", func() bool { return holds(reader) })
	q := c.Client(t, reader)
	made := q.ConsumerProposals()

	lost := c.LoseFrom(t, leader, reader, want[middle], 1)
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	type look struct {
		mail []*events.Event
		err  error
	}
	looked := make(chan look, 1)
	go func() {
		held, err := q.Backlog(bounded, topic, group, mail)
		looked <- look{held, err}
	}()
	eventually(t, time.Minute, "the look to be under way", func() bool { return lost(want[middle]) })
	if n := passes(leader); n != 1 {
		t.Fatalf("premise: the leader reads for %d looks, want this one", n)
	}
	c.StopMember(leader)

	got := <-looked
	var held []string
	for _, ev := range got.mail {
		held = append(held, ev.Type)
	}
	if got.err != nil || !slices.Equal(held, want) {
		t.Errorf("the look = %q, %v; want all of the mail, once", held, got.err)
	}
	if n := q.ConsumerProposals() - made; n != 0 {
		t.Errorf("the look asked for %d consumers of the members' own list, want none", n)
	}
	c.Reconnect(t, leader, reader)
	c.RestartMember(t, leader)
	eventually(t, time.Minute, "the member that went down to hold the mail again", func() bool { return holds(leader) })
	for i := range c.Servers {
		eventually(t, time.Minute, fmt.Sprintf("member %d to read for no look", i), func() bool { return passes(i) == 0 })
	}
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
