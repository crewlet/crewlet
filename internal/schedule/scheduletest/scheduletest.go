// Package scheduletest is the contract suite every schedule.Ledger must pass.
//
// One suite, every backend — the in-memory twin and the SQL ledger over
// `scheduled_runs`. A backend the suite has not certified does not exist as
// far as the engine is concerned, and a divergence between two of them becomes
// a failing case here instead of a production surprise on whichever node runs
// the other one.
//
// The invariant under all of it is small and absolute: A SCHEDULE FIRES AT
// MOST ONCE PER IDENTITY. Everything else in the scheduler — the tick window,
// the catchup clamp, the fan-out, the fleet-singleton duty — is an efficiency
// or a policy. This is the correctness.
//
// # What the cases SEND
//
// Enumerated deliberately, because no mutation can reveal an input the suite
// never sends: a backend cannot be wrong about a question nobody asks it. Two
// separate axes, and a suite can be thorough on one while blind to the other.
//
// The VALUE axis — what goes into an identity and a row:
//
//   - every identity field varied one at a time, so no field can quietly drop
//     out of the key (a backend keying on four of the five columns passes any
//     test that only ever varies the fifth);
//   - an empty TargetHandle, which is what a skipped catchup writes, beside a
//     non-empty one for the same minute;
//   - a delimiter inside a name, split two ways across adjacent fields, which
//     is the exact aliasing a joined-string key produces;
//   - names carrying non-ASCII text, quotes, percent signs and newlines — a
//     unit name comes out of YAML and is not sanitised anywhere;
//   - a long name, past any column width a backend might have assumed;
//   - a zero FiredAt, which the ledger refuses, and a stamped one, which it
//     must keep verbatim;
//   - a purge cutoff before, exactly at, and after a row's FiredAt.
//
// The LIFECYCLE axis — WHEN each operation is sent, which is the axis that has
// found real divergences here:
//
//   - a read and a Purge of an empty ledger, before anything is claimed;
//   - Claim after a refused Claim of the same identity;
//   - the rows after a refused Claim, which must still be the FIRST row;
//   - Purge twice in succession, the second finding nothing;
//   - Claim of an identity a Purge has just dropped, which must be granted:
//     the case that catches a sweep that drops the record and keeps the key;
//   - MinuteClaimed of an empty ledger, of a minute held by a fire, a paused
//     record or a skip alone, of a minute whose neighbours are held, and of
//     a minute a Purge has just emptied;
//   - the rows after a Purge, which must not include what was swept;
//   - an open claim kept twice, closed, closed twice, purged, and beside a
//     granted row of the same identity;
//   - concurrent Claims of ONE identity, and concurrent Claims of DISTINCT
//     identities, both under -race.
//
// # What the suite reads
//
// The contract's one read is a yes or no about a minute
// ([schedule.Claimer.MinuteClaimed]); nothing in the engine lists a ledger,
// and the usage domain derives the schedules' history from the SQL backend's
// table directly. So each backend's test hands the suite a [Backend] whose
// Rows reads what the ledger holds, and every case asserts on that rather
// than on Claim's boolean alone, which cannot show a refused claim that
// overwrote the first row's trace, or a fire stamped in year 1.
//
// # What the suite does NOT require
//
// A backend may answer "unknown" — a non-nil error — at any moment. That is
// not a defect the suite gets to disallow: a store can be unreachable. What it
// may never do is answer a definite `false` when it does not know, because the
// scheduler reads a false as "somebody already fired this" and skips the run
// for good. The suite asserts on backends it can reach; a fault-injecting
// wrapper belongs to whoever ships a remote backend.
//
// # Known gaps, stated rather than left to be discovered
//
//   - DURABILITY is not tested, because it is not in the interface. The twin
//     loses every claim when the process exits and the SQL ledger does not,
//     and no case here can tell them apart. That difference is the entire
//     reason the SQL backend exists, and it is asserted by whoever wires it.
//   - CONCURRENCY is tested within one process. Two processes claiming the
//     same identity through two connections to one database is what the
//     at-most-once guarantee actually faces, and a single-process suite
//     approximates it with goroutines over one handle.
//   - A NUL byte inside an identity is not sent. SQLite's TEXT type is
//     documented to be able to hold one and the drivers disagree about
//     whether it truncates; a case here would be certifying the driver, not
//     the ledger. No component of a real identity can contain one — handles
//     are slugified, fire labels are formatted from a time — so the exposure
//     is a unit name typed with an escape sequence in YAML.
package scheduletest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/schedule"
)

// budget bounds how long the suite waits on a backend before calling it stuck.
//
// A contract call that never returns has to fail as a NAMED CASE, not as a
// package timeout: the Go test binary's ten-minute panic dumps every goroutine
// in the process and is attributed to whichever package the deadline lands in.
// The heaviest case here issues a few hundred round trips, so 30 s clears a
// contended file-backed store by two orders of magnitude while still reporting
// well inside the default package timeout.
const budget = 30 * time.Second

// Backend is one ledger under test, and how the suite sees what it holds.
type Backend struct {
	Ledger schedule.Ledger

	// Rows reads every row Ledger holds, in any order. Supplied by the
	// backend's own test, since the contract has no listing (see the
	// package doc).
	Rows func(ctx context.Context) ([]schedule.Run, error)
}

