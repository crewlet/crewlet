package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// WHAT A RESTORED LOG LOST, published again.
//
// A broker brought back from an older copy lacks the newest vectors. The nodes that had
// applied them keep their rows ([statelog.StartAfter]), no other ever sees them, and
// nothing sends them: the duty's own row says the source is embedded. So once a restore
// it compares its rows with the log and publishes what the log lacks: the stored vector,
// at no provider call; a withdrawal; the semantic index.
//
// NO LIST OF WHAT IS LEFT is kept. A record published again raises its row's
// generation once applied, so the next comparison finds only the rest, on this node
// after a crash or on the one that takes the duty over.

// RestoredLog is the vectors' log as the comparison reads it, and where this node
// keeps what it last compared.
type RestoredLog interface {
	// Newest is the newest sequence the log holds on each of its subjects.
	Newest(ctx context.Context) (map[string]uint64, error)

	// Payload is the record at a sequence, false where the log no longer holds it.
	Payload(ctx context.Context, seq uint64) ([]byte, bool, error)

	// Removed is the first sequence the trim has not removed of this stream, zero
	// where it removed none. An error is "not known", never "none".
	Removed(ctx context.Context) (uint64, error)

	// Compared is what a comparison last found nothing of lost under, the zero value
	// where there was none, and SetCompared records it.
	Compared(ctx context.Context) (store.VectorsCompared, error)
	SetCompared(ctx context.Context, at store.VectorsCompared) error
}

// comparison is one comparison of these rows with the log.
type comparison struct {
	// at is the generation the log is read under and followed the first sequence read
	// of it after the restore, zero where unknown ([statelog.Checkpoint.FollowedFrom]).
	at       uint32
	followed uint64

	// newest is what the log holds, by subject.
	newest map[string]uint64

	now time.Time
}

// standing is what a comparison says of one row.
type standing int

const (
	// rowKept is a row whose record the log holds, or that a later one replaced.
	rowKept standing = iota
	// rowLost is a row whose record the restored log lacks.
	rowLost
	// rowGone is a row with nothing on the log: lost, or removed by the trim, which
	// takes only what a node's snapshot holds ([comparison.trimmed]).
	rowGone
)

// of judges the row written by the record at version.
func (c comparison) of(subject Subject, version int64) standing {
	row := statelog.Unpack("", version)
	newest, held := c.newest[logSubject(subject)]
	switch {
	case row.Generation >= c.at, held && newest >= row.Seq:
		return rowKept
	case c.followed > 0 && held && newest >= c.followed:
		// WRITTEN SINCE THE RESTORE, so newer than any row of the history before.
		return rowKept
	case held, c.followed > 0 && row.Seq >= c.followed:
		// AN OLDER RECORD, which this row's would have replaced; or a sequence the
		// restored log gave out again.
		return rowLost
	}
	return rowGone
}

// trimmed reports whether the log is without a row's record because retention removed
// it: below what the trim removed, or older than the log keeps anything.
func (c comparison) trimmed(version int64, written time.Time, removed uint64) bool {
	return statelog.Unpack("", version).Seq < removed || c.now.Sub(written) >= VectorLogMaxAge
}

// logSubject is subject as the vectors' log spells it.
func logSubject(subject Subject) string {
	return topics.LogSubject(topics.TrackerVectorsPrefix, string(subject.Source), subject.ID)
}

// lostRow is one vector to publish again, by the version it was judged at.
type lostRow struct {
	subject Subject
	version int64
	written time.Time
}

