package usage_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// A SEAT'S CODE DAY IS STAMPED BY WHAT IT COUNTS, AND ONLY WHERE IT COUNTS
// SOMETHING: a day carrying changes and reviews is stamped 5, so a build below
// 5 retains it rather than applying it with them dropped (replacing the day
// upgraded nodes hold with one counting none); one counting failed checks or
// ejections is stamped 6, held back the same way from a build at 5; a day with
// none stays the base format. A code day rides a seat's record alone, never
// below zero, never all zeros (which would hold older builds back needlessly).
//
// Mutation: drop the Record.Code row from versionedFields — the code day is
// stamped 1, red; drop the Record.Code.ChecksFailed row — the day counting
// failed checks is stamped 5, red; publish a zero code day (Code:
// &CodeDay{}) — the empty day is stamped 5, red.
func TestASeatsCodeDayIsStampedByWhatItCounts(t *testing.T) {
	t.Parallel()
	stamp := func(r usage.Record) (int, error) {
		t.Helper()
		body, err := r.Encode()
		if err != nil {
			return 0, err
		}
		env, err := usage.DecodeEnvelope(body)
		if err != nil {
			t.Fatalf("decode %s: %v", r.Subject, err)
		}
		return env.V, nil
	}
	coded := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	coded.Code = &usage.CodeDay{ChangesOpened: 1, ReviewsGiven: 2, FindingsReceived: 3}
	if v, err := stamp(coded); err != nil || v != 5 {
		t.Errorf("a seat's day counting its changes and reviews is stamped %d (%v), want 5", v, err)
	}
	if v, err := stamp(seatRecord("node-a", "2026-09-23", "seat-1", "m")); err != nil || v != 1 {
		t.Errorf("a seat's day with no change or review is stamped %d (%v), want the base format's 1", v, err)
	}
	for name, c := range map[string]usage.CodeDay{"its failed checks": {ChangesOpened: 1, ChecksFailed: 2},
		"its ejections": {Ejections: 1}} {
		counted := seatRecord("node-a", "2026-09-23", "seat-1", "m")
		counted.Code = &c
		if v, err := stamp(counted); err != nil || v != 6 {
			t.Errorf("a seat's day counting %s is stamped %d (%v), want 6", name, v, err)
		}
	}
	ledgered := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	ledgered.Ledger = []usage.LedgerRow{{Wake: "work_item:assignee", Disposition: "started", Outcome: "moved", Turns: 1}}
	if v, err := stamp(ledgered); err != nil || v != 7 {
		t.Errorf("a seat's day carrying its turn ledger is stamped %d (%v), want 7", v, err)
	}
	busy := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	busyMS := int64(90_000)
	busy.Turns.BusyMS = &busyMS
	if v, err := stamp(busy); err != nil || v != 8 {
		t.Errorf("a seat's day carrying its busy time is stamped %d (%v), want 8", v, err)
	}
	joined := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	joined.Ledger = []usage.LedgerRow{{Wake: "chat:mention", Disposition: "joined", Turns: 1}}
	if v, err := stamp(joined); err != nil || v != 9 {
		t.Errorf("a seat's day counting a wake that joined a running turn is stamped %d (%v), want 9: a "+
			"build before it has no such disposition and would refuse the record", v, err)
	}
	working := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	workingMS := int64(60_000)
	working.Turns.WorkingMS = &workingMS
	if v, err := stamp(working); err != nil || v != 11 {
		t.Errorf("a seat's day carrying its working time is stamped %d (%v), want 11", v, err)
	}
	gapped := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	gapped.Tokens[0].Gapped = 1
	if v, err := stamp(gapped); err != nil || v != 12 {
		t.Errorf("a seat's day counting a run nobody read whole is stamped %d (%v), want 12", v, err)
	}
	if usage.RecordVersion != 12 {
		t.Errorf("this build reads version %d, want 12", usage.RecordVersion)
	}

	person := usage.Record{RecordEnvelope: usage.RecordEnvelope{Writer: "node-a",
		Subject: usage.Subject{Kind: usage.KindPerson, Node: "node-a", Day: "2026-09-23", Person: "founder"}},
		Tokens: []usage.Tokens{{Phase: "auxiliary", Model: "m", Input: 1, Total: 1, Calls: 1}},
		Code:   &usage.CodeDay{ChangesOpened: 1}}
	zeros := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	zeros.Code = &usage.CodeDay{}
	negative := seatRecord("node-a", "2026-09-23", "seat-1", "m")
	negative.Code = &usage.CodeDay{FindingsReceived: -1}
	for name, bad := range map[string]usage.Record{"a person's": person, "all zeros": zeros,
		"a negative figure": negative} {
		if _, err := bad.Encode(); err == nil {
			t.Errorf("a code day on %s record encoded", name)
		}
	}
}