// Run executes the contract suite against backends built by open.
//
// open is called once per case and must hand back an EMPTY ledger. Cases
// assert on counts and on whole sets of rows, so a leftover row from a
// previous case reads as a claim that should not exist, a failure that looks
// like a broken key rather than like a dirty fixture. The harness checks and
// says so.
func Run(t *testing.T, open func(t *testing.T) Backend) {
	t.Helper()
	groups := []struct {
		name  string
		cases []testCase
	}{
		{"claim", claimCases},
		{"record", recordCases},
		{"purge", purgeCases},
		{"minute", minuteCases},
		{"open", openCases},
		{"values", valueCases},
		{"concurrency", concurrencyCases},
	}
	for _, g := range groups {
		t.Run(g.name, func(t *testing.T) {
			t.Parallel()
			for _, c := range g.cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					c.fn(newHarness(t, open))
				})
			}
		})
	}
}

type testCase struct {
	name string
	fn   func(h *harness)
}

// harness is a ledger plus the assertions the cases are written in. Every
// helper that cannot fail in a correct backend fails the test itself, so a
// case body reads as the invariant rather than as error plumbing.
type harness struct {
	t   *testing.T
	ctx context.Context
	l   schedule.Ledger
	b   Backend
}

func newHarness(t *testing.T, open func(t *testing.T) Backend) *harness {
	t.Helper()
	b := open(t)
	if b.Ledger == nil || b.Rows == nil {
		t.Fatal("open returned a backend without a ledger or a way to read it")
	}
	// Every call a case makes carries the budget as a deadline, so a backend
	// that honours cancellation reports a hang as an error on the call that
	// hung rather than as a process-wide timeout. Deliberately NOT the test's
	// own context: that one is cancelled before cleanup, and the concurrency
	// cases join goroutines that are still mid-call at that point.
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	t.Cleanup(cancel)
	h := &harness{t: t, ctx: ctx, l: b.Ledger, b: b}
	// The FIRST thing every case does is read an empty ledger, which is
	// both the fixture check and one of the lifecycle points the suite
	// promises to cover.
	if rows := h.rows(); len(rows) != 0 {
		t.Fatalf("open must return an empty ledger, got %d row(s): %v", len(rows), keysOf(rows))
	}
	return h
}

// --- fixtures -------------------------------------------------------------

// aKey is the identity every case starts from. A role-scoped smoke test at
// 09:00 on a fixed Monday, shared by every backend so a reader comparing two
// backends is comparing behaviour and not fixtures.
//
// THE SCOPE ID IS A SEAT'S AGENT ID and the target handle is a handle: that
// is the shape the scheduler writes, and the two are deliberately different
// strings here so a backend that stored one under the other's column would
// fail rather than round-trip a fixture where they happen to be equal.
func aKey() schedule.FireKey {
	return schedule.FireKey{
		Scope:        types.ScheduleScopeRole,
		ScopeID:      qaSeatID,
		ScheduleName: "smoke",
		FireLabel:    "20260608T0900",
		TargetHandle: "qa",
	}
}

// qaSeatID is the fixture seat's identity, written out rather than derived:
// what these cases need is a value of the right SHAPE that is the same on
// every run, and deriving it would make the suite depend on the org model.
const qaSeatID = "49417a36-5606-59ed-a710-09b0b4212233"

var scheduledAt = time.Date(2026, time.June, 8, 9, 0, 0, 0, time.UTC)

// firedAt is a claim stamped at t, as a claimer whose fleet time reads t
// stamps it.
func firedAt(t time.Time) fleettime.Started {
	return fleettime.New(func() time.Time { return t }, nil).Started()
}

// aRun is a fired run for the given key, claimed twelve seconds after it was due.
func aRun(key schedule.FireKey) schedule.Run {
	return schedule.Run{
		FireKey:     key,
		ScheduledAt: scheduledAt,
		FiredAt:     firedAt(scheduledAt.Add(12 * time.Second)),
		Outcome:     schedule.OutcomeFired,
		TraceID:     "0af7651916cd43dd8448eb211c80319c",
	}
}

// anOpenClaim is a claim on key that is about to be asked for.
func anOpenClaim(key schedule.FireKey) schedule.Run {
	return schedule.Run{FireKey: key, ClaimID: uuid.New(), ScheduledAt: scheduledAt,
		LeftAs: schedule.OutcomeSkippedCatchup}
}

// --- assertions -----------------------------------------------------------

func (h *harness) open(run schedule.Run) {
	h.t.Helper()
	if err := h.l.OpenClaim(h.ctx, run); err != nil {
		h.t.Fatalf("OpenClaim(%v): %v", run.FireKey, err)
	}
}

// wantOpen fails the case unless the ledger's open claims are exactly want, in
// that order.
func (h *harness) wantOpen(want ...schedule.Run) {
	h.t.Helper()
	got, err := h.l.OpenClaims(h.ctx)
	if err != nil {
		h.t.Fatalf("OpenClaims: %v", err)
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("the open claims are %+v, want %+v", got, want)
	}
}

