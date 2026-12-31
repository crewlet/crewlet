package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A SEAT'S FOLLOW-UPS (package doc, "A seat's follow-ups"): one row per pending
// follow-up in executor_followups, written on the seat's subject only, so the
// writer's decide sees every pending follow-up of the seat and the broker
// orders the seat's records.

const (
	// followUpKey is the index executor_followups' primary key builds: one
	// follow-up, and a seat's by its prefix.
	followUpKey = "sqlite_autoindex_executor_followups_1"

	// followUpDueIdx is the duty's read, by next fire; followUpWorkingForIdx
	// a person's, by the seat a follow-up works for.
	followUpDueIdx        = "executor_followups_due"
	followUpWorkingForIdx = "executor_followups_working_for"

	// followUpColumns is every column a [FollowUp] is read from, in scan
	// order ([scanFollowUp]).
	followUpColumns = `agent_handle, followup_id, turn_id, conversation_key, task, at, cron, timezone,
		until_at, working_for, by_kind, by_id, scheduled_at, position, next_fire, last_fire, last_label,
		work_item, asked, emails`

	// followUpStatement is one of a seat's follow-ups; seatFollowUpsStatement
	// every one of a seat's, by id; seatFollowUpCountStatement how many.
	followUpStatement = `SELECT ` + followUpColumns + ` FROM executor_followups INDEXED BY ` + followUpKey + `
		WHERE agent_handle = ? AND followup_id = ?`
	seatFollowUpsStatement = `SELECT ` + followUpColumns + ` FROM executor_followups INDEXED BY ` + followUpKey + `
		WHERE agent_handle = ? ORDER BY followup_id`
	seatFollowUpCountStatement = `SELECT COUNT(*) FROM executor_followups INDEXED BY ` + followUpKey + `
		WHERE agent_handle = ?`

	// dueFollowUpsStatement is every seat's follow-ups due at or before an
	// instant, past a cursor ([FollowUpCursor]), the oldest fire first, at
	// most a limit: a seek from the cursor's fire, then its tie broken.
	dueFollowUpsStatement = `SELECT ` + followUpColumns + ` FROM executor_followups INDEXED BY ` +
		followUpDueIdx + ` WHERE next_fire >= ? AND next_fire <= ? AND (next_fire > ? OR agent_handle > ? OR
		(agent_handle = ? AND followup_id > ?)) ORDER BY next_fire, agent_handle, followup_id LIMIT ?`

	// workingForStatement is every seat's follow-ups working for one seat,
	// past a seat and an id, by seat then id.
	workingForStatement = `SELECT ` + followUpColumns + ` FROM executor_followups INDEXED BY ` +
		followUpWorkingForIdx + ` WHERE working_for_seat = ? AND (agent_handle > ? OR
		(agent_handle = ? AND followup_id > ?)) ORDER BY agent_handle, followup_id LIMIT ?`

	// putFollowUpStatement writes a new follow-up once: a redelivered set
	// writes nothing.
	putFollowUpStatement = `
		INSERT INTO executor_followups (agent_handle, followup_id, turn_id, conversation_key, task, at,
			cron, timezone, until_at, working_for, working_for_seat, by_kind, by_id, scheduled_at, position,
			next_fire, work_item, asked, emails, last_fire, last_label)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '')
		ON CONFLICT (agent_handle, followup_id) DO NOTHING`

	// dropFollowUpStatement takes one follow-up off; firedFollowUpStatement
	// moves a recurrence to its next fire, and doneFollowUpStatement takes a
	// done one off, each only for a fire newer than the row's last.
	dropFollowUpStatement = `DELETE FROM executor_followups INDEXED BY ` + followUpKey + `
		WHERE agent_handle = ? AND followup_id = ?`
	firedFollowUpStatement = `UPDATE executor_followups INDEXED BY ` + followUpKey + `
		SET next_fire = ?, last_fire = ?, last_label = ?
		WHERE agent_handle = ? AND followup_id = ? AND last_fire < ?`
	doneFollowUpStatement = `DELETE FROM executor_followups INDEXED BY ` + followUpKey + `
		WHERE agent_handle = ? AND followup_id = ? AND last_fire < ?`

	// seatFollowUpsDropStatement takes every follow-up a removed seat held.
	seatFollowUpsDropStatement = `DELETE FROM executor_followups WHERE agent_handle = ?`
)

