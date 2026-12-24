package advisordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Reader answers from this node's applied rows, through the domain's read
// authority, at each caller's level.
type Reader struct {
	db  store.ReplicatedReader
	log *statelog.Reader
}

// ReaderOptions configure a reader.
type ReaderOptions struct {
	DB store.ReplicatedReader

	// Log is this domain's read authority, required: without it a read level
	// is a label, not a guarantee.
	Log *statelog.Reader
}

// NewReader builds the advisor read side.
func NewReader(opts ReaderOptions) (*Reader, error) {
	switch {
	case opts.DB.IsZero():
		return nil, errors.New("advisordomain: a reader needs the replicated estate")
	case opts.Log == nil:
		return nil, errors.New("advisordomain: a reader needs its domain's read authority")
	}
	return &Reader{db: opts.DB, log: opts.Log}, nil
}

// DefaultRead is the level a person's read of the advisor takes: their own
// writes, wherever they made them.
func DefaultRead() statelog.Freshness { return statelog.Freshness{Level: statelog.ReadSession} }

// ---- findings ----------------------------------------------------------- //

// FindingRow is one episode as the log keeps it. An instant that was never
// set is the zero time; KeyVersion is the key's version, a write's ifMatch.
type FindingRow struct {
	ID, Key, KeyID, Class string
	Source                Source
	Actor                 Actor
	Area                  string
	Severity              Severity
	SubjectKind           string
	SubjectID             string
	State                 State
	CloseReason           CloseReason

	Revision                     int
	VerdictDigest, FixDigest     string
	ImpactMinutes, ImpactTokens  *int64
	OpenedAt, RevisedAt, FactsAt time.Time

	ClosedAt, AppliedAt, IneffectiveAt, UsefulAt    time.Time
	AppliedFix, AppliedBy, IneffectiveFix, UsefulBy string

	// SnoozedUntil is when a snoozed episode is listed again.
	SnoozedUntil time.Time //fleettime:local it only shapes what a person is shown

	// EffectDueAt is when an applied episode's effect is checked, on the
	// fleet's time ([Move.EffectDueAt]).
	EffectDueAt fleettime.Deadline

	// SeenBefore is how many episodes of the key opened before this one.
	SeenBefore int

	// Explanation is the model's words for the verdict ExplainedDigest names:
	// shown only while that is the row's VerdictDigest.
	Explanation, ExplainedDigest string

	// Look is what the model found when it looked into this episode, or into the
	// earlier one its Episode names, nil where it looked into neither; LookedAt
	// is when the log took it.
	Look     *Look
	LookedAt time.Time

	Body       json.RawMessage
	KeyVersion uint64
}

// findingColumns are a [FindingRow]'s columns, in [scanFinding]'s order.
const findingColumns = `f.id, f.key, f.key_id, f.class, f.source, f.actor, f.area, f.severity,
	f.subject_kind, f.subject_id, f.state, f.close_reason, f.revision, f.verdict_digest, f.fix_digest,
	f.impact_minutes, f.impact_tokens, f.opened_at, f.revised_at, f.facts_at, f.closed_at,
	f.snoozed_until, f.effect_due_at, f.applied_at, f.ineffective_at, f.useful_at, f.applied_fix,
	f.applied_by, f.ineffective_fix, f.useful_by, f.seen_before, f.explanation, f.explained_digest,
	f.look, f.looked_at, f.body, COALESCE(k.version, 0)
	FROM advisor_findings f LEFT JOIN advisor_keys k ON k.key_id = f.key_id`

// scanFinding reads one row of [findingColumns].
func scanFinding(rows interface{ Scan(...any) error }) (FindingRow, error) {
	var (
		f                                            FindingRow
		source, actor, severity, state, reason, body string
		look                                         string
		minutes, tokens                              sql.NullInt64
		opened, revised, facts, closed, snoozed, due int64
		applied, ineffective, useful, version        int64
		looked                                       int64
	)
	if err := rows.Scan(&f.ID, &f.Key, &f.KeyID, &f.Class, &source, &actor, &f.Area, &severity,
		&f.SubjectKind, &f.SubjectID, &state, &reason, &f.Revision, &f.VerdictDigest, &f.FixDigest,
		&minutes, &tokens, &opened, &revised, &facts, &closed, &snoozed, &due, &applied,
		&ineffective, &useful, &f.AppliedFix, &f.AppliedBy, &f.IneffectiveFix, &f.UsefulBy,
		&f.SeenBefore, &f.Explanation, &f.ExplainedDigest, &look, &looked, &body, &version); err != nil {
		return FindingRow{}, err
	}
	if look != "" {
		if err := json.Unmarshal([]byte(look), &f.Look); err != nil {
			return FindingRow{}, fmt.Errorf("advisordomain: the look into episode %s does not decode: %w", f.ID, err)
		}
		f.LookedAt = store.DecodeTime(looked)
	}
	f.Source, f.Actor, f.Severity = Source(source), Actor(actor), Severity(severity)
	f.State, f.CloseReason = State(state), CloseReason(reason)
	if minutes.Valid {
		f.ImpactMinutes = &minutes.Int64
	}
	if tokens.Valid {
		f.ImpactTokens = &tokens.Int64
	}
	f.OpenedAt, f.RevisedAt, f.FactsAt = store.DecodeTime(opened), store.DecodeTime(revised), store.DecodeTime(facts)
	f.ClosedAt, f.SnoozedUntil, f.EffectDueAt = decodeOptional(closed), decodeOptional(snoozed), deadlineAt(due)
	f.AppliedAt, f.IneffectiveAt, f.UsefulAt = decodeOptional(applied), decodeOptional(ineffective),
		decodeOptional(useful)
	f.Body, f.KeyVersion = json.RawMessage(body), uint64(version)
	return f, nil
}