func (h *harness) claimed(run schedule.Run) {
	h.t.Helper()
	ok, err := h.l.Claim(h.ctx, run)
	if err != nil {
		h.t.Fatalf("Claim(%v): unexpected error: %v", run.FireKey, err)
	}
	if !ok {
		h.t.Fatalf("Claim(%v): refused, expected this call to write the row", run.FireKey)
	}
}

func (h *harness) refused(run schedule.Run) {
	h.t.Helper()
	ok, err := h.l.Claim(h.ctx, run)
	if err != nil {
		// The tri-state matters in exactly this direction: a refusal is
		// (false, nil) and an unknown is (_, err). A backend that returned
		// an error here would be saying "I could not tell", and the
		// scheduler would keep retrying rather than treating the fire as
		// spent.
		h.t.Fatalf("Claim(%v): a genuine refusal must be (false, nil), got error: %v", run.FireKey, err)
	}
	if ok {
		h.t.Fatalf("Claim(%v): granted, expected the identity to be taken already", run.FireKey)
	}
}

// rows is every row the ledger holds, sorted by identity so a failure message
// lists them the same way on every run and every backend.
func (h *harness) rows() []schedule.Run {
	h.t.Helper()
	rows, err := h.b.Rows(h.ctx)
	if err != nil {
		h.t.Fatalf("read the ledger's rows: %v", err)
	}
	slices.SortFunc(rows, func(a, b schedule.Run) int {
		return strings.Compare(keyString(a.FireKey), keyString(b.FireKey))
	})
	return rows
}

// minuteClaimed asks the ledger about a minute, failing the case on an error:
// every backend here is reachable, so an error is a defect.
func (h *harness) minuteClaimed(minute schedule.FireMinute) bool {
	h.t.Helper()
	held, err := h.l.MinuteClaimed(h.ctx, minute)
	if err != nil {
		h.t.Fatalf("MinuteClaimed(%v): unexpected error: %v", minute, err)
	}
	return held
}

func (h *harness) purge(before time.Time) int {
	h.t.Helper()
	n, err := h.l.Purge(h.ctx, before)
	if err != nil {
		h.t.Fatalf("Purge(%v): unexpected error: %v", before, err)
	}
	return n
}

func keysOf(rows []schedule.Run) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, keyString(r.FireKey))
	}
	return out
}

// keyString renders an identity for a failure message only. It joins on a
// delimiter precisely because nothing load-bearing may — see the aliasing case.
func keyString(k schedule.FireKey) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s", k.Scope, k.ScopeID, k.ScheduleName, k.FireLabel, k.TargetHandle)
}

// --- claim ----------------------------------------------------------------

