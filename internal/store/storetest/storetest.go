// Package storetest is the store's contract suite.
//
// It was written when there were two drivers and one dialect, to keep every
// statement inside their intersection by running the same assertions against
// both. There is one driver now and the suite is still the
// contract: what it pins is the BEHAVIOUR the packages above the store depend
// on — keyset paging that does not skip a row, a read floor, an idempotent
// append, a retention sweep that stops where it is told — none of which is a
// property of a driver name. A driver pin bump runs it unchanged, which is
// exactly the day it earns its keep.
//
// Run takes a constructor rather than a *store.DB so each subtest gets its own
// file: the store owns its file exclusively, and sharing one across parallel
// subtests would test a configuration the engine never runs in.
//
// It is also where the rest of the tree's tests open a store: [OpenEstate] and
// [OpenNode], and [Seed] for a path a test opens or boots an engine on itself.
// Those copy a migrated estate built once per test binary rather than
// migrating every file from nothing — image.go says why that is safe, and
// what stays fresh because migrating is its subject.
//
// And it is where a case reaches into what a store copy does while it runs:
// [CopyHold] stops a copy at its VACUUM INTO, its connection drawn and its view
// held, so several copies can be stood at one point at once.
// # The plan gates' vocabulary
//
// A domain that holds its tables to their indexes (internal/worklet's
// TestEveryIndexServesARegisteredQuery, internal/doclet' own) asks the planner
// rather than reading the DDL, because an index's trailing comment naming a
// reader is a CLAIM and only the plan says whether that reader reaches it.
// What every such gate reads is here, once: a statement's plan ([PlanTree],
// [Plan], through either estate's [Handle] — the node's own file as much as
// the replicated estate), what a plan line says about an index ([IndexesIn],
// [Seeks], [Walks], [Sorts], [ScansHeap], [Decorrelated]), what the schema
// declares ([IndexesOn]), and every statement the module's source spells
// against a table ([StatementLiterals]), which is what holds a gate's
// registered set COMPLETE. Two gates with a copy each of a plan's spelling are
// two gates a driver bump can blind one at a time — and a gate's private
// reading had already planned a copy of the statement it held — so a walk of
// every Go file of the module, tests included, refuses an EXPLAIN QUERY PLAN
// spelled in a literal anywhere but plan.go
// (TestEveryPlanIsReadThroughStoretest). Package store's own files are the one
// exemption: its internal tests cannot import this package, which imports
// theirs, and none of its statements is a correlated aggregate the shared
// reading would catch.
package storetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
)

// Run executes the contract suite against databases produced by newDB.
func Run(t *testing.T, newDB func(t *testing.T) *store.DB) {
	t.Helper()
	// THE SCHEMA CASES OPEN FRESH FILES OF THEIR OWN, never newDB's. A
	// constructor may hand back a copy of the binary's migrated image
	// ([OpenNode]), and on a copy an applied set equal to the binary's is a
	// fact about the copy rather than about the migrator — which is what
	// these two exist to certify, on both estates.
	fresh := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"Schema", testSchema},
		{"SchemaIsIdempotent", testSchemaIdempotent},
	}
	for _, tc := range fresh {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.fn(t)
		})
	}
	cases := []struct {
		name string
		fn   func(t *testing.T, db *store.DB)
	}{
		{"Capabilities", testCapabilities},
		{"AppendIsIdempotent", testAppendIdempotent},
		{"AppendRejectsAnIncompleteIdentity", testAppendIncomplete},
		{"KeysetPaging", testKeysetPaging},
		{"CursorIsExclusive", testCursorExclusive},
		{"IdenticalTimestampsBreakByID", testIdenticalTimestamps},
		{"OrderIsByTimeNotInsertion", testOrderByTime},
		{"ShortPageIsTheEnd", testShortPage},
		{"Filters", testFilters},
		{"RelatedAgent", testRelatedAgent},
		{"FailureFlag", testFailureFlag},
		{"TraceIsOldestFirst", testTrace},
		{"TraceKeepsTheOldestRowsAtTheCap", testTraceCap},
		{"TurnClosingAnswersTheEndAOneEndedReadLoses", testTurnClosing},
		{"ListReadsAreNeverNil", testListReadsAreNeverNil},
		{"ByID", testByID},
		{"ReadFloor", testReadFloor},
		{"RetentionSweep", testRetention},
		{"RetentionSweepDrainsABacklogWiderThanOneBatch", testRetentionBacklog},
		{"RelatedAgentIsAnIndexSeekNotAScan", testRelatedIndexed},
		{"RelatedAgentIndexIsSweptWithTheLog", testRelatedSwept},
		{"SpendFoldsTheWholeWindowNotACappedPrefix", testSpendUncapped},
		{"SpendSurvivesARecordBuiltByHand", testSpendDerived},
		{"SpendLimitKeepsTheNewestOfTheWindow", testSpendLimited},
		{"BackupIsAReadableCopyOfTheData", testBackup},
		{"BackupIsOneSelfContainedFile", testBackupSelfContained},
		{"BackupRefusesAnOccupiedDestination", testBackupOccupied},
		{"BackupSurvivesConcurrentWrites", testBackupUnderWrites},
		{"RecordSkipsUntrackedTypes", testRecordUntracked},
		{"NullUnconstrainedWorkKey", testWorkKeyNull},
		{"AWorkKeyFilterAnswersForEveryRunOfOneTrigger", testWorkKeyFilter},
		{"OneRowBootsAndOneIsTheFleets", testOneRowBootsAndOneIsTheFleets},
		{"AnInsertedRevisionIsHistory", testAnInsertedRevisionIsHistory},
		{"AWriteCannotArriveMarked", testAWriteCannotArriveMarked},
		{"ARevisionSeenFromTheFleetMovesNoBootRow", testARevisionSeenFromTheFleetMovesNoBootRow},
		{"TheFleetsInstantRisesAndTheServedOneStays", testTheFleetsInstantRisesAndTheServedOneStays},
		{"AnOfferReplacesTheBootRowAndKeepsItsBase", testAnOfferReplacesTheBootRowAndKeepsItsBase},
		{"ServingClearsEveryOffer", testServingClearsEveryOffer},
		{"PlanAndConfirmNameTheBootOfferOrNothing", testPlanAndConfirmNameTheBootOfferOrNothing},
		{"OfferingAStoredRevision", testOfferingAStoredRevision},
		{"RestorableIsTheFleetsRevisionUnlessAnOfferIsBuiltOnIt", testRestorableIsTheFleetsRevisionUnlessAnOfferIsBuiltOnIt},
		{"PayloadRoundTrips", testPayloadRoundTrips},
		{"RevisionsListInInsertionOrder", testRevisionsListInInsertionOrder},
		{"ARevisionRecordsWhatWroteIt", testARevisionRecordsWhatWroteIt},
		{"AWriteThatDoesNotSayWhatWroteItIsRefused", testAnUnattributedWriteIsRefused},
		{"AFleetCopyKeepsItsOriginsAuthor", testAFleetCopyKeepsItsOriginsAuthor},
		{"AFleetCopyRefusesARevisionThatNamesNobody", testAFleetCopyRefusesARevisionThatNamesNobody},
		{"AFleetCopyKeepsTheKnownAuthor", testAFleetCopyKeepsTheKnownAuthor},
		{"AWriteOnABaseThisNodeNeverHeldKeepsTheBaseFirst", testAWriteOnABaseThisNodeNeverHeldKeepsTheBaseFirst},
		// NOT HERE: the token counter. It is fleet state now, certified
		// by coordtest against both coordination backends — a counter
		// this node kept privately was the whole defect (migration
		// 0011), so a suite for one would be certifying the bug.
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.fn(t, newDB(t))
		})
	}
}

