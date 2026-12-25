package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textcut"
)

// The applier is a PURE FUNCTION of the log, so every node's tables stay
// byte-identical, as long as:
//
//  1. IT READS NO CONFIG, NO CLOCK, NO KEYRING AND NO OTHER DOMAIN: every value
//     is the record's or the broker's (the seat's byte budget rides the
//     capture; a row's own instant is [statelog.ApplyOptions.StoredAt]).
//  2. A RECORD THE ROWS NO LONGER ADMIT WRITES NOTHING, NEVER AN ERROR (a
//     capture of an ended turn or a stale one, a second end, a delete of a turn
//     captured since its cutoff): an error would stall every node's log on it. A
//     MALFORMED ONE IS SAID ([applyContext.malformed]), and is no error either.
//  3. EVERY WRITE IS GUARDED by the record's ordinals, the turn's tombstone or
//     the record's position, so a redelivery writes nothing new.

// Applier writes this node's copy of the executor estate.
//
// IT HOLDS NOTHING (no keyring, clock or listener): rule 1 above made
// structural. Nothing on this node waits on a batch: a turn's dispatch reads
// its conversation's head when it starts.
type Applier struct{}

// NewApplier builds the executor applier.
func NewApplier() *Applier { return &Applier{} }

// Committed is the post-commit half, and there is nothing to tell.
func (*Applier) Committed(context.Context) {}

// Gated reports a record that must produce no rows at all, from this same
// transaction: the EVICTION GATE (a record written by a node the fleet evicted
// before its position), the one apply gate on this log. A tombstone is a guard
// the session cases below keep, not a gate (see the package doc).
func (a *Applier) Gated(ctx context.Context, tx *sql.Tx, rec statelog.Record) (
	statelog.Reason, bool, error) {

	if rec.Writer == "" {
		return "", false, nil
	}
	evicted, err := evictedAt(ctx, tx, rec.Writer, rec.Position.Packed())
	if err != nil {
		return "", false, err
	}
	if evicted {
		return statelog.ReasonEvicted, true, nil
	}
	return "", false, nil
}

