package usage_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/schedule/sqlledger"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// santiago is a company clock far from UTC, so a day cut in UTC and a day cut
// on the company's clock put the same event on different days.
var santiago = func() *time.Location {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		panic(err)
	}
	return loc
}()

// newPublisher is node `node`'s publisher over its own store, publishing
// through a loopback into the replicated estate of `into`, at a fixed clock.
func newPublisher(t *testing.T, node string, own, into *store.DB, now time.Time) (*usage.Publisher, *loopback) {
	t.Helper()
	log := &loopback{t: t, into: into, node: node}
	started(t, own, node, now)
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return now }, nil),
		Store: own, Log: log, Estate: into.Replicated(), NodeID: node, Caught: caught,
		Generations: unseen,
		Zone:        func() *time.Location { return santiago },
		Now:         func() time.Time { return now },
		FireHistory: fireHistory, Records: intact(node),
	})
	if err != nil {
		t.Fatalf("build the publisher: %v", err)
	}
	return p, log
}

// A NODE'S DAY IS DERIVED FROM ITS OWN RECORDS, cut on the company's clock.
//
// Every number here has a reader that renders it: the spend by phase and model,
// the turns and how they ended, the pages a seat leaned on, the schedules that
// fired. Each is asserted against the records it came from, and one event is
// placed where a UTC cut and the company's cut disagree about the day.
func TestANodesDayIsDerivedFromItsOwnRecords(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	// 2026-09-23 in Santiago (UTC-3): 09:00 local is 12:00 UTC.
	local := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, santiago) }
	ev := &events{t: t, db: db}

	// Turn t1: its executor's run collected (the launch's own record, where
	// an executor's spend is), reviewed, sent back once, run again and
	// accepted.
	ev.launch(local(9, 0), "seat-1", "t1", 1000, 200)
	ev.phase(local(9, 1), "seat-1", "t1", "review", "self_iterate", 300, 50)
	ev.launch(local(9, 2), "seat-1", "t1", 800, 100)
	ev.phase(local(9, 3), "seat-1", "t1", "review", "done", 200, 40)
	ev.turn(local(9, 4), "seat-1", "dev", "t1", false, 4*time.Minute, "self_iterate", "done")
	// Turn t2: accepted by its first review — a first pass.
	ev.launch(local(10, 0), "seat-1", "t2", 500, 50)
	ev.phase(local(10, 1), "seat-1", "t2", "review", "done", 100, 20)
	ev.turn(local(10, 2), "seat-1", "dev", "t2", false, 2*time.Minute, "done")
	// Turn t3: failed, never reviewed.
	ev.launch(local(11, 0), "seat-1", "t3", 50, 0)
	ev.turn(local(11, 1), "seat-1", "dev", "t3", true, 30*time.Second)
	// Reads: one search that reached two pages, one page read twice.
	ev.read(local(9, 30), "seat-1", "t1", "search", "deploy rollback", "p-deploy", "p-runbook")
	ev.read(local(9, 40), "seat-1", "t1", "get_page", "", "p-deploy")
	ev.read(local(10, 30), "seat-1", "t2", "get_page", "", "p-deploy")
	// 23:30 local is 02:30 UTC the NEXT day — the company's day, not UTC's.
	ev.launch(local(23, 30), "seat-1", "t4", 7, 3)
	// And a fire, dispatched to dev at 08:00.
	if _, err := sqlledger.New(db.SQL()).Claim(t.Context(), schedule.Run{
		FireKey: schedule.FireKey{Scope: "role", ScopeID: "Dev",
			ScheduleName: "standup", FireLabel: "20260923T0800Z", TargetHandle: "dev"},
		ScheduledAt: local(8, 0), FiredAt: fleettime.StoredStarted(local(8, 0)),
		Outcome: schedule.OutcomeFired, TraceID: "trace-standup",
	}); err != nil {
		t.Fatalf("record a fire: %v", err)
	}

	p, _ := newPublisher(t, "node-a", db, db, local(23, 50))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	rows, err := usage.Spend(t.Context(), db.Replicated(), usage.SpendQuery{From: "2026-09-23", To: "2026-09-23"})
	if err != nil {
		t.Fatal(err)
	}
	var in, out, cache, calls int64
	for _, r := range rows {
		if r.Node != "node-a" || r.AgentID != "seat-1" || r.Handle != "dev" {
			t.Errorf("a spend row names node %q seat %q handle %q", r.Node, r.AgentID, r.Handle)
		}
		in, out, cache, calls = in+r.Input, out+r.Output, cache+r.CacheRead, calls+r.Calls
	}
	if in != 2957 || out != 463 || calls != 8 {
		t.Errorf("the day's spend is %d in / %d out over %d calls, want 2957 / 463 "+
			"over 8 — including the 23:30 phase, which is this day on the "+
			"company's clock and the next one in UTC", in, out, calls)
	}
	// Every phase's cache read is half its input, rounded down per phase.
	if cache != 1478 {
		t.Errorf("the day's cache read is %d, want 1478 — the promoted column, "+
			"never an addition to the input", cache)
	}

	d := dump(t, db)
	if len(d["usage_turns"]) != 1 {
		t.Fatalf("head rows: %v", d["usage_turns"])
	}
	head := d["usage_turns"][0]
	for _, want := range []string{"turns=3", "failed=1", "reviewed=2", "first_pass=1", "sent_back=1", "handle=dev"} {
		if !contains(head, want) {
			t.Errorf("the head row %q does not carry %s", head, want)
		}
	}
	if got := len(d["usage_reads"]); got != 3 {
		t.Errorf("the reads fold to %d (page, via) rows, want 3: %v", got, d["usage_reads"])
	}
	var deploySearch, deployGet string
	for _, r := range d["usage_reads"] {
		switch {
		case contains(r, "page_id=p-deploy") && contains(r, "via=search"):
			deploySearch = r
		case contains(r, "page_id=p-deploy") && contains(r, "via=get_page"):
			deployGet = r
		}
	}
	if !contains(deployGet, "reads=2") || !contains(deployGet, "last_turn_id=t2") {
		t.Errorf("p-deploy by get_page is %q — two reads, the newest in t2", deployGet)
	}
	if !contains(deploySearch, "last_query=deploy rollback") {
		t.Errorf("p-deploy by search is %q — it carries the search's query", deploySearch)
	}
	if fires := d["usage_schedule_runs"]; len(fires) != 1 ||
		!contains(fires[0], "name=standup") || !contains(fires[0], "target=dev") ||
		!contains(fires[0], "outcome=fired") || !contains(fires[0], "trace_id=trace-standup") {
		t.Errorf("the fires are %v", fires)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// A SEAT THE CHART NO LONGER HOLDS KEEPS ITS NAME WHEN ITS DAY IS DERIVED AGAIN.
//
// A seat's handle is the chart's while the chart holds it and otherwise the
// day's own rows' — and spend rows carry none, so a removed seat whose day is
// spend alone derives no name. Derived again, the join would take the
// derivation's EMPTY handle as the newer label and every node's history of the
// day would lose the name a reader falls back on. A handle never changes, so
// the fleet's is kept, and a carried label is not said short.
//
// Mutation: take an empty handle as the derivation's in the join, and the day
// names nobody; or decide shortness against the derivation as derived, and the
// re-derivation is logged as `usage_rederive_short`.
func TestARemovedSeatKeepsItsNameWhenItsDayIsDerivedAgain(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	noon := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	// Spend alone: no ended turn and no read, so no row of the day names
	// the seat.
	ev.phase(noon.Add(-2*time.Hour), "seat-1", "t-a", "execute", "", 100, 1)
	var charted atomic.Bool
	charted.Store(true)
	p, lines := publisherWith(t, own, nil, &clock{t: noon},
		&loopback{t: t, into: own, node: "node-a"}, publisherOptions{
			handle: func(agentID string) (string, bool) {
				if agentID == "seat-1" && charted.Load() {
					return "alice", true
				}
				return "", false
			},
		})
	subject := usage.Subject{Kind: usage.KindSeat, Node: "node-a", Day: "2026-09-23", Seat: "seat-1"}
	named := func(when string) usage.Record {
		t.Helper()
		rec, ok, err := usage.Applied(t.Context(), own.Replicated(), subject)
		if err != nil || !ok {
			t.Fatalf("%s: read the seat's day: ok=%v err=%v", when, ok, err)
		}
		return rec
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec := named("in the chart"); rec.Handle != "alice" || rec.Role != "Dev" {
		t.Fatalf("the premise: the day was published naming %q/%q", rec.Handle, rec.Role)
	}

	// THE SEAT LEAVES THE CHART, and its day grows: derived again, it names
	// nobody.
	charted.Store(false)
	ev.phase(noon.Add(-time.Hour), "seat-1", "t-b", "execute", "", 50, 1)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec := named("out of the chart")
	if rec.Handle != "alice" || rec.Role != "Dev" {
		t.Errorf("the day derived again after the seat left the chart names %q/%q, want "+
			"alice/Dev — the derivation states no name, and a handle never changes",
			rec.Handle, rec.Role)
	}
	var input int64
	for _, c := range rec.Tokens {
		input += c.Input
	}
	if input != 150 {
		t.Errorf("the day holds %d input tokens, want 150 — the new row published", input)
	}
	if got := lines.said("usage_rederive_short"); got != 0 {
		t.Errorf("a name carried from the fleet's record was said short %d time(s), "+
			"want never — no row of this node's was lost", got)
	}
}

// A REPUBLISHED DAY WRITES BYTE-IDENTICAL ROWS, AND AN UNCHANGED ONE PUBLISHES
// NOTHING.
//
// Two halves of one property. A process that restarts republishes today and
// yesterday in full, and every peer applies it — so a derivation that is not a
// pure function of the node's records would move every peer's rows on every
// restart. And a tick that finds the day unchanged must cost the stream
// nothing, or a quiet company writes a record per seat every fifteen seconds.
func TestARepublishedDayWritesByteIdenticalRows(t *testing.T) {
	t.Parallel()
	own, peer := openStore(t), openStore(t)
	at := time.Date(2026, 9, 23, 15, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	ev.phase(at.Add(-2*time.Hour), "seat-1", "t1", "execute", "", 400, 40)
	ev.phase(at.Add(-2*time.Hour+time.Minute), "seat-1", "t1", "review", "done", 100, 10)
	ev.turn(at.Add(-2*time.Hour+2*time.Minute), "seat-1", "dev", "t1", false, 3*time.Minute, "done")
	ev.read(at.Add(-time.Hour), "seat-1", "t1", "search", "q", "p-1", "p-2")

	first, log := newPublisher(t, "node-a", own, peer, at)
	if err := first.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := log.sent()
	if sent == 0 {
		t.Fatal("the first flush published nothing")
	}
	before := dump(t, peer)

	if err := first.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if log.sent() != sent {
		t.Fatalf("a flush over an unchanged day published %d more record(s)",
			log.sent()-sent)
	}

	// A FRESH PROCESS — a restart — republishes everything it derives.
	restarted, log2 := newPublisher(t, "node-a", own, peer, at)
	if err := restarted.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if log2.sent() == 0 {
		t.Fatal("a restarted node republished nothing, so a day whose last flush " +
			"was lost across the restart would never reach the fleet")
	}
	// But for the edition of the file each went out under, which only rises.
	unstamped := func(body []byte) (string, int64) {
		t.Helper()
		rec, err := usage.Decode(body)
		if err != nil {
			t.Fatal(err)
		}
		edition := rec.FileEdition
		rec.FileEdition = 0
		plain, err := rec.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return string(plain), edition
	}
	for i, body := range log2.payloads {
		was, wasEdition := unstamped(log.payloads[i])
		is, edition := unstamped(body)
		if is != was || edition <= wasEdition {
			t.Errorf("record %d republished as different bytes, or under no higher an edition than %d (%d):\n%s\n%s",
				i, wasEdition, edition, was, is)
		}
	}
	after := dump(t, peer)
	for _, table := range sortedKeys(before) {
		if !slices.Equal(before[table], after[table]) {
			t.Errorf("%s moved on a republish of the same day:\nbefore %v\nafter  %v",
				table, before[table], after[table])
		}
	}
}

// A BOOT AFTER MIDNIGHT REPUBLISHES YESTERDAY.
//
// A node that stopped at 23:59:50 lost whatever its last tick would have sent.
// When it comes back the day it was in is YESTERDAY, and a publisher that
// looked only at today would leave that day short on every node for good.
func TestABootAfterMidnightRepublishesYesterday(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	late := time.Date(2026, 9, 23, 23, 59, 50, 0, santiago)
	ev := &events{t: t, db: own}
	ev.phase(late, "seat-1", "t9", "execute", "", 123, 4)

	booted, _ := newPublisher(t, "node-a", own, own,
		time.Date(2026, 9, 24, 0, 0, 30, 0, santiago))
	if err := booted.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := usage.Spend(t.Context(), own.Replicated(), usage.SpendQuery{From: "2026-09-23", To: "2026-09-24"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Day != "2026-09-23" || rows[0].Input != 123 {
		t.Fatalf("a node booted half a minute past midnight holds %+v for the day "+
			"it stopped in", rows)
	}
}

// AN UNRESOLVED PUBLISH IS SENT AGAIN.
//
// An unknown outcome means the broker never said. Counted as sent, a day's last
// change — the one that happened right before nothing else did, which is the
// end of every day — would never be retried and every peer would hold the day
// short.
func TestAnUnresolvedPublishIsSentAgain(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	(&events{t: t, db: own}).phase(at.Add(-time.Minute), "seat-1", "t1", "execute", "", 10, 1)

	p, log := newPublisher(t, "node-a", own, own, at)
	log.unresolved = 1
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	seat := log.sentOf(usage.KindSeat)
	if len(seat) != 2 || log.sent() != 3 {
		t.Fatalf("an unresolved publish followed by a quiet tick sent %d record(s) of the seat and %d "+
			"in all, want the retry and the day's meters once", len(seat), log.sent())
	}
	if seat[0].OpID != seat[1].OpID {
		t.Fatalf("the retry carries op id %s and the first attempt %s — the same "+
			"content must be the same operation, or the broker cannot collapse a "+
			"copy that did land", seat[1].OpID, seat[0].OpID)
	}
	rows, err := usage.Spend(t.Context(), own.Replicated(), usage.SpendQuery{From: "2026-09-23", To: "2026-09-23"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("after the retry the day holds %v (%v)", rows, err)
	}
}

// THE READS CAP COUNTS WHAT IT DROPPED.
//
// A seat that searched all day reaches more pages than one record should carry,
// so the writer keeps the most-read and says how many it left out. A cap that
// dropped silently would make "no reads of this page" and "too many reads to
// list" the same answer.
func TestTheReadsCapCountsWhatItDropped(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	at := time.Date(2026, 9, 23, 18, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	total := usage.ReadsPerSeatDay + 44
	for i := range total {
		ev.read(at.Add(-time.Duration(total-i)*time.Second), "seat-1", "t1", "get_page", "",
			fmt.Sprintf("p-%04d", i))
	}
	// The favourite: read three more times, so it is the most-read and must
	// survive the cap whatever its key sorts as.
	for range 3 {
		ev.read(at.Add(-time.Second/2), "seat-1", "t1", "get_page", "", "p-0000")
	}

	p, _ := newPublisher(t, "node-a", own, own, at)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := dump(t, own)
	if got := len(d["usage_reads"]); got != usage.ReadsPerSeatDay {
		t.Fatalf("the seat-day holds %d read rows, want the cap %d", got, usage.ReadsPerSeatDay)
	}
	if !contains(d["usage_turns"][0], "reads_elided=44") {
		t.Fatalf("the head row %q does not count the 44 it dropped", d["usage_turns"][0])
	}
	if !slices.ContainsFunc(d["usage_reads"], func(r string) bool {
		return contains(r, "page_id=p-0000 ") && contains(r, "reads=4")
	}) {
		t.Fatal("the most-read page did not survive the cap")
	}
}

// refusalLines counts a publisher's `usage_publish_refused` lines.
type refusalLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *refusalLines) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

// text is every line written so far.
func (r *refusalLines) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func (r *refusalLines) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Count(r.buf.String(), "msg=usage_publish_refused")
}

// newLoggedPublisher is [newPublisher] with its log lines kept for counting.
func newLoggedPublisher(t *testing.T, node string, own, into *store.DB, now time.Time) (
	*usage.Publisher, *loopback, *refusalLines) {

	t.Helper()
	lines := &refusalLines{}
	log := &loopback{t: t, into: into, node: node}
	started(t, own, node, now)
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return now }, nil),
		Store: own, Log: log, Estate: into.Replicated(), NodeID: node, Caught: caught,
		Generations: unseen,
		Zone:        func() *time.Location { return santiago },
		Now:         func() time.Time { return now },
		Logger:      slog.New(slog.NewTextHandler(lines, nil)),
		FireHistory: fireHistory, Records: intact(node),
	})
	if err != nil {
		t.Fatalf("build the publisher: %v", err)
	}
	return p, log, lines
}

// A REFUSAL NO RETRY CHANGES IS SAID ONCE, AND THE OBJECT WAITS FOR NEW CONTENT.
//
// A record larger than the log takes is the same record on every tick that
// re-derives the same day, so sending it again every fifteen seconds puts the
// same refused append and the same warning on the log for as long as the day
// lasts. Skipped until its content changes, the object is sent again exactly
// when there is a different record to try — and the flush that met the refusal
// still answers it, so a caller is not told the day landed.
func TestARefusalNoRetryChangesIsSaidOnce(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	ev.phase(at.Add(-time.Hour), "seat-1", "t1", "execute", "", 10, 1)

	p, log, lines := newLoggedPublisher(t, "node-a", own, own, at)
	log.refuse = func(bool) error {
		return &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge}
	}
	err := p.Flush(t.Context())
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonRecordTooLarge {
		t.Fatalf("the flush that met the refusal answered %v, want the %s refusal",
			err, statelog.ReasonRecordTooLarge)
	}
	// TWO OBJECTS, the seat's day and the day's meters, each refused and said.
	if log.sent() != 2 || lines.count() != 2 {
		t.Fatalf("the first flush sent %d record(s) and logged %d refusal(s), want 2 and 2",
			log.sent(), lines.count())
	}

	// THE SAME DAY, UNCHANGED: nothing is sent and nothing is said.
	for range 3 {
		if err := p.Flush(t.Context()); err != nil {
			t.Fatalf("a flush over an unchanged, refused day answered %v", err)
		}
	}
	if log.sent() != 2 || lines.count() != 2 {
		t.Fatalf("three quiet ticks after the refusal sent %d record(s) and logged %d "+
			"refusal(s) in all, want 2 and 2: a refusal no retry changes was retried",
			log.sent(), lines.count())
	}

	// NEW CONTENT IS A NEW RECORD, and that one is tried.
	ev.phase(at.Add(-time.Minute), "seat-1", "t2", "execute", "", 20, 2)
	_ = p.Flush(t.Context())
	if log.sent() != 4 || lines.count() != 4 {
		t.Fatalf("a change to the refused objects sent %d record(s) and logged %d "+
			"refusal(s) in all, want 4 and 4", log.sent(), lines.count())
	}
}