// FollowUp is one of a seat's pending follow-ups as its row holds it.
type FollowUp struct {
	ID     uuid.UUID
	Handle string

	// Turn is the turn that scheduled it, and ConversationKey that turn's
	// conversation, "" where it had none.
	Turn            string
	ConversationKey string

	// Task is the seat's own words to its later turn, which may carry what
	// it read: fenced wherever it is handed on.
	Task string `untrusted:"fence"`

	// At is a one-shot's instant, zero for a recurrence; Cron and Timezone
	// are a recurrence's ("" is UTC), which ends at Until.
	At       time.Time
	Cron     string
	Timezone string
	Until    time.Time

	// WorkingFor is who the scheduling turn worked for, as its gate's ceiling
	// composed it (ADR-0109); the nobody kind for the seat's own work.
	WorkingFor *types.WorkingFor

	// WorkItem is the work item the scheduling turn was on, nil for none:
	// what each fire's turn is charged to (ADR-0022).
	WorkItem *types.WorkItem

	// Asked is who asked for the scheduling turn's work and for what, zero
	// where that is not kept: whose words each is, its fields say.
	Asked types.Asked

	// Emails is what the scheduling turn held of its agent's emails, its own conversation's among
	// them: whoever may not see those isn't shown the task ([Session.Emails]).
	Emails executorkeep.EmailHeld `json:",omitempty"`

	// ByKind and By are who scheduled it (as iam.ActorFor records a
	// principal: the seat), ScheduledAt the broker's instant and Position
	// where its record landed.
	ByKind      string
	By          string `untrusted:"name"`
	ScheduledAt time.Time
	Position    statelog.Position

	// Next is the next fire; LastFire and LastLabel the newest fire
	// recorded, zero before the first.
	Next      time.Time
	LastFire  time.Time
	LastLabel string
}

// Recurring reports a follow-up on a cron, rather than a one-shot.
func (f FollowUp) Recurring() bool { return f.Cron != "" }

// scanFollowUp reads one row of [followUpColumns].
func scanFollowUp(rows interface{ Scan(...any) error }) (FollowUp, error) {
	var (
		f                                         FollowUp
		id, workingFor, workItem, asked           string
		at, until, scheduled, packed, next, fired int64
	)
	if err := rows.Scan(&f.Handle, &id, &f.Turn, &f.ConversationKey, &f.Task, &at, &f.Cron, &f.Timezone,
		&until, &workingFor, &f.ByKind, &f.By, &scheduled, &packed, &next, &fired, &f.LastLabel,
		&workItem, &asked, &f.Emails); err != nil {
		return FollowUp{}, err
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return FollowUp{}, fmt.Errorf("executordomain: %s's follow-up %q: %w", f.Handle, id, err)
	}
	f.ID = parsed
	if workingFor != "" {
		f.WorkingFor = new(types.WorkingFor)
		if jsonErr := json.Unmarshal([]byte(workingFor), f.WorkingFor); jsonErr != nil {
			return FollowUp{}, fmt.Errorf("executordomain: %s's follow-up %s's requester: %w", f.Handle, id, jsonErr)
		}
	}
	if workItem != "" {
		f.WorkItem = new(types.WorkItem)
		if jsonErr := json.Unmarshal([]byte(workItem), f.WorkItem); jsonErr != nil {
			return FollowUp{}, fmt.Errorf("executordomain: %s's follow-up %s's work item: %w", f.Handle, id, jsonErr)
		}
	}
	if asked != "" {
		if jsonErr := json.Unmarshal([]byte(asked), &f.Asked); jsonErr != nil {
			return FollowUp{}, fmt.Errorf("executordomain: who asked for %s's follow-up %s: %w", f.Handle, id, jsonErr)
		}
	}
	f.At, f.Until, f.ScheduledAt = instant(at), store.DecodeTime(until), store.DecodeTime(scheduled)
	f.Next, f.LastFire = store.DecodeTime(next), instant(fired)
	f.Position = statelog.Unpack(Domain{}.Stream().Name, packed)
	return f, nil
}

// instant is a stored instant where 0 stands for none.
func instant(encoded int64) time.Time {
	if encoded == 0 {
		return time.Time{}
	}
	return store.DecodeTime(encoded)
}

// encodedInstant is t as stored, 0 for the zero instant.
func encodedInstant(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return store.EncodeTime(t)
}

// readFollowUp is one of a seat's follow-ups, found false where it holds none
// by that id (never set, cancelled, or done).
func readFollowUp(ctx context.Context, tx *sql.Tx, handle string, id uuid.UUID) (FollowUp, bool, error) {
	f, err := scanFollowUp(tx.QueryRowContext(ctx, followUpStatement, handle, id.String()))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return FollowUp{}, false, nil
	case err != nil:
		return FollowUp{}, false, fmt.Errorf("executordomain: read %s's follow-up %s: %w", handle, id, err)
	}
	return f, true, nil
}

// pendingFollowUps is how many follow-ups a seat holds.
func pendingFollowUps(ctx context.Context, tx *sql.Tx, handle string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, seatFollowUpCountStatement, handle).Scan(&n); err != nil {
		return 0, fmt.Errorf("executordomain: count %s's follow-ups: %w", handle, err)
	}
	return n, nil
}

// carriesItsRequester reports whether a follow-up record's carrier may be
// kept: one that names nobody, or a seat without its grants or with a faulty
// pin, writes nothing ([FollowUpCarrierFault]). A kind this build does not
// know is kept, a newer peer's, and read as a stranger's where it fires.
func carriesItsRequester(w *types.WorkingFor) bool {
	return w != nil && w.PinFault() == nil && (w.Kind != types.WorkingForSeat || w.Grants != nil)
}

