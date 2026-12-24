package advisordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The applier is a PURE FUNCTION of the log: it reads no config, clock,
// keyring or other domain; every instant it writes is the broker's or the
// record's own; it judges no text (package doc, "The applier judges no text");
// a record the rows no longer admit writes nothing rather than failing; and
// every write is guarded so a redelivery writes nothing new.

// Applier writes this node's copy of the advisor estate. It holds nothing.
type Applier struct{}

// NewApplier builds the advisor applier.
func NewApplier() *Applier { return &Applier{} }

// Committed is the post-commit half, and there is nothing to tell: a reader
// asks again.
func (*Applier) Committed(context.Context) {}

// Gated reports a record its writer published inside that writer's eviction
// window, this log's one gate: it produces no row.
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

// applyContext is what every case needs, gathered once.
type applyContext struct {
	record   MutationRecord
	position statelog.Position
	packed   int64

	// brokerAt is the broker's own instant for this record, the only instant
	// a row records of its own.
	brokerAt time.Time
}

// at is the broker instant as it is stored.
func (c applyContext) at() int64 { return store.EncodeTime(c.brokerAt) }

// holdUntil is h's lapse as `hold_until` stores it: 0 for good, else the span
// from this record's broker instant, so every node sets it on the log's clock
// and the writer's Open and the expiry judge it there (ADR-0210).
func (c applyContext) holdUntil(h Hold) int64 {
	if h.ForGood {
		return 0
	}
	return store.EncodeTime(c.brokerAt.Add(h.For))
}

// Apply writes one record's rows, dispatched on the subject kind.
func (a *Applier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	opts statelog.ApplyOptions) (int, error) {

	record, err := Decode(rec.Payload)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: decode the record at %s: %w", rec.Position, err)
	}
	c := applyContext{record: record, position: rec.Position, packed: rec.Position.Packed(),
		brokerAt: opts.StoredAt}
	payload, err := DecodeMutation(record)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: the record at %s: %w", rec.Position, err)
	}
	switch record.Subject.Kind {
	case KindBarrier:
		return 0, nil
	case KindTrimmed:
		// The framework removes this log's anchors below the floor in this
		// same transaction (ADR-0080); this domain writes nothing for it.
		return 0, nil
	case KindEviction:
		return applyEviction(ctx, tx, c, payload)
	case KindGeneration:
		return applyGeneration(ctx, tx, c, payload)
	case KindFinding:
		return applyFinding(ctx, tx, c, payload)
	case KindRun:
		return applyRun(ctx, tx, c, payload)
	case KindReport:
		return applyReport(ctx, tx, c, payload)
	case KindAlarm:
		return applyAlarm(ctx, tx, c, payload)
	case KindMachines:
		return applyMachines(ctx, tx, c, payload)
	case KindRetention:
		return applyExpire(ctx, tx, c, payload)
	}
	// A kind this build does not know reaches here only when the record names
	// no field for it: a writer publishing a kind it never declared, which
	// failing makes visible.
	return 0, fmt.Errorf("advisordomain: %s is not a kind this build applies, and the record "+
		"at %s names no field that says so: a kind is declared before it is published",
		record.Subject.Kind, rec.Position)
}

// ---- a finding ---------------------------------------------------------- //