// republishLost publishes up to [EmbedSourcesPerTick] of what a restored log lost and
// reports how many, or nothing where this copy of the rows was already compared at the
// log's generation.
//
// ONLY WITH THE WHOLE LOG APPLIED, as the index's step: a record not yet applied looks
// like one these rows had dropped.
func (e *Embedder) republishLost(ctx context.Context, dim int) (int, error) {
	at, followed, owed, err := e.comparisonOwed(ctx)
	if err != nil || !owed {
		return 0, err
	}
	standing, err := e.deps.Standing(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the vector log's standing: %w", err)
	}
	if !standing.Current {
		return 0, nil
	}
	c := comparison{at: at.Generation, followed: followed, now: e.deps.Now()}
	// THE ROWS BEFORE THE LOG, so a record written in between reads as newer than its
	// row and never as a row with no record.
	rows, held, err := e.olderRows(ctx, c.at, dim)
	if err != nil {
		return 0, err
	}
	if c.newest, err = e.deps.Restored.Newest(ctx); err != nil {
		return 0, fmt.Errorf("read what the vector log holds: %w", err)
	}
	e.deps.Budget.Advanced()

	lost, unknown := e.lostRows(ctx, c, rows)
	published, more, err := e.republishRows(ctx, dim, lost)
	if err != nil {
		return published, err
	}
	if !more {
		n, left, forgetErr := e.withdrawAgain(ctx, c, held, EmbedSourcesPerTick-published)
		published, more = published+n, left
		if forgetErr != nil {
			return published, forgetErr
		}
	}
	n, err := e.republishIndex(ctx, c, dim)
	published += n
	if err != nil {
		return published, err
	}
	if published > 0 || more {
		// NOT YET THROUGH: what was sent has to be applied and compared again.
		e.deps.Logger.InfoContext(ctx, "search_lost_vectors_republished", "records", published,
			"more", more, "generation", c.at,
			"detail", "the vectors' log was restored from an older copy, and this node "+
				"published what it held and the log lacked, at no provider call")
		return published, nil
	}
	if unknown != nil {
		return 0, fmt.Errorf("some vectors aren't on the log, and whether the trim removed them "+
			"couldn't be read, so they are compared again on the next tick: %w", unknown)
	}
	return 0, e.deps.Restored.SetCompared(ctx, at)
}

// comparisonOwed is what the rows stand under now, the position the log was followed
// from, and whether no comparison was finished under it.
//
// GENERATION 0 OWES NOTHING: nobody restored that log.
func (e *Embedder) comparisonOwed(ctx context.Context) (store.VectorsCompared, uint64, bool, error) {
	var none store.VectorsCompared
	checkpoint, found, err := statelog.CheckpointOf(ctx, e.deps.Estate, e.deps.Log)
	if err != nil || !found || checkpoint.At.Generation == 0 {
		return none, 0, false, err
	}
	at := store.VectorsCompared{Generation: checkpoint.At.Generation}
	if err = e.deps.Estate.Read(ctx, func(tx *sql.Tx) (err error) {
		at.EstateInstance, err = statelog.EstateInstance(ctx, tx)
		return err
	}); err != nil {
		return none, 0, false, fmt.Errorf("read which copy of the estate the vectors are in: %w", err)
	}
	compared, err := e.deps.Restored.Compared(ctx)
	return at, checkpoint.FollowedFrom, err == nil && compared != at, err
}

// olderRowsStatement is every vector of one source with the record that wrote it, a
// range of the primary key. Its columns stand on both sides of the embedding, so it
// reads each row whole: once a tick until a comparison finds nothing left.
const olderRowsStatement = `
	SELECT source_id, model, dim, version, embedded_at FROM kb_vectors WHERE source = ?`