// base is the instant the seeded fixtures hang off: a day ago, truncated to
// the minute so a failure prints round numbers.
//
// Relative to now, not a calendar date, because the log has a 30-day read
// floor. A literal date is correct on the day it is written and then silently
// ages out of every query — the suite would keep compiling and start
// asserting that an empty page equals a full one.
var base = time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Minute)

// testSchema migrates a fresh node and its replicated estate and finds each
// file's whole sequence applied, in order.
func testSchema(t *testing.T) {
	node, replicated := openFresh(t, filepath.Join(t.TempDir(), "fresh.db"))
	defer func() { _ = node.Close() }()
	for _, db := range []*store.DB{node, replicated} {
		applied, err := db.AppliedMigrations(t.Context())
		if err != nil {
			t.Fatalf("the %s estate's AppliedMigrations: %v", db.Estate(), err)
		}
		want := store.SchemaVersions(db.Estate())
		if len(want) == 0 {
			t.Fatalf("no %s schema files embedded", db.Estate())
		}
		if !slices.Equal(applied, want) {
			t.Fatalf("the %s estate applied %v, want %v", db.Estate(), applied, want)
		}
	}
}

// testSchemaIdempotent reopens both freshly migrated files. A forward-only
// migrator that re-ran an applied file would fail on the second CREATE TABLE,
// so a clean reopen is the whole assertion.
func testSchemaIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh.db")
	node, _ := openFresh(t, path)
	if err := node.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	again, replicated := openFresh(t, path)
	defer func() { _ = again.Close() }()

	for _, db := range []*store.DB{again, replicated} {
		applied, err := db.AppliedMigrations(t.Context())
		if err != nil {
			t.Fatalf("the %s estate's AppliedMigrations: %v", db.Estate(), err)
		}
		if !slices.Equal(applied, store.SchemaVersions(db.Estate())) {
			t.Fatalf("reopening changed the %s estate's applied set: %v",
				db.Estate(), applied)
		}
	}
}

// openFresh opens a node's store at path and its replicated estate beside it
// through the production path and NOTHING ELSE — no image is seeded — so a
// file that is not there yet is migrated from nothing.
func openFresh(t *testing.T, path string) (*store.DB, *store.DB) {
	t.Helper()
	node, err := store.OpenNode(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatalf("open the node's store at %s: %v", path, err)
	}
	replicated, err := node.OpenReplicated(t.Context(), 1)
	if err != nil {
		_ = node.Close()
		t.Fatalf("open the replicated estate beside %s: %v", path, err)
	}
	return node, replicated
}

// testCapabilities asserts the probe is self-consistent: a capability reported
// present must actually work. Which capabilities SHOULD be present on which
// driver is the subject of capability_test.go — that is a claim about a pinned
// driver version, not a contract every driver must meet.
func testCapabilities(t *testing.T, db *store.DB) {
	caps := db.Caps()
	if !caps.VectorFunctions {
		t.Skip("driver reports no vector functions; there is nothing to hold it to")
	}
	var d float64
	err := db.SQL().QueryRowContext(t.Context(),
		`SELECT vector_distance_cos(vector32('[1,0,0,0]'), vector32('[1,0,0,0]'))`,
	).Scan(&d)
	if err != nil {
		t.Fatalf("probe reported VectorFunctions but the query fails: %v", err)
	}
	if d > 1e-6 {
		t.Fatalf("cosine distance of a vector to itself = %v, want ~0", d)
	}
}

func testAppendIdempotent(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	rec := store.EventRecord{
		ID: "dup", Type: "task_assigned", Source: "pm", Time: base,
		Category: "task", Summary: "first",
	}
	if err := log.Append(ctx, rec); err != nil {
		t.Fatalf("first append: %v", err)
	}
	// A replay presents the same identity carrying a different summary.
	// First writer wins; the second is silently dropped, because a publish
	// retry is not an error to report.
	rec.Summary = "second"
	if err := log.Append(ctx, rec); err != nil {
		t.Fatalf("replayed append: %v", err)
	}

	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page) != 1 {
		t.Fatalf("got %d rows, want 1 (replay must not duplicate)", len(page))
	}
	if page[0].Summary != "first" {
		t.Fatalf("summary %q, want the first writer's", page[0].Summary)
	}
}

// testAppendIncomplete: a zero identity is the one write SQL cannot refuse.
// NOT NULL catches a missing column, not a zero one, so both of these store
// happily and then read as nothing — a zero timestamp lands in year 1,
// permanently below the read floor, and an empty id collides with every other
// record that forgot the same field.
func testAppendIncomplete(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		rec  store.EventRecord
	}{
		{"no id", store.EventRecord{Type: "task_assigned", Time: base}},
		{"no timestamp", store.EventRecord{ID: "x", Type: "task_assigned"}},
	} {
		if err := log.Append(ctx, tc.rec); !errors.Is(err, store.ErrIncompleteRecord) {
			t.Errorf("%s: got %v, want ErrIncompleteRecord", tc.name, err)
		}
	}
	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page) != 0 {
		t.Fatalf("a refused write landed anyway: %v", ids(page))
	}
}

func testKeysetPaging(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	seed(t, log, 6)

	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), Limit: 3})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := ids(page); !slices.Equal(got, []string{"e05", "e04", "e03"}) {
		t.Fatalf("first page %v", got)
	}

	oldest := page[len(page)-1]
	next, err := log.List(ctx, store.ListQuery{
		FloorAt: time.Now(),
		Limit:   3,
		Before:  &store.Cursor{Time: oldest.Time, ID: oldest.ID},
	})
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if got := ids(next); !slices.Equal(got, []string{"e02", "e01", "e00"}) {
		t.Fatalf("second page %v", got)
	}
}

func testCursorExclusive(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	seed(t, log, 3)

	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), Limit: 3})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	oldest := page[len(page)-1]
	next, err := log.List(ctx, store.ListQuery{
		FloorAt: time.Now(),
		Before:  &store.Cursor{Time: oldest.Time, ID: oldest.ID},
	})
	if err != nil {
		t.Fatalf("page: %v", err)
	}
	if slices.Contains(ids(next), oldest.ID) {
		t.Fatalf("cursor row %q came back; the row a caller holds must not repeat", oldest.ID)
	}
}

