package jetstream

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
)

// A LOOK HOLDS BACK NO MAIL THAT ITS SEAT IS DONE WITH, neither what it brought nor what lay past its
// limit: a stream kept by interest keeps what any consumer still wants, and a look's wants all of it,
// acknowledging none, until it is gone a moment later.
//
// Mutation: in jsapi keep a pass's consumer for an hour after its reader.
func TestALookHoldsBackNoMailThatIsDoneWith(t *testing.T) {
	t.Parallel()
	q := copyReadQueue(t)
	const topic, group, mail, most = "seat.done", "grp", 8, 3
	if _, err := q.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatal(err)
	}
	for range mail {
		if err := q.Publish(t.Context(), topic, &events.Event{Type: "mail"}); err != nil {
			t.Fatal(err)
		}
	}
	stream, err := q.streamFor(t.Context(), topic)
	if err != nil {
		t.Fatal(err)
	}
	seat, err := q.js.Consumer(t.Context(), stream, consumerName(topic, group))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := seat.Fetch(mail, jetstream.FetchMaxWait(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var taken []jetstream.Msg
	for msg := range batch.Messages() {
		taken = append(taken, msg)
	}
	if len(taken) != mail {
		t.Fatalf("premise: the seat took %d messages, want %d (%v)", len(taken), mail, batch.Error())
	}
	if looked, err := q.Backlog(t.Context(), topic, group, most); err != nil || len(looked) != most {
		t.Fatalf("the look = %d messages, %v; want %d", len(looked), err, most)
	}
	for _, msg := range taken {
		if err := msg.DoubleAck(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "the stream to let go of the mail its seat is done with", func() bool {
		held, err := q.js.Stream(t.Context(), stream)
		return err == nil && held.CachedInfo().State.Msgs == 0
	})
}
