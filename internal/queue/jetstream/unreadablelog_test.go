package jetstream

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// logIn is spec's log on a broker that keeps it under dir, until stop: one started
// there again has none of its records in memory.
func logIn(t *testing.T, dir string, spec DomainStream) (q *Queue, log *DomainLog, stop func()) {
	t.Helper()
	q, err := Open(t.Context(), Config{ServerName: "member", StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stop = func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("Stop: %v", err)
		}
	}
	t.Cleanup(stop)
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	if log, err = q.DomainLog(t.Context(), spec.Name); err != nil {
		t.Fatalf("DomainLog: %v", err)
	}
	return q, log, stop
}

// A RECORD THE LOG HOLDS AND COULD NOT READ IS NEITHER AN EMPTY SUBJECT NOR A
// TRIMMED ONE: a writer whose append was refused publishes again at zero over an
// empty subject, and a reanchor steps over a record that is gone. Below the log's
// first record and past its last there is none, once its files open.
//
// Mutations, each red: answer LastSeq, or At, on the first read's word; take what
// lies past a sequence for the record there.
func TestALogsUnreadableRecordIsNotAbsent(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	const subject = "crewlet.probe.log.object.a"
	_, log, stop := logIn(t, dir, probeDomain())
	trimmed := appendHeard(t, log, subject).seq
	at := appendHeard(t, log, subject).seq
	if err := log.Purge(t.Context(), at); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	stop()
	_, log, _ = logIn(t, dir, probeDomain())
	mend := brokertest.Unopenable(t, dir, probeDomain().Name)
	stored, err := log.js.Stream(t.Context(), probeDomain().Name)
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := stored.GetLastMsgForSubject(t.Context(), subject); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("one read of the record = %+v, %v: the case's fault is not there", msg, err)
	}
	if seq, found, err := log.LastSeq(t.Context(), subject); !errors.Is(err, jsapi.ErrUnread) || found {
		t.Errorf("LastSeq of a record the server cannot read = %d, %v, %v; want ErrUnread", seq, found, err)
	}
	if _, found, err := log.LastSeq(t.Context(), "crewlet.probe.log.object.never"); err != nil || found {
		t.Errorf("LastSeq of a subject never written = %v, %v; want it empty", found, err)
	}
	if _, _, _, held, err := log.At(t.Context(), at); !errors.Is(err, jsapi.ErrUnread) || held {
		t.Errorf("At of a record the server cannot read = %v, %v; want ErrUnread", held, err)
	}
	mend()
	if seq, found, err := log.LastSeq(t.Context(), subject); err != nil || !found || seq != at {
		t.Errorf("LastSeq once its file opens = %d, %v, %v; want %d", seq, found, err, at)
	}
	if _, _, _, held, err := log.At(t.Context(), at); err != nil || !held {
		t.Errorf("At once its file opens = %v, %v; want the record", held, err)
	}
	for name, seq := range map[string]uint64{"a trimmed record": trimmed, "a sequence past the last": at + 1} {
		if _, _, _, held, err := log.At(t.Context(), seq); err != nil || held {
			t.Errorf("At of %s = %v, %v; want nothing there", name, held, err)
		}
	}
}

// A LOG THAT KEEPS ONE RECORD A SUBJECT HAS GAPS BETWEEN ITS ENDS: a record
// replaced there is gone, neither unread nor the one that follows it.
//
// Mutation: take what lies past a sequence for the record there, and it is held.
func TestAReplacedRecordIsGone(t *testing.T) {
	t.Parallel()
	spec := probeDomain()
	spec.MaxPerSubject = 1
	log, err := domainQueue(t, spec).DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("DomainLog: %v", err)
	}
	appendHeard(t, log, "crewlet.probe.log.object.a")
	replaced := appendHeard(t, log, "crewlet.probe.log.object.b").seq
	appendHeard(t, log, "crewlet.probe.log.object.b")
	if _, _, _, held, err := log.At(t.Context(), replaced); err != nil || held {
		t.Errorf("At of a replaced record = %v, %v; want it gone", held, err)
	}
}