// testIdenticalTimestamps is the reason the cursor carries an id at all. Burst
// writes share a timestamp at microsecond resolution, and a cursor over a
// non-unique key skips or repeats whatever collided with it — silently.
func testIdenticalTimestamps(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	for _, id := range []string{"a", "b", "c"} {
		write(t, log, store.EventRecord{
			ID: id, Type: "task_assigned", Source: "pm", Time: base,
			Category: "task", Summary: id,
		})
	}
	first, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), Limit: 1})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if first[0].ID != "c" {
		t.Fatalf("head is %q, want the highest id among equal timestamps", first[0].ID)
	}
	rest, err := log.List(ctx, store.ListQuery{
		FloorAt: time.Now(),
		Before:  &store.Cursor{Time: base, ID: "c"},
	})
	if err != nil {
		t.Fatalf("page: %v", err)
	}
	if got := ids(rest); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("page after the tie %v, want [b a]", got)
	}
}

// testOrderByTime: backfilled writes are real — a webhook replay, a gap
// re-read. Ordering by insertion puts them at the head, which under a cursor
// shows up as rows appearing above rows already scrolled past.
func testOrderByTime(t *testing.T, db *store.DB) {
	log := db.Events()
	for _, c := range []struct {
		id     string
		minute int
	}{{"late", 5}, {"early", 1}, {"middle", 3}} {
		write(t, log, store.EventRecord{
			ID: c.id, Type: "task_assigned", Source: "pm",
			Time:     base.Add(time.Duration(c.minute) * time.Minute),
			Category: "task", Summary: c.id,
		})
	}
	page, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := ids(page); !slices.Equal(got, []string{"late", "middle", "early"}) {
		t.Fatalf("order %v", got)
	}
}

func testShortPage(t *testing.T, db *store.DB) {
	log := db.Events()
	seed(t, log, 2)
	page, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now(), Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("got %d rows, want 2", len(page))
	}
}

func testFilters(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "t1", Type: "task_assigned", Source: "pm", Time: base,
		Category: "task", Actor: "alice", TraceID: "tr-1",
	})
	write(t, log, store.EventRecord{
		ID: "s1", Type: "llm_unavailable", Source: "engine",
		Time: base.Add(time.Minute), Category: "system", Actor: "bob",
		TraceID: "tr-2",
	})
	write(t, log, store.EventRecord{
		ID: "t2", Type: "task_assigned", Source: "pm",
		Time: base.Add(2 * time.Minute), Category: "task", Actor: "alice",
		TraceID: "tr-1",
	})

	for _, tc := range []struct {
		name string
		q    store.ListQuery
		want []string
	}{
		// The Activity view's category pills push their selection into
		// the query: filtering a page client-side silently excludes, and
		// a page holding 2 matches reads as "only 2 exist".
		{"category", store.ListQuery{FloorAt: time.Now(), At: time.Now(), Category: "task"}, []string{"t2", "t1"}},
		{"type", store.ListQuery{FloorAt: time.Now(), At: time.Now(), Type: "llm_unavailable"}, []string{"s1"}},
		{"source", store.ListQuery{FloorAt: time.Now(), At: time.Now(), Source: "engine"}, []string{"s1"}},
		{"actor", store.ListQuery{FloorAt: time.Now(), At: time.Now(), Actor: "alice"}, []string{"t2", "t1"}},
		{"trace", store.ListQuery{FloorAt: time.Now(), At: time.Now(), TraceID: "tr-1"}, []string{"t2", "t1"}},
	} {
		got, err := log.List(ctx, tc.q)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(ids(got), tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, ids(got), tc.want)
		}
	}
}

// seatsOf is the resolver a process holding the chart installs
// ([store.DB.SetEventSeats]): which agent id each handle names.
func seatsOf(ids map[string]string) store.SeatResolver {
	return func(handle string) (string, bool) {
		id, ok := ids[handle]
		return id, ok
	}
}

// testRelatedAgent covers what the related filter answers: every event that
// involves an agent BY ITS AGENT ID — its own, and one naming it by a handle —
// plus the trace sibling that carries it nowhere but caused its work.
//
// And what it does not: the parties used to be NAMES — the actor, the
// `agent_role` tag and the participant tags as they came — so a namesake's
// work was listed as the seat's own, and an external sender sharing a handle
// was filed under that seat. The namesake here carries the same `agent_role`
// under another agent id, and the stranger shares the seat's handle as a
// vendor sender.
func testRelatedAgent(t *testing.T, db *store.DB) {
	db.SetEventSeats(seatsOf(map[string]string{"eng": "a-eng", "qa": "a-qa"}))
	t.Cleanup(func() { db.SetEventSeats(nil) })
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "trigger", Type: "external_notification", Source: "slack",
		Time: base, Category: "notification", Actor: "human",
		TraceID: "tr-1",
	})
	write(t, log, store.EventRecord{
		ID: "work", Type: "task_assigned", Source: "engine",
		Time: base.Add(time.Minute), Category: "task", Actor: "Engineer",
		Tags:    map[string]string{"agent_id": "a-eng", "agent_role": "Engineer"},
		TraceID: "tr-1",
	})
	write(t, log, store.EventRecord{
		ID: "delivered", Type: "webhook:push", Source: "github",
		Time: base.Add(2 * time.Minute), Category: "webhook",
		Actor: "github", Tags: map[string]string{"recipient": "eng"},
		TraceID: "tr-2",
	})
	write(t, log, store.EventRecord{
		ID: "asked", Type: "a2a_message_sent", Source: "qa",
		Time: base.Add(3 * time.Minute), Category: "a2a", Actor: "qa",
		Tags: map[string]string{"channel_id": "ch-1", "sender": "eng",
			"recipient": "qa"},
		TraceID: "tr-3",
	})
	write(t, log, store.EventRecord{
		ID: "namesake", Type: "task_assigned", Source: "engine",
		Time: base.Add(4 * time.Minute), Category: "task", Actor: "Engineer",
		Tags:    map[string]string{"agent_id": "a-eng-2", "agent_role": "Engineer"},
		TraceID: "tr-4",
	})
	write(t, log, store.EventRecord{
		ID: "stranger", Type: "external_notification", Source: "slack",
		Time: base.Add(5 * time.Minute), Category: "notification", Actor: "eng",
		Tags:    map[string]string{"agent_id": "a-qa", "sender": "eng"},
		TraceID: "tr-5",
	})
	write(t, log, store.EventRecord{
		ID: "unrelated", Type: "task_assigned", Source: "pm",
		Time: base.Add(6 * time.Minute), Category: "task", Actor: "other",
		TraceID: "tr-9",
	})

	got, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: "a-eng"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	set := ids(got)
	for _, want := range []string{"work", "delivered", "asked", "trigger"} {
		if !slices.Contains(set, want) {
			t.Errorf("missing %q from %v", want, set)
		}
	}
	for _, not := range []string{"namesake", "stranger", "unrelated"} {
		if slices.Contains(set, not) {
			t.Errorf("%q leaked into %v", not, set)
		}
	}
	if len(set) != len(slices.Compact(slices.Clone(set))) {
		t.Errorf("duplicate ids in %v", set)
	}
	// AND THE OTHER END OF THE CHANNEL IS A PARTY TOO.
	other, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: "a-qa"})
	if err != nil {
		t.Fatalf("list the other end: %v", err)
	}
	if !slices.Contains(ids(other), "asked") {
		t.Errorf("the A2A recipient's related events %v miss the message it was sent",
			ids(other))
	}
}

