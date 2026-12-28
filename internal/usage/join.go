package usage

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
)

// What a node publishes for one object of one day: its own derivation RAISED to
// what the fleet holds wherever that is more, the JOIN ([Join]).

// Why a join: inside the event log's read floor every figure of a node's day
// only GROWS (a kept settle adds rows, a settle as not kept deletes rows no
// count held, a settled batch never goes back in flight). So the TRUE value is monotone and both
// values a publisher sees are LOWER BOUNDS of it: its own derivation (its log
// can have lost rows: a store restored beside a usage log copied later, or one
// started empty) and the fleet's record (derived earlier). The tightest value is the larger,
// figure by figure; in the ordinary case the fleet's record is an EARLIER
// derivation of the same rows, so the join IS the derivation, byte for byte.
// Holding a short derivation back WHOLE would freeze every other figure with it.

// The order each figure grows in: every counter grows by addition, so it joins
// by MAX. A seat's first-pass turns do NOT grow (a review that sends a turn
// back takes it out), so its turns with an unaccepted review join by max and
// first-pass is read back from it ([joinTurns]). A turn duration can move UP a
// bin, so per-bin counts do not grow but the count AT OR ABOVE every bin does,
// and the histograms join on those ([Hist.Join]). A newest instant joins by the
// later one; a fire, superseded fire or read entry the fleet holds that the
// derivation lacks is kept under its own identity.

// A label (handle, role, a fire's outcome, a read's newest context) is the
// derivation's wherever it STATES one, because a newer label is the truer. A
// handle or role it leaves EMPTY keeps the fleet's: that is a seat the chart no
// longer holds (spend rows carry no handle), and a handle never changes
// (ADR-0013), so the fleet's cannot name the wrong seat; taken as the
// derivation's, re-deriving an older day would wipe the name readers fall back
// on. A carried label is not a figure the derivation is SHORT of, so it never
// says `usage_rederive_short` ([Publisher.publish] compares under the same
// labels).

// What it cannot do: recover what was lost, or lower a figure. New rows beside lost ones
// would count for nothing here, so they count in another life's days (life.go); a day published
// TOO HIGH (counting a custody batch another node kept) keeps that figure until
// the node's own count passes it.

