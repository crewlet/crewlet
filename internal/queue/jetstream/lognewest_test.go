package jetstream

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// THE NEWEST SEQUENCE OF EVERY SUBJECT IS READ IN ONE WALK, past more records than one
// pull carries, and a log that holds nothing answers so rather than waiting for a record.
func TestTheNewestOfEverySubjectIsReadInOneWalk(t *testing.T) {
	t.Parallel()
	spec := probeDomain()
	spec.MaxPerSubject = 1
	q := domainQueue(t, spec)
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	if got, err := log.Newest(t.Context()); err != nil || len(got) != 0 {
		t.Fatalf("an empty log holds %v (%v), want nothing", got, err)
	}
	want := map[string]uint64{}
	const subjects = 1_200
	for i := range subjects + 100 {
		subject := fmt.Sprintf("crewlet.probe.log.object.%d", i%subjects)
		seq, _, err := log.Append(t.Context(), subject, fmt.Sprintf("op-%d", i), nil, []byte("x"))
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		want[subject] = seq
	}
	got, err := log.Newest(t.Context())
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("the walk found %d subjects (%v), want the %d with their newest sequence", len(got), err, len(want))
	}

	// ITS LAST RECORD PURGED, the log still ends at that one's sequence, and whether a
	// member was behind is asked of the leader. Mutation: ask by the sequence.
	newest := fmt.Sprintf("crewlet.probe.log.object.%d", 99)
	stream, err := q.JetStream().Stream(t.Context(), spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context(), jetstream.WithPurgeSubject(newest)); err != nil {
		t.Fatalf("purge the last record: %v", err)
	}
	last := want[newest]
	delete(want, newest)
	if got, err := log.Newest(t.Context()); err != nil || !maps.Equal(got, want) {
		t.Fatalf("with its last record purged the walk found %d subjects (%v), want %d", len(got), err, len(want))
	}
	_, _, at, held, err := log.At(t.Context(), last-2)
	if err != nil || !held {
		t.Fatalf("read the record before the newest: %t, %v", held, err)
	}
	if next, more, err := log.after(t.Context(), last-2, at); err != nil || !more || next != last-1 {
		t.Errorf("past %d the leader holds %d, %t (%v), want %d", last-2, next, more, err, last-1)
	}

	// EMPTIED, its last sequence outlives its records.
	if err := log.Purge(t.Context(), subjects+101); err != nil {
		t.Fatalf("purge: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if got, err := log.Newest(ctx); err != nil || len(got) != 0 {
		t.Fatalf("an emptied log holds %v (%v), want nothing", got, err)
	}
}