// applyFinding writes one record on a finding key. A key at or past this
// record's position has taken it (a redelivery) and writes nothing; otherwise
// the op writes what the rows admit and the key's version moves to it.
func applyFinding(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	keyID := c.record.Subject.ID
	k, err := loadKey(ctx, tx, keyID)
	if err != nil {
		return 0, err
	}
	if k.found && k.version >= c.packed {
		return 0, nil
	}
	var written int
	switch p := payload.(type) {
	case Opening:
		// THE KEY ROW IS WRITTEN BY THE OPENING ITSELF, so it returns whole.
		return applyOpen(ctx, tx, c, k, p)
	case Revision:
		written, err = applyRevise(ctx, tx, c, k, p)
	case Refresh:
		written, err = applyRefresh(ctx, tx, c, k, p)
	case Move:
		written, err = applyMove(ctx, tx, c, k, p)
	case Explanation:
		written, err = applyExplain(ctx, tx, c, k, p)
	case Release:
		written, err = applyRelease(ctx, tx, c, k)
	case Look:
		written, err = applyLook(ctx, tx, c, k, p)
	case Act:
		written, err = applyAct(ctx, tx, c, p)
	default:
		return 0, fmt.Errorf("advisordomain: the finding record at %s carries a %T", c.position, payload)
	}
	if err != nil || !k.found {
		return written, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE advisor_keys SET version = ? WHERE key_id = ? AND version < ?`,
		c.packed, keyID, c.packed)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: move key %s to %s: %w", keyID, c.position, err)
	}
	return written + affected(res), nil
}

// history writes one line of an episode's history at this record.
func history(ctx context.Context, tx *sql.Tx, c applyContext, finding string, event Event,
	moved []byte) (int, error) {

	return historyLine(ctx, tx, c, finding, event, moved, "")
}

// historyLine is [history] with what the Advisor did by itself, as its record carried it, on a
// line that says so.
func historyLine(ctx context.Context, tx *sql.Tx, c applyContext, finding string, event Event,
	moved []byte, act string) (int, error) {

	if len(strings.TrimSpace(string(moved))) == 0 {
		moved = []byte("[]")
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_finding_history (finding_id, position, at, event, by_kind, by_name, moved, act)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (finding_id, position) DO NOTHING`,
		finding, c.packed, c.at(), string(event), string(c.record.ActorKind), c.record.Actor, string(moved), act)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: record %s's %s at %s: %w", finding, event, c.position, err)
	}
	return affected(res), nil
}

// applyOpen writes a new episode where the key has no non-closed one: its
// row, which starts with the key's look while that stands, the key's row created
// or moved, and its first history line. The hold is the writer's to judge, at its
// own clock: the applier reads none.
func applyOpen(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, o Opening) (int, error) {
	if o.Episode == "" || o.Key == "" {
		return 0, fmt.Errorf("advisordomain: the opening at %s names no episode or key", c.position)
	}
	if k.current != "" {
		return 0, nil
	}
	if e, err := loadEpisode(ctx, tx, o.Episode); err != nil || e.found {
		return 0, err
	}
	look, looked, err := k.standingLook(ctx, tx, c.at())
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_findings (id, key_id, key, class, source, actor, area, severity,
			subject_kind, subject_id, state, revision, verdict_digest, fix_digest, impact_minutes,
			impact_tokens, opened_at, revised_at, facts_at, seen_before, body, look, looked_at, position)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.Episode, c.record.Subject.ID, o.Key, o.Class, string(o.Source), string(o.Actor), o.Area,
		string(o.Severity), o.SubjectKind, o.SubjectID, string(StateOpen), o.Revision, o.VerdictDigest,
		o.FixDigest, nullable(o.ImpactMinutes), nullable(o.ImpactTokens), c.at(), c.at(), c.at(),
		k.episodes, string(o.Body), look, looked, c.packed)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: open episode %s at %s: %w", o.Episode, c.position, err)
	}
	written := affected(res)
	res, err = tx.ExecContext(ctx, `
		INSERT INTO advisor_keys (key_id, key, version, episodes, current_episode)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT (key_id) DO UPDATE SET version = excluded.version,
			episodes = advisor_keys.episodes + 1, current_episode = excluded.current_episode
		WHERE excluded.version > advisor_keys.version`,
		c.record.Subject.ID, o.Key, c.packed, o.Episode)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: open key %s at %s: %w", o.Key, c.position, err)
	}
	written += affected(res)
	n, err := history(ctx, tx, c, o.Episode, EventOpened, nil)
	return written + n, err
}