// deadlineAt is a deadline column read back: zero for none.
//
//fleettime:decode
func deadlineAt(v int64) fleettime.Deadline { return fleettime.StoredDeadline(decodeOptional(v)) }

// startedAt is a start column read back: zero for none.
//
//fleettime:decode
func startedAt(v int64) fleettime.Started { return fleettime.StoredStarted(decodeOptional(v)) }

// scanFindings reads every row of a [findingColumns] query, and closes them.
func scanFindings(rows *sql.Rows) ([]FindingRow, error) {
	var out []FindingRow
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, f)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// Filter narrows a page of findings: the non-closed ones (Open), the closed
// ones (Closed), both or neither for every one, and by severity, area and
// class where set.
type Filter struct {
	Open, Closed bool
	Severity     Severity
	Area, Class  string

	// Cursor is where the page continues, empty for the newest; Limit how
	// many rows it holds, 1 to [MaxPageSize], DefaultPageSize where zero.
	Cursor string
	Limit  int
}

// cursorSeparator parts a cursor's instant and id; neither holds it.
const cursorSeparator = "~"

// findingCursor is where a page continues below f.
func findingCursor(f FindingRow) string {
	return strconv.FormatInt(store.EncodeTime(f.OpenedAt), 10) + cursorSeparator + f.ID
}

// parseFindingCursor reads a cursor back.
func parseFindingCursor(cursor string) (int64, string, error) {
	at, id, ok := strings.Cut(cursor, cursorSeparator)
	opened, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || !IsUUID(id) {
		return 0, "", invalid("cursor %q is not one a page of findings answered", cursor)
	}
	return opened, id, nil
}

// limitOf is a page's limit, refused outside 1..MaxPageSize.
func limitOf(limit int) (int, error) {
	switch {
	case limit == 0:
		return DefaultPageSize, nil
	case limit < 0 || limit > MaxPageSize:
		return 0, invalid("limit is 1 to %d, and %d is not", MaxPageSize, limit)
	}
	return limit, nil
}

// Findings reads one page of episodes, newest first by when they opened, and
// the cursor of the page after it, empty on the last. A page holds its rows to
// the bytes the read carries ([statelog.RowsOf]), so it may end short of its
// limit with a cursor.
func (r *Reader) Findings(ctx context.Context, f Filter, fresh statelog.Freshness) ([]FindingRow, string, error) {
	limit, err := limitOf(f.Limit)
	if err != nil {
		return nil, "", err
	}
	if f.Severity != "" && !f.Severity.Valid() {
		return nil, "", invalid("severity %q is not one of blocks, costs or note", f.Severity)
	}
	where, args := []string{"1 = 1"}, []any{}
	switch {
	case f.Open && !f.Closed:
		where = append(where, "f.closed_at = 0")
	case f.Closed && !f.Open:
		where = append(where, "f.closed_at != 0")
	}
	for _, eq := range []struct{ column, value string }{
		{"f.severity", string(f.Severity)}, {"f.area", f.Area}, {"f.class", f.Class},
	} {
		if eq.value != "" {
			where, args = append(where, eq.column+" = ?"), append(args, eq.value)
		}
	}
	if f.Cursor != "" {
		opened, id, cursorErr := parseFindingCursor(f.Cursor)
		if cursorErr != nil {
			return nil, "", cursorErr
		}
		where = append(where, "(f.opened_at < ? OR (f.opened_at = ? AND f.id < ?))")
		args = append(args, opened, opened, id)
	}
	var (
		out []FindingRow
		cut bool
	)
	_, err = r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out, cut = nil, false
		rows, queryErr := tx.QueryContext(ctx, `SELECT `+findingColumns+` WHERE `+strings.Join(where, " AND ")+`
			ORDER BY f.opened_at DESC, f.id DESC LIMIT ?`, append(args, limit+1)...)
		if queryErr != nil {
			return queryErr
		}
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			row, scanErr := scanFinding(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			if !held.TakeEncoded(row) {
				break
			}
			out = append(out, row)
		}
		cut = held.Cut()
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, "", fmt.Errorf("advisordomain: read a page of findings: %w", err)
	}
	switch {
	case len(out) > limit:
		return out[:limit], findingCursor(out[limit-1]), nil
	case cut:
		return out, findingCursor(out[len(out)-1]), nil
	}
	return out, "", nil
}

