package usage_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// A SEAT'S DAY NAMES THE FIELDS IT CARRIES, AND ONLY WHERE THEY COUNT SOMETHING:
// a day carrying changes and reviews names the code day, so a build that does
// not read it retains the record rather than replacing the day upgraded nodes
// hold with one counting none; one counting failed checks or ejections names
// each beside it; a day with none stays the base format. A code day rides a
// seat's record alone, never below zero, never all zeros (which would hold older
// builds back needlessly).
//
// Mutation: drop a row from versionedFields — the day carrying it leaves its
// name out, red; accept a zero code day (Code: &CodeDay{}), red.
func TestASeatsDayNamesTheFieldsItCarries(t *testing.T) {
	t.Parallel()
	busyMS, workingMS := int64(90_000), int64(60_000)
	for _, tc := range []struct {
		name string
		set  func(*usage.Record)
		want []string
	}{
		{"no change or review", func(*usage.Record) {}, nil},
		{"its changes and reviews", func(r *usage.Record) {
			r.Code = &usage.CodeDay{ChangesOpened: 1, ReviewsGiven: 2, FindingsReceived: 3}
		}, []string{"Record.Code"}},
		{"its failed checks", func(r *usage.Record) {
			r.Code = &usage.CodeDay{ChangesOpened: 1, ChecksFailed: 2}
		}, []string{"Record.Code", "Record.Code.ChecksFailed"}},
		{"its ejections", func(r *usage.Record) {
			r.Code = &usage.CodeDay{Ejections: 1}
		}, []string{"Record.Code", "Record.Code.Ejections"}},
		{"its turn ledger", func(r *usage.Record) {
			r.Ledger = []usage.LedgerRow{{Wake: "work_item:assignee", Disposition: "started",
				Outcome: "moved", Turns: 1}}
		}, []string{"Record.Ledger"}},
		// A build that does not know the disposition would refuse the row.
		{"a wake that joined a running turn", func(r *usage.Record) {
			r.Ledger = []usage.LedgerRow{{Wake: "chat:mention", Disposition: "joined", Turns: 1}}
		}, []string{"LedgerRow.Disposition joined", "Record.Ledger"}},
		{"its busy time", func(r *usage.Record) { r.Turns.BusyMS = &busyMS },
			[]string{"Turns.BusyMS"}},
		{"its working time", func(r *usage.Record) { r.Turns.WorkingMS = &workingMS },
			[]string{"Turns.WorkingMS"}},
		{"a run nobody read whole", func(r *usage.Record) { r.Tokens[0].Gapped = 1 },
			[]string{"Tokens.Gapped"}},
	} {
		day := seatRecord("node-a", "2026-09-23", "seat-1", "m")
		tc.set(&day)
		if got := needsOf(t, day); !slices.Equal(got, tc.want) {
			t.Errorf("a seat's day carrying %s names %q, want %q", tc.name, got, tc.want)
		}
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

// needsOf is the versioned fields r is published naming.
func needsOf(t *testing.T, r usage.Record) []string {
	t.Helper()
	body, err := r.Encode()
	if err != nil {
		t.Fatalf("encode %s: %v", r.Subject, err)
	}
	env, err := usage.DecodeEnvelope(body)
	if err != nil {
		t.Fatalf("decode %s: %v", r.Subject, err)
	}
	return env.Needs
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
	recs, err := p.Records("node-a", "2026-09-23", store.UsageDay{Seats: []store.UsageSeat{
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