// nullable is an optional count as a row stores it.
func nullable(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// current is the key's non-closed episode named id, false where the rows no
// longer hold it.
func current(ctx context.Context, tx *sql.Tx, k keyState, id string) (episodeState, bool, error) {
	if !k.found || k.current == "" || k.current != id {
		return episodeState{}, false, nil
	}
	e, err := loadEpisode(ctx, tx, id)
	if err != nil || !e.found || e.state.Closed() {
		return episodeState{}, false, err
	}
	return e, true, nil
}

// applyRevise writes a moved verdict or fix: the next revision only.
func applyRevise(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, r Revision) (int, error) {
	e, ok, err := current(ctx, tx, k, r.Episode)
	if err != nil || !ok || r.Revision != e.revision+1 {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE advisor_findings SET revision = ?, severity = ?, verdict_digest = ?, fix_digest = ?,
			impact_minutes = ?, impact_tokens = ?, body = ?, revised_at = ?, facts_at = ?, position = ?
		WHERE id = ?`,
		r.Revision, string(r.Severity), r.VerdictDigest, r.FixDigest, nullable(r.ImpactMinutes),
		nullable(r.ImpactTokens), string(r.Body), c.at(), c.at(), c.packed, r.Episode)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: revise episode %s at %s: %w", r.Episode, c.position, err)
	}
	n, err := history(ctx, tx, c, r.Episode, EventRevised, r.Moved)
	return affected(res) + n, err
}

// applyRefresh writes refreshed facts on the revision they were read under;
// a newer stored revision takes nothing.
func applyRefresh(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, r Refresh) (int, error) {
	e, ok, err := current(ctx, tx, k, r.Episode)
	if err != nil || !ok || r.Revision != e.revision {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE advisor_findings SET impact_minutes = ?, impact_tokens = ?, body = ?, facts_at = ?,
			position = ?
		WHERE id = ?`,
		nullable(r.ImpactMinutes), nullable(r.ImpactTokens), string(r.Body), c.at(), c.packed, r.Episode)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: refresh episode %s at %s: %w", r.Episode, c.position, err)
	}
	return affected(res), nil
}

// applyMove writes one legal transition (package doc, "Legal moves"), and its
// history line; an illegal one takes nothing.
func applyMove(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, m Move) (int, error) {
	e, ok, err := current(ctx, tx, k, m.Episode)
	if err != nil || !ok || !legalFrom(m.Event, e.state) || (m.Event == EventClosed) != m.State.Closed() {
		return 0, err
	}
	var (
		statement string
		args      []any
	)
	switch m.Event {
	case EventApplied:
		statement, args = applied(c, m.FixDigest, m.EffectDueAt)
	case EventIneffective:
		statement = `state = ?, ineffective_fix = ?, ineffective_at = ?, effect_due_at = 0`
		args = []any{string(StateOpen), m.FixDigest, c.at()}
	case EventSnoozed:
		statement, args = `snoozed_until = ?`, []any{encodeOptional(m.SnoozedUntil)}
	case EventUnsnoozed:
		statement, args = `snoozed_until = 0`, nil
	case EventUseful:
		statement, args = `useful_by = ?, useful_at = ?`, []any{c.record.Actor, c.at()}
	case EventClosed:
		statement = `state = ?, close_reason = ?, closed_at = ?`
		args = []any{string(m.State), string(m.Reason), c.at()}
	default:
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE advisor_findings SET `+statement+`, position = ? WHERE id = ?`,
		append(args, c.packed, m.Episode)...)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: move episode %s %s at %s: %w", m.Episode, m.Event,
			c.position, err)
	}
	written := affected(res)
	keyID := c.record.Subject.ID
	switch {
	case m.Event == EventIneffective:
		res, err = tx.ExecContext(ctx, `UPDATE advisor_keys SET ineffective = ? WHERE key_id = ?`,
			k.withIneffective(m.FixDigest), keyID)
	case m.Event == EventClosed && m.Hold != nil:
		res, err = tx.ExecContext(ctx, `
			UPDATE advisor_keys SET current_episode = NULL, hold_until = ?, hold_reason = ?,
				hold_severity = ?, hold_episode = ?
			WHERE key_id = ?`,
			c.holdUntil(*m.Hold), m.Hold.Reason, string(m.Hold.Severity), m.Episode, keyID)
	case m.Event == EventClosed:
		res, err = tx.ExecContext(ctx, `UPDATE advisor_keys SET current_episode = NULL WHERE key_id = ?`,
			keyID)
	default:
		res = nil
	}
	if err != nil {
		return 0, fmt.Errorf("advisordomain: move key %s at %s: %w", keyID, c.position, err)
	}
	if res != nil {
		written += affected(res)
	}
	n, err := history(ctx, tx, c, m.Episode, m.Event, m.Moved)
	return written + n, err
}

// applyExplain writes the model's words while the stored verdict is the one
// they explain.
func applyExplain(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, x Explanation) (int, error) {
	e, ok, err := current(ctx, tx, k, x.Episode)
	if err != nil || !ok || e.verdictDigest != x.VerdictDigest {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE advisor_findings SET explanation = ?, explained_digest = ?, position = ? WHERE id = ?`,
		x.Text, x.VerdictDigest, c.packed, x.Episode)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: explain episode %s at %s: %w", x.Episode, c.position, err)
	}
	n, err := history(ctx, tx, c, x.Episode, EventExplained, nil)
	return affected(res) + n, err
}