// A FULL LOG'S SKIPS GO BACK IN LINE ONLY WHEN A NEW SUBJECT LANDS.
//
// A full compacted log still takes a record that REPLACES its subject's last
// one, so a busy seat's next change lands while a seat new to the day is
// refused — and reopening the skips on that would retry every refused object on
// every tick of a log that is still full. What proves room is a subject the log
// did not hold landing; then the day is derived again, and the object nothing
// will ever change again — yesterday's last value, say — reaches the fleet
// without waiting for a restart.
func TestAFullLogsSkipsReopenOnlyWhenANewSubjectLands(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	ev.phase(at.Add(-3*time.Hour), "seat-1", "t1", "execute", "", 10, 1)

	p, log, lines := newLoggedPublisher(t, "node-a", own, own, at)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush seat-1 onto a log with room: %v", err)
	}

	// THE LOG FILLS: a new subject is refused, a replacement still lands.
	full := true
	log.refuse = func(fresh bool) error {
		if full && fresh {
			return &statelog.Unavailable{Reason: statelog.ReasonLogFull}
		}
		return nil
	}
	ev.phase(at.Add(-2*time.Hour), "seat-2", "t2", "execute", "", 20, 2)
	if err := p.Flush(t.Context()); err == nil {
		t.Fatal("a flush whose new seat met a full log answered no refusal")
	}
	sent := log.sent()
	ev.phase(at.Add(-time.Hour), "seat-1", "t3", "execute", "", 30, 3)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("a flush whose one change replaced its subject answered %v", err)
	}
	if got := log.sent() - sent; got != 2 || lines.count() != 1 {
		t.Fatalf("a replacement landing on a full log sent %d record(s) and the "+
			"refusals logged are %d — it is not proof of room, so the refused seat "+
			"must not be tried again (want seat-1's and the day's meters, and 1)", got, lines.count())
	}

	// ROOM AGAIN: a seat new to the log lands, and the next tick derives the
	// day again and sends the seat that was skipped for the full log.
	full = false
	ev.phase(at.Add(-30*time.Minute), "seat-3", "t4", "execute", "", 40, 4)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush seat-3 onto a log with room again: %v", err)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("the tick after a new subject landed answered %v", err)
	}
	rows, err := usage.Spend(t.Context(), own.Replicated(), usage.SpendQuery{From: "2026-09-23", To: "2026-09-23"})
	if err != nil {
		t.Fatal(err)
	}
	seats := map[string]bool{}
	for _, r := range rows {
		seats[r.AgentID] = true
	}
	if !seats["seat-2"] {
		t.Fatalf("after the log had room again the day holds %v — the seat skipped "+
			"for the full log, whose content never changed, never reached the fleet", rows)
	}
}