// A READ THROUGH A CONSUMER IS NO BETTER INFORMED: in a log with a gap the server
// opens a file to count what a consumer has to come, and where the file does not open
// it counts nothing (nats-server v2.15.4, streamNumPending). So nothing to come is
// nothing held only where the leader's index, or the newest record's place, agrees.
//
// Mutation: answer any of them on its consumer's count, and the record is not there.
func TestAConsumersReadOfAnUnreadableRecordFails(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	spec := probeDomain()
	spec.MaxPerSubject = 1
	_, log, stop := logIn(t, dir, spec)
	appendHeard(t, log, "crewlet.probe.log.object.a")
	appendHeard(t, log, "crewlet.probe.log.object.b")
	at := appendHeard(t, log, "crewlet.probe.log.object.b").seq
	stop()
	q, log, _ := logIn(t, dir, spec)
	copies := q.copiesOf(log.name, log.leader)
	mend := brokertest.Unopenable(t, dir, log.name)
	reads := map[string]func() (bool, error){
		"at its sequence": func() (bool, error) {
			found, err := copies.at(t.Context(), at)
			return found.held, err
		},
		"as the newest": func() (bool, error) {
			_, found, err := copies.last(t.Context(), ">")
			return found, err
		},
		"as the first from its sequence": func() (bool, error) {
			found, err := copies.next(t.Context(), at)
			return found.held, err
		},
		"as the first on its subject from there": func() (bool, error) {
			found, err := copies.nextOn(t.Context(), "crewlet.probe.log.object.b", at)
			return found.held, err
		},
		"as the oldest since an instant": func() (bool, error) {
			oldest, err := copies.since(t.Context(), time.Unix(1, 0))
			return oldest.Seq > 0, err
		},
	}
	for name, read := range reads {
		if found, err := read(); !errors.Is(err, jsapi.ErrUnread) || found {
			t.Errorf("the record read %s, its file unreadable = %v, %v; want ErrUnread", name, found, err)
		}
	}
	mend()
	for name, read := range reads {
		if found, err := read(); err != nil || !found {
			t.Errorf("the record read %s, once its file opens = %v, %v; want it", name, found, err)
		}
	}
	for name, seq := range map[string]uint64{"a replaced record": at - 1, "a sequence past the last": at + 1} {
		if got, err := copies.at(t.Context(), seq); err != nil || got.held {
			t.Errorf("%s = %+v, %v; want nothing there", name, got, err)
		}
	}
}

// A LOG'S RECORDS SINCE AN INSTANT, AND THE ONE BELOW A SEQUENCE, ARE NEVER READ PAST A
// FILE ITS LEADER CANNOT READ, by the leader or through a consumer: the trim keeps from
// the first, and a restored log's rows go on from it.
//
// Mutations: take the server's search by instant for the answer, and the first record of
// the next file is the oldest, 60 records too late; look for the one below by instant.
func TestALogIsNeverReadPastAFileItsLeaderCannotRead(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	// ONE RECORD REPLACED near the end: a consumer of a log with no gap is told of
	// records to come by the log's ends, and its read of them ends in its deadline.
	spec := probeDomain()
	spec.MaxPerSubject = 1
	_, log, stop := logIn(t, dir, spec)
	// 60 KB each, so the log's files, a quarter of its ceiling at most, are three.
	const records, asked, replaced = 180, uint64(5), 170
	stored := map[uint64]time.Time{}
	for i := range records {
		if i == records-1 {
			i = replaced
		}
		seq, _, err := log.Append(t.Context(), fmt.Sprintf("crewlet.probe.log.object.%d", i), "", nil, make([]byte, 60<<10))
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		_, _, at, held, err := log.At(t.Context(), seq)
		if err != nil || !held {
			t.Fatalf("read %d: %v, %v", seq, held, err)
		}
		stored[seq] = at
	}
	stop()
	q, log, _ := logIn(t, dir, spec)
	copies := q.copiesOf(log.name, log.leader)
	mend := brokertest.UnopenableBlock(t, dir, log.name, 1)
	if passed, err := copies.sinceDelivered(t.Context(), stored[asked]); err != nil || passed.Seq <= asked {
		t.Fatalf("the server's own search since %d's instant = %+v, %v: the case's fault is not there", asked, passed, err)
	}
	reads := map[string]struct {
		since  func(time.Time) (uint64, error)
		before func(uint64) (time.Time, error)
	}{
		"by the leader": {
			since: func(at time.Time) (uint64, error) {
				seq, _, _, err := log.Since(t.Context(), at)
				return seq, err
			},
			before: func(seq uint64) (time.Time, error) {
				at, _, err := log.Before(t.Context(), seq)
				return at, err
			},
		},
		"through a consumer": {
			since: func(at time.Time) (uint64, error) {
				oldest, err := copies.since(t.Context(), at)
				return oldest.Seq, err
			},
			before: func(seq uint64) (time.Time, error) {
				newest, err := copies.before(t.Context(), seq)
				return newest.At, err
			},
		},
	}
	for name, read := range reads {
		if seq, err := read.since(stored[asked]); !errors.Is(err, jsapi.ErrUnread) {
			t.Errorf("the oldest record since %d's instant, its file unreadable, %s = %d, %v; want ErrUnread", asked, name, seq, err)
		}
		if at, err := read.before(asked + 1); !errors.Is(err, jsapi.ErrUnread) {
			t.Errorf("the newest record below %d, its file unreadable, %s = %s, %v; want ErrUnread", asked+1, name, at, err)
		}
		if seq, err := read.since(stored[records]); err != nil || seq != records {
			t.Errorf("the oldest record since the last one's instant, in a file that opens, %s = %d, %v; want %d", name, seq, err, records)
		}
		if at, err := read.before(records); err != nil || !at.Equal(stored[records-1]) {
			t.Errorf("the newest record below the last, in a file that opens, %s = %s, %v; want %s", name, at, err, stored[records-1])
		}
	}
	mend()
	for name, read := range reads {
		if seq, err := read.since(stored[asked]); err != nil || seq != asked {
			t.Errorf("the oldest record since %d's instant, once its file opens, %s = %d, %v", asked, name, seq, err)
		}
		if at, err := read.before(asked + 1); err != nil || !at.Equal(stored[asked]) {
			t.Errorf("the newest record below %d, once its file opens, %s = %s, %v; want %s", asked+1, name, at, err, stored[asked])
		}
	}
}
