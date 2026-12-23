package search_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// restoredLog is the harness's log as a duty compares its rows with it, with what the
// trim removed as a test says.
type restoredLog struct {
	h *embedHarness

	removed    uint64
	removedErr error

	// unknown is a record signed under a key this node no longer holds.
	unknown uint64

	compared store.VectorsCompared
	walks    int
}

func (r *restoredLog) Newest(ctx context.Context) (map[string]uint64, error) {
	r.walks++
	return r.h.log.Newest(ctx)
}

func (r *restoredLog) Payload(ctx context.Context, seq uint64) ([]byte, bool, error) {
	if seq == r.unknown {
		return nil, true, statelog.ErrRecordUnverified
	}
	_, framed, _, held, err := r.h.log.At(ctx, seq)
	if err != nil || !held {
		return nil, false, err
	}
	return r.h.open(seq, framed), true, nil
}

func (r *restoredLog) Removed(context.Context) (uint64, error) { return r.removed, r.removedErr }

func (r *restoredLog) Compared(context.Context) (store.VectorsCompared, error) {
	return r.compared, nil
}

func (r *restoredLog) SetCompared(_ context.Context, at store.VectorsCompared) error {
	r.compared = at
	return nil
}

// logCopy is what a copy of the log holds: its records by sequence, and where it ends.
type logCopy struct {
	records map[uint64]logRecord
	end     uint64
}

// copyLog takes a copy of the log now.
func (h *embedHarness) copyLog() *logCopy {
	h.t.Helper()
	last, records := h.readLog(1)
	out := &logCopy{records: map[uint64]logRecord{}, end: last}
	for _, rec := range records {
		out.records[rec.seq] = rec
	}
	return out
}

// envelopeOf is the envelope of one record read off the log.
func (h *embedHarness) envelopeOf(rec logRecord) search.RecordEnvelope {
	h.t.Helper()
	env, err := search.DecodeEnvelope(h.open(rec.seq, rec.payload))
	if err != nil {
		h.t.Fatalf("read record %d: %v", rec.seq, err)
	}
	return env
}

// restore brings the log back from the copy, each record at its own sequence, so the
// next one written takes a sequence a lost record had. This node re-anchored its rows
// at the next generation, and followed the log from sequence followed.
//
// THE STREAM IS MADE ANEW, as the broker's directory is: a broker brought back
// remembers no message id of what it lost, and one that did would drop a vector
// published again as a duplicate.
func (h *embedHarness) restore(from *logCopy, followed uint64) {
	h.t.Helper()
	name, prefix := search.Domain{}.Stream().Name, topics.TrackerVectorsPrefix
	broker, declared := h.broker.JetStream(), h.stream.CachedInfo().Config
	if err := broker.DeleteStream(h.t.Context(), name); err != nil {
		h.t.Fatalf("take the log away: %v", err)
	}
	// BY THE BROKER'S OWN CALL: the queue does not provision a stream twice.
	stream, err := broker.CreateStream(h.t.Context(), declared)
	if err != nil {
		h.t.Fatalf("make the log again: %v", err)
	}
	h.stream = stream
	filler := prefix + ".filler.gone"
	for seq := uint64(1); seq <= from.end; seq++ {
		// A RECORD THE COPY LACKS leaves its sequence to one taken away below.
		subject, payload := filler, []byte(nil)
		if rec, held := from.records[seq]; held {
			about := h.envelopeOf(rec).Subject
			subject, payload = topics.LogSubject(prefix, string(about.Source), about.ID), rec.payload
		}
		ack, err := broker.Publish(h.t.Context(), subject, payload)
		if err != nil || ack.Sequence != seq {
			h.t.Fatalf("bring record %d back: %+v, %v", seq, ack, err)
		}
	}
	if err := stream.Purge(h.t.Context(), jetstream.WithPurgeSubject(filler)); err != nil {
		h.t.Fatalf("take the fillers away: %v", err)
	}
	h.consumed = from.end
	h.generation++
	h.placeCheckpoint(from.end, followed)
}