// NonClosed reads every open and applied episode, for the duty, refusing past
// [MaxNonClosed] or the bytes the read carries ([statelog.RowsOf]) rather
// than answering a slice of them: the duty reconciles them from one snapshot.
func (r *Reader) NonClosed(ctx context.Context, fresh statelog.Freshness) ([]FindingRow, error) {
	var out []FindingRow
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+findingColumns+` WHERE f.closed_at = 0
			ORDER BY f.opened_at, f.id LIMIT ?`, MaxNonClosed+1)
		if err != nil {
			return err
		}
		out = nil
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			row, scanErr := scanFinding(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			if !held.TakeEncoded(row) {
				_ = rows.Close()
				return fmt.Errorf("advisordomain: the open and applied findings pass the %d bytes one "+
					"read answers", statelog.AnswerBytes)
			}
			out = append(out, row)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(out) > MaxNonClosed {
			return fmt.Errorf("advisordomain: more than %d findings are open or applied, past what one "+
				"read answers", MaxNonClosed)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the non-closed findings: %w", err)
	}
	return out, nil
}

// HistoryRow is one line of an episode's history: when, what, who (the
// engine's actor or a person's), and the facts that moved.
type HistoryRow struct {
	At     time.Time
	Event  Event
	ByKind iam.ActorKind
	ByName string
	Moved  json.RawMessage

	// Act is what the Advisor did by itself, on the line of [EventActed] that says so and
	// nil on every other: as it was sent, dated then, with the answer once that was written.
	Act *Act
}

// Finding reads one episode by its id, with its history oldest first, or
// [ErrNotFound].
func (r *Reader) Finding(ctx context.Context, id string, fresh statelog.Freshness) (FindingRow, []HistoryRow, error) {
	if !IsUUID(id) {
		return FindingRow{}, nil, invalid("%q is not an episode id", id)
	}
	var (
		out     FindingRow
		lines   []HistoryRow
		missing bool
	)
	resolve := func(ctx context.Context, tx *sql.Tx) (statelog.ScopeSet, error) {
		var keyID string
		err := tx.QueryRowContext(ctx, `SELECT key_id FROM advisor_findings WHERE id = ?`, id).Scan(&keyID)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return DomainScope(), nil
		case err != nil:
			return statelog.ScopeSet{}, err
		}
		return statelog.ScopeSet{Paths: []string{ScopeTerm{Kind: TermFinding, ID: keyID}.Path()}}, nil
	}
	_, err := r.log.Read(ctx, fresh.Resolved(resolve, false), func(tx *sql.Tx) error {
		row, err := scanFinding(tx.QueryRowContext(ctx, `SELECT `+findingColumns+` WHERE f.id = ?`, id))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			missing = true
			return nil
		case err != nil:
			return err
		}
		out, missing = row, false
		lines, err = historyOf(ctx, tx, id)
		return err
	})
	if err != nil {
		return FindingRow{}, nil, fmt.Errorf("advisordomain: read finding %s: %w", id, err)
	}
	if missing {
		return FindingRow{}, nil, fmt.Errorf("%w: the log holds no finding %s", ErrNotFound, id)
	}
	return out, lines, nil
}

