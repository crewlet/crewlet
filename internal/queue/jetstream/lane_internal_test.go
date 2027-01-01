package jetstream

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A MAILBOX WHOSE LANE IS GONE IS LISTED AS PARTIAL AND COUNTS AS MISSING, AND
// ENSURING IT REPAIRS IT.
//
// A priority event published to a lane no consumer covers is handed to nobody, so
// a seat whose lane consumer was deleted would work no message that a person
// sent it. A node's mailbox pass learns it from MissingSubscriptions and calls
// EnsureSubscription; both are held here because the conformance suite cannot
// remove one consumer without the backend's own client.
//
// Mutation: in MissingSubscriptions, leave the lane's name out.
func TestALaneThatWentMissingIsNoticedAndEnsuredBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	topic := topics.AgentInbox(uuid.New())
	if _, err := q.EnsureSubscription(ctx, topic, "grp"); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		t.Fatalf("streamFor: %v", err)
	}
	if err := q.js.DeleteConsumer(ctx, stream, consumerName(queue.LaneOf(topic), "grp")); err != nil {
		t.Fatalf("delete the lane's consumer: %v", err)
	}

	subs, err := q.ListSubscriptions(ctx, topic)
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(subs) != 1 || !subs[0].Partial {
		t.Fatalf("a mailbox without its lane is listed as %+v, want it partial", subs)
	}
	pair := []queue.Subscription{{Topic: topic, Group: "grp"}}
	if missing, err := q.MissingSubscriptions(ctx, pair); err != nil || !slices.Equal(missing, pair) {
		t.Fatalf("with its lane gone, missing are %v (%v), want the mailbox", missing, err)
	}

	made, err := q.EnsureSubscription(ctx, topic, "grp")
	if err != nil {
		t.Fatalf("EnsureSubscription again: %v", err)
	}
	if !made {
		t.Error("ensuring a partial mailbox reported provisioning nothing")
	}
	subs, err = q.ListSubscriptions(ctx, topic)
	if err != nil {
		t.Fatalf("ListSubscriptions again: %v", err)
	}
	if len(subs) != 1 || subs[0].Partial {
		t.Fatalf("after ensuring it the mailbox is listed as %+v, want it complete", subs)
	}
	if missing, err := q.MissingSubscriptions(ctx, pair); err != nil || len(missing) != 0 {
		t.Fatalf("after ensuring it, missing are %v (%v), want none", missing, err)
	}
}