// placeCheckpoint has the estate stand at seq of the log in this generation, followed from
// sequence followed.
func (h *embedHarness) placeCheckpoint(seq, followed uint64) {
	h.t.Helper()
	if err := statelog.NameEstate(h.t.Context(), h.db.Replicated(), h.now); err != nil {
		h.t.Fatal(err)
	}
	if err := h.db.Replicated().Tx(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, followed_from, applied_fields)
			VALUES (?, ?, ?, 1, 0, ?, '[]')
			ON CONFLICT (stream) DO UPDATE SET generation = excluded.generation, seq = excluded.seq,
				followed_from = excluded.followed_from`,
			search.Domain{}.Stream().Name, int64(h.generation), int64(seq), int64(followed))
		return err
	}); err != nil {
		h.t.Fatalf("place the checkpoint: %v", err)
	}
}

// compare ticks the duty until it recorded a comparison that found nothing, applying the
// log after each tick, and answers how many records the ticks published.
func (h *embedHarness) compare(duty *search.Embedder) int {
	h.t.Helper()
	published := 0
	for range 8 {
		n, err := duty.Tick(h.t.Context())
		if err != nil {
			h.t.Fatalf("tick: %v", err)
		}
		published += n
		h.drain()
		if h.view.compared.Generation == h.generation {
			return published
		}
	}
	h.t.Fatalf("no comparison was finished after %d records", published)
	return 0
}

// generationOf is the generation of the record that wrote a source's vector.
func (h *embedHarness) generationOf(id string) uint32 {
	h.t.Helper()
	var version int64
	if err := h.db.Replicated().Read(h.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(h.t.Context(),
			`SELECT version FROM kb_vectors WHERE source_id = ?`, id).Scan(&version)
	}); err != nil {
		h.t.Fatalf("read %s's vector: %v", id, err)
	}
	return statelog.Unpack("", version).Generation
}

// embedded seeds and embeds one task a tick, so each stands at a sequence of its own in
// the order given, and answers what a copy taken after the first `copied` of them holds.
func (h *embedHarness) embedded(copied int, ids ...string) *logCopy {
	h.t.Helper()
	var out *logCopy
	for i, id := range ids {
		if i == copied {
			out = h.copyLog()
		}
		h.seedTitled(id, id, "the body of "+id)
		if _, err := h.duty.Tick(h.t.Context()); err != nil {
			h.t.Fatalf("tick: %v", err)
		}
		h.drain()
	}
	if out == nil {
		out = h.copyLog()
	}
	if h.consumed != uint64(len(ids)) {
		h.t.Fatalf("setup: %d sources stand at %d", len(ids), h.consumed)
	}
	return out
}

// THE VECTORS A RESTORED LOG LOST ARE PUBLISHED AGAIN, AT NO PROVIDER CALL, and only
// those: nothing else ever sends them, since the duty's own row says each is embedded.
// Once nothing is missing the log is not read again.
//
// Mutations: no comparison, and nothing is published; every older row, and the one the
// copy holds goes out too; the comparison recorded before it found nothing, or never.
func TestTheVectorsARestoredLogLostArePublishedAgain(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	copied := h.embedded(1, "t-kept", "t-lost", "t-too")
	sent := len(h.embedder.sent())
	was := h.storedRow(search.SourceTask, "t-lost")
	h.restore(copied, 2)

	if n := h.compare(h.duty); n != 2 {
		t.Fatalf("the duty published %d records, want the two the log lost", n)
	}
	if again := len(h.embedder.sent()) - sent; again != 0 {
		t.Errorf("it asked the provider %d times for vectors it held", again)
	}
	for id, want := range map[string]uint32{"t-kept": 0, "t-lost": 1, "t-too": 1} {
		if got := h.generationOf(id); got != want {
			t.Errorf("%s's vector is of generation %d, want %d", id, got, want)
		}
	}
	if got := h.storedRow(search.SourceTask, "t-lost"); got.sha != was.sha || got.rev != was.rev ||
		got.container != was.container || !bytes.Equal(got.embedding, was.embedding) {
		t.Errorf("the row came back as another one: %+v, want %+v", got, was)
	}
	walks := h.view.walks
	if n := h.compare(h.duty); n != 0 || h.view.walks != walks {
		t.Errorf("a tick after a finished comparison published %d and read the log %d times",
			n, h.view.walks-walks)
	}
}

// A COMPARISON CUT OFF PART-WAY IS TAKEN UP WHERE IT STOPPED, by any duty: what is left
// is read off the rows and the log.
//
// Mutation: the comparison recorded as it begins, and the second vector is never sent.
func TestAComparisonCutOffSendsTheRestLater(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	copied := h.embedded(1, "t-kept", "t-lost", "t-too")
	h.restore(copied, 2)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cut := h.dutyWithin(cutOffPast{h: h, end: h.consumed, stop: stop}, h.tasks())
	if n, err := cut.Tick(ctx); n != 1 || err == nil {
		t.Fatalf("setup: the cut-off tick published %d (%v), want one and why it stopped", n, err)
	}
	h.drain()
	if n := h.compare(h.dutyOver(h.tasks())); n != 1 {
		t.Fatalf("the next duty published %d records, want the one that was left", n)
	}
	for _, id := range []string{"t-lost", "t-too"} {
		if got := h.generationOf(id); got != 1 {
			t.Errorf("%s's vector is of generation %d, want 1", id, got)
		}
	}
}

// cutOffPast ends a tick once the log grew past end.
type cutOffPast struct {
	h    *embedHarness
	end  uint64
	stop context.CancelFunc
}

func (c cutOffPast) Advanced() {
	if last, err := c.h.log.End(context.WithoutCancel(c.h.t.Context())); err == nil && last > c.end {
		c.stop()
	}
}
func (cutOffPast) Exempt() func() { return func() {} }

// A WITHDRAWAL THE LOG LOST IS PUBLISHED AGAIN, and only one: a vector this node has not
// seen yet looks the same, a record with no row.
//
// Mutations: no position asked for, and a vector written since is withdrawn on every
// node; the body not read, and the withdrawal the copy holds goes out again.
func TestAWithdrawalARestoredLogLostIsPublishedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		followed uint64
		want     int
	}{
		"both stand below where the log goes on":  {followed: 5, want: 1},
		"written since the restore":               {followed: 2, want: 0},
		"where the log goes on from is not known": {want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newEmbedHarness(t)
			h.embedded(0, "t-kept", "t-gone", "t-before")
			h.withdraw("t-before")
			copied := h.copyLog()
			h.withdraw("t-gone")
			h.restore(copied, tc.followed)

			if n := h.compare(h.duty); n != tc.want {
				t.Fatalf("the duty published %d records, want %d", n, tc.want)
			}
			if tc.want == 0 {
				return
			}
			_, records := h.readLog(copied.end + 1)
			if env := h.envelopeOf(records[0]); env.Op != search.OpForget || env.Subject.ID != "t-gone" {
				t.Fatalf("it published %s of %s, want t-gone's withdrawal", env.Op, env.Subject)
			}
		})
	}
}

// A RECORD UNDER A KEY DROPPED SINCE ENDS NO COMPARISON: the restored log holds one again
// after a rotation, these rows hold nothing of it, and nobody can read which it is. It is
// withdrawn, once, and the comparison after finds nothing left.
//
// Mutation: take it for a failure, and every tick fails on it.
func TestARecordUnderADroppedKeyIsWithdrawn(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	h.embedded(0, "t-kept", "t-before")
	h.withdraw("t-before")
	copied := h.copyLog()
	h.restore(copied, copied.end+1)
	h.view.unknown = copied.end

	if n := h.compare(h.duty); n != 1 {
		t.Fatalf("the duty published %d records, want the one withdrawal", n)
	}
	_, records := h.readLog(copied.end + 1)
	if env := h.envelopeOf(records[0]); env.Op != search.OpForget || env.Subject.ID != "t-before" {
		t.Fatalf("it published %s of %s, want t-before's withdrawal", env.Op, env.Subject)
	}
}

// withdraw removes a task and publishes its vector's withdrawal.
func (h *embedHarness) withdraw(id string) {
	h.t.Helper()
	h.removeTask(id)
	if n, err := h.duty.Tick(h.t.Context()); err != nil || n != 1 {
		h.t.Fatalf("withdraw %s: %d records, %v", id, n, err)
	}
	h.drain()
}

// WHAT CANNOT BE JUDGED IS LEFT ALONE AND ASKED AGAIN: a record the trim removed is in a
// snapshot, and while nobody can say what it removed the comparison is not finished,
// though what is lost for certain goes out.
//
// Mutations: a vanished record counts as lost, and the trimmed one is sent; an unread
// answer counts as none, or ends the comparison.
func TestAVectorTheTrimRemovedIsNotPublishedAgain(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	copied := h.embedded(2, "t-trimmed", "t-kept", "t-lost")
	delete(copied.records, 1)
	h.restore(copied, 3)

	h.view.removedErr = errors.New("the coordination store is away")
	if n, err := h.duty.Tick(t.Context()); n != 1 {
		t.Fatalf("the tick published %d (%v), want the one that is lost for certain", n, err)
	}
	h.drain()
	if n, err := h.duty.Tick(t.Context()); n != 0 || !errors.Is(err, h.view.removedErr) ||
		h.view.compared.Generation != 0 {
		t.Fatalf("the tick published %d (%v) and recorded %+v, want nothing, the reason, and no comparison",
			n, err, h.view.compared)
	}
	h.view.removedErr, h.view.removed = nil, 2
	if n := h.compare(h.duty); n != 0 || h.generationOf("t-trimmed") != 0 {
		t.Fatalf("the duty published %d records of a vector the trim removed", n)
	}
}

// NOTHING IS COMPARED WHERE NOTHING CAN BE CONCLUDED: on a log nobody restored, and on a
// node that has not applied the whole of it. An adopted snapshot is other rows, compared
// at the same generation again.
//
// Mutations: a walk at generation 0, the cost of every fleet that never restored; the
// standing not asked; the copy of the estate left out of what is recorded.
func TestALogIsComparedOnceARestoreAndACopy(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	copied := h.embedded(1, "t-kept", "t-lost")
	h.placeCheckpoint(h.consumed, 0)
	if n, err := h.duty.Tick(t.Context()); err != nil || n != 0 || h.view.walks != 0 {
		t.Fatalf("on a log nobody restored it published %d (%v) and read the log %d times", n, err, h.view.walks)
	}
	h.restore(copied, 2)
	applied := h.consumed
	h.consumed = 0
	if n, err := h.duty.Tick(t.Context()); err != nil || n != 0 || h.view.walks != 0 {
		t.Fatalf("behind the log it published %d (%v) and read the log %d times", n, err, h.view.walks)
	}
	h.consumed = applied
	if n := h.compare(h.duty); n != 1 {
		t.Fatalf("the duty published %d records, want 1", n)
	}
	done, walks := h.view.compared, h.view.walks
	h.view.compared.EstateInstance = "the copy this node held before"
	if n, err := h.duty.Tick(t.Context()); err != nil || n != 0 || h.view.walks != walks+1 || h.view.compared != done {
		t.Fatalf("another copy of the estate was compared %d times (%v) and left %+v, want once and %+v",
			h.view.walks-walks, err, h.view.compared, done)
	}
}

// ANOTHER MODEL'S VECTORS ARE NOT SENT AGAIN: the duty embeds their sources anew.
func TestAnotherModelsVectorsAreNotPublishedAgain(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	copied := h.embedded(0, "t-lost")
	h.restore(copied, 1)
	if err := h.db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE kb_vectors SET model = 'retired'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := h.dutyOver(quietCorpus{}).Tick(t.Context()); err != nil || n != 0 {
		t.Fatalf("the duty published %d records of a retired model (%v)", n, err)
	}
}

// quietCorpus is the tasks with nothing to embed or withdraw.
type quietCorpus struct{}

func (quietCorpus) Source() search.Source { return search.SourceTask }
func (quietCorpus) Stale(context.Context, string, int, int, search.Held) ([]search.Document, []string, error) {
	return nil, nil, nil
}
func (quietCorpus) Coverage(context.Context, string, int) (int, int, error) { return 0, 0, nil }

// THE INDEX COMES BACK WITH THE VECTORS, as it was trained: a node that never applied it
// searches with the one before, and the duty's own node reads its row as installed. More
// vectors than a tick embeds are sent over several, and the comparison waits for the last.
//
// Mutations: the index left out; its rollout left to the rows, which this node filed
// already; the comparison recorded while vectors are left.
func TestTheIndexARestoredLogLostIsPublishedAgain(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{true, false} {
		t.Run(fmt.Sprintf("with every vector %t", all), func(t *testing.T) {
			t.Parallel()
			h := newEmbedHarness(t)
			embedder := topicalEmbedder{width: 128, topics: 8, requests: new(atomic.Int64)}
			duty := indexDuty(t, h, embedder, h.standing(), func() time.Time { return h.now })
			h.seedTasks(taskBodies(2_000))
			before, _ := runToRest(t, h, duty, embedder.width)
			if before.Head.Lists == 0 || before.Sources <= search.EmbedSourcesPerTick {
				t.Fatalf("setup: %d sources came to rest with %+v", before.Sources, before.Head)
			}
			centroids, requests := h.centroids(), embedder.requests.Load()

			// THE COPY IS FROM BEFORE ANY OF IT, or lacks the rollout alone.
			copied := &logCopy{}
			if !all {
				copied = h.copyLog()
				for seq, rec := range copied.records {
					if h.envelopeOf(rec).Op == search.OpReassign {
						delete(copied.records, seq)
					}
				}
			}
			h.restore(copied, copied.end+1)
			h.compare(duty)
			after, _ := runToRest(t, h, duty, embedder.width)
			if !bytes.Equal(h.centroids(), centroids) || after.Head.Lists != before.Head.Lists ||
				after.Head.TrainedOn != before.Head.TrainedOn || after.Stale() != 0 {
				t.Errorf("the index came to rest as %+v, want the one trained before, %+v", after, before)
			}
			// THE NODES THE INDEX IS SENT FOR stand at another generation than the duty's.
			h.peerFilesEveryRow(after)
			if got := embedder.requests.Load(); got != requests {
				t.Errorf("the duty asked the provider %d times", got-requests)
			}
			ops := map[search.Op]int{}
			_, records := h.readLog(copied.end + 1)
			for _, rec := range records {
				ops[h.envelopeOf(rec).Op]++
			}
			if all && (ops[search.OpEmbed] != before.Sources || ops[search.OpCentroids] != 1 || ops[search.OpReassign] == 0) {
				t.Errorf("the duty published %v, want every vector, the index once and its rollout", ops)
			}
			if !all && (len(ops) != 1 || ops[search.OpReassign] != h.batches()) {
				t.Errorf("the duty published %v, want the %d batches of the rollout alone", ops, h.batches())
			}
		})
	}
}

// centroids is the installed index's centroids.
func (h *embedHarness) centroids() []byte {
	h.t.Helper()
	var out []byte
	h.read(`SELECT centroids FROM kb_ivf_centroids`, &out)
	return out
}

// batches is how many batches the installed index's rollout has.
func (h *embedHarness) batches() int {
	h.t.Helper()
	var out int
	h.read(`SELECT COUNT(*) FROM kb_ivf_rollout`, &out)
	return out
}

func (h *embedHarness) read(statement string, into any) {
	h.t.Helper()
	if err := h.db.Replicated().Read(h.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(h.t.Context(), statement).Scan(into)
	}); err != nil {
		h.t.Fatalf("%s: %v", statement, err)
	}
}

// tasks is the corpus of this harness's tasks.
func (h *embedHarness) tasks() search.Corpus {
	return search.TaskCorpus{DB: h.db.Replicated().Reader()}
}

// THE DUTY IS REFUSED WITHOUT A LOG TO COMPARE WITH, by the field's name.
func TestADutyThatCannotCompareIsRefused(t *testing.T) {
	t.Parallel()
	h := newEmbedHarness(t)
	_, err := search.NewEmbedder(search.EmbedDeps{
		Publisher: h.publisher, Estate: h.db.Replicated().Reader(), Log: search.Domain{}.Stream().Name,
		Standing: h.standing(), Embedder: h.embedder, Model: embedModel,
		Corpora: []search.Corpus{h.tasks()}, Budget: unbounded{}, Refusals: search.NewRefusals(),
		Now: func() time.Time { return h.now },
	})
	if err == nil || !strings.Contains(err.Error(), "EmbedDeps.Restored") {
		t.Fatalf("a duty with no log to compare with built as %v, want a refusal naming EmbedDeps.Restored", err)
	}
}