// historyOf is one episode's history, oldest first. AN ACT IS ONE LINE, though its records
// are two: the one that says how it was answered is read into the one that says it was sent.
func historyOf(ctx context.Context, tx *sql.Tx, id string) ([]HistoryRow, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT at, event, by_kind, by_name, moved, act FROM advisor_finding_history
		WHERE finding_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	var out []HistoryRow
	for rows.Next() {
		var (
			h                       HistoryRow
			at                      int64
			event, kind, moved, act string
		)
		if err := rows.Scan(&at, &event, &kind, &h.ByName, &moved, &act); err != nil {
			_ = rows.Close()
			return nil, err
		}
		h.At, h.Event, h.ByKind, h.Moved = store.DecodeTime(at), Event(event), iam.ActorKind(kind),
			json.RawMessage(moved)
		if act != "" {
			if err := json.Unmarshal([]byte(act), &h.Act); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("advisordomain: what was done for episode %s does not decode: %w", id, err)
			}
			if sent := slices.IndexFunc(out, func(was HistoryRow) bool {
				return was.Act != nil && was.Act.Run == h.Act.Run && was.Act.N == h.Act.N
			}); sent >= 0 {
				out[sent].Act = h.Act
				continue
			}
		}
		out = append(out, h)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// Episodes reads every kept episode of a key, newest first.
func (r *Reader) Episodes(ctx context.Context, key string, fresh statelog.Freshness) ([]FindingRow, error) {
	if err := validKey(key); err != nil {
		return nil, err
	}
	var out []FindingRow
	_, err := r.log.Read(ctx, fresh.Query(KeyScope(key), true), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+findingColumns+` WHERE f.key_id = ?
			ORDER BY f.opened_at DESC, f.id DESC LIMIT ?`, KeyID(key), MaxEpisodes)
		if err != nil {
			return err
		}
		out, err = scanFindings(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the episodes of %s: %w", key, err)
	}
	return out, nil
}

// EpisodesPage is one page of a key's kept episodes, newest first, after
// cursor (empty for the first), held to the bytes the read carries
// ([statelog.RowsOf]), and the cursor of the page after it, empty on the last.
func (r *Reader) EpisodesPage(ctx context.Context, key, cursor string,
	fresh statelog.Freshness) ([]FindingRow, string, error) {

	if err := validKey(key); err != nil {
		return nil, "", err
	}
	where, args := "f.key_id = ?", []any{KeyID(key)}
	if cursor != "" {
		opened, id, err := parseFindingCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		where += " AND (f.opened_at < ? OR (f.opened_at = ? AND f.id < ?))"
		args = append(args, opened, opened, id)
	}
	var (
		out  []FindingRow
		next string
	)
	_, err := r.log.Read(ctx, fresh.Query(KeyScope(key), true), func(tx *sql.Tx) error {
		out, next = nil, ""
		rows, err := tx.QueryContext(ctx, `SELECT `+findingColumns+` WHERE `+where+`
			ORDER BY f.opened_at DESC, f.id DESC LIMIT ?`, append(args, MaxEpisodes)...)
		if err != nil {
			return err
		}
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			row, scanErr := scanFinding(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			if !held.TakeEncoded(row) {
				next = findingCursor(out[len(out)-1])
				break
			}
			out = append(out, row)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, "", fmt.Errorf("advisordomain: read the episodes of %s: %w", key, err)
	}
	return out, next, nil
}

// KeyRow is one finding key: its version (a write's ifMatch), how many
// episodes it opened, its non-closed one, its hold and the fixes that did not
// take.
type KeyRow struct {
	KeyID, Key string
	Version    uint64
	Episodes   int
	Current    string

	// HoldUntil is when the hold lapses on the advisor log's clock, zero for
	// none or for one that holds for good (HoldForGood); HoldEpisode is the
	// episode whose dismissal set it.
	HoldUntil               time.Time
	HoldForGood             bool
	HoldReason, HoldEpisode string
	HoldSeverity            Severity
	Ineffective             []string
}

// Held reports whether the key holds a hold, lapsed or not.
func (k KeyRow) Held() bool { return k.HoldForGood || !k.HoldUntil.IsZero() }

// Key reads one key, and whether the log holds it.
func (r *Reader) Key(ctx context.Context, key string, fresh statelog.Freshness) (KeyRow, bool, error) {
	if err := validKey(key); err != nil {
		return KeyRow{}, false, err
	}
	var (
		out   KeyRow
		found bool
	)
	_, err := r.log.Read(ctx, fresh.Query(KeyScope(key), false), func(tx *sql.Tx) error {
		var (
			current, reason, severity, episode sql.NullString
			hold                               sql.NullInt64
			version                            int64
			ineffective                        string
		)
		err := tx.QueryRowContext(ctx, `
			SELECT key, version, episodes, current_episode, hold_until, hold_reason, hold_severity,
				hold_episode, ineffective
			FROM advisor_keys WHERE key_id = ?`, KeyID(key)).Scan(&out.Key, &version, &out.Episodes,
			&current, &hold, &reason, &severity, &episode, &ineffective)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out, found = KeyRow{}, false
			return nil
		case err != nil:
			return err
		}
		out.KeyID, out.Version, out.Current = KeyID(key), uint64(version), current.String
		out.HoldReason, out.HoldSeverity, out.HoldEpisode = reason.String, Severity(severity.String), episode.String
		if hold.Valid {
			out.HoldForGood = hold.Int64 == 0
			out.HoldUntil = decodeOptional(hold.Int64)
		}
		found = true
		return json.Unmarshal([]byte(ineffective), &out.Ineffective)
	})
	if err != nil {
		return KeyRow{}, false, fmt.Errorf("advisordomain: read key %s: %w", key, err)
	}
	return out, found, nil
}

// Counts reads how many episodes are open or applied, by severity.
func (r *Reader) Counts(ctx context.Context, fresh statelog.Freshness) (map[Severity]int, error) {
	out := map[Severity]int{}
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		clear(out)
		rows, err := tx.QueryContext(ctx, `
			SELECT severity, COUNT(*) FROM advisor_findings WHERE closed_at = 0 GROUP BY severity`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				severity string
				n        int
			)
			if err := rows.Scan(&severity, &n); err != nil {
				_ = rows.Close()
				return err
			}
			out[Severity(severity)] = n
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: count the open findings: %w", err)
	}
	return out, nil
}

// ---- runs --------------------------------------------------------------- //

// RunRow is one run: requested by a person, begun by the engine, recorded when
// it ended. Status is empty until it has. RequestedAt is when the log took its
// request or its begin, and RecordedAt its record, zero until it has one (and in
// an older data node's answer).
type RunRow struct {
	ID      string
	Trigger Trigger
	By      string

	RequestedAt, StartedAt, EndedAt, RecordedAt time.Time
	Status                                      RunStatus

	Classes json.RawMessage
	Model   json.RawMessage
	// Kind is what the run does, [RunKindRules] where its record names none.
	Kind RunKind
	// Findings are the episodes a look is into, none for another kind.
	Findings []string
}

// runColumns are a [RunRow]'s columns, in [scanRun]'s order.
const runColumns = `run_id, trigger_kind, by_name, requested_at, started_at, ended_at, recorded_at, status,
	classes, model, kind, findings FROM advisor_runs`

// scanRun reads one row of [runColumns].
func scanRun(rows interface{ Scan(...any) error }) (RunRow, error) {
	var (
		r                                               RunRow
		trigger, status, classes, model, kind, findings string
		requested, started, ended, recorded             int64
	)
	if err := rows.Scan(&r.ID, &trigger, &r.By, &requested, &started, &ended, &recorded, &status, &classes,
		&model, &kind, &findings); err != nil {
		return RunRow{}, err
	}
	if err := json.Unmarshal([]byte(findings), &r.Findings); err != nil {
		return RunRow{}, fmt.Errorf("advisordomain: run %s's findings do not decode: %w", r.ID, err)
	}
	r.Trigger, r.Status = Trigger(trigger), RunStatus(status)
	r.RequestedAt, r.StartedAt, r.EndedAt, r.RecordedAt = decodeOptional(requested), decodeOptional(started),
		decodeOptional(ended), decodeOptional(recorded)
	r.Classes, r.Model, r.Kind = json.RawMessage(classes), json.RawMessage(model), RunKind(kind).OrRules()
	return r, nil
}

// oneRun reads the run a statement selects, and whether there is one.
func (r *Reader) oneRun(ctx context.Context, q statelog.Query, statement string, args ...any) (RunRow, bool, error) {
	var (
		out   RunRow
		found bool
	)
	_, err := r.log.Read(ctx, q, func(tx *sql.Tx) error {
		row, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` `+statement, args...))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out, found = RunRow{}, false
			return nil
		case err != nil:
			return err
		}
		out, found = row, true
		return nil
	})
	return out, found, err
}

