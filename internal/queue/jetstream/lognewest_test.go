package jetstream

import (
	"context"
	"fmt"
	"maps"
	"strings"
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

// A LOG WHOSE LAST RECORD SOMEBODY REMOVED still ends at that one's sequence, and the walk
// ends at the newest there is. The fleet's own logs refuse a delete, so this is on a stream
// without that rule.
//
// Mutation: ask whether a member was behind by the log's last sequence.
func TestTheNewestOfALogWhoseLastRecordIsGone(t *testing.T) {
	t.Parallel()
	q, spec := newQueue(t), probeDomain()
	stream, err := q.JetStream().CreateStream(t.Context(), jetstream.StreamConfig{
		Name: spec.Name, Subjects: spec.Subjects, MaxMsgsPerSubject: 1, MaxMsgSize: int32(spec.MaxMessageBytes),
	})
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	want := map[string]uint64{}
	var last uint64
	for i := range 3 {
		subject := fmt.Sprintf("crewlet.probe.log.object.%d", i)
		if last, _, err = log.Append(t.Context(), subject, fmt.Sprintf("op-%d", i), nil, []byte("x")); err != nil {
			t.Fatalf("append: %v", err)
		}
		if i < 2 {
			want[subject] = last
		}
	}
	if err := stream.DeleteMsg(t.Context(), last); err != nil {
		t.Fatalf("delete the last record: %v", err)
	}
	if _, ends, err := log.Bounds(t.Context()); err != nil || ends != last {
		t.Fatalf("the log ends at %d (%v), want the deleted record's %d: the premise fails", ends, err, last)
	}
	if got, err := log.Newest(t.Context()); err != nil || !maps.Equal(got, want) {
		t.Fatalf("with its last record gone the walk found %v (%v), want %v", got, err, want)
	}
	_, _, at, held, err := log.At(t.Context(), last-2)
	if err != nil || !held {
		t.Fatalf("read the record before the newest: %t, %v", held, err)
	}
	if next, more, err := log.after(t.Context(), last-2, at); err != nil || !more || next != last-1 {
		t.Errorf("past %d the leader holds %d, %t (%v), want %d", last-2, next, more, err, last-1)
	}
}

// A SUBJECT WRITTEN AGAIN DURING THE WALK IS IN IT, at its new sequence: its old record is
// gone before the walk gets there, and left out it reads as one the log lost. A member that
// stays behind the leader fails the walk instead.
//
// Mutations: end where the log ended as the walk began; end with the iterator's own pending
// count alone.
func TestTheNewestOfASubjectWrittenAgainDuringTheWalk(t *testing.T) {
	t.Parallel()
	behind := func(newest uint64) func(context.Context, uint64, time.Time) (uint64, bool, error) {
		return func(_ context.Context, seq uint64, _ time.Time) (uint64, bool, error) {
			return newest, newest > seq, nil
		}
	}
	// The log held a, b and c at 1 to 3 as the walk began. Then b was written again, at 4.
	first, last := walkedMsg{subject: "a", seq: 1, pending: 1}, walkedMsg{subject: "c", seq: 3}
	newest := map[string]uint64{}
	records := &walkedRecords{msgs: []walkedMsg{first, last, {subject: "b", seq: 4}}}
	if err := walkNewest(t.Context(), records, newest, 3, time.Minute, behind(4)); err != nil {
		t.Fatal(err)
	}
	if want := map[string]uint64{"a": 1, "b": 4, "c": 3}; !maps.Equal(newest, want) {
		t.Errorf("the walk found %v, want %v", newest, want)
	}

	records = &walkedRecords{msgs: []walkedMsg{first, last}}
	err := walkNewest(t.Context(), records, map[string]uint64{}, 3, time.Millisecond, behind(4))
	if err == nil || !strings.Contains(err.Error(), "past 3") || !strings.Contains(err.Error(), "goes on to 4") {
		t.Errorf("the walk on a member behind its leader ends with %v, want what it lacks named", err)
	}
}

// walkedRecords delivers msgs and then nothing.
type walkedRecords struct {
	jetstream.MessagesContext
	msgs []walkedMsg
}

func (r *walkedRecords) Next(...jetstream.NextOpt) (jetstream.Msg, error) {
	if len(r.msgs) == 0 {
		return nil, context.DeadlineExceeded
	}
	msg := r.msgs[0]
	r.msgs = r.msgs[1:]
	return msg, nil
}

type walkedMsg struct {
	jetstream.Msg
	subject      string
	seq, pending uint64
}

func (m walkedMsg) Subject() string { return m.subject }

func (m walkedMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: m.seq}, NumPending: m.pending}, nil
}

// WHAT A LOG HOLDS AT OR PAST A SEQUENCE IS FOUND ACROSS THE RECORDS IT LOST, by its leader
// and through a consumer alike, and "nothing" is no error.
//
// Mutation: answer the sequence asked about, and the removed ones read as held.
func TestTheFirstRecordFromASequenceIsFoundPastTheLostOnes(t *testing.T) {
	t.Parallel()
	q := copyReadQueue(t)
	for seq := uint64(2); seq <= 5; seq++ {
		copyPublish(t, q, "copyread.a", seq)
	}
	stream, err := q.js.Stream(t.Context(), copiedStream)
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint64{2, 3, 5} {
		if err := stream.DeleteMsg(t.Context(), seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	byLeader, err := q.DomainLog(t.Context(), copiedStream)
	if err != nil {
		t.Fatal(err)
	}
	byConsumer, err := q.DomainLog(t.Context(), copiedStream)
	if err != nil {
		t.Fatal(err)
	}
	byConsumer.copies = q.copiesOf(copiedStream, byConsumer.leader)
	for how, log := range map[string]*DomainLog{"by its leader": byLeader, "through a consumer": byConsumer} {
		for from, want := range map[uint64]uint64{1: 1, 2: 4, 3: 4, 4: 4, 5: 0, 9: 0} {
			got, held, err := log.FirstFrom(t.Context(), from)
			if err != nil || got != want || held != (want > 0) {
				t.Errorf("%s: the first record from %d = %d (held %v, %v), want %d", how, from, got, held, err, want)
			}
		}
	}
}