// applyLook keeps what the model found on the episode it looked into, closed
// since or not, and until when an episode of the key opens with it. ONE THAT SAYS IT
// ENDED THE EPISODE APPLIES IT, where it is still open: a person's change made
// meanwhile stands, and is the one whose effect is checked.
func applyLook(ctx context.Context, tx *sql.Tx, c applyContext, k keyState, l Look) (int, error) {
	e, err := loadEpisode(ctx, tx, l.Episode)
	if err != nil || !k.found || !e.found || e.keyID != c.record.Subject.ID {
		return 0, err
	}
	statement, args := `look = ?, looked_at = ?`, []any{string(c.record.Mutation), c.at()}
	event := EventLooked
	if l.FixDigest != "" && legalFrom(EventApplied, e.state) {
		set, fix := applied(c, l.FixDigest, l.EffectDueAt)
		statement, args, event = statement+", "+set, append(args, fix...), EventApplied
	}
	res, err := tx.ExecContext(ctx, `UPDATE advisor_findings SET `+statement+`, position = ? WHERE id = ?`,
		append(args, c.packed, l.Episode)...)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: keep the look into episode %s at %s: %w", l.Episode, c.position, err)
	}
	written := affected(res)
	res, err = tx.ExecContext(ctx, `UPDATE advisor_keys SET looked_episode = ?, look_until = ? WHERE key_id = ?`,
		l.Episode, store.EncodeTime(c.brokerAt.Add(l.For)), c.record.Subject.ID)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: keep key %s's look at %s: %w", c.record.Subject.ID, c.position, err)
	}
	written += affected(res)
	n, err := history(ctx, tx, c, l.Episode, event, nil)
	return written + n, err
}

// applied is what an episode's row holds once fix was applied to it at this record, and is
// checked at due.
func applied(c applyContext, fix string, due fleettime.Deadline) (statement string, args []any) {
	return `state = ?, applied_fix = ?, applied_at = ?, applied_by = ?, effect_due_at = ?, snoozed_until = 0`,
		[]any{string(StateApplied), fix, c.at(), c.record.Actor, encodeOptional(due.Shown())}
}

// applyAct writes what the Advisor did by itself on the history of the episode it was for,
// closed since or not. It moves nothing else: what it came to is the look's to say.
func applyAct(ctx context.Context, tx *sql.Tx, c applyContext, a Act) (int, error) {
	e, err := loadEpisode(ctx, tx, a.Episode)
	if err != nil || !e.found || e.keyID != c.record.Subject.ID {
		return 0, err
	}
	return historyLine(ctx, tx, c, a.Episode, EventActed, nil, string(c.record.Mutation))
}