var claimCases = []testCase{
	{"the_first_claimer_wins_and_the_second_is_refused", func(h *harness) {
		h.claimed(aRun(aKey()))
		h.refused(aRun(aKey()))
	}},

	{"a_refused_claim_leaves_the_first_row_intact", func(h *harness) {
		// The other half of a refusal, and the half a boolean cannot show.
		// A read-modify-write backend that validates after writing returns
		// the right answer and still overwrites the row — so the second
		// caller's trace id would replace the one the first fire's turn is
		// actually running under, and the dashboard link would go nowhere.
		first := aRun(aKey())
		h.claimed(first)

		second := aRun(aKey())
		second.Outcome = schedule.OutcomeSkippedCatchup
		second.TraceID = "ffffffffffffffffffffffffffffffff"
		second.ScheduledAt = scheduledAt.Add(time.Hour)
		h.refused(second)

		rows := h.rows()
		if len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1: a refusal must not insert", len(rows))
		}
		if rows[0].TraceID != first.TraceID || rows[0].Outcome != first.Outcome {
			h.t.Fatalf("the row moved to %+v, want the first claim's %+v", rows[0], first)
		}
		if !rows[0].ScheduledAt.Equal(first.ScheduledAt) {
			h.t.Fatalf("scheduled_at moved to %v, want %v", rows[0].ScheduledAt, first.ScheduledAt)
		}
	}},

	{"every_field_of_the_identity_is_part_of_it", func(h *harness) {
		// One field varied at a time. A backend keying on four of the five
		// columns passes any case that only ever varies the fifth, so each
		// field gets its own claim and each must be granted.
		base := aKey()
		h.claimed(aRun(base))

		for _, tc := range []struct {
			field string
			key   schedule.FireKey
		}{
			{"scope", func() schedule.FireKey { k := base; k.Scope = types.ScheduleScopeUnit; return k }()},
			{"scope id", func() schedule.FireKey {
				k := base
				k.ScopeID = "6d6f2d51-4c3d-5a2a-9d01-2f0e7ab1c934"
				return k
			}()},
			{"schedule name", func() schedule.FireKey { k := base; k.ScheduleName = "other"; return k }()},
			{"fire label", func() schedule.FireKey { k := base; k.FireLabel = "20260608T1000"; return k }()},
			{"target handle", func() schedule.FireKey { k := base; k.TargetHandle = "other"; return k }()},
		} {
			ok, err := h.l.Claim(h.ctx, aRun(tc.key))
			if err != nil {
				h.t.Fatalf("Claim varying %s: %v", tc.field, err)
			}
			if !ok {
				h.t.Fatalf("Claim varying %s was refused — that field is not part of the identity, "+
					"so two distinct fires collapse onto one and one of them never runs", tc.field)
			}
		}
		if got := len(h.rows()); got != 6 {
			h.t.Fatalf("the ledger holds %d rows, want 6", got)
		}
	}},

	{"a_different_runner_is_a_different_fire", func(h *harness) {
		// The `each` fan-out mints one identity per member. If the runner
		// were not part of the key, the first member claimed would suppress
		// every sibling and a standup would reach exactly one person.
		lead := aKey()
		lead.Scope, lead.ScopeID, lead.ScheduleName = types.ScheduleScopeUnit, "Quality", "standup"
		lead.TargetHandle = "qa-lead"
		dev := lead
		dev.TargetHandle = "qa-dev"

		h.claimed(aRun(lead))
		h.claimed(aRun(dev))
		h.refused(aRun(lead))
	}},

	{"two_instants_sharing_a_fire_label_claim_once", func(h *harness) {
		// DST fall-back. The evaluator reports both UTC instants of a
		// repeated local minute, and the LABEL is what collapses them: two
		// runs with different ScheduledAt and one FireLabel are one fire.
		//
		// This is the ledger's half of the split; the evaluator's half is
		// TestARepeatedLocalHourYieldsTwoInstants.
		first := aRun(aKey())
		first.ScheduledAt = time.Date(2026, time.October, 25, 0, 30, 0, 0, time.UTC)
		second := aRun(aKey())
		second.ScheduledAt = time.Date(2026, time.October, 25, 1, 30, 0, 0, time.UTC)

		h.claimed(first)
		h.refused(second)
		if got := len(h.rows()); got != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1: one local minute is one fire", got)
		}
	}},

	{"a_skip_row_and_a_fire_row_for_one_minute_do_not_collide", func(h *harness) {
		// A skipped catchup resolved no runner, so it writes an empty
		// target handle. A fire for the same minute carries a real one, and
		// the two are distinct identities — otherwise recording the skip
		// would silently consume the claim a later corrected tick needs.
		skip := aRun(aKey())
		skip.TargetHandle = ""
		skip.Outcome = schedule.OutcomeSkippedCatchup

		h.claimed(skip)
		h.claimed(aRun(aKey()))
		if got := len(h.rows()); got != 2 {
			h.t.Fatalf("the ledger holds %d rows, want 2", got)
		}
	}},

	{"a_delimiter_in_a_name_cannot_alias_two_identities", func(h *harness) {
		// The identity is the column TUPLE, never a joined string. Split the
		// same characters two ways across adjacent fields: a backend joining
		// on ':' produces one key for both, and one of the two schedules
		// then never fires again.
		a := aKey()
		a.Scope, a.ScopeID, a.ScheduleName = types.ScheduleScopeUnit, "q3:launch", "review"
		b := a
		b.ScopeID, b.ScheduleName = "q3", "launch:review"

		h.claimed(aRun(a))
		h.claimed(aRun(b))
		h.refused(aRun(a))
		h.refused(aRun(b))
	}},

	{"an_empty_scope_id_is_still_an_identity", func(h *harness) {
		// Not reachable from a validated org — but a ledger that treated an
		// empty component as "no identity" would either reject the row or
		// collapse it onto every other empty one, and both are silent.
		blank := aKey()
		blank.ScopeID = ""
		h.claimed(aRun(blank))
		h.refused(aRun(blank))

		other := blank
		other.ScheduleName = "other"
		h.claimed(aRun(other))
	}},

	{"a_claim_after_a_purge_that_dropped_it_is_granted", func(h *harness) {
		// The lifecycle point that catches a sweep dropping the record and
		// keeping the key: the store has no evidence of the fire and must
		// not go on refusing it.
		h.claimed(aRun(aKey()))
		if n := h.purge(time.Now().Add(time.Hour)); n != 1 {
			h.t.Fatalf("Purge dropped %d rows, want 1", n)
		}
		h.claimed(aRun(aKey()))
	}},
}

// --- record ---------------------------------------------------------------

