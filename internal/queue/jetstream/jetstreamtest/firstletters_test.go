package jetstreamtest

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A MEMBER KEEPS THE LETTERS OF A MAILBOX IT HASN'T HEARD OF. One that was away while mailboxes were made and
// got their first letters holds them all once it is back, as every other copy does. It may lead the stream next,
// and a letter that its copy lacks is then handed to nobody.
//
// Mutation: keep a mailbox's letter only for the readers a member knows of (interest retention).
func TestAMemberKeepsTheLettersOfAMailboxItHasNotHeardOf(t *testing.T) {
	t.Parallel()
	const near, away, mailboxes, letters = 0, 2, 6, 3
	ctx := t.Context()
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	_, api := memberAPI(t, c, near)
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
	for range mailboxes {
		seat := uuid.New()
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
}