// testFailureFlag: one rule for failure, whichever surface asks.
func testFailureFlag(t *testing.T, db *store.DB) {
	log := db.Events()
	write(t, log, store.EventRecord{
		ID: "dead", Type: "agent_phase_completed", Source: "engine",
		Time: base, Category: "system", Tags: map[string]string{"failed": "true"},
	})
	write(t, log, store.EventRecord{
		ID: "typed", Type: "llm_unavailable", Source: "engine",
		Time: base.Add(time.Minute), Category: "system",
	})
	write(t, log, store.EventRecord{
		ID: "fine", Type: "agent_phase_completed", Source: "engine",
		Time: base.Add(2 * time.Minute), Category: "system",
	})

	page, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := map[string]bool{"dead": true, "typed": true, "fine": false}
	for _, rec := range page {
		if rec.Failed != want[rec.ID] {
			t.Errorf("%s failed=%v, want %v", rec.ID, rec.Failed, want[rec.ID])
		}
	}
}

func testTrace(t *testing.T, db *store.DB) {
	log := db.Events()
	for _, c := range []struct {
		id     string
		minute int
	}{{"third", 3}, {"first", 1}, {"second", 2}} {
		write(t, log, store.EventRecord{
			ID: c.id, Type: "task_assigned", Source: "pm",
			Time:     base.Add(time.Duration(c.minute) * time.Minute),
			Category: "task", TraceID: "tr-1",
		})
	}
	got, err := log.Trace(t.Context(), "tr-1", time.Now())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	// A trace runs the other way from a feed: it is read as a causal
	// sequence, and the root is what explains it.
	if !slices.Equal(ids(got), []string{"first", "second", "third"}) {
		t.Fatalf("trace order %v", ids(got))
	}
}

// testTraceCap: a trace is unbounded in principle — a long turn with
// sub-agents accumulates thousands of spans — and the whole thing goes out in
// one WebSocket frame, so the read is capped. Which END the cap keeps is the
// part worth asserting: the root is what explains a trace, so a truncated tail
// is legible where a truncated head is not.
func testTraceCap(t *testing.T, db *store.DB) {
	log := db.Events()
	over := store.MaxTraceEvents + 10
	recs := make([]store.EventRecord, over)
	for i := range recs {
		recs[i] = store.EventRecord{
			ID:       "s" + fourDigits(i),
			Type:     "task_assigned",
			Source:   "pm",
			Time:     base.Add(time.Duration(i) * time.Millisecond),
			Category: "task",
			TraceID:  "tr-long",
		}
	}
	WriteEvents(t, log, recs)
	got, err := log.Trace(t.Context(), "tr-long", time.Now())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if len(got) != store.MaxTraceEvents {
		t.Fatalf("trace returned %d rows, want the cap %d", len(got), store.MaxTraceEvents)
	}
	if got[0].ID != "s"+fourDigits(0) {
		t.Fatalf("trace starts at %q; the cap must keep the ROOT, not the tail", got[0].ID)
	}
}

// testTurnClosing: a turn read is capped and ordered OLDEST first, so what a
// long turn loses is its ending — and the ending is where the two records a
// reader takes the outcome, the wall clock and the plan summary from live. A
// view that shows the opening and cannot say how the turn ended looks exactly
// like a turn that never finished, so the ending is readable on its own.
func testTurnClosing(t *testing.T, db *store.DB) {
	log := db.Events()
	over := store.MaxTurnEvents + 10
	recs := make([]store.EventRecord, over)
	for i := range recs {
		recs[i] = store.EventRecord{
			ID:       "c" + fourDigits(i),
			Type:     "agent_phase_completed",
			Source:   "pm",
			Time:     base.Add(time.Duration(i) * time.Millisecond),
			Category: "lifecycle",
			Payload:  []byte(`{"turn_id":"tn-long"}`),
		}
	}
	WriteEvents(t, log, recs)

	// The head read keeps the OPENING, as its own doc says.
	head, _, err := log.Turn(t.Context(), "tn-long", 0, time.Now())
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	if len(head) != store.MaxTurnEvents {
		t.Fatalf("turn returned %d rows, want the cap %d", len(head), store.MaxTurnEvents)
	}
	if head[len(head)-1].ID == "c"+fourDigits(over-1) {
		t.Fatal("the capped read reached the turn's last row; this case is " +
			"not exercising a cut at all")
	}

	got, err := log.TurnClosing(t.Context(), "tn-long", 5, 0, time.Now())
	if err != nil {
		t.Fatalf("turn closing: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("closing returned %d rows, want 5", len(got))
	}
	// THE NEWEST rows, which is the whole point — and OLDEST FIRST among
	// themselves, so a caller appends them after the head rather than
	// reversing a list whose order it was not told about.
	if got[len(got)-1].ID != "c"+fourDigits(over-1) {
		t.Errorf("closing ends at %q, want the turn's own last row", got[len(got)-1].ID)
	}
	if got[0].ID != "c"+fourDigits(over-5) {
		t.Errorf("closing starts at %q; the rows are not oldest-first among "+
			"themselves", got[0].ID)
	}
	// THE PAYLOAD RIDES ALONG. Without it the recovered ending is a row with
	// no outcome, no duration and no summary on it — which is every field the
	// recovery exists for.
	if len(got[len(got)-1].Payload) == 0 {
		t.Error("the closing rows carry no payload, so the records a reader " +
			"came for are empty")
	}
	// A limit of zero asks for nothing rather than for everything.
	none, err := log.TurnClosing(t.Context(), "tn-long", 0, 0, time.Now())
	if err != nil {
		t.Fatalf("turn closing, no limit: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("a limit of 0 returned %d rows", len(none))
	}
	// AND IT IS ALLOCATED, which `len` cannot tell you. [store.EventLog]
	// states that every list read here answers a non-nil slice, naming one
	// deliberate exception — nil marshals as `null` where empty marshals as
	// `[]`, and a JSON surface forwarding this would hand a client the shape
	// it crashes on. A second silent exception is how that contract stops
	// being true.
	if none == nil {
		t.Error("a limit of 0 answered nil, which serializes as null rather than []")
	}
}

// EVERY LIST READ ANSWERS AN ALLOCATED SLICE, on the empty case too.
//
// The distinction exists in exactly one place — the JSON — and that is the
// place all of these end up. It is invisible to `len`, so nothing catches a
// read that quietly goes back to `var out []T` except a case that asks.
func testListReadsAreNeverNil(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()

	if got, err := log.PhaseTokens(ctx, store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1}); err != nil {
		t.Fatalf("phase tokens: %v", err)
	} else if got == nil {
		t.Error("PhaseTokens answered nil on an empty window, which serializes as null")
	}
	if got, _, err := log.Turn(ctx, "tn-nothing-wrote-this", 0, time.Now()); err != nil {
		t.Fatalf("turn: %v", err)
	} else if got == nil {
		t.Error("Turn answered nil for a turn with no rows, which serializes as null")
	}
	if got, err := log.Trace(ctx, "tr-nothing-shares-this", time.Now()); err != nil {
		t.Fatalf("trace: %v", err)
	} else if got == nil {
		t.Error("Trace answered nil for a trace with no rows, which serializes as null")
	}
	if got, err := log.TurnClosing(ctx, "tn-nothing-wrote-this", 5, 0, time.Now()); err != nil {
		t.Fatalf("turn closing: %v", err)
	} else if got == nil {
		t.Error("TurnClosing answered nil for a turn with no rows, which serializes as null")
	}
}

func testByID(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "one", Type: "task_assigned", Source: "pm", Time: base,
		Category: "task", Summary: "the one",
		Payload: json.RawMessage(`{"id":"one","detail":"kept"}`),
	})

	rec, err := log.ByID(ctx, "one", time.Now())
	if err != nil {
		t.Fatalf("ByID: %v", err)
	}
	if rec.Summary != "the one" {
		t.Fatalf("summary %q", rec.Summary)
	}
	var body map[string]any
	if err = json.Unmarshal(rec.Payload, &body); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if body["detail"] != "kept" {
		t.Fatalf("payload lost its fields: %v", body)
	}

	// A listing never selects the payload column; that is what keeps the
	// feed cheap over thirty days of history.
	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page[0].Payload) != 0 {
		t.Fatalf("listing carried a payload: %s", page[0].Payload)
	}

	if _, err := log.ByID(ctx, "absent", time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing id gave %v, want ErrNotFound", err)
	}
}