// What a claim RECORDS, which is what the usage domain derives a schedule's
// history from: every field of the row, and the instant the ledger stamps.
var recordCases = []testCase{
	{"a_row_round_trips_every_field", func(h *harness) {
		want := aRun(aKey())
		want.FiredAt = firedAt(time.Date(2026, time.June, 8, 9, 0, 12, 0, time.UTC))
		h.claimed(want)

		rows := h.rows()
		if len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1", len(rows))
		}
		got := rows[0]
		if got.FireKey != want.FireKey {
			h.t.Fatalf("identity came back as %v, want %v", keyString(got.FireKey), keyString(want.FireKey))
		}
		if !got.ScheduledAt.Equal(want.ScheduledAt) {
			h.t.Fatalf("scheduled_at = %v, want %v", got.ScheduledAt, want.ScheduledAt)
		}
		if !got.FiredAt.Equal(want.FiredAt) {
			h.t.Fatalf("fired_at = %v, want %v", got.FiredAt, want.FiredAt)
		}
		if got.Outcome != want.Outcome {
			h.t.Fatalf("outcome = %q, want %q", got.Outcome, want.Outcome)
		}
		if got.TraceID != want.TraceID {
			// Not decoration. The trace is the only link from a fire to
			// the turn it caused, and the schedule's history follows
			// exactly it, to that turn and to a fire its seat did not run.
			h.t.Fatalf("trace_id = %q, want %q", got.TraceID, want.TraceID)
		}
	}},

	{"a_zero_fired_at_is_refused_and_claims_nothing", func(h *harness) {
		// The claimer stamps every fire on the fleet's time; a ledger that
		// let a zero through would put the row in year 1, below every
		// retention cutoff and at the wrong end of every listing.
		unstamped := aRun(aKey())
		unstamped.FiredAt = fleettime.Started{}
		ok, err := h.l.Claim(h.ctx, unstamped)
		if !errors.Is(err, schedule.ErrUnstamped) || ok {
			h.t.Fatalf("Claim of an unstamped run = %v, %v; want it refused with ErrUnstamped", ok, err)
		}
		if rows := h.rows(); len(rows) != 0 {
			h.t.Fatalf("a refused claim left %d rows, want none", len(rows))
		}
		h.claimed(aRun(aKey()))
	}},
}

// --- minute ---------------------------------------------------------------

// What the catchup pass asks before it records the most recent fire as
// missed: does anybody hold this minute? A minute held by any runner, for any
// outcome, or by an earlier skip, was not missed, and a backend that answered
// false there writes the same tick into the schedule's history twice.
var minuteCases = []testCase{
	{"a_minute_nobody_claimed_reads_unclaimed", func(h *harness) {
		if h.minuteClaimed(aKey().FireMinute) {
			h.t.Fatal("an empty ledger reads the minute claimed")
		}
	}},

	{"a_minute_any_runner_holds_reads_claimed_whatever_the_outcome", func(h *harness) {
		// One minute per outcome, each held by a runner that is not the
		// fixture's, so a backend that matched on the handle as well
		// answers false.
		for _, outcome := range []schedule.Outcome{
			schedule.OutcomeFired, schedule.OutcomeFiredManually, schedule.OutcomeSkippedPaused,
			schedule.OutcomeSkippedHeld, schedule.OutcomeSkippedCatchup,
		} {
			key := aKey()
			key.FireLabel = "outcome-" + string(outcome)
			key.TargetHandle = "qa-dev"
			run := aRun(key)
			run.Outcome = outcome
			h.claimed(run)
			if !h.minuteClaimed(key.FireMinute) {
				h.t.Fatalf("a minute held by a %s row reads unclaimed, so the catchup pass "+
					"records it as missed", outcome)
			}
		}
	}},

	{"a_run_a_person_asked_for_holds_its_ask_and_no_minute", func(h *harness) {
		// A run a person asked for is claimed under the ask's own label,
		// as `fired_manually`, beside the tick of the same minute: both
		// rows land, each keeps its outcome, and the tick's minute reads
		// held only once the tick claimed it, so an ask never answers the
		// catchup pass's question about a minute it did not stand for.
		ask := aRun(aKey())
		ask.FireLabel = schedule.ManualFireLabel("op-1")
		ask.Outcome = schedule.OutcomeFiredManually
		h.claimed(ask)
		h.refused(ask)
		tick := aRun(aKey())
		if h.minuteClaimed(tick.FireMinute) {
			h.t.Fatal("a run a person asked for holds the minute of the tick it was asked in")
		}
		h.claimed(tick)
		if !h.minuteClaimed(tick.FireMinute) || !h.minuteClaimed(ask.FireMinute) {
			h.t.Fatal("the tick and the ask do not each hold their own label")
		}
		outcomes := map[string]schedule.Outcome{}
		for _, row := range h.rows() {
			outcomes[row.FireLabel] = row.Outcome
		}
		if outcomes[ask.FireLabel] != schedule.OutcomeFiredManually ||
			outcomes[tick.FireLabel] != schedule.OutcomeFired || len(outcomes) != 2 {
			h.t.Fatalf("rows by label = %v, want the ask fired_manually beside the tick fired", outcomes)
		}
	}},

	{"a_minute_a_skip_alone_holds_reads_claimed", func(h *harness) {
		// The second restart after a missed tick. The first one recorded
		// the skip, under no runner, and the minute must read held or every
		// restart records the miss again.
		skip := aRun(aKey())
		skip.TargetHandle = ""
		skip.Outcome = schedule.OutcomeSkippedCatchup
		h.claimed(skip)
		if !h.minuteClaimed(skip.FireMinute) {
			h.t.Fatal("a minute held only by a skip reads unclaimed")
		}
	}},

	{"every_field_of_the_minute_is_part_of_it", func(h *harness) {
		// Each neighbour varies one field of the minute and is claimed,
		// for a runner and for none; the fixture's own minute stays
		// unclaimed. A backend that dropped a field from the read answers
		// true for the minute nobody holds.
		base := aKey()
		for _, tc := range []struct {
			field string
			key   schedule.FireKey
		}{
			{"scope", func() schedule.FireKey { k := base; k.Scope = types.ScheduleScopeUnit; return k }()},
			{"scope id", func() schedule.FireKey {
				k := base
				k.ScopeID = "6d6f2d51-4c3d-5a2a-9d01-2f0e7ab1c934"
				return k
			}()},
			{"schedule name", func() schedule.FireKey { k := base; k.ScheduleName = "other"; return k }()},
			{"fire label", func() schedule.FireKey { k := base; k.FireLabel = "20260608T1000"; return k }()},
		} {
			h.claimed(aRun(tc.key))
			skip := aRun(tc.key)
			skip.TargetHandle = ""
			h.claimed(skip)
			if h.minuteClaimed(base.FireMinute) {
				h.t.Fatalf("a claim varying the %s answers for the fixture's minute, which "+
					"nobody holds", tc.field)
			}
		}
	}},

	{"a_delimiter_in_a_name_cannot_alias_two_minutes", func(h *harness) {
		// The read is over the column tuple as the claim is, never over a
		// joined string or a prefix of one.
		a := aKey()
		a.Scope, a.ScopeID, a.ScheduleName = types.ScheduleScopeUnit, "q3:launch", "review"
		b := a
		b.ScopeID, b.ScheduleName = "q3", "launch:review"
		h.claimed(aRun(a))
		if h.minuteClaimed(b.FireMinute) {
			h.t.Fatal("a minute reads claimed because a minute spelling the same characters " +
				"across two fields is")
		}
	}},

	{"a_minute_a_purge_emptied_reads_unclaimed", func(h *harness) {
		// Dropping the rows drops what the read sees, as it drops the
		// claim: the ledger has no evidence of the minute any more.
		h.claimed(aRun(aKey()))
		if n := h.purge(time.Now().Add(time.Hour)); n != 1 {
			h.t.Fatalf("Purge dropped %d rows, want 1", n)
		}
		if h.minuteClaimed(aKey().FireMinute) {
			h.t.Fatal("a minute reads claimed after a purge dropped its only row")
		}
	}},
}