// THE TICK'S TODAY IS THE BUDGET'S DAY: the tick finds today at the instant
// coord.WindowsAt cuts a budget day from, on the same clock, so a node never
// publishes as today a day its meter is not charging. A node whose own clock
// still reads 23:59:55 when the fleet's is past midnight publishes the new
// day; one 10 s ahead does not yet; and one whose measure is looser than
// fleettime.WindowClockErr cuts both on its own clock.
func TestTheTicksTodayIsTheBudgetsDay(t *testing.T) {
	t.Parallel()
	before := time.Date(2026, 9, 23, 23, 59, 55, 0, santiago)
	measured := func(raw time.Time, offset, err time.Duration) fleettime.Clock {
		return fleettime.New(func() time.Time { return raw },
			func() (time.Duration, time.Duration, bool) { return offset, err, true })
	}
	for _, tc := range []struct {
		name  string
		raw   time.Time
		fleet fleettime.Clock
		want  string
	}{
		{"own clock 10 s behind the fleet's past midnight", before,
			measured(before, -10*time.Second, time.Second), "2026-09-24"},
		{"own clock 10 s ahead of the fleet's before midnight", before.Add(10 * time.Second),
			measured(before.Add(10*time.Second), 10*time.Second, time.Second), "2026-09-23"},
		{"a measure looser than the window's error", before,
			measured(before, -10*time.Second, 30*time.Second), "2026-09-23"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := coord.WindowsAt(tc.fleet, santiago)[0].Label; got != tc.want {
				t.Fatalf("the budget's day is %s, want %s", got, tc.want)
			}
			db := openStore(t)
			(&events{t: t, db: db}).launch(before.Add(15*time.Second), "seat-1", "t1", 7, 3)
			started(t, db, "node-a", tc.raw)
			p, err := usage.NewPublisher(usage.PublisherDeps{
				Fleet: tc.fleet,
				Store: db, Log: &loopback{t: t, into: db, node: "node-a"}, Estate: db.Replicated(),
				NodeID: "node-a", Caught: caught, Generations: unseen,
				Zone:        func() *time.Location { return santiago },
				Now:         func() time.Time { return tc.raw },
				FireHistory: fireHistory, Records: intact("node-a"),
			})
			if err != nil {
				t.Fatalf("build the publisher: %v", err)
			}
			if err := p.Flush(t.Context()); err != nil {
				t.Fatalf("flush: %v", err)
			}
			rows, err := usage.Spend(t.Context(), db.Replicated(),
				usage.SpendQuery{From: "2026-09-24", To: "2026-09-24"})
			if err != nil {
				t.Fatal(err)
			}
			if published := len(rows) > 0; published != (tc.want == "2026-09-24") {
				t.Errorf("the tick published 24 September: %v, while the budget's day is %s: "+
					"the tick cut today at another instant than coord.WindowsAt", published, tc.want)
			}
		})
	}
}