// testReadFloor: past the floor every page is empty forever. A UI that cannot
// name the floor draws that as "the org went quiet", which is why the floor is
// a named constant rather than a literal in two queries.
func testReadFloor(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	old := time.Now().UTC().Add(-store.EventHistory - time.Hour)
	write(t, log, store.EventRecord{
		ID: "ancient", Type: "task_assigned", Source: "pm", Time: old,
		Category: "task", TraceID: "tr-1",
	})
	write(t, log, store.EventRecord{
		ID: "recent", Type: "task_assigned", Source: "pm",
		Time: time.Now().UTC().Add(-time.Hour), Category: "task", TraceID: "tr-1",
	})

	page, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !slices.Equal(ids(page), []string{"recent"}) {
		t.Fatalf("listing reached past the floor: %v", ids(page))
	}
	tr, err := log.Trace(ctx, "tr-1", time.Now())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if !slices.Equal(ids(tr), []string{"recent"}) {
		t.Fatalf("trace reached past the floor: %v", ids(tr))
	}
	// A LINK TO IT IS DEAD TOO: one event by id is a read of the log like
	// any other, so the floor stops it — a row the sweep has not reached yet
	// is not history the log serves.
	if _, err := log.ByID(ctx, "ancient", time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ByID on a row past the floor gave %v, want ErrNotFound", err)
	}
	// The row is still THERE — unreadable, not deleted. That is exactly the
	// state the retention sweep exists to end. Asked at an instant two hours
	// back, whose floor lies below the row, the same read finds it.
	if _, err := log.ByID(ctx, "ancient", time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("ByID asked at an instant whose floor is below the row: %v", err)
	}
}

// testRetention: the sweep deletes a row past retention and keeps one inside
// it — and the row is GONE, which only a read the history floor cannot hide
// can say. Asked at now, the floor sits thirty days back and a row past
// retention is unreadable whether or not the sweep removed it, so this asks at
// an instant a retention back, whose floor lies below the row: it finds the
// row before the purge, which is what makes its absence after the purge the
// purge's doing.
func testRetention(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "stale", Type: "task_assigned", Source: "pm",
		Time:     time.Now().UTC().Add(-store.EventRetention - time.Hour),
		Category: "task",
	})
	write(t, log, store.EventRecord{
		ID: "keep", Type: "task_assigned", Source: "pm",
		Time: time.Now().UTC().Add(-time.Hour), Category: "task",
	})
	beneath := time.Now().UTC().Add(-store.EventRetention)
	if _, err := log.ByID(ctx, "stale", beneath); err != nil {
		t.Fatalf("before the purge, a read whose floor is below the stale row "+
			"does not find it: %v", err)
	}

	n, err := log.Purge(ctx, fleettime.New(nil, nil))
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 1 {
		t.Fatalf("purged %d rows, want 1", n)
	}
	if _, err := log.ByID(ctx, "stale", beneath); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("swept row still present: %v", err)
	}
	if _, err := log.ByID(ctx, "keep", time.Now()); err != nil {
		t.Fatalf("sweep took a row inside retention: %v", err)
	}

	// The sweep must never reach a row a reader can still ask for.
	if store.EventRetention < store.EventHistory {
		t.Fatalf("retention %v is shorter than the read floor %v",
			store.EventRetention, store.EventHistory)
	}
}

// testRetentionBacklog: a purge over a backlog wider than one batch drains
// it completely and keeps what is inside retention. The batch bound exists
// so no single statement holds the writer for a whole overhang — but a loop
// that stopped after one batch would leave the tail in place and report a
// sweep that had not finished. Drained is counted on the TABLE rather than
// read through the log, because every read of the log is floored thirty days
// back and the backlog is a day below that: unreadable whether or not it went.
func testRetentionBacklog(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	stale := store.EventPurgeBatch + 3
	when := time.Now().UTC().Add(-store.EventRetention - time.Hour)
	recs := make([]store.EventRecord, stale)
	for i := range recs {
		recs[i] = store.EventRecord{
			ID: fmt.Sprintf("stale-%04d", i), Type: "task_assigned", Source: "pm",
			Time: when.Add(time.Duration(i) * time.Millisecond), Category: "task",
		}
	}
	WriteEvents(t, log, recs)
	write(t, log, store.EventRecord{
		ID: "keep", Type: "task_assigned", Source: "pm",
		Time: time.Now().UTC().Add(-time.Hour), Category: "task",
	})
	backlog := func() int {
		t.Helper()
		var left int
		if err := db.SQL().QueryRowContext(ctx,
			`SELECT count(*) FROM crewlet_events WHERE event_id LIKE 'stale-%'`,
		).Scan(&left); err != nil {
			t.Fatalf("count the backlog: %v", err)
		}
		return left
	}
	if left := backlog(); left != stale {
		t.Fatalf("the table holds %d of the %d stale rows before the purge", left, stale)
	}

	n, err := log.Purge(ctx, fleettime.New(nil, nil))
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != int64(stale) {
		t.Fatalf("purged %d rows, want the whole %d-row backlog", n, stale)
	}
	if left := backlog(); left != 0 {
		t.Fatalf("the purge reported %d rows gone and %d of the backlog are still "+
			"in the table", n, left)
	}
	if _, err := log.ByID(ctx, "keep", time.Now()); err != nil {
		t.Fatalf("sweep took a row inside retention: %v", err)
	}
}