// LatestRun reads the run that ended last, and whether one has: when the company
// was last checked, so a look, which checks one thing, is left to [Reader.Looks].
func (r *Reader) LatestRun(ctx context.Context, fresh statelog.Freshness) (RunRow, bool, error) {
	out, found, err := r.oneRun(ctx, fresh.Query(RunsScope(), true),
		`INDEXED BY advisor_runs_ended_idx WHERE status != '' AND kind != 'look'
		ORDER BY ended_at DESC, run_id DESC LIMIT 1`)
	if err != nil {
		return RunRow{}, false, fmt.Errorf("advisordomain: read the latest run: %w", err)
	}
	return out, found, nil
}

// Run reads one run by its id, and whether the log holds it.
func (r *Reader) Run(ctx context.Context, id string, fresh statelog.Freshness) (RunRow, bool, error) {
	if !IsUUID(id) {
		return RunRow{}, false, invalid("%q is not a run id", id)
	}
	out, found, err := r.oneRun(ctx, fresh.Query(RunsScope(), false), `WHERE run_id = ?`, id)
	if err != nil {
		return RunRow{}, false, fmt.Errorf("advisordomain: read run %s: %w", id, err)
	}
	return out, found, nil
}

// PendingRequests reads every run a person requested that no record has
// ended yet, oldest first.
func (r *Reader) PendingRequests(ctx context.Context, fresh statelog.Freshness) ([]RunRow, error) {
	out, err := r.manyRuns(ctx, fresh, `INDEXED BY advisor_runs_pending_idx
		WHERE status = '' AND kind != 'look' ORDER BY requested_at, run_id LIMIT ?`, MaxPending)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the pending run requests: %w", err)
	}
	return out, nil
}

// Looks reads the looks, begun last first, at most [MaxLooks]: each with the
// episodes it is into, and no status while no record has ended it.
func (r *Reader) Looks(ctx context.Context, fresh statelog.Freshness) ([]RunRow, error) {
	out, err := r.manyRuns(ctx, fresh, `INDEXED BY advisor_runs_looks_idx
		WHERE kind = 'look' ORDER BY requested_at DESC, run_id DESC LIMIT ?`, MaxLooks)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the looks: %w", err)
	}
	return out, nil
}