// applyFollowUpSet writes a new follow-up AS the record's actor, once. The
// pending cap is the decide's alone: every record of a seat's follow-ups is
// arbitrated on its subject, so no two sets decide from one count.
func applyFollowUpSet(ctx context.Context, tx *sql.Tx, c applyContext, p FollowUpSet) (int, error) {
	// AN ID IN ITS ONE SPELLING, as a turn's is ([canonicalTurn]), so one
	// follow-up is never two rows; AND WHOM IT WORKS FOR, always
	// ([carriesItsRequester]).
	switch {
	case !present(p.Turn):
		return c.refused(p.Handle, "", "the follow-up names no turn that set it")
	case !canonicalTurn(p.ID):
		return c.refused(p.Handle, p.Turn, "the follow-up's id is not a UUID in its one spelling")
	case p.Task == "" || p.Next.IsZero() || p.Until.IsZero():
		return c.refused(p.Handle, p.Turn, "the follow-up names no task, no next or no until")
	case !carriesItsRequester(p.WorkingFor):
		return c.refused(p.Handle, p.Turn, "the follow-up's working_for is not whom one may be kept for")
	}
	encoded, err := json.Marshal(p.WorkingFor)
	if err != nil {
		return 0, fmt.Errorf("executordomain: encode %s's follow-up %s's requester at %s: %w",
			p.Handle, p.ID, c.position, err)
	}
	workingFor, workItem, asked := string(encoded), "", ""
	if p.WorkItem != nil {
		encoded, err = json.Marshal(p.WorkItem)
		if err != nil {
			return 0, fmt.Errorf("executordomain: encode %s's follow-up %s's work item at %s: %w",
				p.Handle, p.ID, c.position, err)
		}
		workItem = string(encoded)
	}
	if p.Asked != (types.Asked{}) {
		if encoded, err = json.Marshal(p.Asked); err != nil {
			return 0, fmt.Errorf("executordomain: encode who asked for %s's follow-up %s at %s: %w",
				p.Handle, p.ID, c.position, err)
		}
		asked = string(encoded)
	}
	res, err := tx.ExecContext(ctx, putFollowUpStatement, p.Handle, p.ID, p.Turn, p.ConversationKey, p.Task,
		encodedInstant(p.At), p.Cron, p.Timezone, store.EncodeTime(p.Until), workingFor,
		workingForSeat(p.WorkingFor), string(c.record.ActorKind), c.record.Actor, c.at(), c.packed,
		store.EncodeTime(p.Next), workItem, asked, string(holding(p.ConversationKey, p.Emails)))
	if err != nil {
		return 0, fmt.Errorf("executordomain: write %s's follow-up %s at %s: %w", p.Handle, p.ID, c.position, err)
	}
	return affected(res), nil
}

// workingForSeat is the seat w names, where it names one: what a person's
// read of the follow-ups working for them seeks ([Reader.FollowUpsWorkingFor]).
func workingForSeat(w *types.WorkingFor) string {
	if w == nil || w.Kind != types.WorkingForSeat {
		return ""
	}
	return w.Seat
}

// applyFollowUpCancel takes one follow-up off; one already gone writes
// nothing.
func applyFollowUpCancel(ctx context.Context, tx *sql.Tx, c applyContext, p FollowUpCancel) (int, error) {
	if !present(p.ID) {
		return c.refused(p.Handle, "", "it names no follow-up")
	}
	res, err := tx.ExecContext(ctx, dropFollowUpStatement, p.Handle, p.ID)
	if err != nil {
		return 0, fmt.Errorf("executordomain: cancel %s's follow-up %s at %s: %w", p.Handle, p.ID, c.position, err)
	}
	return affected(res), nil
}

// applyFollowUpFired records a fire newer than the row's last: a done
// follow-up goes, a recurrence moves to its next fire. A fire already
// recorded, or of a follow-up gone, writes nothing.
func applyFollowUpFired(ctx context.Context, tx *sql.Tx, c applyContext, p FollowUpFired) (int, error) {
	if !present(p.ID) || p.Fire.IsZero() {
		return c.refused(p.Handle, "", "it names no follow-up, or no fire of it")
	}
	fire := store.EncodeTime(p.Fire)
	var (
		res sql.Result
		err error
	)
	if p.Next.IsZero() {
		res, err = tx.ExecContext(ctx, doneFollowUpStatement, p.Handle, p.ID, fire)
	} else {
		res, err = tx.ExecContext(ctx, firedFollowUpStatement, store.EncodeTime(p.Next), fire, p.Label,
			p.Handle, p.ID, fire)
	}
	if err != nil {
		return 0, fmt.Errorf("executordomain: record %s's follow-up %s fired at %s: %w",
			p.Handle, p.ID, c.position, err)
	}
	return affected(res), nil
}