// testRelatedIndexed: the filter answers correctly, and the shape it answers
// through is one the engine can seek rather than scan.
//
// Matching once lived in a JSON blob, so a QUIET seat in a busy org walked the
// whole retention window to find nothing.
//
// TWO ASSERTIONS OF DIFFERENT KINDS. The List calls are a behavioural test.
// The EXPLAIN is a TRIPWIRE on the schema and planner (is the party index there
// and used, as capability_test.go asks of the driver), and it re-states the
// join rather than borrowing List's string, so a List that quietly stopped
// joining is caught by the behavioural half plus the unused plan. Timing is
// deliberately not asserted: a scan is fast enough on a fixture this small.
func testRelatedIndexed(t *testing.T, db *store.DB) {
	db.SetEventSeats(seatsOf(map[string]string{"lead": "a-lead"}))
	t.Cleanup(func() { db.SetEventSeats(nil) })
	log := db.Events()
	ctx := t.Context()
	for i := range 200 {
		write(t, log, store.EventRecord{
			ID: fmt.Sprintf("noise-%03d", i), Type: "task_assigned", Source: "pm",
			Time: base.Add(time.Duration(i) * time.Second), Category: "task",
			Actor: "somebody-else",
		})
	}
	write(t, log, store.EventRecord{
		ID: "mine", Type: "task_assigned", Source: "pm",
		Time: base.Add(time.Hour), Category: "task",
		Tags: map[string]string{"recipient": "lead"},
	})

	got, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: "a-lead"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 || got[0].ID != "mine" {
		t.Fatalf("related page = %v, want just the matching event", ids(got))
	}

	// A seat with nothing to show must not read the log to find that out.
	quiet, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: "nobody"})
	if err != nil {
		t.Fatalf("quiet list: %v", err)
	}
	if len(quiet) != 0 {
		t.Fatalf("a seat with no events got %d rows", len(quiet))
	}

	plan := strings.Join(Plan(t, db, `
		SELECT crewlet_events.event_id FROM crewlet_events
		JOIN crewlet_event_parties
		  ON crewlet_event_parties.event_time = crewlet_events.event_time
		 AND crewlet_event_parties.event_id = crewlet_events.event_id
		WHERE crewlet_event_parties.party = ?
		ORDER BY crewlet_events.event_time DESC LIMIT 50`, []any{"a-lead"}), "\n")
	if strings.Contains(plan, "SCAN crewlet_events") {
		t.Fatalf("the related filter scans the log rather than seeking an index:\n%s", plan)
	}
	if !strings.Contains(plan, "crewlet_event_parties") {
		t.Fatalf("the party index is not used at all:\n%s", plan)
	}
}