// manyRuns reads the runs a statement selects, in its order.
func (r *Reader) manyRuns(ctx context.Context, fresh statelog.Freshness, statement string,
	args ...any) ([]RunRow, error) {

	var out []RunRow
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT `+runColumns+` `+statement, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			out = append(out, run)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	return out, err
}

// LastRunOfClasses reads, per class, the end of its newest run whose class
// status was done: what a finding's freshness is judged by.
func (r *Reader) LastRunOfClasses(ctx context.Context, fresh statelog.Freshness) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		clear(out)
		rows, err := tx.QueryContext(ctx, `SELECT class, ended_at FROM advisor_class_runs`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				class string
				ended int64
			)
			if err := rows.Scan(&class, &ended); err != nil {
				_ = rows.Close()
				return err
			}
			out[class] = store.DecodeTime(ended)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read each class's last run: %w", err)
	}
	return out, nil
}

// ClassRunsPage is [Reader.LastRunOfClasses] a page at a time, by class,
// after `after` (empty for the first), held to the bytes the read carries
// ([statelog.RowsOf]), and the last class kept where more follow.
func (r *Reader) ClassRunsPage(ctx context.Context, after string,
	fresh statelog.Freshness) (map[string]time.Time, string, error) {

	out := map[string]time.Time{}
	var next string
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		clear(out)
		next = ""
		rows, err := tx.QueryContext(ctx, `SELECT class, ended_at FROM advisor_class_runs
			WHERE class > ? ORDER BY class`, after)
		if err != nil {
			return err
		}
		held, last := statelog.RowsOf(ctx), ""
		for rows.Next() {
			var (
				class string
				ended int64
			)
			if err := rows.Scan(&class, &ended); err != nil {
				_ = rows.Close()
				return err
			}
			if !held.TakeEncoded(map[string]time.Time{class: store.DecodeTime(ended)}) {
				next = last
				break
			}
			out[class], last = store.DecodeTime(ended), class
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, "", fmt.Errorf("advisordomain: read each class's last run: %w", err)
	}
	return out, next, nil
}

// ---- reports ------------------------------------------------------------ //

// ReportRow is one week's report.
type ReportRow struct {
	Week      string
	From, To  time.Time
	WrittenAt time.Time
	Body      json.RawMessage
}

// scanReport reads one report row.
func scanReport(rows interface{ Scan(...any) error }) (ReportRow, error) {
	var (
		r                 ReportRow
		from, to, written int64
		body              string
	)
	if err := rows.Scan(&r.Week, &from, &to, &written, &body); err != nil {
		return ReportRow{}, err
	}
	r.From, r.To, r.WrittenAt, r.Body = store.DecodeTime(from), store.DecodeTime(to),
		store.DecodeTime(written), json.RawMessage(body)
	return r, nil
}

// Reports reads one page of reports, newest week first, and the cursor of the
// page after it, empty on the last. limit is 1 to [MaxPageSize],
// DefaultPageSize where zero; a page holds its rows to the bytes the read
// carries ([statelog.RowsOf]), so it may end short of limit with a cursor.
func (r *Reader) Reports(ctx context.Context, cursor string, limit int,
	fresh statelog.Freshness) ([]ReportRow, string, error) {

	limit, limitErr := limitOf(limit)
	if limitErr != nil {
		return nil, "", limitErr
	}
	below := "9999-W99"
	if cursor != "" {
		if !IsWeek(cursor) {
			return nil, "", invalid("cursor %q is not one a page of reports answered", cursor)
		}
		below = cursor
	}
	var (
		out []ReportRow
		cut bool
	)
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out, cut = nil, false
		rows, err := tx.QueryContext(ctx, `
			SELECT week, period_from, period_to, written_at, body FROM advisor_reports
			WHERE week < ? ORDER BY week DESC LIMIT ?`, below, limit+1)
		if err != nil {
			return err
		}
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			report, err := scanReport(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			if !held.TakeEncoded(report) {
				break
			}
			out = append(out, report)
		}
		cut = held.Cut()
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, "", fmt.Errorf("advisordomain: read a page of reports: %w", err)
	}
	switch {
	case len(out) > limit:
		return out[:limit], out[limit-1].Week, nil
	case cut:
		return out, out[len(out)-1].Week, nil
	}
	return out, "", nil
}

// Report reads one week's report, and whether it was written.
func (r *Reader) Report(ctx context.Context, week string, fresh statelog.Freshness) (ReportRow, bool, error) {
	if !IsWeek(week) {
		return ReportRow{}, false, invalid("week %q is not an ISO week such as 2026-W47", week)
	}
	var (
		out   ReportRow
		found bool
	)
	scope := statelog.ScopeSet{Paths: []string{ScopeTerm{Kind: TermReport, ID: week}.Path()}}
	_, err := r.log.Read(ctx, fresh.Query(scope, false), func(tx *sql.Tx) error {
		row, err := scanReport(tx.QueryRowContext(ctx, `
			SELECT week, period_from, period_to, written_at, body FROM advisor_reports WHERE week = ?`, week))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out, found = ReportRow{}, false
			return nil
		case err != nil:
			return err
		}
		out, found = row, true
		return nil
	})
	if err != nil {
		return ReportRow{}, false, fmt.Errorf("advisordomain: read the report of %s: %w", week, err)
	}
	return out, found, nil
}

// Tally is how many episodes a period opened, resolved, had a person's fix
// applied to, and dismissed, and how many of the resolved a look of the
// Advisor's ended by itself: what a week's report counts.
type Tally struct {
	Opened, Resolved, EndedAlone, Applied, Dismissed int
}

// Tally counts the episodes of [from, to): opened in it, closed resolved or
// dismissed in it, and applied in it. An episode closed since it was applied
// counts as applied all the same, so a fix that worked is not taken back. ONE
// THE ADVISOR ENDED BY ITSELF COUNTS ONCE THE ENGINE FOUND IT GONE, never while
// it only says so.
func (r *Reader) Tally(ctx context.Context, from, to time.Time, fresh statelog.Freshness) (Tally, error) {
	if from.IsZero() || !to.After(from) {
		return Tally{}, invalid("a tally names the period it counts, from before to")
	}
	lo, hi := store.EncodeTime(from), store.EncodeTime(to)
	var out Tally
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			SELECT
				COALESCE(SUM(CASE WHEN opened_at >= ? AND opened_at < ? THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN state = ? AND closed_at >= ? AND closed_at < ? THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN close_reason = ? AND applied_fix = ? AND closed_at >= ? AND closed_at < ?
					THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN applied_at >= ? AND applied_at < ? AND applied_fix != ? THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN state = ? AND closed_at >= ? AND closed_at < ? THEN 1 ELSE 0 END), 0)
			FROM advisor_findings`,
			lo, hi, string(StateResolved), lo, hi, string(ReasonFixedByThis), FixByLook, lo, hi, lo, hi, FixByLook,
			string(StateDismissed), lo, hi).
			Scan(&out.Opened, &out.Resolved, &out.EndedAlone, &out.Applied, &out.Dismissed)
	})
	if err != nil {
		return Tally{}, fmt.Errorf("advisordomain: count the findings of %s to %s: %w", from, to, err)
	}
	return out, nil
}