// --- purge ----------------------------------------------------------------

// openCases is the claims asked for and not answered. They are questions, never
// claims: one refuses nobody and is no row of the history.
var openCases = []testCase{
	{"an_open_claim_is_read_back_whole_and_refuses_nobody", func(h *harness) {
		first, second := anOpenClaim(aKey()), anOpenClaim(aKey())
		second.TargetHandle, second.ScheduledAt = "", scheduledAt.Add(-time.Minute)
		second.LeftAs = schedule.OutcomeSkippedPaused
		h.open(first)
		h.open(second)
		h.wantOpen(second, first)
		if rows := h.rows(); len(rows) != 0 {
			h.t.Fatalf("an open claim is in the history as %v", keysOf(rows))
		}
		if h.minuteClaimed(aKey().FireMinute) {
			h.t.Fatal("an open claim holds its minute")
		}
		h.claimed(aRun(aKey()))
		h.wantOpen(second, first)
	}},

	{"an_open_claim_kept_again_takes_what_it_is_left_as_and_nothing_else", func(h *harness) {
		run := anOpenClaim(aKey())
		h.open(run)
		again := run
		again.LeftAs, again.ScheduleName = schedule.OutcomeSkippedHeld, "another"
		h.open(again)
		run.LeftAs = schedule.OutcomeSkippedHeld
		h.wantOpen(run)
	}},

	{"a_closed_claim_is_gone_and_only_that_one", func(h *harness) {
		first, second := anOpenClaim(aKey()), anOpenClaim(aKey())
		second.ScheduledAt = scheduledAt.Add(time.Minute)
		h.open(first)
		h.open(second)
		for range 2 {
			if err := h.l.CloseClaim(h.ctx, first.ClaimID); err != nil {
				h.t.Fatalf("CloseClaim: %v", err)
			}
		}
		h.wantOpen(second)
	}},

	{"purge_drops_the_open_claims_on_fires_due_before_the_cutoff", func(h *harness) {
		older, exact := anOpenClaim(aKey()), anOpenClaim(aKey())
		older.ScheduledAt = scheduledAt.Add(-time.Second)
		h.open(older)
		h.open(exact)
		if n := h.purge(scheduledAt); n != 1 {
			h.t.Fatalf("Purge dropped %d, want the one open claim due before the cutoff", n)
		}
		h.wantOpen(exact)
	}},

	{"an_open_claim_nobody_could_account_for_is_refused", func(h *harness) {
		nameless, silent := anOpenClaim(aKey()), anOpenClaim(aKey())
		nameless.ClaimID, silent.LeftAs = uuid.Nil, ""
		for _, run := range []schedule.Run{nameless, silent} {
			if err := h.l.OpenClaim(h.ctx, run); !errors.Is(err, schedule.ErrUnopenable) {
				h.t.Errorf("OpenClaim(%v, left as %q) = %v, want ErrUnopenable", run.ClaimID, run.LeftAs, err)
			}
		}
		h.wantOpen()
	}},
}