// testRelatedSwept: the party index is purged with the log it indexes. Left
// unswept it grows for the life of the deployment while pointing at rows that
// no longer exist.
func testRelatedSwept(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "old", Type: "task_assigned", Source: "pm",
		Time:     time.Now().UTC().Add(-store.EventRetention - time.Hour),
		Category: "task", Actor: "lead", Tags: map[string]string{"agent_id": "a-lead"},
	})
	write(t, log, store.EventRecord{
		ID: "new", Type: "task_assigned", Source: "pm",
		Time: time.Now().UTC().Add(-time.Hour), Category: "task", Actor: "lead",
		Tags: map[string]string{"agent_id": "a-lead"},
	})

	if _, err := log.Purge(ctx, fleettime.New(nil, nil)); err != nil {
		t.Fatalf("purge: %v", err)
	}
	var orphans int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT count(*) FROM crewlet_event_parties p
		 WHERE NOT EXISTS (SELECT 1 FROM crewlet_events e
		   WHERE e.event_time = p.event_time AND e.event_id = p.event_id)`,
	).Scan(&orphans); err != nil {
		t.Fatalf("count orphans: %v", err)
	}
	if orphans != 0 {
		t.Errorf("%d party rows outlived their events", orphans)
	}
	// And the live one still resolves.
	got, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), RelatedAgent: "a-lead"})
	if err != nil {
		t.Fatalf("list after purge: %v", err)
	}
	if len(got) != 1 || got[0].ID != "new" {
		t.Fatalf("after the sweep the filter returns %v", ids(got))
	}
}

// testSpendUncapped: the rollup folds EVERY phase completion in the window.
//
// It used to stop at twenty thousand rows, newest first, and say nothing —
// so a busy org's monthly spend was short by whatever fell past the cap, and
// an undercount reads exactly like an underspend. This writes more rows than
// that old ceiling and insists every one is counted.
//
// The window is written in ONE transaction ([WriteEvents]), through the same
// row builder an Append runs, because what this case certifies is the fold
// over the rows and not how they arrived: one commit per row was 20,001
// fsync'd commits and 69 s of the package's wall clock.
func testSpendUncapped(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	const rows = 20001
	at := time.Now().UTC().Add(-time.Hour)
	recs := make([]store.EventRecord, rows)
	for i := range recs {
		recs[i] = store.EventRecord{
			ID:       fmt.Sprintf("spend-%05d", i),
			Type:     "agent_phase_completed",
			Source:   "agent",
			Time:     at.Add(time.Duration(i) * time.Millisecond),
			Category: "agent",
			Payload: []byte(`{"phase":"execute","model":"m","input_tokens":1,` +
				`"output_tokens":2,"total_tokens":3}`),
		}
	}
	WriteEvents(t, log, recs)

	got, err := log.PhaseTokens(ctx, store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	if len(got) != rows {
		t.Fatalf("folded %d of %d phase completions — the window is being truncated",
			len(got), rows)
	}
	var total int
	for _, r := range got {
		total += r.TotalTokens
	}
	if want := rows * 3; total != want {
		t.Errorf("total tokens = %d, want %d", total, want)
	}
}

// testSpendLimited: a Limit keeps the NEWEST records of the window, and zero
// keeps the whole window.
//
// The tail is for a caller that retains only a bounded tail anyway (the live
// projection's startup seed); the whole window is what every rollup reads, and
// the case above insists that one is never cut. The window applies BEFORE the
// limit, so a record that aged out is never the one a short read returns.
func testSpendLimited(t *testing.T, db *store.DB) {
	log := db.Events()
	now := time.Now().UTC()
	for i, id := range []string{"oldest", "older", "newer", "newest"} {
		write(t, log, store.EventRecord{
			ID: id, Type: "agent_phase_completed", Source: "agent", Category: "agent",
			Time:    now.Add(-time.Duration(4-i) * time.Minute),
			Payload: []byte(`{"phase":"execute","model":"m","total_tokens":1}`),
		})
	}
	write(t, log, store.EventRecord{
		ID: "aged-out", Type: "agent_phase_completed", Source: "agent", Category: "agent",
		Time:    now.Add(-48 * time.Hour),
		Payload: []byte(`{"phase":"execute","model":"m","total_tokens":1}`),
	})

	spendIDs := func(q store.PhaseTokenQuery) []string {
		t.Helper()
		q.At = now
		got, err := log.PhaseTokens(t.Context(), q)
		if err != nil {
			t.Fatalf("phase tokens %+v: %v", q, err)
		}
		out := make([]string, len(got))
		for i, r := range got {
			out[i] = r.EventID
		}
		return out
	}
	if got := spendIDs(store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1, Limit: 2}); !slices.Equal(got, []string{"newest", "newer"}) {
		t.Errorf("limit 2 = %v, want the two newest of the window", got)
	}
	if got := spendIDs(store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1, Limit: 10}); !slices.Equal(got,
		[]string{"newest", "newer", "older", "oldest"}) {
		t.Errorf("limit past the window = %v, want the window and nothing older", got)
	}
	if got := spendIDs(store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1}); len(got) != 4 {
		t.Errorf("no limit = %v, want the whole window", got)
	}
}

// testSpendDerived: a record built by hand, carrying only a payload, still
// records its spend. The write path derives it rather than trusting the
// caller — a phase completion stored with zero tokens is a company that
// reports having spent nothing.
func testSpendDerived(t *testing.T, db *store.DB) {
	log := db.Events()
	write(t, log, store.EventRecord{
		ID: "byhand", Type: "agent_phase_completed", Source: "agent",
		Time: time.Now().UTC().Add(-time.Minute), Category: "agent",
		Payload: []byte(`{"phase":"execute","provider_key":"anthropic",` +
			`"turn_id":"t1","iteration":2,"input_tokens":10,` +
			`"output_tokens":5,"total_tokens":15}`),
	})

	got, err := log.PhaseTokens(t.Context(), store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d records, want 1", len(got))
	}
	rec := got[0]
	if rec.TotalTokens != 15 || rec.InputTokens != 10 || rec.OutputTokens != 5 {
		t.Errorf("token counts lost: %+v", rec)
	}
	if rec.Phase != "execute" || rec.TurnID != "t1" || rec.Iteration != 2 {
		t.Errorf("call identity lost: %+v", rec)
	}
	// An entry naming no model is identified by the provider slot it ran
	// on, so a breakdown never groups real spend under an empty key.
	if rec.Model != "anthropic" {
		t.Errorf("model = %q, want the provider key as the fallback", rec.Model)
	}
}

// testBackup: the copy a backup produces is a database that OPENS and holds
// the rows the original held. The whole artifact is worthless if it cannot be
// read back, and this is the only place that is proven before the day it
// matters.
func testBackup(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	write(t, log, store.EventRecord{
		ID: "backed-up", Type: "task_assigned", Source: "pm",
		Time: base, Category: "task",
	})

	dest := filepath.Join(t.TempDir(), "copy.db")
	info, err := db.Backup(ctx, dest)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if info.Path != dest {
		t.Errorf("BackupInfo.Path = %q, want %q", info.Path, dest)
	}
	if info.Bytes <= 0 {
		t.Errorf("backup reports %d bytes", info.Bytes)
	}
	// The schema the copy carries is what a restore would bring back, so a
	// copy that claims a different one than this binary applied would
	// restore into a migration that runs from the wrong place.
	if !slices.Equal(info.Migrations, store.SchemaVersions(store.EstateNode)) {
		t.Errorf("copy carries schema %v, want %v", info.Migrations,
			store.SchemaVersions(store.EstateNode))
	}

	// Opened as a database in its own right — the restore path, exercised.
	restored, err := store.OpenNode(ctx, dest, store.Options{})
	if err != nil {
		t.Fatalf("the copy will not open as a database: %v", err)
	}
	defer func() { _ = restored.Close() }()
	if _, err := restored.Events().ByID(ctx, "backed-up", time.Now()); err != nil {
		t.Fatalf("the copy lost a row the original held: %v", err)
	}
}

// testBackupSelfContained: the copy is ONE file. A backup that silently
// depended on a -wal beside it would restore as an older database — or as a
// corrupt one — whenever an operator moved only the file they were told to.
func testBackupSelfContained(t *testing.T, db *store.DB) {
	write(t, db.Events(), store.EventRecord{
		ID: "solo", Type: "task_assigned", Source: "pm", Time: base, Category: "task",
	})
	dest := filepath.Join(t.TempDir(), "copy.db")
	if _, err := db.Backup(t.Context(), dest); err != nil {
		t.Fatalf("backup: %v", err)
	}
	for _, sidecar := range []string{"-wal", "-shm", "-tshm", ".part"} {
		if _, err := os.Stat(dest + sidecar); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the backup left %s beside it, so the artifact is not one file", dest+sidecar)
		}
	}
}

// testBackupOccupied: a destination that exists is refused, and the file in
// the way is left alone. It is by construction somebody's only copy of
// something.
func testBackupOccupied(t *testing.T, db *store.DB) {
	dest := filepath.Join(t.TempDir(), "taken.db")
	if err := os.WriteFile(dest, []byte("an earlier backup"), 0o600); err != nil {
		t.Fatalf("seed the destination: %v", err)
	}
	_, err := db.Backup(t.Context(), dest)
	if !errors.Is(err, store.ErrBackupExists) {
		t.Fatalf("backup onto an occupied path: %v, want ErrBackupExists", err)
	}
	body, readErr := os.ReadFile(dest)
	if readErr != nil || string(body) != "an earlier backup" {
		t.Fatalf("the refused backup disturbed what was already there: %q, %v", body, readErr)
	}
}

// testBackupUnderWrites: the copy is taken WITHOUT stopping the engine, so
// the case that matters is a database being written throughout. The copy must
// still open and verify — a point-in-time image, not a torn one.
func testBackupUnderWrites(t *testing.T, db *store.DB) {
	ctx := t.Context()
	log := db.Events()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// Failures are not asserted on: the point is that the
			// backup does not break the writer's database, not that
			// every write in a hot loop commits.
			_ = log.Append(ctx, store.EventRecord{
				ID:   fmt.Sprintf("live-%04d", i),
				Type: "task_assigned", Source: "pm",
				Time: base.Add(time.Duration(i) * time.Millisecond), Category: "task",
			})
		}
	})

	dest := filepath.Join(t.TempDir(), "hot.db")
	_, err := db.Backup(ctx, dest)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("backup under concurrent writes: %v", err)
	}

	restored, err := store.OpenNode(ctx, dest, store.Options{})
	if err != nil {
		t.Fatalf("a copy taken under writes will not open: %v", err)
	}
	if err := restored.Close(); err != nil {
		t.Fatalf("close the copy: %v", err)
	}
	// The original is still writable afterwards: a backup must not leave
	// the live database wedged behind a lock or a stale transaction.
	if err := log.Append(ctx, store.EventRecord{
		ID: "after", Type: "task_assigned", Source: "pm", Time: base, Category: "task",
	}); err != nil {
		t.Fatalf("the live database is unwritable after a backup: %v", err)
	}
}

// testRecordUntracked: a type absent from the category map is not stored. The
// two checked here are deliberately absent and are the two whose ABSENCE this
// store's own volume depends on — each fires on a tick rather than on a
// gesture. Every other absence is a bug, which is why the drop is a documented
// rule rather than a silent default; internal/events carries the full list
// with each one's reason.
func testRecordUntracked(t *testing.T, db *store.DB) {
	log := db.Events()
	if _, tracked := store.Category("agent_turn_progress"); tracked {
		t.Fatal("agent_turn_progress must stay out of the store: it is a live-only signal")
	}
	if _, tracked := store.Category("budget_meters"); tracked {
		t.Fatal("budget_meters must stay out of the store: it is a ROLLUP " +
			"of live meters on a 15-second tick (and at a window's first " +
			"refusal), so a durable row per tick " +
			"is about two million a year to answer what the live projection " +
			"answers for free — and the audit log already holds the per-turn " +
			"spend it is a sum of")
	}
	if cat, tracked := store.Category("task_assigned"); !tracked || cat != "task" {
		t.Fatalf("agent_phase_started -> %q,%v", cat, tracked)
	}
	page, err := log.List(t.Context(), store.ListQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page) != 0 {
		t.Fatalf("empty log listed %d rows", len(page))
	}
}

// testWorkKeyNull proves the nullable-work_key design on the live driver: a
// PLAIN unique index over a nullable column gives the semantics a partial
// index (and an advisory lock) would otherwise be needed for, and a bare ON CONFLICT can target it.
func testWorkKeyNull(t *testing.T, db *store.DB) {
	ctx := t.Context()
	insert := func(id, handle, workKey string) error {
		_, err := db.SQL().ExecContext(ctx, `
			INSERT INTO episodes (
				id, agent_handle, agent_role, turn_id, started_at, ended_at,
				plan_summary, task_summary, review_outcome, duration_ms, work_key
			) VALUES (?, ?, 'engineer', ?, ?, ?, '', '', 'done', 0, ?)
			ON CONFLICT (agent_handle, work_key) DO NOTHING`,
			id, handle, id, store.EncodeTime(base), store.EncodeTime(base),
			store.NullText(workKey))
		return err
	}
	count := func(handle string) int {
		var n int
		if err := db.SQL().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM episodes WHERE agent_handle = ?`, handle,
		).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	// An empty work key means "legitimately unconstrained" — a sub-agent, a
	// sandbox resume. NULLs are distinct, so those rows all land.
	for _, id := range []string{"u1", "u2", "u3"} {
		if err := insert(id, "engineer", ""); err != nil {
			t.Fatalf("unconstrained insert %s: %v", id, err)
		}
	}
	if got := count("engineer"); got != 3 {
		t.Fatalf("unconstrained episodes collapsed: %d rows, want 3", got)
	}

	// A real work key collapses the duplicate two nodes produce for one
	// trigger, which is the whole reason the key exists.
	if err := insert("k1", "engineer", "trigger-a"); err != nil {
		t.Fatalf("keyed insert: %v", err)
	}
	if err := insert("k2", "engineer", "trigger-a"); err != nil {
		t.Fatalf("duplicate keyed insert must not error: %v", err)
	}
	if got := count("engineer"); got != 4 {
		t.Fatalf("duplicate work key landed: %d rows, want 4", got)
	}

	// Per agent, not global: two seats legitimately act on one trigger.
	if err := insert("k3", "reviewer", "trigger-a"); err != nil {
		t.Fatalf("second seat, same trigger: %v", err)
	}
	if got := count("reviewer"); got != 1 {
		t.Fatalf("a second seat's episode was refused: %d rows, want 1", got)
	}
}