// evictedAt reports whether a record at packed, written by writer, falls in
// writer's eviction window. THE WINDOW IS HALF-OPEN AT BOTH ENDS: a record at
// or below the eviction's own position was written while the node was counted,
// and one at or above a readmission by a node the fleet took back.
func evictedAt(ctx context.Context, tx *sql.Tx, writer string, packed int64) (bool, error) {
	var from, readmitted sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT from_position, readmitted_position FROM executor_evictions
		WHERE node_id = ?`, writer).Scan(&from, &readmitted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read the eviction gate for node "+
			"%s: %w", writer, err)
	}
	evicted := from.Valid && packed > from.Int64
	back := readmitted.Valid && packed >= readmitted.Int64
	return evicted && !back, nil
}

// applyContext is what every case needs, gathered once.
type applyContext struct {
	record   MutationRecord
	position statelog.Position

	// packed is the composed position: every row's version, and an end's
	// own place in its conversation.
	packed int64

	// brokerAt is the broker's own instant for this record, the ONLY
	// instant a row records of its own.
	brokerAt time.Time

	// say is [statelog.ApplyOptions.SayMalformed], by [applyContext.malformed].
	say func(operation, why string)
}

// malformed says that the record breaks a rule of its own, naming the seat, the
// turn where it is about one, and what is wrong. The writer holds every record
// to the same rules, so one on the log is a writer's defect. NEVER for a record
// the rows no longer admit (rule 2 above), which every fleet has.
func (c applyContext) malformed(handle, turn, why string) {
	about := "seat " + strconv.Quote(textcut.Within(handle, namedMaxBytes))
	if turn != "" {
		about += ", turn " + strconv.Quote(textcut.Within(turn, namedMaxBytes))
	}
	c.say(string(c.record.Op), about+": "+why)
}

// namedMaxBytes bounds a seat or a turn as a malformed record's line names it.
const namedMaxBytes = 64

// refused is [applyContext.malformed] for a record that writes nothing at all.
func (c applyContext) refused(handle, turn, why string) (int, error) {
	c.malformed(handle, turn, why)
	return 0, nil
}

// at is the broker instant as it is stored.
func (c applyContext) at() int64 { return store.EncodeTime(c.brokerAt) }

// Apply writes one record's rows. The dispatch is on the SUBJECT KIND, and
// every kind has a case.
func (a *Applier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	opts statelog.ApplyOptions) (int, error) {

	record, err := Decode(rec.Payload)
	if err != nil {
		return 0, fmt.Errorf("executordomain: decode the record at %s: %w", rec.Position, err)
	}
	c := applyContext{
		record: record, position: rec.Position, packed: rec.Position.Packed(),
		brokerAt: opts.StoredAt, say: opts.SayMalformed,
	}
	payload, err := DecodeMutation(record)
	if err != nil {
		return 0, fmt.Errorf("executordomain: the record at %s: %w", rec.Position, err)
	}
	switch record.Subject.Kind {
	case KindBarrier:
		// THE READ INDEX'S OWN APPEND writes no row on any node.
		return 0, nil
	case KindTrimmed:
		// THE TRIM'S OWN RECORD: the framework removes this log's anchors
		// below the floor its subject names, in this same transaction
		// (ADR-0080).
		return 0, nil
	case KindEviction:
		return applyEviction(ctx, tx, c, payload)
	case KindGeneration:
		return applyGeneration(ctx, tx, c, payload)
	case KindConversation:
		return applyConversation(ctx, tx, c, payload)
	case KindSeat:
		return applySeat(ctx, tx, c, payload)
	case KindHarness:
		return applyHarness(ctx, tx, c, payload)
	}
	// A KIND THIS BUILD DOES NOT KNOW REACHES HERE ONLY WHEN THE RECORD NAMES
	// NO FIELD FOR IT, which is a writer publishing a kind it never declared;
	// failing is what makes that writer's mistake visible.
	return 0, fmt.Errorf("executordomain: %s is not a kind this build applies, "+
		"and the record at %s names no field that says so: a kind is declared before it "+
		"is published", record.Subject.Kind, rec.Position)
}

// applyEviction records a node's removal from this log, or its readmission, as
// an INVERSE COMMIT rather than a delete.
func applyEviction(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	e, ok := payload.(Eviction)
	if !ok || e.NodeID == "" {
		return 0, fmt.Errorf("executordomain: the eviction at %s names no node", c.position)
	}
	if e.Readmitted {
		return evictions.Readmit(ctx, tx, c.position, e.NodeID, c.brokerAt)
	}
	return evictions.Evict(ctx, tx, c.position, e.NodeID, e.EvictedBy, c.brokerAt)
}

// applyGeneration writes a reanchor's audit row, create-only.
func applyGeneration(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	g, ok := payload.(Generation)
	if !ok {
		return 0, fmt.Errorf("executordomain: the generation record at %s carries "+
			"a %T", c.position, payload)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO executor_log_generations
			(generation, at, by, new_stream_created_at, prev_last_seq_seen, record_id)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (generation) DO NOTHING`,
		g.Generation, c.at(), g.By, store.EncodeTime(g.StreamAt),
		int64(g.PrevHighest), c.record.OpID)
	if err != nil {
		return 0, fmt.Errorf("executordomain: record generation %d at %s: %w",
			g.Generation, c.position, err)
	}
	carried, err := evictions.Carry(ctx, tx, c.position, g.Gates)
	return affected(res) + carried, err
}

// affected is how many rows a statement wrote, the row budget's input.
func affected(res sql.Result) int {
	n, _ := res.RowsAffected()
	return int(n)
}

// unnamed is what is wrong with a record that names no seat or no turn, "" for
// one naming both.
func unnamed(handle, turn string) string {
	switch {
	case !present(handle):
		return "it names no seat"
	case !present(turn):
		return "it names no turn"
	}
	return ""
}

// present reports an id a payload carries, false for an empty one: a record
// naming no object applies as nothing. Ids are the opaque keys the rows hold
// here; that a turn's is a UUID is the writer's to hold.
func present(id string) bool { return strings.TrimSpace(id) != "" }