// applyRelease lifts the key's hold, with a line in the history of the
// episode whose dismissal set it, where that episode is still kept.
func applyRelease(ctx context.Context, tx *sql.Tx, c applyContext, k keyState) (int, error) {
	if !k.found || !k.hold.Valid {
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE advisor_keys SET hold_until = NULL, hold_reason = NULL, hold_severity = NULL,
			hold_episode = NULL
		WHERE key_id = ?`, c.record.Subject.ID)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: release key %s at %s: %w", c.record.Subject.ID, c.position, err)
	}
	written := affected(res)
	e, err := loadEpisode(ctx, tx, k.holdEpisode)
	if err != nil || !e.found {
		return written, err
	}
	n, err := history(ctx, tx, c, k.holdEpisode, EventReleased, nil)
	return written + n, err
}

// ---- runs, reports, alarms ---------------------------------------------- //

// applyRun writes a run's request, its begin or its record. A request or a begin
// creates the run's row once; a record fills it once, and moves the newest run of
// each class it ran to done.
func applyRun(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	run := c.record.Subject.ID
	switch p := payload.(type) {
	case RunRequest:
		res, err := tx.ExecContext(ctx, `
			INSERT INTO advisor_runs (run_id, trigger_kind, by_name, requested_at, kind, position)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (run_id) DO NOTHING`, run, string(TriggerPerson), p.By, c.at(), string(p.RunKind), c.packed)
		if err != nil {
			return 0, fmt.Errorf("advisordomain: request run %s at %s: %w", run, c.position, err)
		}
		return affected(res), nil
	case RunBegun:
		res, err := tx.ExecContext(ctx, `
			INSERT INTO advisor_runs (run_id, trigger_kind, requested_at, kind, findings, position)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (run_id) DO NOTHING`, run, string(p.Trigger), c.at(), string(p.RunKind),
			encodeList(p.Findings), c.packed)
		if err != nil {
			return 0, fmt.Errorf("advisordomain: begin run %s at %s: %w", run, c.position, err)
		}
		return affected(res), nil
	case RunRecord:
		return applyRecord(ctx, tx, c, run, p)
	case RunProgress:
		n := 0
		if p.Text != "" {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO advisor_run_progress (run_id, at, logged_at, run_started, text, step, failed,
					detail, why, position)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (run_id, position) DO NOTHING`, run, store.EncodeTime(p.At), c.at(),
				encodeOptional(p.Started.Shown()), p.Text, string(p.Step), p.Failed, p.Detail, p.Why, c.packed)
			if err != nil {
				return 0, fmt.Errorf("advisordomain: progress of run %s at %s: %w", run, c.position, err)
			}
			n += affected(res)
		}
		if len(p.Checkpoint) > 0 {
			// THE NEWEST CHECKPOINT STANDS, by the log's order: a record
			// replayed or applied late never puts an older one back.
			res, err := tx.ExecContext(ctx, `
				INSERT INTO advisor_run_checkpoint (run_id, at, logged_at, body, position)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (run_id) DO UPDATE SET at = excluded.at, logged_at = excluded.logged_at,
					body = excluded.body, position = excluded.position
				WHERE excluded.position > advisor_run_checkpoint.position`,
				run, store.EncodeTime(p.At), c.at(), string(p.Checkpoint), c.packed)
			if err != nil {
				return 0, fmt.Errorf("advisordomain: checkpoint of run %s at %s: %w", run, c.position, err)
			}
			n += affected(res)
		}
		return n, nil
	}
	return 0, fmt.Errorf("advisordomain: the run record at %s carries a %T", c.position, payload)
}

// applyRecord fills a run's row once, and the newest end of each class whose
// status was done.
func applyRecord(ctx context.Context, tx *sql.Tx, c applyContext, run string, r RunRecord) (int, error) {
	lines, err := runClasses(r.Classes)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: the run record at %s: %w", c.position, err)
	}
	model := strings.TrimSpace(string(r.Model))
	if model == "" {
		model = "null"
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_runs (run_id, trigger_kind, by_name, started_at, ended_at, recorded_at, status,
			classes, model, kind, position)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_id) DO UPDATE SET trigger_kind = excluded.trigger_kind,
			by_name = excluded.by_name, started_at = excluded.started_at, ended_at = excluded.ended_at,
			recorded_at = excluded.recorded_at, status = excluded.status, classes = excluded.classes,
			model = excluded.model,
			kind = CASE WHEN excluded.kind != '' THEN excluded.kind ELSE advisor_runs.kind END,
			position = excluded.position
		WHERE advisor_runs.status = ''`,
		run, string(r.Trigger), r.By, store.EncodeTime(r.StartedAt.Shown()), store.EncodeTime(r.EndedAt.Shown()),
		c.at(), string(r.Status), string(r.Classes), model, string(r.RunKind), c.packed)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: record run %s at %s: %w", run, c.position, err)
	}
	written := affected(res)
	if written == 0 {
		return 0, nil
	}
	ended := store.EncodeTime(r.EndedAt.Shown())
	for _, l := range lines {
		if l.Status != ClassDone {
			continue
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO advisor_class_runs (class, ended_at, position) VALUES (?, ?, ?)
			ON CONFLICT (class) DO UPDATE SET ended_at = excluded.ended_at, position = excluded.position
			WHERE excluded.ended_at > advisor_class_runs.ended_at`, l.Class, ended, c.packed)
		if err != nil {
			return 0, fmt.Errorf("advisordomain: record class %s's run at %s: %w", l.Class, c.position, err)
		}
		written += affected(res)
	}
	return written, nil
}