// olderRows is every row in the space being embedded that an older generation's record
// wrote, and the log subject of every row at all.
//
// ANOTHER MODEL'S ROWS are not published again: the duty embeds their sources anew.
func (e *Embedder) olderRows(ctx context.Context, generation uint32, dim int) ([]lostRow, map[string]bool, error) {
	var older []lostRow
	held := map[string]bool{}
	err := e.deps.Estate.Read(ctx, func(tx *sql.Tx) error {
		older, held = nil, map[string]bool{}
		for _, corpus := range e.deps.Corpora {
			rows, err := tx.QueryContext(ctx, olderRowsStatement, string(corpus.Source()))
			if err != nil {
				return err
			}
			err = func() error {
				defer func() { _ = rows.Close() }()
				for rows.Next() {
					row := lostRow{subject: Subject{Source: corpus.Source()}}
					var model string
					var width int
					var written int64
					if err = rows.Scan(&row.subject.ID, &model, &width, &row.version, &written); err != nil {
						return err
					}
					held[logSubject(row.subject)] = true
					if len(held)%progressStride == 0 {
						e.deps.Budget.Advanced()
					}
					if model == e.deps.Model && width == dim && statelog.Unpack("", row.version).Generation < generation {
						row.written = store.DecodeTime(written)
						older = append(older, row)
					}
				}
				return rows.Err()
			}()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the vectors this node holds: %w", err)
	}
	return older, held, nil
}

// lostRows is the rows whose record the log lost, and why the ones with nothing on the
// log could not be told from trimmed ones, nil where they were or there are none.
func (e *Embedder) lostRows(ctx context.Context, c comparison, rows []lostRow) ([]lostRow, error) {
	var lost, gone []lostRow
	for _, row := range rows {
		switch c.of(row.subject, row.version) {
		case rowLost:
			lost = append(lost, row)
		case rowGone:
			gone = append(gone, row)
		case rowKept:
		}
	}
	if len(gone) == 0 {
		return lost, nil
	}
	removed, err := e.deps.Restored.Removed(ctx)
	if err != nil {
		return lost, err
	}
	for _, row := range gone {
		if !c.trimmed(row.version, row.written, removed) {
			lost = append(lost, row)
		}
	}
	return lost, nil
}

// storedRowStatement is one vector whole, as the record at a version wrote it.
const storedRowStatement = `
	SELECT container, source_rev, text_sha, title, embedding FROM kb_vectors
	WHERE source = ? AND source_id = ? AND version = ?`

// republishRows publishes a tick's worth of lost rows, each as its own embed record, and
// reports how many it sent and whether it left any for the next tick.
//
// A ROW THAT MOVED since it was judged has a newer record, and is passed over.
func (e *Embedder) republishRows(ctx context.Context, dim int, lost []lostRow) (published int, more bool, err error) {
	run := lost[:min(len(lost), EmbedSourcesPerTick)]
	for batch := range slices.Chunk(run, EmbedBatch) {
		stored := make([]storedRow, 0, len(batch))
		if err := e.deps.Estate.Read(ctx, func(tx *sql.Tx) error {
			stored = stored[:0]
			for _, row := range batch {
				got := storedRow{subject: row.subject}
				var rev int64
				err := tx.QueryRowContext(ctx, storedRowStatement, string(row.subject.Source),
					row.subject.ID, row.version).Scan(&got.p.doc.Container, &rev, &got.p.sha,
					&got.p.doc.Title, &got.packed)
				switch {
				case errors.Is(err, sql.ErrNoRows):
					continue
				case err != nil:
					return err
				}
				got.p.doc.ID, got.p.doc.Version = row.subject.ID, uint64(rev)
				if len(got.packed) == 4*dim {
					stored = append(stored, got)
				}
			}
			return nil
		}); err != nil {
			return published, false, fmt.Errorf("read the vectors the log lost: %w", err)
		}
		for _, row := range stored {
			if err := e.publishPacked(ctx, row.subject.Source, dim, row.p, row.packed); err != nil {
				return published, false, err
			}
			published++
			e.deps.Budget.Advanced()
		}
	}
	return published, len(lost) > len(run), nil
}

// storedRow is a vector as its row holds it.
type storedRow struct {
	subject Subject
	p       pending
	packed  []byte
}

// withdrawAgain publishes the withdrawal of up to limit vectors that these rows had
// dropped and the restored log still holds, and reports whether it left any.
//
// BELOW WHERE THE LOG WAS FOLLOWED FROM ALONE: every record there is of the history
// these rows applied, so one without a row was withdrawn. Above it, or where that
// position is unknown, it may be a vector this node never saw.
//
// THE BODY SAYS WHICH: a withdrawal the log kept is a record on the subject too. One
// signed under a key this node dropped since says neither, and is withdrawn: these rows
// consumed it and hold nothing of it, so at worst that repeats a withdrawal. As a
// failure it would come back on every tick, and no comparison would finish. One whose
// key was never here is retained, and a node that retains any compares nothing.
func (e *Embedder) withdrawAgain(ctx context.Context, c comparison, held map[string]bool, limit int) (published int, more bool, err error) {
	ours := map[string]bool{}
	for _, corpus := range e.deps.Corpora {
		ours[string(corpus.Source())] = true
	}
	for subject, seq := range c.newest {
		kind, id, _ := topics.LogPath(topics.TrackerVectorsPrefix, subject)
		if !ours[kind] || held[subject] || seq >= c.followed {
			continue
		}
		still, err := e.stillEmbedded(ctx, seq)
		if err != nil {
			return published, false, fmt.Errorf("read what the vector log holds on %s: %w", subject, err)
		}
		e.deps.Budget.Advanced()
		switch {
		case !still:
			continue
		case published == limit:
			return published, true, nil
		}
		if err := e.forget(ctx, Source(kind), id); err != nil {
			return published, false, err
		}
		published++
	}
	return published, false, nil
}

// stillEmbedded is whether the log's record at seq may be a vector: all but a withdrawal
// and one that is no longer there.
func (e *Embedder) stillEmbedded(ctx context.Context, seq uint64) (bool, error) {
	payload, there, err := e.deps.Restored.Payload(ctx, seq)
	switch {
	case errors.Is(err, statelog.ErrRecordUnverified):
		return true, nil
	case err != nil || !there:
		return false, err
	}
	env, err := DecodeEnvelope(payload)
	return env.Op == OpEmbed, err
}

// republishIndex publishes the installed index again where the log lost its record, and
// otherwise every batch of its rollout the log does not hold.
//
// THE INDEX ALONE where it was lost: it installs at a new position, under which the
// rollout files every row again by itself. Its batches are sent whether they were lost
// or trimmed, since a row does not say which record filed it, there is one a thousand
// sources, and filing a row again changes nothing. A lost measurement is not sent: the
// duty measures again within [IVFMeasureInterval].
func (e *Embedder) republishIndex(ctx context.Context, c comparison, dim int) (int, error) {
	var head IndexHead
	var record IndexRecord
	var indexed bool
	err := e.deps.Estate.Read(ctx, func(tx *sql.Tx) (err error) {
		if head, indexed, err = readIndexHead(ctx, tx); err != nil || !indexed {
			return err
		}
		record, err = readIndexRecord(ctx, tx, head)
		return err
	})
	if err != nil || !indexed || !head.InSpace(e.deps.Model, dim) ||
		statelog.Unpack("", head.Generation).Generation >= c.at {
		return 0, err
	}
	lost := false
	switch c.of(IndexCentroids, head.Generation) {
	case rowLost:
		lost = true
	case rowGone:
		removed, err := e.deps.Restored.Removed(ctx)
		if err != nil {
			return 0, fmt.Errorf("read whether the trim removed the index's record: %w", err)
		}
		lost = !c.trimmed(head.Generation, head.TrainedAt, removed)
	case rowKept:
	}
	if lost {
		return e.publishIndex(ctx, dim, record)
	}
	var missing []int
	for n := range record.Rollout {
		if _, held := c.newest[logSubject(ReassignSubject(head.Name(), n))]; !held {
			missing = append(missing, n)
		}
	}
	return e.publishBatches(ctx, head.Name(), missing, len(record.Rollout))
}

// readIndexRecord is the installed index as the record that installed it said it, with
// its latest measurement.
func readIndexRecord(ctx context.Context, tx *sql.Tx, head IndexHead) (IndexRecord, error) {
	record := IndexRecord{Log: head.Log, Lists: head.Lists, Probes: head.Probes,
		TrainedOn: head.TrainedOn, Largest: head.Largest, Measurement: head.Measurement, Why: head.Why}
	var seed int64
	if err := tx.QueryRowContext(ctx, `SELECT basis, seed FROM kb_ivf WHERE id = 1`).
		Scan(&record.Basis, &seed); err != nil {
		return IndexRecord{}, fmt.Errorf("search: read what the index was trained from: %w", err)
	}
	record.Seed = uint64(seed)
	if head.Lists == 0 {
		return record, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT centroids FROM kb_ivf_centroids WHERE id = 1`).
		Scan(&record.Centroids); err != nil {
		return IndexRecord{}, fmt.Errorf("search: read the index's centroids: %w", err)
	}
	if digestOf(record.Centroids) != head.Digest {
		return IndexRecord{}, errors.New("search: the index's centroids do not match the digest " +
			"its head names — kb_ivf was written by something other than the vector applier")
	}
	var err error
	record.Rollout, err = readRollout(ctx, tx)
	return record, err
}
