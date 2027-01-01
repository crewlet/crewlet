package jetstreamtest

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// A MEMBER KEEPS THE LETTERS OF A MAILBOX IT HASN'T HEARD OF. One that was away while mailboxes were made and
// got their first letters holds them all once it is back, as every other copy does. So it counts as whole, and
// leads their readers as well as any other: a letter that a leader's copy lacks is handed to nobody.
//
// Mutation: keep a mailbox's letter only for the readers a member knows of (interest retention). Then its copy
// lacks them, and with that wait left out it is called short.
func TestAMemberKeepsTheLettersOfAMailboxItHasNotHeardOf(t *testing.T) {
	t.Parallel()
	const near, away, mailboxes, letters = 0, 2, 6, 3
	ctx := t.Context()
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	conn, api := memberAPI(t, c, near)
	sender := c.Client(t, near)
	// THE STREAM IS MADE WHILE ALL ARE THERE, so what the one away misses is the mailboxes alone.
	first := uuid.New()
	if _, err := sender.EnsureSubscription(ctx, topics.AgentInbox(first), topics.AgentInboxGroup(first)); err != nil {
		t.Fatalf("make the first mailbox: %v", err)
	}
	stream, err := api.StreamNameBySubject(ctx, topics.AgentInbox(first))
	if err != nil {
		t.Fatalf("find the mailboxes' stream: %v", err)
	}
	c.Partition(t, away)
	seats := make([]uuid.UUID, mailboxes)
	for i := range seats {
		seats[i] = uuid.New()
		seat := seats[i]
		eventually(t, time.Minute, "the two that are there to make a mailbox", func() bool {
			_, err := sender.EnsureSubscription(ctx, topics.AgentInbox(seat), topics.AgentInboxGroup(seat))
			return err == nil
		})
		for range letters {
			letter := &events.Event{ID: uuid.New(), Type: "mail"}
			eventually(t, time.Minute, "the two that are there to take a letter", func() bool {
				return sender.Publish(ctx, topics.AgentInbox(seat), letter) == nil
			})
		}
	}
	c.Heal(t, away)
	// AS MANY AS THE LARGEST COPY HOLDS, at least all: a letter whose answer was lost is sent again and
	// lies in its mailbox twice.
	eventually(t, 2*time.Minute, "every member to hold every letter", func() bool {
		stores, err := c.Servers[near].Stores(ctx)
		if err != nil || len(stores) != len(c.Servers) {
			return false
		}
		var last, size uint64
		for _, member := range stores {
			held := member.Copies[stream]
			last, size = max(last, held.Last), max(size, held.Bytes)
		}
		for _, member := range stores {
			if held := member.Copies[stream]; held.Last != last || held.Bytes != size {
				return false
			}
		}
		return last >= mailboxes*letters && size > 0
	})
	name := c.Configs[away].ServerName
	eventually(t, 2*time.Minute, "the copy of the one that was away to count as whole", func() bool {
		got, err := sender.OthersLack(ctx)
		_, heard := got.Heard[raftpeer.IDOf(name)]
		return err == nil && heard && len(got.Settling)+len(got.Uncompared)+len(got.Lacking) == 0
	})
	for _, seat := range seats {
		reader := awaitMailbox(t, conn, topics.AgentInbox(seat), func(i *jetstream.ConsumerInfo) bool {
			leads := i.Cluster != nil && i.Cluster.Leader == name
			if !leads {
				askConsumerToMove(t, conn, stream, i.Name, name)
			}
			// AT LEAST the letters it got, and none until it has counted: a new leader names itself
			// first, and counts only what its own copy holds.
			return leads && i.NumPending >= letters
		})
		lettersFor(t, api, stream, reader.Name, map[uint64]bool{}, int(reader.NumPending))
	}
}