// ---- alarm episodes ----------------------------------------------------- //

// AlarmEpisodeRow is one episode of an alarm series: raised, and cleared or
// still open. RaisedLogged and ClearedLogged are the broker instants the log
// took its raise and its clear at (the clear zero while it stands, both zero
// in an answer from a build before them), which a window cuts on; StoodFor is
// how long it stood as its one tracker measured it, zero where none was.
type AlarmEpisodeRow struct {
	SeriesID                    string
	Node, Kind, Instance        string
	RaisedLogged, ClearedLogged time.Time
	StoodFor                    time.Duration
}

// episodeColumns are an [AlarmEpisodeRow]'s, then the raise's instant and
// position its page's cursor orders by.
const episodeColumns = `series_id, node, kind, instance, raised_logged_at, cleared_logged_at,
	stood_for_micros, raised_at, raised_position`

// scanEpisode reads one row of [episodeColumns].
func scanEpisode(rows *sql.Rows) (e AlarmEpisodeRow, raised, position int64, err error) {
	var (
		raisedLogged, clearedLogged int64
		stood                       sql.NullInt64
	)
	err = rows.Scan(&e.SeriesID, &e.Node, &e.Kind, &e.Instance, &raisedLogged, &clearedLogged, &stood,
		&raised, &position)
	e.RaisedLogged, e.ClearedLogged = decodeOptional(raisedLogged), decodeOptional(clearedLogged)
	e.StoodFor = time.Duration(stood.Int64) * time.Microsecond
	return e, raised, position, err
}