// The statements [Applied] reads an object's rows with, held to the key they
// seek by the plan test beside this file.
//
// `INDEXED BY` ON THE TWO SPEND READS: with no statistics (nothing here runs
// ANALYZE) the planner prefers the one-column day index over the primary key,
// which covers neither table's figures, and walks the whole company's day to
// read one seat's cells. Naming the key also makes the statement a guard: a
// reshaped key fails with `no such index` rather than quietly walking the day
// again. AND ON A SCHEDULE'S FIRES, the planner prefers the schedule's history
// index (replicated 0076) and reads every day of it on every node to find one
// node's day.
const (
	appliedSeatHeadSQL = `
		SELECT handle, role, turns, failed, reviewed, first_pass, sent_back,
		       duration_hist, last_ended_at, reads_elided, tools_elided,
		       changes_opened, reviews_given, findings_received, checks_failed, ejections,
		       ledger_elided, refusals_elided, ledger_untallied, busy_ms, working_ms
		  FROM usage_turns
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedSeatTokensSQL = `
		SELECT phase, worker, model, provider_key, input, output, cache_read,
		       cache_write, total, calls, gapped
		  FROM usage_tokens INDEXED BY sqlite_autoindex_usage_tokens_1
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedSeatReadsSQL = `
		SELECT backend, page_id, via, reads, last_at, last_turn_id,
		       last_work_key, last_query
		  FROM usage_reads
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedSeatToolsSQL = `
		SELECT server, tool, calls, failed, unavailable, refused, total_ms, last_at
		  FROM usage_tool_calls
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedSeatLedgerSQL = `
		SELECT wake, disposition, outcome, turns, input, output, cache_read, cache_write, gapped
		  FROM usage_turn_ledger
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedSeatRefusalsSQL = `
		SELECT server, tool, class, calls
		  FROM usage_tool_refusals
		 WHERE day = ? AND node = ? AND agent_id = ?`
	appliedPersonSQL = `
		SELECT role, phase, worker, model, provider_key, input, output,
		       cache_read, cache_write, total, calls
		  FROM usage_person_tokens INDEXED BY sqlite_autoindex_usage_person_tokens_1
		 WHERE day = ? AND node = ? AND person = ?`
	appliedScheduleSQL = `
		SELECT fired_at, scheduled_at, fire_label, target, outcome, trace_id, turn_id
		  FROM usage_schedule_runs INDEXED BY sqlite_autoindex_usage_schedule_runs_1
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	appliedSupersededSQL = `
		SELECT trace_id, at
		  FROM usage_schedule_superseded
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	// A REPOSITORY'S READERS name the key for the reason the spend reads do:
	// the reader index (usage_repo_reads_repo_idx) COVERS every column read
	// here and leads with the repository, so taken on its own it walks the
	// repository's every reader on every node and day to read one day of one
	// node's.
	appliedRepoReadHeadSQL = `
		SELECT repo_name, readers_elided
		  FROM usage_repo_read_days INDEXED BY sqlite_autoindex_usage_repo_read_days_1
		 WHERE day = ? AND node = ? AND repo_id = ?`
	appliedRepoReadsSQL = `
		SELECT principal_kind, principal, via, seat, reads, bytes, last_at
		  FROM usage_repo_reads INDEXED BY sqlite_autoindex_usage_repo_reads_1
		 WHERE day = ? AND node = ? AND repo_id = ?`
)

// Applied reads the record the rows `estate` holds for one subject, which is what the
// fleet holds of the object as this node's applier wrote it, and false when it holds
// none. The head row and the cells are read in one transaction, so the two are one
// state of the estate.
func Applied(ctx context.Context, estate Estate, s Subject) (Record, bool, error) {
	at, err := appliedNow(ctx, estate, s)
	return at.rec, at.version != 0, err
}

// applied is what the rows hold of one object: its record and the version it was
// applied at, zero where they hold none.
type applied struct {
	rec     Record
	version int64
}

// same reports whether two readings of one object found the same rows. BOTH THE
// VERSION AND THE CONTENT: a version names a record only within its generation, and a
// snapshot installed between the readings may bring another record under it.
func (a applied) same(b applied) (bool, error) {
	if a.version != b.version || a.version == 0 {
		return a.version == b.version, nil
	}
	one, err := a.rec.Encode()
	if err != nil {
		return false, err
	}
	other, err := b.rec.Encode()
	return bytes.Equal(one, other), err
}

// appliedNow is [appliedIn] in one transaction of its own.
func appliedNow(ctx context.Context, estate Estate, s Subject) (applied, error) {
	var at applied
	err := estate.Read(ctx, func(tx *sql.Tx) (err error) {
		at, err = appliedIn(ctx, tx, s)
		return err
	})
	return at, err
}

// appliedIn reads what the rows hold of one object, in the caller's transaction.
func appliedIn(ctx context.Context, tx *sql.Tx, s Subject) (applied, error) {
	version, err := versionOf(ctx, tx, s)
	if err != nil || version == 0 {
		return applied{}, err
	}
	rec, err := recordIn(ctx, tx, s)
	if err != nil {
		return applied{}, fmt.Errorf("usage: read what is applied of %s: %w", s, err)
	}
	return applied{rec: rec, version: version}, nil
}

// recordIn reads the rows of an object [versionOf] found.
func recordIn(ctx context.Context, tx *sql.Tx, s Subject) (Record, error) {
	rec := Record{RecordEnvelope: RecordEnvelope{Subject: s}}
	switch s.Kind {
	case KindSeat:
		var (
			turns   Turns
			hist    string
			lastEnd int64
			code    CodeDay
			busy    sql.NullInt64
			working sql.NullInt64
		)
		if err := tx.QueryRowContext(ctx, appliedSeatHeadSQL, s.Day, s.Node, s.Seat).Scan(
			&rec.Handle, &rec.Role, &turns.Count, &turns.Failed, &turns.Reviewed,
			&turns.FirstPass, &turns.SentBack, &hist, &lastEnd, &rec.ReadsElided,
			&rec.ToolsElided, &code.ChangesOpened, &code.ReviewsGiven, &code.FindingsReceived,
			&code.ChecksFailed, &code.Ejections, &rec.LedgerElided, &rec.RefusalsElided,
			&rec.LedgerUntallied, &busy, &working); err != nil {
			return rec, err
		}
		rec.Code = codeDayOf(code)
		if err := turns.Durations.UnmarshalJSON([]byte(hist)); err != nil {
			return rec, err
		}
		if lastEnd != 0 {
			turns.LastEndedAt = store.DecodeTime(lastEnd)
		}
		if busy.Valid {
			turns.BusyMS = &busy.Int64
		}
		if working.Valid {
			turns.WorkingMS = &working.Int64
		}
		rec.Turns = &turns
		var err error
		if rec.Tokens, err = appliedCells(ctx, tx, appliedSeatTokensSQL, nil,
			s.Day, s.Node, s.Seat); err != nil {
			return rec, err
		}
		if rec.Reads, err = appliedReads(ctx, tx, s); err != nil {
			return rec, err
		}
		if rec.Tools, err = appliedTools(ctx, tx, s); err != nil {
			return rec, err
		}
		if rec.Ledger, err = appliedLedger(ctx, tx, s); err != nil {
			return rec, err
		}
		rec.Refusals, err = appliedRefusals(ctx, tx, s)
		return rec, err
	case KindPerson:
		var err error
		rec.Tokens, err = appliedCells(ctx, tx, appliedPersonSQL, &rec.Role,
			s.Day, s.Node, s.Person)
		return rec, err
	case KindSchedule:
		var err error
		if rec.Fires, err = appliedFires(ctx, tx, s); err != nil {
			return rec, err
		}
		rec.Superseded, err = appliedSuperseded(ctx, tx, s)
		return rec, err
	case KindRepoRead:
		if err := tx.QueryRowContext(ctx, appliedRepoReadHeadSQL, s.Day, s.Node, s.Repo).Scan(
			&rec.RepoName, &rec.RepoReadersElided); err != nil {
			return rec, err
		}
		var err error
		rec.RepoReads, err = appliedRepoReads(ctx, tx, s)
		return rec, err
	case KindMeters:
		m, _, err := appliedMeters(ctx, tx, s)
		rec.Meters = &m
		return rec, err
	}
	return rec, fmt.Errorf("%s is a kind this build holds no rows of", s)
}

// appliedCells reads the spend cells one statement names, in cell order —
// with the role each row carries into `role` where the caller wants it (a
// person's rows each repeat their record's).
func appliedCells(ctx context.Context, tx *sql.Tx, query string, role *string,
	args ...any) ([]Tokens, error) {

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Tokens
	for rows.Next() {
		var t Tokens
		dest := []any{&t.Phase, &t.Worker, &t.Model, &t.ProviderKey, &t.Input,
			&t.Output, &t.CacheRead, &t.CacheWrite, &t.Total, &t.Calls}
		// A SEAT'S CELLS carry their gapped launches; a person's, which only
		// auxiliary calls fill, have no column for it ([Tokens.Gapped]).
		if role != nil {
			dest = append([]any{role}, dest...)
		} else {
			dest = append(dest, &t.Gapped)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	slices.SortFunc(out, compareCell)
	return out, rows.Err()
}

// appliedReads reads a seat-day's read entries, in key order.
func appliedReads(ctx context.Context, tx *sql.Tx, s Subject) ([]Read, error) {
	rows, err := tx.QueryContext(ctx, appliedSeatReadsSQL, s.Day, s.Node, s.Seat)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Read
	for rows.Next() {
		var (
			r    Read
			last int64
		)
		if err := rows.Scan(&r.Backend, &r.PageID, &r.Via, &r.Count, &last,
			&r.LastTurnID, &r.LastWorkKey, &r.LastQuery); err != nil {
			return nil, err
		}
		if last != 0 {
			r.LastAt = store.DecodeTime(last)
		}
		out = append(out, r)
	}
	slices.SortFunc(out, compareReadKey)
	return out, rows.Err()
}

// appliedRepoReads reads a repository-day's readers, in reader order.
func appliedRepoReads(ctx context.Context, tx *sql.Tx, s Subject) ([]RepoRead, error) {
	rows, err := tx.QueryContext(ctx, appliedRepoReadsSQL, s.Day, s.Node, s.Repo)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RepoRead
	for rows.Next() {
		var (
			r    RepoRead
			last int64
		)
		if err := rows.Scan(&r.PrincipalKind, &r.Principal, &r.Via, &r.Seat, &r.Reads, &r.Bytes,
			&last); err != nil {
			return nil, err
		}
		if last != 0 {
			r.LastAt = store.DecodeTime(last)
		}
		out = append(out, r)
	}
	slices.SortFunc(out, compareRepoReader)
	return out, rows.Err()
}

// appliedTools reads a seat-day's tool calls, in key order.
func appliedTools(ctx context.Context, tx *sql.Tx, s Subject) ([]ToolCalls, error) {
	rows, err := tx.QueryContext(ctx, appliedSeatToolsSQL, s.Day, s.Node, s.Seat)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ToolCalls
	for rows.Next() {
		var (
			t    ToolCalls
			last int64
		)
		if err := rows.Scan(&t.Server, &t.Tool, &t.Calls, &t.Failed, &t.Unavailable,
			&t.Refused, &t.TotalMS, &last); err != nil {
			return nil, err
		}
		if last != 0 {
			t.LastAt = store.DecodeTime(last)
		}
		out = append(out, t)
	}
	slices.SortFunc(out, compareToolKey)
	return out, rows.Err()
}

// appliedLedger reads a seat-day's turn ledger, in key order.
func appliedLedger(ctx context.Context, tx *sql.Tx, s Subject) ([]LedgerRow, error) {
	rows, err := tx.QueryContext(ctx, appliedSeatLedgerSQL, s.Day, s.Node, s.Seat)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LedgerRow
	for rows.Next() {
		var l LedgerRow
		if err := rows.Scan(&l.Wake, &l.Disposition, &l.Outcome, &l.Turns, &l.Input, &l.Output,
			&l.CacheRead, &l.CacheWrite, &l.Gapped); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	slices.SortFunc(out, compareLedgerKey)
	return out, rows.Err()
}

// appliedRefusals reads a seat-day's refused calls, in key order.
func appliedRefusals(ctx context.Context, tx *sql.Tx, s Subject) ([]RefusalRow, error) {
	rows, err := tx.QueryContext(ctx, appliedSeatRefusalsSQL, s.Day, s.Node, s.Seat)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RefusalRow
	for rows.Next() {
		var f RefusalRow
		if err := rows.Scan(&f.Server, &f.Tool, &f.Class, &f.Calls); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	slices.SortFunc(out, compareRefusalKey)
	return out, rows.Err()
}

// appliedFires reads a schedule-day's fires, in fire order.
//
//fleettime:decode
func appliedFires(ctx context.Context, tx *sql.Tx, s Subject) ([]Fire, error) {
	rows, err := tx.QueryContext(ctx, appliedScheduleSQL, s.Day, s.Node, s.ScopeType,
		s.ScopeID, s.Schedule)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Fire
	for rows.Next() {
		var (
			f          Fire
			fired, due int64
		)
		if err := rows.Scan(&fired, &due, &f.FireLabel, &f.Target, &f.Outcome,
			&f.TraceID, &f.TurnID); err != nil {
			return nil, err
		}
		f.At, f.ScheduledAt = fleettime.StoredStarted(store.DecodeTime(fired)), store.DecodeTime(due)
		out = append(out, f)
	}
	slices.SortFunc(out, compareFire)
	return out, rows.Err()
}

// appliedSuperseded reads a schedule-day's superseded fires, in their order.
func appliedSuperseded(ctx context.Context, tx *sql.Tx, s Subject) ([]Superseded, error) {
	rows, err := tx.QueryContext(ctx, appliedSupersededSQL, s.Day, s.Node, s.ScopeType,
		s.ScopeID, s.Schedule)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Superseded
	for rows.Next() {
		var (
			sup Superseded
			at  int64
		)
		if err := rows.Scan(&sup.TraceID, &at); err != nil {
			return nil, err
		}
		sup.At = store.DecodeTime(at)
		out = append(out, sup)
	}
	slices.SortFunc(out, compareSuperseded)
	return out, rows.Err()
}

// Join is the record a node publishes for an object: `derived`, raised to
// `applied` — what the fleet holds of the same object — in every figure the
// fleet holds more of. See the file's header for why each figure joins the way
// it does, and why the join of a derivation with an earlier derivation of the
// same rows is the derivation itself.
//
// Its subject and envelope are the derivation's, and so is every label the
// derivation states; a handle or a role it leaves empty keeps the fleet's (see
// the header).
func Join(derived, applied Record) Record {
	out := derived
	// A LABEL THE DERIVATION DOES NOT STATE KEEPS THE FLEET'S: an empty one is
	// a seat the chart no longer holds whose day's own rows name nobody, not a
	// rename — a handle never changes (ADR-0013). A person's record carries no
	// handle at all — decoding refuses one there — so only its role is carried.
	out.Role = cmp.Or(derived.Role, applied.Role)
	switch derived.Subject.Kind {
	case KindSeat:
		out.Handle = cmp.Or(derived.Handle, applied.Handle)
		out.Turns = joinTurns(derived.Turns, applied.Turns)
		out.Tokens = joinCells(derived.Tokens, applied.Tokens)
		out.Reads, out.ReadsElided = joinReads(derived.Reads, derived.ReadsElided,
			applied.Reads, applied.ReadsElided)
		out.Code = joinCode(derived.Code, applied.Code)
		out.Tools, out.ToolsElided = joinTools(derived.Tools, derived.ToolsElided,
			applied.Tools, applied.ToolsElided)
		out.Ledger, out.LedgerElided = joinLedger(derived.Ledger, derived.LedgerElided,
			applied.Ledger, applied.LedgerElided)
		out.Refusals, out.RefusalsElided = joinRefusals(derived.Refusals, derived.RefusalsElided,
			applied.Refusals, applied.RefusalsElided)
		out.LedgerUntallied = max(derived.LedgerUntallied, applied.LedgerUntallied)
	case KindPerson:
		out.Tokens = joinCells(derived.Tokens, applied.Tokens)
	case KindSchedule:
		out.Fires = joinFires(derived.Fires, applied.Fires)
		out.Superseded = joinSuperseded(derived.Superseded, applied.Superseded)
	case KindRepoRead:
		// THE NAME IS A LABEL, the derivation's where it states one — the
		// newest read's — and the fleet's where it states none.
		out.RepoName = cmp.Or(derived.RepoName, applied.RepoName)
		out.RepoReads, out.RepoReadersElided = joinRepoReads(derived.RepoReads,
			derived.RepoReadersElided, applied.RepoReads, applied.RepoReadersElided)
	case KindMeters:
		if derived.Meters != nil && applied.Meters != nil {
			joined := derived.Meters.Join(*applied.Meters)
			out.Meters = &joined
		}
	}
	return out
}

// joinRepoReads joins two repository-days' readers and what each cap dropped,
// as [joinReads] joins a seat's page reads: the union keyed by reader, each
// reader's reads and bytes the larger of the two and its newest read the
// later, capped again by the rule the derivation is ([capRepoReads]), and the
// elided count what the larger side says the day held less what survives the
// cap. On the ordinary day the fleet's record is an earlier derivation of the
// same rows, every reader of it at or below the new one's, and the join is the
// derivation.
func joinRepoReads(d []RepoRead, dElided int, a []RepoRead, aElided int) ([]RepoRead, int) {
	if len(a) == 0 && aElided == 0 {
		return d, dElided
	}
	all := slices.Clone(d)
	at := make(map[RepoReaderKey]int, len(all))
	for i, r := range all {
		at[r.Key()] = i
	}
	for _, r := range a {
		i, ok := at[r.Key()]
		if !ok {
			all = append(all, r)
			continue
		}
		c := &all[i]
		c.Reads, c.Bytes = max(c.Reads, r.Reads), max(c.Bytes, r.Bytes)
		if r.LastAt.After(c.LastAt) {
			c.LastAt = r.LastAt
		}
	}
	held := max(len(d)+dElided, len(a)+aElided, len(all))
	kept, _ := capRepoReads(all)
	return kept, held - len(kept)
}

// joinCode joins a seat's code days: each figure counts openings, reviews or
// findings that only accrue within a day, so each joins by max — nil for a
// day neither side counted any of.
func joinCode(d, a *CodeDay) *CodeDay {
	var dc, ac CodeDay
	if d != nil {
		dc = *d
	}
	if a != nil {
		ac = *a
	}
	return codeDayOf(CodeDay{ChangesOpened: max(dc.ChangesOpened, ac.ChangesOpened),
		ReviewsGiven: max(dc.ReviewsGiven, ac.ReviewsGiven), FindingsReceived: max(dc.FindingsReceived,
			ac.FindingsReceived), ChecksFailed: max(dc.ChecksFailed, ac.ChecksFailed),
		Ejections: max(dc.Ejections, ac.Ejections)})
}

// joinTurns joins a seat's turn figures.
//
// FIRST-PASS IS READ BACK, NOT JOINED: a turn the reviewer sent back stops
// being a first-pass turn, so that figure can fall as the day grows, and a max
// of it would keep a turn the day has since learned was sent back. The turns
// with an unaccepted review only grow, so they are what joins.
func joinTurns(d, a *Turns) *Turns {
	if d == nil || a == nil {
		return d
	}
	t := *d
	t.Count = max(d.Count, a.Count)
	t.Failed = max(d.Failed, a.Failed)
	t.Reviewed = max(d.Reviewed, a.Reviewed)
	t.SentBack = max(d.SentBack, a.SentBack)
	t.FirstPass = t.Reviewed - max(d.Reviewed-d.FirstPass, a.Reviewed-a.FirstPass)
	t.Durations = d.Durations.Join(a.Durations)
	t.BusyMS = joinBusy(d.BusyMS, a.BusyMS)
	t.WorkingMS = joinBusy(d.WorkingMS, a.WorkingMS)
	if a.LastEndedAt.After(d.LastEndedAt) {
		t.LastEndedAt = a.LastEndedAt
	}
	return &t
}

// joinBusy is the larger busy or working time of two values of one day, as
// the stretches counted in it only grow; one a record did not measure yields
// to the other.
func joinBusy(d, a *int64) *int64 {
	switch {
	case d == nil:
		return a
	case a == nil || *d >= *a:
		return d
	}
	return a
}

// cellKey is a spend cell's identity within its record.
type cellKey struct{ phase, worker, model, provider string }

func keyOfCell(t Tokens) cellKey {
	return cellKey{t.Phase, t.Worker, t.Model, t.ProviderKey}
}

// compareCell is a record's cell order: the key, field by field, as the store
// derives the cells and the estate's key holds them.
func compareCell(a, b Tokens) int {
	return cmp.Or(cmp.Compare(a.Phase, b.Phase), cmp.Compare(a.Worker, b.Worker),
		cmp.Compare(a.Model, b.Model), cmp.Compare(a.ProviderKey, b.ProviderKey))
}

// joinCells joins two records' spend cells, each figure of a cell on its own.
//
// EACH FIGURE BY ITSELF, so a joined cell's Total can fall short of its Input
// plus Output where the two sides each counted rows the other did not: every
// figure is still a lower bound of the cell's true one, and nudging Total up to
// the parts' sum would make it exceed the derivation's own on the ordinary day,
// where providers' reported totals are what was derived.
func joinCells(d, a []Tokens) []Tokens {
	if len(a) == 0 {
		return d
	}
	out := slices.Clone(d)
	at := make(map[cellKey]int, len(out))
	for i, t := range out {
		at[keyOfCell(t)] = i
	}
	for _, t := range a {
		i, ok := at[keyOfCell(t)]
		if !ok {
			out = append(out, t)
			continue
		}
		c := &out[i]
		c.Input, c.Output = max(c.Input, t.Input), max(c.Output, t.Output)
		c.CacheRead, c.CacheWrite = max(c.CacheRead, t.CacheRead), max(c.CacheWrite, t.CacheWrite)
		c.Total, c.Calls, c.Gapped = max(c.Total, t.Total), max(c.Calls, t.Calls), max(c.Gapped, t.Gapped)
	}
	slices.SortFunc(out, compareCell)
	return out
}

// readKey is a read entry's identity within its record.
type readKey struct{ backend, page, via string }

func keyOfRead(r Read) readKey { return readKey{r.Backend, r.PageID, r.Via} }

// joinReads joins two seat-days' read entries and what each cap dropped.
//
// THE UNION IS CAPPED AGAIN by the rule the derivation is ([capReads]), and
// what it elides is what the larger side says the day held — the derivation's
// visible and elided entries, the fleet's, or the union, whichever is most —
// less what survives the cap. An entry the fleet shows that the derivation
// ELIDED has a count no higher than the derivation's own of it, which ranked
// below every entry it kept, so on the ordinary day the cap drops it again and
// the join is the derivation.
func joinReads(d []Read, dElided int, a []Read, aElided int) ([]Read, int) {
	if len(a) == 0 && aElided == 0 {
		return d, dElided
	}
	all := slices.Clone(d)
	at := make(map[readKey]int, len(all))
	for i, r := range all {
		at[keyOfRead(r)] = i
	}
	for _, r := range a {
		i, ok := at[keyOfRead(r)]
		if !ok {
			all = append(all, r)
			continue
		}
		c := &all[i]
		c.Count = max(c.Count, r.Count)
		if r.LastAt.After(c.LastAt) {
			c.LastAt, c.LastTurnID, c.LastWorkKey, c.LastQuery =
				r.LastAt, r.LastTurnID, r.LastWorkKey, r.LastQuery
		}
	}
	held := max(len(d)+dElided, len(a)+aElided, len(all))
	kept, _ := capReads(all)
	return kept, held - len(kept)
}

// toolKey is a tool-calls entry's identity within its record.
type toolKey struct{ server, tool string }

func keyOfTool(t ToolCalls) toolKey { return toolKey{t.Server, t.Tool} }

// compareToolKey is a record's tool order: the server, then the tool, as the
// store derives them and the estate's key holds them.
func compareToolKey(a, b ToolCalls) int {
	return cmp.Or(cmp.Compare(a.Server, b.Server), cmp.Compare(a.Tool, b.Tool))
}

// joinTools joins two seat-days' tool calls and what each cap dropped, on
// [joinReads]' terms: every figure of an entry both hold at the larger of the
// two (each a count that only grows), the newest instant the later one, an
// entry only the fleet holds kept, and the union capped again by the rule the
// derivation is ([capTools]).
func joinTools(d []ToolCalls, dElided int, a []ToolCalls, aElided int) ([]ToolCalls, int) {
	if len(a) == 0 && aElided == 0 {
		return d, dElided
	}
	all := slices.Clone(d)
	at := make(map[toolKey]int, len(all))
	for i, t := range all {
		at[keyOfTool(t)] = i
	}
	for _, t := range a {
		i, ok := at[keyOfTool(t)]
		if !ok {
			all = append(all, t)
			continue
		}
		c := &all[i]
		c.Calls, c.Failed = max(c.Calls, t.Calls), max(c.Failed, t.Failed)
		c.Unavailable, c.Refused = max(c.Unavailable, t.Unavailable), max(c.Refused, t.Refused)
		c.TotalMS = max(c.TotalMS, t.TotalMS)
		if t.LastAt.After(c.LastAt) {
			c.LastAt = t.LastAt
		}
	}
	held := max(len(d)+dElided, len(a)+aElided, len(all))
	kept, _ := capTools(all)
	return kept, held - len(kept)
}

// joinLedger joins two seat-days' turn ledgers on [joinTools]' terms: every
// figure of a row both hold at the larger of the two, a row only the fleet holds
// kept, and the union capped again by the derivation's rule ([capLedger]).
func joinLedger(d []LedgerRow, dElided int, a []LedgerRow, aElided int) ([]LedgerRow, int) {
	if len(a) == 0 && aElided == 0 {
		return d, dElided
	}
	all := slices.Clone(d)
	at := make(map[ledgerKey]int, len(all))
	for i, l := range all {
		at[keyOfLedger(l)] = i
	}
	for _, l := range a {
		i, ok := at[keyOfLedger(l)]
		if !ok {
			all = append(all, l)
			continue
		}
		c := &all[i]
		c.Turns, c.Input, c.Output = max(c.Turns, l.Turns), max(c.Input, l.Input), max(c.Output, l.Output)
		c.CacheRead, c.CacheWrite = max(c.CacheRead, l.CacheRead), max(c.CacheWrite, l.CacheWrite)
		c.Gapped = max(c.Gapped, l.Gapped)
	}
	held := max(len(d)+dElided, len(a)+aElided, len(all))
	kept, _ := capLedger(all)
	return kept, held - len(kept)
}

// joinRefusals joins two seat-days' refused calls on [joinTools]' terms: each
// count at the larger of the two, a row only the fleet holds kept, the union
// capped again by the derivation's rule ([capRefusals]).
func joinRefusals(d []RefusalRow, dElided int, a []RefusalRow, aElided int) ([]RefusalRow, int) {
	if len(a) == 0 && aElided == 0 {
		return d, dElided
	}
	all := slices.Clone(d)
	at := make(map[refusalKey]int, len(all))
	for i, f := range all {
		at[keyOfRefusal(f)] = i
	}
	for _, f := range a {
		if i, ok := at[keyOfRefusal(f)]; ok {
			all[i].Calls = max(all[i].Calls, f.Calls)
			continue
		}
		all = append(all, f)
	}
	held := max(len(d)+dElided, len(a)+aElided, len(all))
	kept, _ := capRefusals(all)
	return kept, held - len(kept)
}

// fireKey is a fire's identity within its record — the estate's own key below
// the schedule: when it fired, at the store's precision, and its target.
type fireKey struct {
	at     int64
	target string
}

func keyOfFire(f Fire) fireKey { return fireKey{store.EncodeTime(f.At.Shown()), f.Target} }

// compareFire is a record's fire order: when it fired, then its target, as the
// store derives them.
func compareFire(a, b Fire) int {
	return cmp.Or(compareInstant(a.At.Shown(), b.At.Shown()), cmp.Compare(a.Target, b.Target))
}

func compareInstant(a, b time.Time) int {
	return cmp.Compare(store.EncodeTime(a), store.EncodeTime(b))
}

// compareSuperseded is a record's order of superseded fires: when each was
// recorded, then its trace, as the store derives them.
func compareSuperseded(a, b Superseded) int {
	return cmp.Or(compareInstant(a.At, b.At), cmp.Compare(a.TraceID, b.TraceID))
}

// joinSuperseded joins two schedule-days' superseded fires: every fire either
// holds, once per trace, at the derivation's instant where both hold it. A
// fire a seat set aside stays set aside, so the set only grows: a log that
// lost the record (swept, restored) does not make the fire run after all.
func joinSuperseded(d, a []Superseded) []Superseded {
	if len(a) == 0 {
		return d
	}
	out := slices.Clone(d)
	seen := make(map[string]bool, len(out))
	for _, sup := range out {
		seen[sup.TraceID] = true
	}
	for _, sup := range a {
		if !seen[sup.TraceID] {
			out = append(out, sup)
		}
	}
	slices.SortStableFunc(out, compareSuperseded)
	return out
}

// joinFires joins two schedule-days' fires: every fire either holds, under the
// derivation's labels where both hold it — a fire's outcome and turn label can
// change, and a not-kept settle can clear the label, so a label is never kept
// over a newer derivation of the same fire.
func joinFires(d, a []Fire) []Fire {
	if len(a) == 0 {
		return d
	}
	out := slices.Clone(d)
	seen := make(map[fireKey]bool, len(out))
	for _, f := range out {
		seen[keyOfFire(f)] = true
	}
	for _, f := range a {
		if !seen[keyOfFire(f)] {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, compareFire)
	return out
}