// --- helpers --------------------------------------------------------------

func seed(t *testing.T, log *store.EventLog, n int) {
	t.Helper()
	for i := range n {
		write(t, log, store.EventRecord{
			ID:       "e" + twoDigits(i),
			Type:     "task_assigned",
			Source:   "pm",
			Time:     base.Add(time.Duration(i) * time.Minute),
			Category: "task",
			Summary:  "event " + twoDigits(i),
		})
	}
}

func write(t *testing.T, log *store.EventLog, rec store.EventRecord) {
	t.Helper()
	if err := log.Append(t.Context(), rec); err != nil {
		t.Fatalf("append %s: %v", rec.ID, err)
	}
}

func ids(recs []store.EventRecord) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.ID
	}
	return out
}

// twoDigits and fourDigits keep seeded ids lexicographically ordered, so the
// id tiebreak agrees with the time ordering and a paging failure shows up as a
// wrong sequence rather than an arbitrary one.
func twoDigits(i int) string  { return zeroPad(i, 2) }
func fourDigits(i int) string { return zeroPad(i, 4) }

func zeroPad(i, width int) string {
	out := make([]byte, width)
	for p := width - 1; p >= 0; p-- {
		out[p] = byte('0' + i%10)
		i /= 10
	}
	return string(out)
}

// testWorkKeyFilter certifies the second identity a turn carries.
//
// A turn id names ONE RUN, so a trigger that fails without acting and is
// redelivered is several runs — and `work_key` is what groups them (ADR-0017).
// Both halves are asserted here rather than only the filter: a promoted column
// that the writer does not fill answers nothing, and a filter with no column
// behind it is a scan.
func testWorkKeyFilter(t *testing.T, db *store.DB) {
	log := db.Events()
	ctx := t.Context()
	for _, r := range []struct{ id, run, key string }{
		{"a1", "run-1", "wk-1"},
		{"a2", "run-2", "wk-1"},
		{"b1", "run-3", "wk-2"},
	} {
		write(t, log, store.EventRecord{
			ID: r.id, Type: "agent_phase_completed", Source: "engine",
			Time: base, Category: "lifecycle", Actor: "dev",
			Tags: map[string]string{"turn_id": r.run, "work_key": r.key},
		})
	}
	// The run selects ONE execution.
	got, err := log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), TurnID: "run-1"})
	if err != nil {
		t.Fatalf("List by run: %v", err)
	}
	if len(got) != 1 || got[0].ID != "a1" {
		t.Errorf("the run filter answered %d rows: %+v", len(got), ids(got))
	}
	// The work key selects EVERY execution of one unit of work, which is
	// the question a turn id by construction cannot ask once it names one.
	got, err = log.List(ctx, store.ListQuery{FloorAt: time.Now(), At: time.Now(), WorkKey: "wk-1"})
	if err != nil {
		t.Fatalf("List by work key: %v", err)
	}
	found := ids(got)
	slices.Sort(found)
	if !slices.Equal(found, []string{"a1", "a2"}) {
		t.Errorf("the work-key filter answered %v, want both runs of wk-1", found)
	}
}