var purgeCases = []testCase{
	{"purge_drops_only_what_is_strictly_older_than_the_cutoff", func(h *harness) {
		// Three rows straddling the cutoff, including one exactly ON it.
		// "Before" is strict: a row at the boundary is inside the window a
		// tick could still evaluate, and deleting it lets that fire run
		// twice.
		cutoff := scheduledAt
		for name, at := range map[string]time.Time{
			"older": cutoff.Add(-time.Minute),
			"exact": cutoff,
			"newer": cutoff.Add(time.Minute),
		} {
			run := aRun(aKey())
			run.ScheduleName = name
			run.FiredAt = firedAt(at)
			h.claimed(run)
		}
		if n := h.purge(cutoff); n != 1 {
			h.t.Fatalf("Purge dropped %d rows, want 1 (only the strictly older one)", n)
		}
		var names []string
		for _, row := range h.rows() {
			names = append(names, row.ScheduleName)
		}
		slices.Sort(names)
		if want := []string{"exact", "newer"}; !slices.Equal(names, want) {
			h.t.Fatalf("survivors = %v, want %v", names, want)
		}
	}},

	{"purge_frees_the_claim_of_what_it_dropped_and_not_of_what_it_kept", func(h *harness) {
		dropped := aRun(aKey())
		dropped.ScheduleName = "dropped"
		dropped.FiredAt = firedAt(scheduledAt.Add(-time.Hour))
		kept := aRun(aKey())
		kept.ScheduleName = "kept"
		kept.FiredAt = firedAt(scheduledAt.Add(time.Hour))
		h.claimed(dropped)
		h.claimed(kept)

		if n := h.purge(scheduledAt); n != 1 {
			h.t.Fatalf("Purge dropped %d rows, want 1", n)
		}
		// A sweep that drops the record but keeps the key goes on refusing
		// a fire it has no evidence of — silently, for ever.
		h.claimed(dropped)
		// And one that over-collects frees a claim still inside the window.
		h.refused(kept)
	}},

	{"purge_on_an_empty_ledger_reports_nothing", func(h *harness) {
		if n := h.purge(time.Now().Add(time.Hour)); n != 0 {
			h.t.Fatalf("Purge on an empty ledger dropped %d rows, want 0", n)
		}
	}},

	{"purge_is_idempotent", func(h *harness) {
		h.claimed(aRun(aKey()))
		cutoff := time.Now().Add(time.Hour)
		if n := h.purge(cutoff); n != 1 {
			h.t.Fatalf("first Purge dropped %d rows, want 1", n)
		}
		if n := h.purge(cutoff); n != 0 {
			h.t.Fatalf("second Purge dropped %d rows, want 0 — a count that keeps rising is a "+
				"sweep reporting rows it did not delete", n)
		}
		if rows := h.rows(); len(rows) != 0 {
			h.t.Fatalf("the ledger holds %d rows after the Purge, want none", len(rows))
		}
	}},

	{"purge_of_nothing_leaves_every_row_and_its_claim", func(h *harness) {
		h.claimed(aRun(aKey()))
		if n := h.purge(scheduledAt.Add(-24 * time.Hour)); n != 0 {
			h.t.Fatalf("Purge below every row dropped %d, want 0", n)
		}
		h.refused(aRun(aKey()))
		if rows := h.rows(); len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1", len(rows))
		}
	}},
}

// --- values ---------------------------------------------------------------

var valueCases = []testCase{
	{"awkward_names_round_trip_and_stay_distinct", func(h *harness) {
		// A unit name comes out of YAML and is sanitised nowhere. Each of
		// these is claimed, read back verbatim, and re-claimed to prove the
		// identity survived whatever encoding the backend chose.
		names := []string{
			"Qualité & Sécurité",              // non-ASCII
			`the "nightly" run`,               // double quotes
			"o'brien's team",                  // an apostrophe, which is SQL's own quote
			"100% coverage",                   // a percent sign, LIKE's wildcard
			"line\nbreak",                     // an embedded newline
			"tab\there",                       // an embedded tab
			strings.Repeat("long-", 60) + "x", // 301 characters
			"emoji 🚀 unit",
		}
		for _, name := range names {
			key := aKey()
			key.Scope, key.ScopeID = types.ScheduleScopeUnit, name
			h.claimed(aRun(key))
		}
		rows := h.rows()
		if len(rows) != len(names) {
			h.t.Fatalf("the ledger holds %d rows, want %d: two awkward names collapsed onto one identity",
				len(rows), len(names))
		}
		seen := map[string]struct{}{}
		for _, row := range rows {
			seen[row.ScopeID] = struct{}{}
		}
		for _, name := range names {
			if _, ok := seen[name]; !ok {
				h.t.Fatalf("%q did not come back verbatim; got %v", name, seen)
			}
			key := aKey()
			key.Scope, key.ScopeID = types.ScheduleScopeUnit, name
			h.refused(aRun(key))
		}
	}},

	{"an_unset_outcome_and_trace_round_trip_as_unset", func(h *harness) {
		// The zero Run. Not something the scheduler writes, but a ledger
		// that substituted a default here would make "nobody said" and
		// "fired" the same row, and the dashboard would draw a dispatch
		// that never happened.
		run := schedule.Run{FireKey: aKey(), ScheduledAt: scheduledAt, FiredAt: aRun(aKey()).FiredAt}
		h.claimed(run)
		rows := h.rows()
		if len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1", len(rows))
		}
		if rows[0].Outcome != "" {
			h.t.Fatalf("outcome = %q, want it to come back unset", rows[0].Outcome)
		}
		if rows[0].TraceID != "" {
			h.t.Fatalf("trace_id = %q, want it to come back unset", rows[0].TraceID)
		}
	}},

	{"a_zero_scheduled_at_round_trips_as_zero", func(h *harness) {
		// The other zero, and the one with a storage trap: an instant
		// encoded as an integer offset puts the zero time at a large
		// negative number, and a backend that clamped it would report a
		// fire scheduled at the epoch.
		run := aRun(aKey())
		run.ScheduledAt = time.Time{}
		h.claimed(run)
		rows := h.rows()
		if len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1", len(rows))
		}
		if !rows[0].ScheduledAt.IsZero() {
			h.t.Fatalf("scheduled_at = %v, want the zero time back", rows[0].ScheduledAt)
		}
	}},
}

