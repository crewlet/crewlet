package memory_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
)

// A FAILED BATCH KEEPS ITS ROOM beside newer mail, which leaves room for a part of it: it
// is one turn both times, as on the broker (TestAFailedBatchIsNotSplitByNewerMail there).
//
// Mutation: keep no room for it, and it comes back as two turns.
func TestAFailedBatchIsNotSplitByADrainsBytes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	publish := func(label string) {
		if err := q.Publish(ctx, "topic", &events.Event{ID: uuid.New(), Type: label, Timestamp: time.Now().UTC(),
			Payload: map[string]any{"text": strings.Repeat("x", 7<<18)}}); err != nil {
			t.Errorf("Publish(%s): %v", label, err)
		}
	}
	if _, err := q.EnsureSubscription(ctx, "topic", "g"); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	// 1.75 MIB EACH: four fit one drain, and a fifth does not.
	for _, label := range []string{"a", "b", "c", "d"} {
		publish(label)
	}
	turns := make(chan string, 8)
	failed := false // one consume loop runs the handler
	if err := q.SubscribeBatch(ctx, "topic", "g", func(_ context.Context, evs []*events.Event) queue.Result {
		turn := ""
		for _, ev := range evs {
			turn += ev.Type
		}
		turns <- turn
		if !failed {
			failed = true
			publish("newer")
			return queue.Nak(errors.New("fails once"))
		}
		return queue.Ack()
	}, func(ev *events.Event) string {
		if ev.Type == "newer" {
			return "another"
		}
		return "one"
	}, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	var got []string
	for range 3 {
		select {
		case turn := <-turns:
			got = append(got, turn)
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("only the turns %q ran, want three", got)
		}
	}
	if want := []string{"abcd", "newer", "abcd"}; !slices.Equal(got, want) {
		t.Errorf("the turns held %q, want %q", got, want)
	}
}