// A SEAT'S DAY COUNTS ITS LAUNCHES NOT READ WHOLE: each launch record whose
// spend is unknown or cut counts once in its cell, so a period summing the
// cells reads its tokens as the lower bound they are; a launch read whole
// counts none.
//
// Mutation: drop the count from the derived day, the record or the applied
// row, and this goes red.
func TestASeatsDayCountsItsLaunchesNotReadWhole(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	local := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, santiago) }
	ev := &events{t: t, db: db}
	ev.launch(local(9, 0), "seat-1", "t1", 1000, 200)
	for i, gap := range []string{"unknown", "cut"} {
		ev.add("executor_collected", local(10, i), "seat-1", "Dev", map[string]any{
			"agent_id": "seat-1", "role": "Dev", "turn_id": "t2", "iteration": 1,
			"launch_id": fmt.Sprintf("job-gap-%d", i), "model": "m-1", "provider_key": "primary",
			"input_tokens": i * 100, "output_tokens": i * 10, "total_tokens": i * 110,
			"spend_gap": gap, "spend_gap_why": "box lost before it was read",
		})
	}
	p, _ := newPublisher(t, "node-a", db, db, local(23, 50))
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	rows, err := usage.Spend(t.Context(), db.Replicated(), usage.SpendQuery{From: "2026-09-23", To: "2026-09-23"})
	if err != nil {
		t.Fatal(err)
	}
	var in, gapped int64
	for _, r := range rows {
		in, gapped = in+r.Input, gapped+r.Gapped
	}
	if in != 1100 || gapped != 2 {
		t.Errorf("the day reads %d input with %d launches not read whole, want 1100 with 2", in, gapped)
	}
}