// --- concurrency ----------------------------------------------------------

var concurrencyCases = []testCase{
	{"exactly_one_of_many_concurrent_claimers_wins", func(h *harness) {
		// THE invariant. Every node's tick enumerates every schedule and
		// all but one lose this race on every due fire; a backend that let
		// two through sends one company two standups.
		const claimers = 16
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			won  int
			errs []error
		)
		start := make(chan struct{})
		for range claimers {
			wg.Go(func() {
				<-start
				ok, err := h.l.Claim(h.ctx, aRun(aKey()))
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					// Unknown is permitted at any moment — a contended
					// store can honestly fail to say who won. It is only
					// counted, never treated as a win.
					errs = append(errs, err)
				case ok:
					won++
				}
			})
		}
		close(start)
		h.await(&wg, "concurrent claims of one identity")

		if won != 1 {
			h.t.Fatalf("%d of %d claimers won, want exactly 1 (%d reported unknown: %v)",
				won, claimers, len(errs), errs)
		}
		if rows := h.rows(); len(rows) != 1 {
			h.t.Fatalf("the ledger holds %d rows, want 1", len(rows))
		}
	}},

	{"concurrent_claims_of_distinct_identities_all_win", func(h *harness) {
		// The other direction: a backend serialising on one global key
		// would pass the case above and quietly refuse a whole fan-out.
		const runners = 12
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			won    int
			failed []error
		)
		start := make(chan struct{})
		for i := range runners {
			wg.Go(func() {
				key := aKey()
				key.TargetHandle = fmt.Sprintf("member-%02d", i)
				<-start
				ok, err := h.l.Claim(h.ctx, aRun(key))
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					failed = append(failed, err)
				case ok:
					won++
				}
			})
		}
		close(start)
		h.await(&wg, "concurrent claims of distinct identities")

		if won+len(failed) != runners {
			h.t.Fatalf("%d of %d distinct identities were REFUSED — a refusal means the identity "+
				"was already taken, and no two of these share one", runners-won-len(failed), runners)
		}
		if won != runners {
			h.t.Fatalf("%d of %d claims won, %d reported unknown: %v", won, runners, len(failed), failed)
		}
	}},

	{"claims_and_reads_interleave_without_tearing", func(h *harness) {
		// -race is the point of this one. A twin whose correctness rests
		// on a single-threaded scheduler turns every implicit
		// serialisation into a real race here.
		const rounds = 40
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := range rounds {
				key := aKey()
				key.FireLabel = fmt.Sprintf("20260608T%04d", i)
				if _, err := h.l.Claim(h.ctx, aRun(key)); err != nil {
					return
				}
			}
		})
		wg.Go(func() {
			for range rounds {
				if _, err := h.b.Rows(h.ctx); err != nil {
					return
				}
			}
		})
		wg.Go(func() {
			for range rounds {
				// A cutoff below every row, so the sweep runs its whole
				// scan and deletes nothing — the read-write interleaving is
				// the subject, not the deletion.
				if _, err := h.l.Purge(h.ctx, time.Time{}); err != nil {
					return
				}
			}
		})
		h.await(&wg, "interleaved claims, reads and sweeps")

		if got := len(h.rows()); got != rounds {
			h.t.Fatalf("the ledger holds %d rows, want %d: a claim was lost or duplicated under "+
				"concurrent reads", got, rounds)
		}
	}},
}

// await joins the suite's own goroutines within the budget. what names what
// they were doing, so a stuck backend fails on a line that says which call
// never came back rather than on a goroutine dump.
func (h *harness) await(wg *sync.WaitGroup, what string) {
	h.t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(budget):
		// Evidence, not a verdict: this helper cannot tell a call that
		// never returns from one merely slower than a budget the SUITE
		// chose, and "never returns" is a serious accusation to hand an
		// author on no more than a timer firing.
		h.t.Fatalf("%s: still running after %v, which is this suite's budget rather than a "+
			"promise the contract makes. Most likely a Ledger call is not returning; a store "+
			"merely slower than that looks identical from here", what, budget)
	}
}