// A SEAT'S CODE DAY IS ITS HEAD ROW'S, REPLACED WITH IT: applied, a seat's day
// writes its changes opened, reviews given and findings received on the head
// row, which the seat-days read answers; a later record of the day that counts
// none writes zeros rather than keeping the earlier figures; and the join with
// what the fleet holds raises each figure to the larger, as every counter of a
// day joins.
//
// Mutation: leave the columns out of the upsert's update — the later record's
// day still counts the morning's, red; join by the derivation alone — the
// fleet's larger review count is lost, red.
func TestASeatsCodeDayIsAppliedOnItsHeadRow(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	const day = "2026-09-23"
	read := func() usage.CodeDay {
		t.Helper()
		days, err := usage.SeatDays(t.Context(), db.Replicated(), usage.SpendQuery{From: day, To: day})
		if err != nil || len(days) != 1 {
			t.Fatalf("read the seat days: %+v, %v", days, err)
		}
		return days[0].Code
	}
	morning := seatRecord("node-a", day, "seat-1", "m")
	morning.Code = &usage.CodeDay{ChangesOpened: 2, ReviewsGiven: 1, FindingsReceived: 4}
	if err := applyRecord(t.Context(), db, recordAt(t, morning, 1)); err != nil {
		t.Fatalf("apply the morning: %v", err)
	}
	if got := read(); got != *morning.Code {
		t.Fatalf("the seat's day reads %+v, want the morning's %+v", got, *morning.Code)
	}
	applied, held, err := usage.Applied(t.Context(), db.Replicated(), morning.Subject)
	if err != nil || !held || applied.Code == nil || *applied.Code != *morning.Code {
		t.Fatalf("what the fleet holds of the day is %+v (%v, %v), want the morning's code day", applied.Code,
			held, err)
	}

	derived := seatRecord("node-a", day, "seat-1", "m")
	derived.Code = &usage.CodeDay{ChangesOpened: 3}
	if got := usage.Join(derived, applied).Code; got == nil || *got != (usage.CodeDay{ChangesOpened: 3,
		ReviewsGiven: 1, FindingsReceived: 4}) {
		t.Fatalf("the join's code day is %+v, want each figure the larger of the two", got)
	}

	if err := applyRecord(t.Context(), db, recordAt(t, seatRecord("node-a", day, "seat-1", "m"), 2)); err != nil {
		t.Fatalf("apply the afternoon: %v", err)
	}
	if got := read(); got != (usage.CodeDay{}) {
		t.Fatalf("after a record counting none the seat's day reads %+v, want zeros — a record replaces the day",
			got)
	}
}

// THE PUBLISHER CARRIES A SEAT'S CODE DAY, and none for a day with none: the
// store's counts of a seat's changes and reviews become its record's code day.
func TestThePublisherCarriesASeatsCodeDay(t *testing.T) {
	t.Parallel()
	into := openStore(t)
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(nil, nil),
		Store: oneSeatDay{}, Log: &loopback{t: t, into: into, node: "node-a"}, Estate: into.Replicated(),
		NodeID: "node-a", Caught: caught, Generations: unseen,
		Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory, Records: intact("node-a"),
	})
	if err != nil {
		t.Fatal(err)
	}
	recs, err := p.Records("2026-09-23", store.UsageDay{Seats: []store.UsageSeat{
		{AgentID: "seat-1", Code: store.UsageCode{ChangesOpened: 1, FindingsReceived: 2}},
		{AgentID: "seat-2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Code == nil || *recs[0].Code != (usage.CodeDay{ChangesOpened: 1,
		FindingsReceived: 2}) || recs[1].Code != nil {
		t.Fatalf("the records carry %+v and %+v, want seat-1's code day and none for seat-2", recs[0].Code,
			recs[1].Code)
	}
}