// AlarmEpisodes reads every episode open at any instant since since, a
// broker instant: those still open and those the log took a clear of at or
// after it, oldest raised first, refusing past [MaxAlarmEpisodes].
func (r *Reader) AlarmEpisodes(ctx context.Context, since time.Time,
	fresh statelog.Freshness) ([]AlarmEpisodeRow, error) {

	var out []AlarmEpisodeRow
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT `+episodeColumns+` FROM advisor_alarm_episodes
			WHERE cleared_position IS NULL OR cleared_logged_at >= ?
			ORDER BY raised_at, series_id, raised_position LIMIT ?`,
			store.EncodeTime(since), MaxAlarmEpisodes+1)
		if err != nil {
			return err
		}
		for rows.Next() {
			e, _, _, err := scanEpisode(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			out = append(out, e)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(out) > MaxAlarmEpisodes {
			return fmt.Errorf("advisordomain: more than %d alarm episodes since %s, past what one read "+
				"answers", MaxAlarmEpisodes, since.UTC())
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the alarm episodes: %w", err)
	}
	return out, nil
}

// AlarmEpisodesPage is [Reader.AlarmEpisodes] a page at a time, after cursor
// (empty for the first), held to the bytes the read carries
// ([statelog.RowsOf]), and the cursor of the page after it, empty on the last.
func (r *Reader) AlarmEpisodesPage(ctx context.Context, since time.Time, cursor string,
	fresh statelog.Freshness) ([]AlarmEpisodeRow, string, error) {

	var (
		raisedAfter, posAfter int64
		seriesAfter           string
	)
	if cursor != "" {
		raised, rest, ok := strings.Cut(cursor, "|")
		cut := strings.LastIndex(rest, "|")
		var err1, err2 error
		if ok && cut >= 0 {
			raisedAfter, err1 = strconv.ParseInt(raised, 10, 64)
			posAfter, err2 = strconv.ParseInt(rest[cut+1:], 10, 64)
			seriesAfter = rest[:cut]
		}
		if !ok || cut < 0 || err1 != nil || err2 != nil {
			return nil, "", invalid("the cursor %q is not one a page answered", cursor)
		}
	}
	var (
		out  []AlarmEpisodeRow
		next string
	)
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out, next = nil, ""
		rows, err := tx.QueryContext(ctx, `SELECT `+episodeColumns+` FROM advisor_alarm_episodes
			WHERE (cleared_position IS NULL OR cleared_logged_at >= ?) AND (? = '' OR
				(raised_at, series_id, raised_position) > (?, ?, ?))
			ORDER BY raised_at, series_id, raised_position LIMIT ?`,
			store.EncodeTime(since), cursor, raisedAfter, seriesAfter, posAfter, MaxAlarmEpisodes)
		if err != nil {
			return err
		}
		held, last := statelog.RowsOf(ctx), ""
		for rows.Next() {
			e, raised, raisedP, err := scanEpisode(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			if !held.TakeEncoded(e) {
				next = last
				break
			}
			out = append(out, e)
			last = strconv.FormatInt(raised, 10) + "|" + e.SeriesID + "|" + strconv.FormatInt(raisedP, 10)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, "", fmt.Errorf("advisordomain: read the alarm episodes: %w", err)
	}
	return out, next, nil
}

// ProgressLine is one line of a deep run's progress as the log keeps it: a
// line with no step reads as a note.
// LoggedAt is when the log took it, which a cut reads (zero in an older data
// node's answer).
type ProgressLine struct {
	At       time.Time //fleettime:local the running node's own reading, shown with the line
	LoggedAt time.Time
	Text     string
	Step     ProgressStep
	Failed   bool
	Detail   string
	Why      string
}

// progressColumns are a [ProgressLine]'s columns, in [scanProgress]'s order.
const progressColumns = `at, logged_at, text, step, failed, detail, why`

// scanProgress reads one row of [progressColumns].
func scanProgress(rows interface{ Scan(...any) error }) (ProgressLine, error) {
	var (
		l          ProgressLine
		at, logged int64
		step       string
	)
	if err := rows.Scan(&at, &logged, &l.Text, &step, &l.Failed, &l.Detail, &l.Why); err != nil {
		return ProgressLine{}, err
	}
	l.At, l.LoggedAt, l.Step = store.DecodeTime(at), decodeOptional(logged), ProgressStep(step)
	return l, nil
}

// LiveProgress is the newest run with progress lines and no record yet, and
// its lines oldest first: a deep run in flight. false where none is.
func (r *Reader) LiveProgress(ctx context.Context, fresh statelog.Freshness) (string, []ProgressLine, bool, error) {
	var (
		run   string
		lines []ProgressLine
	)
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		run, lines = "", nil
		err := tx.QueryRowContext(ctx, `SELECT p.run_id FROM advisor_run_progress p
			LEFT JOIN advisor_runs r ON r.run_id = p.run_id
			WHERE r.run_id IS NULL OR r.status = ''
			ORDER BY p.position DESC LIMIT 1`).Scan(&run)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+progressColumns+` FROM advisor_run_progress WHERE run_id = ?
			ORDER BY position LIMIT ?`, run, MaxProgressLines)
		if err != nil {
			return err
		}
		for rows.Next() {
			line, err := scanProgress(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			lines = append(lines, line)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return "", nil, false, fmt.Errorf("advisordomain: read the live run's progress: %w", err)
	}
	return run, lines, run != "", nil
}

// UnownedRun is a run that wrote progress and has no row: no request, no
// record. Only a deep run at its slot writes one, so its holder stopped mid-run.
type UnownedRun struct {
	Run string
	// First and Last are when the log took its first and newest lines, zero
	// in an older data node's answer.
	First, Last time.Time
	// Started is when the run began on the fleet's time, as its lines carry
	// it: zero where none did.
	Started fleettime.Started
}

// Unowned is every [UnownedRun], the first heard first by the log's stamps, at
// most [MaxPending]: what the duty's holder closes or takes over.
func (r *Reader) Unowned(ctx context.Context, fresh statelog.Freshness) ([]UnownedRun, error) {
	var out []UnownedRun
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT p.run_id, MIN(p.logged_at), MAX(p.logged_at), MAX(p.run_started)
			FROM advisor_run_progress p LEFT JOIN advisor_runs r ON r.run_id = p.run_id
			WHERE r.run_id IS NULL
			GROUP BY p.run_id ORDER BY MIN(p.logged_at), p.run_id LIMIT ?`, MaxPending)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				u                    UnownedRun
				first, last, started int64
			)
			if err := rows.Scan(&u.Run, &first, &last, &started); err != nil {
				_ = rows.Close()
				return err
			}
			u.First, u.Last, u.Started = decodeOptional(first), decodeOptional(last), startedAt(started)
			out = append(out, u)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read the runs nobody holds: %w", err)
	}
	return out, nil
}

// Checkpoint is the newest checkpoint run wrote, as the deep run keeps it,
// and whether it wrote one: what a holder taking the run over resumes from.
func (r *Reader) Checkpoint(ctx context.Context, run string, fresh statelog.Freshness) (json.RawMessage, bool, error) {
	var body string
	found := false
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT body FROM advisor_run_checkpoint WHERE run_id = ?`, run).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			found = false
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("advisordomain: read run %s's checkpoint: %w", run, err)
	}
	if !found {
		return nil, false, nil
	}
	return json.RawMessage(body), true, nil
}

// RunProgress is every progress line run wrote, oldest first, at most
// [MaxProgressLines]: a finished deep run's whole trail (the reads it asked,
// the verdict on each agenda item), kept with the run until its retention.
func (r *Reader) RunProgress(ctx context.Context, run string, fresh statelog.Freshness) ([]ProgressLine, error) {
	var lines []ProgressLine
	_, err := r.log.Read(ctx, fresh.Query(RunsScope(), true), func(tx *sql.Tx) error {
		lines = nil
		rows, err := tx.QueryContext(ctx, `SELECT `+progressColumns+` FROM advisor_run_progress WHERE run_id = ?
			ORDER BY position LIMIT ?`, run, MaxProgressLines)
		if err != nil {
			return err
		}
		for rows.Next() {
			line, err := scanProgress(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			lines = append(lines, line)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, fmt.Errorf("advisordomain: read run %s's progress: %w", run, err)
	}
	return lines, nil
}

// MaxProgressLines bounds the lines one read of a run's progress answers: as
// many as a deep run writes, so its whole trail is read.
const MaxProgressLines = 400