// applyReport writes a week's report once.
func applyReport(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	r, ok := payload.(Report)
	if !ok {
		return 0, fmt.Errorf("advisordomain: the report record at %s carries a %T", c.position, payload)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_reports (week, period_from, period_to, written_at, body, position)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (week) DO NOTHING`,
		c.record.Subject.ID, store.EncodeTime(r.From), store.EncodeTime(r.To), c.at(), string(r.Body), c.packed)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: write the report of %s at %s: %w", c.record.Subject.ID,
			c.position, err)
	}
	return affected(res), nil
}

// applyAlarm opens an episode of the series where none is open, or closes the
// open one. A series that holds this record's position or a later one has
// taken it (a redelivery) and writes nothing.
func applyAlarm(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	series := c.record.Subject.ID
	var raised, cleared sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
		SELECT MAX(raised_position), MAX(cleared_position) FROM advisor_alarm_episodes
		WHERE series_id = ?`, series).Scan(&raised, &cleared); err != nil {
		return 0, fmt.Errorf("advisordomain: read alarm series %s at %s: %w", series, c.position, err)
	}
	if raised.Int64 >= c.packed || cleared.Int64 >= c.packed {
		return 0, nil
	}
	open, err := openEpisode(ctx, tx, series)
	if err != nil {
		return 0, err
	}
	var res sql.Result
	switch p := payload.(type) {
	case AlarmRaise:
		if open {
			return 0, nil
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO advisor_alarm_episodes (series_id, raised_position, node, kind, instance, raised_at,
				raised_logged_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			series, c.packed, p.Node, p.Kind, p.Instance, store.EncodeTime(p.RaisedAt), c.at())
	case AlarmClear:
		if !open {
			return 0, nil
		}
		res, err = tx.ExecContext(ctx, `
			UPDATE advisor_alarm_episodes SET cleared_at = ?, cleared_logged_at = ?, stood_for_micros = ?,
				cleared_position = ?
			WHERE series_id = ? AND cleared_position IS NULL`,
			store.EncodeTime(p.ClearedAt), c.at(), stoodFor(p.StoodFor), c.packed, series)
	default:
		return 0, fmt.Errorf("advisordomain: the alarm record at %s carries a %T", c.position, payload)
	}
	if err != nil {
		return 0, fmt.Errorf("advisordomain: apply alarm series %s at %s: %w", series, c.position, err)
	}
	return affected(res), nil
}

// stoodFor is a clear's span as its column keeps it, in microseconds as an
// instant is: NULL where it carried none.
func stoodFor(d time.Duration) sql.NullInt64 {
	return sql.NullInt64{Int64: d.Microseconds(), Valid: d.Microseconds() > 0}
}

// ---- the machines ------------------------------------------------------- //

// applyMachines adds a minute of each machine to its rows, one for each span it is
// kept by, and drops the rows of it kept no longer. ONE THAT HAS GONE IS IN NO RECORD,
// so what it was last doing stays as fine as it was until the expiry.
func applyMachines(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	m, ok := payload.(Machines)
	if !ok {
		return 0, fmt.Errorf("advisordomain: the machines' record at %s carries a %T", c.position, payload)
	}
	written := 0
	for _, n := range m.Nodes {
		wrote, err := applyMachine(ctx, tx, c, m, n)
		if err != nil {
			return 0, fmt.Errorf("advisordomain: keep what %s's machine did at %s: %w", n.Node, c.position, err)
		}
		written += wrote
	}
	return written, nil
}

// applyMachine is [applyMachines] for one. ITS WIDEST ROW SAYS WHETHER IT HAS TAKEN
// THIS RECORD (a redelivery writes nothing): a record is in a row of each span, and
// the expiry alone removes the widest.
func applyMachine(ctx context.Context, tx *sql.Tx, c applyContext, m Machines, n NodeMachine) (int, error) {
	written := 0
	for i, k := range m.Kept {
		start := m.Minute.Truncate(k.Span)
		did, position, err := machineRow(ctx, tx, n.Node, k.Span, start)
		if err != nil {
			return 0, err
		}
		if i == 0 && position >= c.packed {
			return 0, nil
		}
		figures, err := json.Marshal(did.Add(n.Did))
		if err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO advisor_machines (node, span, start, figures, logged_at, position)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (node, span, start) DO UPDATE SET figures = excluded.figures, position = excluded.position`,
			n.Node, spanSeconds(k.Span), store.EncodeTime(start), string(figures), c.at(), c.packed)
		if err != nil {
			return 0, err
		}
		written += affected(res)
		if k.Keep <= 0 {
			continue
		}
		// A WIDEST ROW'S AT A TIME, so that a span has every reading of one or none of
		// them, and a reader tells which by the rows alone.
		cut := c.brokerAt.Add(-k.Keep).Truncate(m.Kept[0].Span)
		res, err = tx.ExecContext(ctx, `DELETE FROM advisor_machines WHERE node = ? AND span = ? AND start < ?`,
			n.Node, spanSeconds(k.Span), store.EncodeTime(cut))
		if err != nil {
			return 0, err
		}
		written += affected(res)
	}
	return written, nil
}

// machineRow is what node's machine did in the span from start, as kept so far, and the
// newest record in it: neither where there is none.
func machineRow(ctx context.Context, tx *sql.Tx, node string, span time.Duration, start time.Time) (
	did machine.Summary, position int64, err error) {

	var figures string
	err = tx.QueryRowContext(ctx, `
		SELECT figures, position FROM advisor_machines WHERE node = ? AND span = ? AND start = ?`,
		node, spanSeconds(span), store.EncodeTime(start)).Scan(&figures, &position)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return machine.Summary{}, 0, nil
	case err != nil:
		return machine.Summary{}, 0, fmt.Errorf("advisordomain: read %s's %s from %s: %w", node, span, start, err)
	}
	if err := json.Unmarshal([]byte(figures), &did); err != nil {
		return machine.Summary{}, 0, fmt.Errorf("advisordomain: read %s's %s from %s: %w", node, span, start, err)
	}
	return did, position, nil
}

// spanSeconds is a span as its column keeps it.
func spanSeconds(span time.Duration) int64 { return int64(span / time.Second) }

// ---- retention ---------------------------------------------------------- //

// expiryStatements are what a day's expiry deletes, each cutting at the
// expiry's broker instant less the span it is held to, against the broker
// instant the applier stamped the row with: closed episodes and their history;
// a key with nothing left on it (no episode, no hold standing at the expiry's
// broker instant, no ineffective fix); runs, reports, cleared alarm episodes
// and machines' rows past theirs; and the record of older expiries. A zero
// stamp, an open episode's, is never past a cut.
var expiryStatements = []struct {
	statement string
	span      func(e Expiry) time.Duration
}{
	{`DELETE FROM advisor_finding_history WHERE finding_id IN (SELECT id FROM advisor_findings
		INDEXED BY advisor_findings_closed_idx WHERE closed_at != 0 AND closed_at < ?)`,
		func(e Expiry) time.Duration { return e.ClosedFor }},
	{`DELETE FROM advisor_findings WHERE closed_at != 0 AND closed_at < ?`,
		func(e Expiry) time.Duration { return e.ClosedFor }},
	{`DELETE FROM advisor_keys WHERE current_episode IS NULL AND ineffective = '[]'
		AND (hold_until IS NULL OR (hold_until != 0 AND hold_until < ?))
		AND NOT EXISTS (SELECT 1 FROM advisor_findings WHERE advisor_findings.key_id = advisor_keys.key_id)`,
		nil},
	{`DELETE FROM advisor_runs WHERE (status != '' AND recorded_at != 0 AND recorded_at < ?)
		OR (status = '' AND requested_at != 0 AND requested_at < ?)`,
		func(e Expiry) time.Duration { return e.RunsFor }},
	{`DELETE FROM advisor_run_progress WHERE logged_at != 0 AND logged_at < ?`,
		func(e Expiry) time.Duration { return e.RunsFor }},
	{`DELETE FROM advisor_run_checkpoint WHERE logged_at != 0 AND logged_at < ?`,
		func(e Expiry) time.Duration { return e.RunsFor }},
	{`DELETE FROM advisor_reports WHERE written_at != 0 AND written_at < ?`,
		func(e Expiry) time.Duration { return e.ReportsFor }},
	{`DELETE FROM advisor_alarm_episodes WHERE cleared_logged_at != 0 AND cleared_logged_at < ?`,
		func(e Expiry) time.Duration { return e.AlarmsFor }},
	{`DELETE FROM advisor_machines WHERE logged_at != 0 AND logged_at < ?`,
		func(e Expiry) time.Duration { return e.MachinesFor }},
	{`DELETE FROM advisor_expiries WHERE at != 0 AND at < ?`,
		func(e Expiry) time.Duration { return e.RunsFor }},
}

// applyExpire records the day's expiry once, and removes what is past each
// retention it names: a statement whose span is zero removes nothing, never
// everything.
func applyExpire(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	e, ok := payload.(Expiry)
	if !ok {
		return 0, fmt.Errorf("advisordomain: the expiry at %s carries a %T", c.position, payload)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_expiries (day, at, position) VALUES (?, ?, ?)
		ON CONFLICT (day) DO NOTHING`, c.record.Subject.ID, c.at(), c.packed)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: record the expiry of %s at %s: %w", c.record.Subject.ID,
			c.position, err)
	}
	written := affected(res)
	if written == 0 {
		return 0, nil
	}
	for _, s := range expiryStatements {
		cut := c.brokerAt
		if s.span != nil {
			span := s.span(e)
			if span <= 0 {
				continue
			}
			cut = cut.Add(-span)
		}
		args := slices.Repeat([]any{store.EncodeTime(cut)}, strings.Count(s.statement, "?"))
		res, err := tx.ExecContext(ctx, s.statement, args...)
		if err != nil {
			return 0, fmt.Errorf("advisordomain: expire at %s: %w", c.position, err)
		}
		written += affected(res)
	}
	return written, nil
}

// ---- the framework's ---------------------------------------------------- //

// applyEviction records a node's removal from this log, or its readmission, as
// an INVERSE COMMIT rather than a delete.
func applyEviction(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	e, ok := payload.(Eviction)
	if !ok || e.NodeID == "" {
		return 0, fmt.Errorf("advisordomain: the eviction at %s names no node", c.position)
	}
	var (
		res sql.Result
		err error
	)
	if e.Readmitted {
		res, err = tx.ExecContext(ctx, `
			UPDATE advisor_evictions SET readmitted_position = ?, version = ?
			WHERE node_id = ? AND version < ?`, c.packed, c.packed, e.NodeID, c.packed)
	} else {
		// A SECOND EVICTION CLEARS THE READMISSION, so the evicted,
		// readmitted, evicted sequence reads as three facts.
		res, err = tx.ExecContext(ctx, `
			INSERT INTO advisor_evictions
				(node_id, at, by, from_position, readmitted_position, version)
			VALUES (?, ?, ?, ?, NULL, ?)
			ON CONFLICT (node_id) DO UPDATE SET
				at = excluded.at, by = excluded.by,
				from_position = excluded.from_position,
				readmitted_position = NULL, version = excluded.version
			WHERE excluded.version > advisor_evictions.version`,
			e.NodeID, c.at(), e.EvictedBy, c.packed, c.packed)
	}
	if err != nil {
		return 0, fmt.Errorf("advisordomain: apply the eviction of %s at %s: %w",
			e.NodeID, c.position, err)
	}
	return affected(res), nil
}

// applyGeneration writes a reanchor's audit row, create-only.
func applyGeneration(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	g, ok := payload.(Generation)
	if !ok {
		return 0, fmt.Errorf("advisordomain: the generation record at %s carries a %T", c.position, payload)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO advisor_log_generations
			(generation, at, by, new_stream_created_at, prev_last_seq_seen, record_id)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (generation) DO NOTHING`,
		g.Generation, c.at(), g.By, store.EncodeTime(g.StreamAt),
		int64(g.PrevHighest), c.record.OpID)
	if err != nil {
		return 0, fmt.Errorf("advisordomain: record generation %d at %s: %w", g.Generation, c.position, err)
	}
	return affected(res), nil
}

// affected is how many rows a statement wrote, the row budget's input.
func affected(res sql.Result) int {
	n, _ := res.RowsAffected()
	return int(n)
}
