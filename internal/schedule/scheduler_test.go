package schedule

// Behavioural tests for the tick loop — the scheduler's cases, including the
// ones only Go's shape makes reachable.
//
// Internal (package schedule) rather than black-box for exactly one reason:
// the loop is driven by seeding how far its schedules are settled, which there is
// no honest way to reach from outside: an exported seeder would be test-only API
// in production code, and sleeping through a real window would make every case
// here slow and flaky.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// --- fakes ----------------------------------------------------------------

// fakeQueue records every publish and can refuse a named topic.
type fakeQueue struct {
	mu        sync.Mutex
	published []published
	refuse    map[string]error
	// deaf loses the answer of every publish, each of which lands.
	deaf bool
}

type published struct {
	topic string
	ev    *events.Event
}

func newQueue() *fakeQueue { return &fakeQueue{refuse: map[string]error{}} }

func (q *fakeQueue) Publish(_ context.Context, topic string, ev *events.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err, refused := q.refuse[topic]; refused {
		return err
	}
	q.published = append(q.published, published{topic: topic, ev: ev})
	if q.deaf {
		return errSilent
	}
	return nil
}

// inboxTasks is every TaskAssigned that reached a seat's inbox.
func (q *fakeQueue) inboxTasks() []published {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []published
	for _, p := range q.published {
		if _, ok := events.DataAs[*types.TaskAssigned](p.ev); ok && strings.HasSuffix(p.topic, ".inbox") {
			out = append(out, p)
		}
	}
	return out
}

func (q *fakeQueue) inboxTopics() []string {
	var out []string
	for _, p := range q.inboxTasks() {
		out = append(out, p.topic)
	}
	return out
}

func (q *fakeQueue) lifecycleEvents() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, p := range q.published {
		if _, ok := events.DataAs[*types.ScheduledTaskFired](p.ev); ok {
			n++
		}
	}
	return n
}

// countingLedger wraps a ledger and counts the claims and minute reads that
// reached it, so a case can assert that a gated tick did not merely fail to
// publish but never reached the store at all.
type countingLedger struct {
	inner   *MemoryLedger
	mu      sync.Mutex
	claims  int
	reads   int
	err     error
	readErr error
}

func newCountingLedger() *countingLedger { return &countingLedger{inner: NewMemoryLedger()} }

func (c *countingLedger) Claim(ctx context.Context, run Run) (bool, error) {
	c.mu.Lock()
	c.claims++
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return false, err
	}
	return c.inner.Claim(ctx, run)
}

func (c *countingLedger) Record(ctx context.Context, run Run) error { return c.inner.Record(ctx, run) }

func (c *countingLedger) Finish(ctx context.Context, run Run) error { return c.inner.Finish(ctx, run) }

func (c *countingLedger) MinuteClaims(ctx context.Context, minute FireMinute) ([]Run, error) {
	c.mu.Lock()
	c.reads++
	err := c.readErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.inner.MinuteClaims(ctx, minute)
}

func (c *countingLedger) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.claims
}

func (c *countingLedger) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func (c *countingLedger) rows(t *testing.T) []Run {
	t.Helper()
	return c.inner.Rows()
}

// --- fixtures -------------------------------------------------------------

// at is a fixed Monday (2026-06-08) so weekday-restricted crons are stable.
func tickAt(h, m, s int) time.Time {
	return time.Date(2026, time.June, 8, h, m, s, 0, time.UTC)
}

func roleOrg(schedules ...org.Schedule) *org.Organization {
	if len(schedules) == 0 {
		schedules = []org.Schedule{{Name: "smoke", Cron: "0 9 * * *", Task: "run smoke tests"}}
	}
	return &org.Organization{
		Name: "Acme",
		Roles: []*org.Role{
			{Name: "QA Engineer", DeclaredHandle: "qa", Schedules: schedules},
		},
	}
}

func unitOrg(target org.ScheduleTarget) *org.Organization {
	return &org.Organization{
		Name: "Acme",
		Units: []*org.Unit{{
			Name: "Quality",
			Type: org.UnitTypeTeam,
			Lead: "qa-lead",
			Roles: []*org.Role{
				{Name: "QA Lead", DeclaredHandle: "qa-lead"},
				{Name: "QA Dev", DeclaredHandle: "qa-dev"},
			},
			Schedules: []org.Schedule{{
				Name: "standup", Cron: "0 9 * * *", Task: "standup", Target: target,
			}},
		}},
	}
}

// harness is a scheduler with the fakes it was built from.
type harness struct {
	t      *testing.T
	s      *Scheduler
	q      *fakeQueue
	ledger *countingLedger
	marks  *fakeMarks
	org    *org.Organization
	opts   Options
	mu     sync.Mutex
}

// testClaimRetention is the memory every harness ledger is said to have: the
// fleet's week, so a case sits where the engine does.
const testClaimRetention = 7 * 24 * time.Hour

func build(t *testing.T, o *org.Organization, apply ...func(*Options)) *harness {
	t.Helper()
	h := &harness{t: t, q: newQueue(), ledger: newCountingLedger(), marks: &fakeMarks{}, org: o}
	opts := Options{
		Publisher:      h.q,
		Fleet:          fleettime.New(nil, nil),
		Org:            h.currentOrg,
		Ledger:         h.ledger,
		Marks:          h.marks,
		ClaimRetention: testClaimRetention,
	}
	for _, fn := range apply {
		fn(&opts)
	}
	h.opts = opts
	h.marks, _ = opts.Marks.(*fakeMarks)
	h.restart()
	return h
}

// restart replaces the scheduler with a fresh one over the same ledger, queue
// company and mark, the way a process restart does.
func (h *harness) restart() {
	h.t.Helper()
	s, err := New(h.opts)
	if err != nil {
		h.t.Fatalf("New: %v", err)
	}
	h.s = s
}

func (h *harness) currentOrg() *org.Organization {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.org
}

// reload swaps the company, the way engine.reload_config does.
func (h *harness) reload(o *org.Organization) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.org = o
}

// seed pretends the schedules the company declares now are settled up to t, by a
// tick of this scheduler or by the duty's last holder: which of them the next
// tick finds is its own to work out. Without it a case is a company's first
// tick, which judges nothing from before itself.
func (h *harness) seed(t time.Time) {
	h.t.Helper()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.s.lastTick, h.s.standings = t, nil
	h.settled(t.Add(-h.s.jitter), h.s.judge(h.t.Context(), h.currentOrg(), h.s.companyZone(), Entries(h.currentOrg())))
}

// downSince is a scheduler that starts now, over schedules its predecessor had
// settled up to t.
func (h *harness) downSince(t time.Time) {
	h.t.Helper()
	h.seed(t)
	h.restart()
}

// settled writes the mark a holder that knew schedules left at through.
func (h *harness) settled(through time.Time, schedules []judged) {
	h.t.Helper()
	h.marks.put(coord.FireMark{Through: through, Schedules: named(slices.Clone(schedules))})
}

// fakeMarks is the store the mark is kept in, which a case can have fail. Its
// own and not the memory twin, which holds a mark to the wall clock: a case's
// clock is its own.
type fakeMarks struct {
	mu            sync.Mutex
	mark          coord.FireMark
	revision      uint64
	unread, stuck error
	moves         int
}

func (m *fakeMarks) put(mark coord.FireMark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revision++
	m.mark, m.mark.Revision = mark, m.revision
}

// through is how far the schedules are settled, as the next holder reads it.
func (m *fakeMarks) through() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mark.Through
}

func (m *fakeMarks) FireMark(context.Context) (coord.FireMark, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unread != nil {
		return coord.FireMark{}, m.unread
	}
	return m.mark, nil
}

func (m *fakeMarks) MoveFireMark(_ context.Context, next coord.FireMark) (uint64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.stuck != nil:
		return 0, false, m.stuck
	case next.Revision != m.mark.Revision:
		return 0, false, nil
	}
	m.moves++
	m.revision++
	m.mark, m.mark.Revision = next, m.revision
	return m.revision, true, nil
}

func (h *harness) lastTick() time.Time {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.lastTick
}

// minuteOf is the time of day a tick's fire is named by, in UTC.
func minuteOf(r Run) string { return strings.TrimSuffix(r.FireLabel[9:], "Z") }

// history is what became of each fire, by the UTC minute it was due.
func (h *harness) history() string {
	h.t.Helper()
	var out []string
	for _, row := range h.ledger.rows(h.t) {
		word := strings.Replace(string(row.Outcome), "skipped_catchup", "missed", 1)
		if row.Outcome == OutcomeSkippedCatchup && row.TargetHandle != "" {
			word += " by " + row.TargetHandle
		}
		out = append(out, minuteOf(row)+" "+word)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// waiting is how many fires to send, and stretches of missed ones, are not settled.
func (h *harness) waiting() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return len(h.s.waiting) + len(h.s.missed)
}

func (h *harness) tick(now time.Time) int {
	h.t.Helper()
	return h.s.Tick(h.t.Context(), now)
}

// --- construction ---------------------------------------------------------

func TestNewRefusesAnUnusableWiring(t *testing.T) {
	t.Parallel()
	ok := Options{Publisher: newQueue(), Org: func() *org.Organization { return nil }, Ledger: NewMemoryLedger(),
		Marks: &fakeMarks{}, ClaimRetention: testClaimRetention, Fleet: fleettime.New(nil, nil)}
	for _, tc := range []struct {
		name string
		opts Options
		want error
	}{
		{"no publisher", func() Options { o := ok; o.Publisher = nil; return o }(), ErrNoPublisher},
		{"no org", func() Options { o := ok; o.Org = nil; return o }(), ErrNoOrg},
		// Not defaulted to the memory twin. A process-local claim is
		// indistinguishable from a correct one until there are two nodes,
		// and then every company gets two standups.
		{"no ledger", func() Options { o := ok; o.Ledger = nil; return o }(), ErrNoLedger},
		{"no marks", func() Options { o := ok; o.Marks = nil; return o }(), ErrNoMarks},
		// No default either. A guessed retention longer than the ledger's
		// real one has a restart judge a fire the ledger forgot, and record
		// as missed a fire that ran.
		{"no claim retention", func() Options { o := ok; o.ClaimRetention = 0; return o }(), ErrNoClaimRetention},
		{"a negative claim retention", func() Options { o := ok; o.ClaimRetention = -time.Hour; return o }(), ErrNoClaimRetention},
		// No default: a fire stamped on this node's own clock reads settled
		// early on every node its clock trails.
		{"no fleet time", func() Options { o := ok; o.Fleet = fleettime.Clock{}; return o }(), ErrNoFleetTime},
		{"a tick at minute granularity", func() Options { o := ok; o.Tick = time.Minute; return o }(), ErrTickTooLong},
		{"a tick above minute granularity", func() Options { o := ok; o.Tick = 5 * time.Minute; return o }(), ErrTickTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tc.opts); !errors.Is(err, tc.want) {
				t.Fatalf("New = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	if h.s.tick != DefaultTick {
		t.Errorf("tick = %v, want %v", h.s.tick, DefaultTick)
	}
	// No clock is the default company's, which is UTC.
	if zone := h.s.companyZone(); zone != time.UTC {
		t.Errorf("a scheduler built with no clock fires on %v, want UTC", zone)
	}
	if h.s.catchupMin != DefaultCatchupMin || h.s.catchupMax != DefaultCatchupMax {
		t.Errorf("catchup = [%v, %v], want [%v, %v]",
			h.s.catchupMin, h.s.catchupMax, DefaultCatchupMin, DefaultCatchupMax)
	}
	if h.s.RetentionFloor() != DefaultCatchupMax {
		t.Errorf("RetentionFloor = %v, want the catchup ceiling %v — a ledger row a tick could "+
			"still evaluate must survive the sweep", h.s.RetentionFloor(), DefaultCatchupMax)
	}
}

func TestAnInvertedCatchupWindowCollapsesToItsFloor(t *testing.T) {
	t.Parallel()
	// A max below the min is a config nobody meant. Taking the min is the
	// conservative reading: it can only SHORTEN the window a missed fire is
	// replayed in, never lengthen it.
	h := build(t, roleOrg(), func(o *Options) {
		o.CatchupMin = time.Hour
		o.CatchupMax = time.Minute
	})
	if h.s.catchupMax != time.Hour {
		t.Fatalf("catchupMax = %v, want it raised to the min (%v)", h.s.catchupMax, time.Hour)
	}
}

// A CEILING UNDER THE TICK STOPS NO ORDINARY FIRE: a tick finds each one up to an
// interval late, and one that had to wait for a tick or two is not a missed one.
// Mutation: judge a fire by the setting alone, and none of these runs.
func TestACeilingUnderTheTickStopsNoOrdinaryFire(t *testing.T) {
	t.Parallel()
	boxes := refuseMailboxes("qa")
	short := func(o *Options) { o.Tick, o.CatchupMin, o.CatchupMax = 50*time.Second, time.Second, time.Second }
	h := build(t, roleOrg(), short, func(o *Options) { o.Mailboxes = boxes })
	h.seed(tickAt(8, 59, 50))
	h.tick(tickAt(9, 0, 40))
	boxes.admit()
	if got := h.tick(tickAt(9, 1, 30)); got != 1 {
		t.Fatalf("a fire found 40s late that waited one tick more: Tick = %d, want 1", got)
	}
	if got := h.s.RetentionFloor(); got != DutyTTL(50*time.Second)+50*time.Second {
		t.Fatalf("RetentionFloor = %v, want how late a fire may still be sent", got)
	}
	late := build(t, roleOrg(), short)
	late.seed(tickAt(8, 59, 50))
	if got := late.tick(tickAt(9, 3, 21)); got != 0 || late.ledger.rows(t)[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("a fire later than a handover: Tick = %d with %v, want it recorded as missed", got, late.ledger.rows(t))
	}
}

// --- role schedule --------------------------------------------------------

func TestARoleScheduleFiresToItsOwnInbox(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d fires, want 1", got)
	}

	tasks := h.q.inboxTasks()
	if len(tasks) != 1 {
		t.Fatalf("inbox tasks = %d, want 1", len(tasks))
	}
	if tasks[0].topic != seatInbox("qa") {
		t.Fatalf("topic = %q, want the seat's inbox", tasks[0].topic)
	}
	// THE TYPED PAYLOAD, not the envelope's free-form bag. The fire's task
	// text used to travel as Payload["task_description"] and nothing read it
	// back, so the seat was woken with the event's type name and the
	// founder-authored task never reached a model. Asserting the typed field
	// is what keeps that from returning: this is the value
	// [types.TaskAssigned.Brief] renders into the turn's ask.
	fired, ok := events.DataAs[*types.TaskAssigned](tasks[0].ev)
	if !ok {
		t.Fatalf("the fire does not carry a typed TaskAssigned payload")
	}
	for field, got := range map[string]any{
		"Description": fired.Description,
		"Schedule":    fired.Schedule,
		// THE DEFAULT CAP, on a schedule that sets none: a fire always carries
		// the cap its turn is held to, because the cap is what releases the
		// seat long before the next fire, and zero on the wire is no cap.
		"TimeoutSeconds": fired.TimeoutSeconds,
	} {
		want := map[string]any{
			"Description": "run smoke tests", "Schedule": "smoke",
			"TimeoutSeconds": int(org.DefaultScheduleTimeout / time.Second),
		}[field]
		if got != want {
			t.Errorf("%s = %v, want %v", field, got, want)
		}
	}
	// The ask a model is actually handed has to CONTAIN the task text; a
	// brief that named only the id is the bug this test was blind to.
	if brief := fired.Brief(); !strings.Contains(brief, "run smoke tests") {
		t.Errorf("Brief() = %q, want it to carry the schedule's task text", brief)
	}

	// The id is DERIVED from (org name, handle) — the same value every node
	// computes, and the one the seat's turn actually runs under.
	want, _ := org.DeriveAgentID("Acme", "qa")
	data, _ := events.DataAs[*types.TaskAssigned](tasks[0].ev)
	if data.Agent != want.String() {
		t.Errorf("agent id = %q, want the derived %q", data.Agent, want)
	}
	if data.RoleName != "QA Engineer" {
		t.Errorf("role = %q, want the seat's name", data.RoleName)
	}
	if h.q.lifecycleEvents() != 1 {
		t.Errorf("ScheduledTaskFired events = %d, want 1", h.q.lifecycleEvents())
	}
}

// THE LARGEST TASK A SCHEDULE MAY HAVE FITS ITS SEAT'S MAILBOX, whatever is in it: a
// fire refused there is sent again at every tick, and never arrives.
//
// Mutation: raise org.ScheduleTaskMaxBytes to 512 KiB.
func TestTheLargestTaskFitsItsSeatsMailbox(t *testing.T) {
	t.Parallel()
	o := roleOrg()
	o.Roles[0].Schedules[0].Task = strings.Repeat("<", org.ScheduleTaskMaxBytes)
	h := build(t, o)
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 30))
	tasks := h.q.inboxTasks()
	if len(tasks) != 1 {
		t.Fatalf("%d fires were sent, want one", len(tasks))
	}
	wire, err := json.Marshal(tasks[0].ev)
	if err != nil {
		t.Fatalf("encode the fire: %v", err)
	}
	if err := queue.EventFits(tasks[0].topic, wire); err != nil {
		t.Error(err)
	}
}

func TestASecondEvaluationOfOneMinuteIsDeduped(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("first Tick = %d, want 1", got)
	}
	// Rewind the window so the 09:00 fire is in range again. The ledger
	// claim is what refuses it — nothing in the tick remembers.
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("second Tick = %d, want 0", got)
	}
	if got := len(h.q.inboxTasks()); got != 1 {
		t.Fatalf("inbox tasks = %d, want 1", got)
	}
}

func TestAFireRecordsItsTraceAndSharesItWithTheTask(t *testing.T) {
	t.Parallel()
	// Each fire is its own trace: the ledger row stores it and the
	// TaskAssigned carries it, so the turn joins the same trace. This is
	// what the dashboard's "view calls" link follows.
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 30))

	rows := h.ledger.rows(t)
	if len(rows) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(rows))
	}
	if rows[0].Outcome != OutcomeFired {
		t.Errorf("outcome = %q, want %q", rows[0].Outcome, OutcomeFired)
	}
	if rows[0].TraceID == "" {
		t.Fatal("the ledger row carries no trace id")
	}
	if got := h.q.inboxTasks()[0].ev.TraceID; got != rows[0].TraceID {
		t.Fatalf("task trace %q != ledger trace %q — the dashboard link goes nowhere",
			got, rows[0].TraceID)
	}
}

func TestEachMemberRunGetsItsOwnTrace(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetEach))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 2 {
		t.Fatalf("Tick = %d fires, want 2", got)
	}
	seen := map[string]struct{}{}
	for _, p := range h.q.inboxTasks() {
		if p.ev.TraceID == "" {
			t.Fatal("a fire carried no trace id")
		}
		seen[p.ev.TraceID] = struct{}{}
	}
	if len(seen) != 2 {
		t.Fatalf("distinct traces = %d, want 2 — each member's run is self-contained", len(seen))
	}
}

// --- unit delivery --------------------------------------------------------

func TestUnitEachFansOutToEveryDirectMember(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetEach))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 2 {
		t.Fatalf("Tick = %d fires, want 2", got)
	}
	requireTopics(t, h.q.inboxTopics(), seatInbox("qa-lead"), seatInbox("qa-dev"))
}

func TestUnitTargetLeadFiresOnlyToTheLead(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetLead))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d fires, want 1", got)
	}
	requireTopics(t, h.q.inboxTopics(), seatInbox("qa-lead"))
}

func TestAnEmptyTargetMeansEach(t *testing.T) {
	t.Parallel()
	// The zero ScheduleTarget. A unit schedule with no target written is the
	// common case, and reading the zero as anything but `each` would make
	// the default silently different from the documented one.
	h := build(t, unitOrg(""))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 2 {
		t.Fatalf("Tick = %d fires, want 2", got)
	}
}

func TestOneMembersPublishFailureDoesNotBlockItsSiblings(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetEach))
	h.q.refuse[seatInbox("qa-dev")] = errors.New("broker refused the publish")
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d fires, want 1 — the healthy member still runs", got)
	}
	requireTopics(t, h.q.inboxTopics(), seatInbox("qa-lead"))
}

func TestAHandleNamingNoSeatDoesNotBurnTheClaim(t *testing.T) {
	t.Parallel()
	// A decommissioned role, or a config edit landing between runner
	// resolution and the fire. A later tick against a corrected org must
	// still be able to fire, so nothing may be claimed.
	h := build(t, roleOrg())
	entry := Entries(h.currentOrg())[0]
	ghost := dueFire{entry: entry, handle: "ghost", at: tickAt(9, 0, 0), claim: uuid.New()}
	if h.s.fire(t.Context(), h.currentOrg(), &ghost) != fireNotSent {
		t.Fatal("fire to an unknown handle reported success")
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0", got)
	}
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("published %d tasks, want 0", got)
	}
}

func TestAHumanSeatIsNeverARunner(t *testing.T) {
	t.Parallel()
	// Humans are addressable and run no turns, so a fire addressed to one
	// would sit in an inbox nothing consumes. `each` filters them; a `lead`
	// schedule under a human lead resolves to nobody at all, which surfaces
	// as schedule_no_runners rather than as a silent nothing.
	human := &org.Role{
		Name: "Sarah Chen", Kind: org.KindHuman,
	}
	each := &org.Organization{Name: "Acme", Units: []*org.Unit{{
		Name: "Quality", Type: org.UnitTypeTeam, Lead: "qa-lead",
		Roles: []*org.Role{{Name: "QA Lead", DeclaredHandle: "qa-lead"}, human},
		Schedules: []org.Schedule{{
			Name: "standup", Cron: "0 9 * * *", Task: "standup", Target: org.TargetEach,
		}},
	}}}
	h := build(t, each)
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d fires, want 1 (the agent only)", got)
	}
	requireTopics(t, h.q.inboxTopics(), seatInbox("qa-lead"))

	lead := &org.Organization{Name: "Acme", Units: []*org.Unit{{
		Name: "Quality", Type: org.UnitTypeTeam, Lead: "sarah-chen",
		Roles: []*org.Role{human, {Name: "QA Dev", DeclaredHandle: "qa-dev"}},
		Schedules: []org.Schedule{{
			Name: "report", Cron: "0 9 * * *", Task: "report", Target: org.TargetLead,
		}},
	}}}
	h2 := build(t, lead)
	h2.seed(tickAt(8, 59, 30))
	if got := h2.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d fires, want 0 — a human lead runs nothing", got)
	}
	if got := h2.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0 — a fire with no runner must not be recorded", got)
	}
}

func TestADisabledScheduleDoesNotFire(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(org.Schedule{
		Name: "s", Cron: "0 9 * * *", Task: "x", Enabled: org.Off(),
	}))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0 — a disabled schedule is never evaluated", got)
	}
}

func TestAnUnparseableScheduleDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	// Failure is per-fire. Config validation rejects both of these up front,
	// so reaching the tick means a hand-built org or a schema that moved —
	// and either way one typo must not stop a company's ritual calendar.
	h := build(t, roleOrg(
		org.Schedule{Name: "bad-cron", Cron: "not a cron at all", Task: "x"},
		org.Schedule{Name: "bad-zone", Cron: "0 9 * * *", Task: "x", Timezone: "Mars/Olympus"},
		org.Schedule{Name: "good", Cron: "0 9 * * *", Task: "x"},
	))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d fires, want 1 — the healthy schedule still runs", got)
	}
}

// --- timezone -------------------------------------------------------------

// A CLOCK MOVED WEST GOES ON FIRING: it comes back to hours the old one has read, and
// none of them is a minute already fired. Mutation: name a fire as its clock reads,
// and the schedule is silent, without a row, for the hours the clock went back.
func TestAClockMovedWestGoesOnFiring(t *testing.T) {
	t.Parallel()
	often := hourlyFrom("s", "0,30 * * * *")
	moved := often
	often.Timezone = "Asia/Kolkata"
	activated := tickAt(2, 0, 0)
	h := build(t, roleOrg(often), func(o *Options) { o.Activated = func() time.Time { return activated } })
	h.seed(tickAt(2, 59, 30))
	for m := 3 * 60; m < 8*60; m += 30 {
		h.tick(tickAt(m/60, m%60, 10))
	}
	activated = tickAt(7, 45, 0)
	h.reload(roleOrg(moved))
	for m := 8 * 60; m < 14*60; m += 30 {
		if got := h.tick(tickAt(m/60, m%60, 10)); got != 1 {
			t.Errorf("%02d:%02d on the new clock: sent %d fires, want one", m/60, m%60, got)
		}
	}
	if got := len(h.ledger.rows(t)); got != 22 {
		t.Errorf("the history holds %d fires of the 22 half hours", got)
	}
}

func TestADSTFallbackFiresOnce(t *testing.T) {
	t.Parallel()
	// Europe/Amsterdam falls back 2026-10-25 03:00 -> 02:00, so local 02:30
	// happens at both 00:30 and 01:30 UTC. A `30 2 * * *` schedule fires
	// ONCE, at the first (internal/cron's package doc).
	h := build(t, roleOrg(org.Schedule{
		Name: "nightly", Cron: "30 2 * * *", Task: "x", Timezone: "Europe/Amsterdam",
	}))
	h.seed(time.Date(2026, time.October, 25, 0, 29, 30, 0, time.UTC))
	if got := h.tick(time.Date(2026, time.October, 25, 0, 30, 30, 0, time.UTC)); got != 1 {
		t.Fatalf("first instant: Tick = %d, want 1", got)
	}
	h.seed(time.Date(2026, time.October, 25, 1, 29, 30, 0, time.UTC))
	if got := h.tick(time.Date(2026, time.October, 25, 1, 30, 30, 0, time.UTC)); got != 0 {
		t.Fatalf("second instant: Tick = %d, want 0 — one local minute is one fire", got)
	}
	if got := len(h.q.inboxTasks()); got != 1 {
		t.Fatalf("inbox tasks = %d, want 1", got)
	}
}

// AN INTERVAL GOES ON WHILE ITS CLOCK REPEATS AN HOUR, each fire under a name of its
// own; a time on the clock comes once. Mutation: let every expression fire at the first
// of two minutes that read alike, and `*/5` stops for as long as the clock went back;
// name a fire by the first of them, and the second is refused.
func TestAnIntervalGoesOnWhileItsClockRepeatsAnHour(t *testing.T) {
	t.Parallel()
	berlin, howe := time.Date(2026, time.October, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, time.April, 4, 14, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		zone, cron string
		from       time.Time // the first of the minutes the clock reads twice
		minutes    int       // until it has read them all twice
		want       int
	}{
		{"Europe/Berlin", "*/5 * * * *", berlin, 120, 24},
		{"Europe/Berlin", "30 * * * *", berlin, 120, 2},
		{"Europe/Berlin", "30 2 * * *", berlin, 120, 1},
		{"Europe/Berlin", "30 */2 * * *", berlin, 120, 1},
		{"Australia/Lord_Howe", "*/5 * * * *", howe, 60, 12},
		{"Australia/Lord_Howe", "45 * * * *", howe, 60, 2},
		{"Australia/Lord_Howe", "45 1 * * *", howe, 60, 1},
	} {
		sch := hourlyFrom("s", c.cron)
		sch.Timezone = c.zone
		h := build(t, roleOrg(sch))
		h.seed(c.from.Add(-30 * time.Second))
		for m := range c.minutes {
			h.tick(c.from.Add(time.Duration(m)*time.Minute + 5*time.Second))
		}
		labels := map[string]bool{}
		for _, row := range h.ledger.rows(t) {
			labels[row.FireLabel] = true
		}
		if got := len(h.q.inboxTasks()); got != c.want || len(labels) != c.want {
			t.Errorf("%q in %s: sent %d fires under %d labels while the clock repeats, want %d", c.cron, c.zone, got, len(labels), c.want)
		}
	}
}

// A CLOCK CHANGED WHILE THE OLD ONE READS ITS MINUTES AGAIN SENDS NO FIRE TWICE: a time
// on the clock was not due there again, so only the new clock fires; an interval was,
// and the new clock's fire of that instant has the same name. The schedule began after
// the first of the two minutes, which nobody claimed. Mutation: name the second by the
// first, and the fire goes out on each clock.
func TestAClockChangedInItsRepeatedHourSendsNoFireTwice(t *testing.T) {
	t.Parallel()
	berlin, howe := time.Date(2026, time.October, 25, 1, 0, 0, 0, time.UTC), time.Date(2026, time.April, 4, 15, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		zone, cron string
		turned     time.Time
		old        int // how many the old clock sends
	}{
		{"Europe/Berlin", "10,40 2,6 * * *", berlin, 0},
		{"Europe/Berlin", "*/10 * * * *", berlin, 1},
		{"Australia/Lord_Howe", "40 1,20 * * *", howe, 0},
		{"Australia/Lord_Howe", "*/10 * * * *", howe, 1},
	} {
		in := func(m, s int) time.Time {
			return c.turned.Add(time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
		}
		often := hourlyFrom("s", c.cron)
		often.Timezone = c.zone
		moved := often
		moved.Timezone = "Asia/Kolkata"
		activated := in(5, 0)
		h := build(t, roleOrg(often), func(o *Options) { o.Activated = func() time.Time { return activated } })
		h.seed(in(9, 25))
		h.tick(in(9, 35))
		if got := h.tick(in(10, 5)); got != c.old {
			t.Errorf("%q in %s: sent %d fires at a minute its clock read before, want %d", c.cron, c.zone, got, c.old)
		}
		activated = in(9, 42)
		h.reload(roleOrg(moved))
		h.tick(in(10, 40))
		h.tick(in(11, 10))
		if got, want := h.history(), in(10, 0).Format("1504")+" fired"; got != want || len(h.q.inboxTasks()) != 1 {
			t.Errorf("%q in %s: sent %d fires and the history holds %q, want %q alone", c.cron, c.zone, len(h.q.inboxTasks()), got, want)
		}
	}
}

// A SCHEDULE MADE BETWEEN TWO MINUTES THAT READ ALIKE STARTS THE DAY AFTER: its one
// fire of that night was the first. Mutation: let the evaluator report both minutes,
// and it runs that night.
func TestAScheduleMadeBetweenTwoMinutesThatReadAlikeStartsTheDayAfter(t *testing.T) {
	t.Parallel()
	night := time.Date(2026, time.October, 25, 0, 30, 0, 0, time.UTC) // 02:30, and again an hour later
	nightly := hourlyFrom("s", "30 2 * * *")
	nightly.Timezone = "Europe/Berlin"
	h := build(t, roleOrg(nightly), func(o *Options) {
		o.Activated = func() time.Time { return night.Add(20 * time.Minute) }
	})
	h.seed(night.Add(59*time.Minute + 30*time.Second))
	h.tick(night.Add(time.Hour + 5*time.Second))
	if got := h.history(); got != "" {
		t.Errorf("the history holds %q for the night the schedule was made in, want nothing", got)
	}
	next := night.Add(25 * time.Hour)
	h.seed(next.Add(-30 * time.Second))
	h.tick(next.Add(5 * time.Second))
	if got := h.history(); got != "0130 fired" {
		t.Errorf("the history holds %q, want the night after's fire", got)
	}
}

func TestAScheduleFiresOnItsOwnZoneNotUTC(t *testing.T) {
	t.Parallel()
	sch := org.Schedule{Name: "ams", Cron: "30 9 * * *", Task: "x", Timezone: "Europe/Amsterdam"}

	// 09:30 Amsterdam (CEST) is 07:30 UTC in June.
	h := build(t, roleOrg(sch))
	h.seed(tickAt(7, 29, 30))
	if got := h.tick(tickAt(7, 30, 30)); got != 1 {
		t.Fatalf("Tick at 07:30Z = %d, want 1", got)
	}

	// And it does not fire at 09:30 UTC.
	h2 := build(t, roleOrg(sch))
	h2.seed(tickAt(9, 29, 30))
	if got := h2.tick(tickAt(9, 30, 30)); got != 0 {
		t.Fatalf("Tick at 09:30Z = %d, want 0", got)
	}
}

// A SCHEDULE THAT NAMES NO ZONE FIRES ON THE COMPANY'S CLOCK (ADR-0018), the
// one every other calendar edge is cut on — and not on UTC, which is where it
// would fire if the clock were not consulted at all.
func TestAScheduleThatNamesNoZoneFiresOnTheCompanysClock(t *testing.T) {
	t.Parallel()
	amsterdam := mustZone(t, "Europe/Amsterdam")
	sch := org.Schedule{Name: "ams", Cron: "30 9 * * *", Task: "x"}

	// 09:30 Amsterdam (CEST) is 07:30 UTC in June.
	h := build(t, roleOrg(sch), func(o *Options) {
		o.Zone = func() *time.Location { return amsterdam }
	})
	h.seed(tickAt(7, 29, 30))
	if got := h.tick(tickAt(7, 30, 30)); got != 1 {
		t.Fatalf("Tick at 07:30Z = %d, want 1 — the company's clock applies", got)
	}
	h2 := build(t, roleOrg(sch), func(o *Options) {
		o.Zone = func() *time.Location { return amsterdam }
	})
	h2.seed(tickAt(9, 29, 30))
	if got := h2.tick(tickAt(9, 30, 30)); got != 0 {
		t.Fatalf("Tick at 09:30Z = %d, want 0 — that is 09:30 UTC, not the company's 09:30", got)
	}
}

// AND A SCHEDULE'S OWN ZONE OUTRANKS THE COMPANY'S: it is that one piece of
// work's wall clock — the Tokyo team's standup — never a second company clock.
func TestAScheduleNamingItsOwnZoneKeepsIt(t *testing.T) {
	t.Parallel()
	sch := org.Schedule{Name: "ams", Cron: "30 9 * * *", Task: "x", Timezone: "Europe/Amsterdam"}
	h := build(t, roleOrg(sch), func(o *Options) {
		o.Zone = func() *time.Location { return mustZone(t, "Asia/Tokyo") }
	})
	h.seed(tickAt(7, 29, 30))
	if got := h.tick(tickAt(7, 30, 30)); got != 1 {
		t.Fatalf("Tick at 07:30Z = %d, want 1 — the schedule's own Amsterdam 09:30", got)
	}
}

// THE CLOCK IS READ AT EVERY TICK, not captured when the loop was armed.
//
// The loop outlives the apply that armed it, exactly as it outlives the org
// it reads per tick. A zone captured at construction kept firing a company's
// zone-less schedules on the clock it had when the loop started until
// something happened to re-arm it — so a founder who corrected `timezone`
// had standups arriving at the old hour, on a screen showing the new one.
func TestAMovedCompanyClockMovesTheNextTick(t *testing.T) {
	t.Parallel()
	var clock atomic.Pointer[time.Location]
	clock.Store(time.UTC)
	h := build(t, roleOrg(org.Schedule{Name: "ams", Cron: "30 9 * * *", Task: "x"}),
		func(o *Options) { o.Zone = clock.Load })

	// On UTC, 07:30Z is not the 09:30 standup.
	h.seed(tickAt(7, 29, 30))
	if got := h.tick(tickAt(7, 30, 30)); got != 0 {
		t.Fatalf("Tick at 07:30Z on UTC = %d, want 0", got)
	}
	// The apply moves the company to Amsterdam; the same loop, one day
	// later, fires at Amsterdam's 09:30.
	clock.Store(mustZone(t, "Europe/Amsterdam"))
	h.seed(tickAt(7, 29, 30).AddDate(0, 0, 1))
	if got := h.tick(tickAt(7, 30, 30).AddDate(0, 0, 1)); got != 1 {
		t.Fatalf("Tick at 07:30Z after the clock moved to Amsterdam = %d, want 1", got)
	}
}

// A SCHEDULE NAMING A HOST'S OWN CLOCK DOES NOT FIRE, even one assembled in
// code past validation: `Local` is whatever zone the node holding the duty is
// set to, so the standup would move every time the duty did.
func TestAScheduleOnAHostsOwnClockDoesNotFire(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(org.Schedule{Name: "local", Cron: "* * * * *", Task: "x", Timezone: "Local"}))
	h.seed(tickAt(7, 29, 30))
	if got := h.tick(tickAt(7, 30, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0 — a host's own clock is not a calendar", got)
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

// --- catchup --------------------------------------------------------------

func TestCatchupFiresARecentlyMissedTick(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 2, 0)); got != 1 {
		t.Fatalf("Tick = %d, want 1", got)
	}
	requireTopics(t, h.q.inboxTopics(), seatInbox("qa"))
}

func TestCatchupRecordsASkipOutsideTheWindow(t *testing.T) {
	t.Parallel()
	// A daily schedule's window clamps to the two-hour ceiling, so a 09:00
	// fire seen at 17:00 is far outside it: skipped, not fired, and RECORDED
	// so an operator asking "why did the standup not run" gets an answer.
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(17, 0, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("published %d tasks, want 0", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("ledger rows = %v, want one skipped_catchup row", rows)
	}
	if rows[0].TargetHandle != "" {
		t.Fatalf("the skip row names runner %q, want none — an empty handle is what keeps it "+
			"from colliding with a fire row for the same minute", rows[0].TargetHandle)
	}
}

func TestASkipRowDoesNotSuppressALaterFireOfThatMinute(t *testing.T) {
	t.Parallel()
	// The consequence of the empty handle, stated as behaviour. The skip and
	// the fire are different identities, so a corrected later tick can still
	// dispatch the minute that was skipped.
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(17, 0, 0)); got != 0 {
		t.Fatalf("catchup Tick = %d, want 0", got)
	}
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("later Tick = %d, want 1 — the skip row must not consume the fire's claim", got)
	}
}

// A TICK THAT FIRED IS NOT A MISSED TICK, though its holder died before it moved
// the mark past it: recorded as skipped as well, the schedule's history shows one
// tick twice, fired and skipped. Every outcome a runner's
// claim can carry counts: a paused seat's fire was held back on purpose, and
// is not a miss either.
func TestARestartAfterAHandledTickRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		paused  bool
		outcome Outcome
	}{
		{"fired", false, OutcomeFired},
		{"skipped paused", true, OutcomeSkippedPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := build(t, roleOrg(), func(o *Options) {
				o.Paused = func(uuid.UUID) (bool, error) { return tc.paused, nil }
			})
			h.seed(tickAt(8, 59, 30))
			h.tick(tickAt(9, 0, 30))
			published := len(h.q.published)
			claims := h.ledger.count()

			// Eight hours on: the 09:00 fire is far outside a daily
			// schedule's two-hour window.
			h.downSince(tickAt(8, 59, 30))
			if got := h.tick(tickAt(17, 0, 0)); got != 0 {
				t.Fatalf("catchup Tick = %d, want 0", got)
			}
			rows := h.ledger.rows(t)
			if len(rows) != 1 || rows[0].Outcome != tc.outcome {
				t.Fatalf("ledger rows = %v, want only the %s row: the restart recorded the tick "+
					"that ran as missed too", rows, tc.outcome)
			}
			if got := h.ledger.count(); got != claims {
				t.Fatalf("the restart made %d claim(s), want none", got-claims)
			}
			if got := len(h.q.published); got != published {
				t.Fatalf("the restart published %d event(s), want none", got-published)
			}
		})
	}
}

// One runner's fire is enough. A unit's standup fanned out to two members ran
// at 09:00 for both; the minute is theirs, and a skip naming no runner beside
// it would say the standup did not happen.
func TestARestartAfterAFannedOutTickRecordsNothing(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetEach))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 2 {
		t.Fatalf("Tick = %d, want 2", got)
	}
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(17, 0, 0))
	for _, row := range h.ledger.rows(t) {
		if row.Outcome == OutcomeSkippedCatchup {
			t.Fatalf("ledger rows = %v: the restart recorded a skip for a minute both members ran",
				h.ledger.rows(t))
		}
	}
}

// The other half: a minute NOBODY holds was missed, and a restart still says
// so, once. The engine was down at 09:00 and comes back at 17:00.
func TestARestartAfterAMissedTickRecordsOneSkip(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(17, 0, 0))
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup || rows[0].TargetHandle != "" {
		t.Fatalf("ledger rows = %v, want one skipped_catchup row naming no runner", rows)
	}
	if !rows[0].ScheduledAt.Equal(tickAt(9, 0, 0)) || rows[0].FireLabel != "20260608T0900Z" {
		t.Fatalf("the skip is for %v (%s), want the missed 09:00 tick",
			rows[0].ScheduledAt, rows[0].FireLabel)
	}
}

// Two restarts, one miss. The second restart finds the first one's skip
// holding the minute, so it neither claims nor announces the miss again: the
// log line every restart used to write came from a claim the ledger refused.
func TestTwoRestartsAfterAMissedTickRecordOneSkip(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(17, 0, 0))
	claims := h.ledger.count()

	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(18, 0, 0))
	if rows := h.ledger.rows(t); len(rows) != 1 {
		t.Fatalf("ledger rows = %v, want the one skip", rows)
	}
	if got := h.ledger.count(); got != claims {
		t.Fatalf("the second restart made %d claim(s), want none: it recorded the same miss again",
			got-claims)
	}
}

// AN UNREADABLE LEDGER RECORDS NOTHING. Nothing is dispatched either way, and
// the choice is between a history row missing and a history row invented: a
// skip written without knowing whether the fire ran is a miss that may never
// have happened. The next tick asks again, and records it then.
func TestAnUnreadableMinuteRecordsNoSkip(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.ledger.readErr = errors.New("store unreachable")
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(17, 0, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the tick made %d claim(s) on a minute it could not read, want none", got)
	}
	h.ledger.readErr = nil
	h.tick(tickAt(17, 0, 10))
	h.tick(tickAt(17, 0, 20))
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup || rows[0].TargetHandle != "" {
		t.Fatalf("ledger rows once the minute could be read = %v, want one skipped_catchup row", rows)
	}
}

// PAST THE LEDGER'S MEMORY, nothing is judged. A monthly report fired on the
// first; a restart on the twentieth asks a ledger that has forgotten that
// claim, reads the minute unclaimed, and recorded the report as missed.
func TestARestartPastTheClaimRetentionJudgesNothing(t *testing.T) {
	t.Parallel()
	monthly := org.Schedule{Name: "report", Cron: "0 9 1 * *", Task: "x"}
	h := build(t, roleOrg(monthly))
	h.downSince(time.Date(2026, time.May, 31, 12, 0, 0, 0, time.UTC))
	h.tick(time.Date(2026, time.June, 20, 12, 0, 0, 0, time.UTC))
	if got := h.ledger.readCount() + h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d call(s), want none for a fire older than it remembers", got)
	}

	// Inside the retention the same schedule is judged as before: a miss
	// nobody holds is recorded.
	recent := build(t, roleOrg(monthly))
	recent.downSince(time.Date(2026, time.May, 31, 12, 0, 0, 0, time.UTC))
	recent.tick(time.Date(2026, time.June, 5, 12, 0, 0, 0, time.UTC))
	rows := recent.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("ledger rows = %v, want one skipped_catchup row for the 1 June fire", rows)
	}
}

// CATCHUP OFF IS NOT RUN LATE, and is said to be missed; what a duty takes to
// move is not late. Mutation: ask the schedule whether it catches up before how
// late the fire is, and the one a restart was seconds late for is lost.
func TestCatchupDisabledFiresNothingLate(t *testing.T) {
	t.Parallel()
	for at, want := range map[time.Time]Outcome{tickAt(9, 0, 35): OutcomeFired, tickAt(9, 2, 0): OutcomeSkippedCatchup} {
		h := build(t, roleOrg(org.Schedule{Name: "s", Cron: "0 9 * * *", Task: "x", Catchup: org.Off()}))
		h.downSince(tickAt(8, 59, 30))
		h.tick(at)
		if rows := h.ledger.rows(t); len(rows) != 1 || rows[0].Outcome != want {
			t.Errorf("found at %s: the history holds %v, want one %s", at.Format(time.TimeOnly), rows, want)
		}
	}
}

func TestCatchupUsesHalfTheSchedulesOwnPeriod(t *testing.T) {
	t.Parallel()
	// A five-minute schedule's window is half its period — 150 s — which the
	// floor then raises to the two-minute minimum, so 150 s stands. A fire
	// missed by four minutes is outside it; one missed by two is inside.
	// This is what stops a frequent schedule from replaying a fire that is
	// closer to the NEXT one than to itself.
	sch := org.Schedule{Name: "often", Cron: "*/5 * * * *", Task: "x"}

	inside := build(t, roleOrg(sch))
	inside.downSince(tickAt(8, 59, 30))
	if got := inside.tick(tickAt(9, 2, 0)); got != 1 {
		t.Fatalf("two minutes late: Tick = %d, want 1", got)
	}
	outside := build(t, roleOrg(sch))
	outside.downSince(tickAt(8, 59, 30))
	if got := outside.tick(tickAt(9, 4, 0)); got != 0 {
		t.Fatalf("four minutes late: Tick = %d, want 0", got)
	}
	rows := outside.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("ledger rows = %v, want one skipped_catchup row", rows)
	}
}

func TestAFireIsJudgedOnce(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 2, 0)); got != 1 {
		t.Fatalf("first Tick = %d, want 1", got)
	}
	if got := h.tick(tickAt(9, 3, 0)); got != 0 {
		t.Fatalf("second Tick = %d, want 0", got)
	}
}

func TestAScheduleWithNoReachableFireCatchesUpNothing(t *testing.T) {
	t.Parallel()
	// February 30th: no skip is recorded for a fire that does not exist.
	h := build(t, roleOrg(org.Schedule{Name: "never", Cron: "0 0 30 2 *", Task: "x"}))
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 2, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0", got)
	}
}

// --- the window -----------------------------------------------------------

func TestAWindowTickCoversEveryFireInsideIt(t *testing.T) {
	t.Parallel()
	// A tick that ran late must not lose the fires it stepped over: the
	// newest runs, and each one before it is recorded.
	h := build(t, roleOrg(org.Schedule{Name: "minutely", Cron: "* * * * *", Task: "x"}))
	h.seed(tickAt(9, 0, 0))
	if got := h.tick(tickAt(9, 3, 0)); got != 1 {
		t.Fatalf("Tick = %d fires, want the 09:03 one", got)
	}
	if got := h.history(); got != "0901 missed, 0902 missed, 0903 fired" {
		t.Fatalf("the history holds %s", got)
	}
}

func TestConsecutiveWindowsPartitionTime(t *testing.T) {
	t.Parallel()
	// A fire landing exactly on a tick boundary belongs to ONE window. The
	// ledger would absorb the duplicate, so this is asserted at the tick
	// level where the bug would otherwise be invisible.
	h := build(t, roleOrg(org.Schedule{Name: "minutely", Cron: "* * * * *", Task: "x"}))
	h.seed(tickAt(9, 0, 0))
	if got := h.tick(tickAt(9, 1, 0)); got != 1 {
		t.Fatalf("first window = %d, want 1", got)
	}
	if got := h.tick(tickAt(9, 2, 0)); got != 1 {
		t.Fatalf("second window = %d, want 1", got)
	}
	if got := len(h.q.inboxTasks()); got != 2 {
		t.Fatalf("inbox tasks = %d, want 2", got)
	}
}

func TestAnEvaluatedTickAdvancesTheWindow(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	at := tickAt(9, 0, 30)
	h.tick(at)
	if got := h.lastTick(); !got.Equal(at) {
		t.Fatalf("lastTick = %v, want %v", got, at)
	}
}

// --- hot reload -----------------------------------------------------------

func TestHotReloadPicksUpANewSchedule(t *testing.T) {
	t.Parallel()
	h := build(t, &org.Organization{
		Name:  "Acme",
		Roles: []*org.Role{{Name: "QA", DeclaredHandle: "qa"}},
	})
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}

	// The operator hot-reloads: the same seat now has a schedule. Nothing is
	// re-wired — the tick reads the live org.
	h.reload(roleOrg())
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick after reload = %d, want 1", got)
	}
}

func TestHotReloadDroppingAScheduleStopsIt(t *testing.T) {
	t.Parallel()
	// The other direction, and the easy one to leave untested. A removed
	// schedule must stop firing on the next tick, not on the next restart.
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d, want 1", got)
	}
	h.reload(&org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "QA", DeclaredHandle: "qa"}}})
	h.seed(tickAt(9, 59, 30))
	if got := h.tick(tickAt(10, 0, 30)); got != 0 {
		t.Fatalf("Tick after removal = %d, want 0", got)
	}
}

func TestATickAgainstNoCompanyFiresNothing(t *testing.T) {
	t.Parallel()
	// A nil org is what a node serving no active configuration reads. It
	// must be quiet rather than panicking one frame into the walk.
	h := build(t, nil)
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
}

// --- jitter ---------------------------------------------------------------

func TestJitterDelaysFiringDeterministically(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(), func(o *Options) { o.Jitter = 45 * time.Second })
	// ON THE SCOPE'S IDENTITY, which for a role is the seat's agent id: the
	// offset has to be the same on every node and every tick.
	offset := h.s.jitterFor(seatScopeID("qa"), "smoke")
	if offset <= 0 || offset > 45*time.Second {
		t.Fatalf("jitter offset = %v, want it inside (0, 45s] for this fixture", offset)
	}
	fire := tickAt(9, 0, 0)

	// One second before the jittered instant: not yet due.
	before := fire.Add(offset - time.Second)
	h.seed(fire.Add(-time.Minute))
	if got := h.tick(before); got != 0 {
		t.Fatalf("before the offset: Tick = %d, want 0", got)
	}
	// At it: fires.
	h.seed(before)
	if got := h.tick(fire.Add(offset)); got != 1 {
		t.Fatalf("at the offset: Tick = %d, want 1", got)
	}

	// And firing exactly on the minute is too early.
	h2 := build(t, roleOrg(), func(o *Options) { o.Jitter = 45 * time.Second })
	h2.seed(fire.Add(-time.Minute))
	if got := h2.tick(fire); got != 0 {
		t.Fatalf("on the minute: Tick = %d, want 0", got)
	}
}

// A JITTER IS NOT LATENESS: a fire goes out on its offset however far past the
// ceiling that is. Mutation: measure a fire's age from its minute, and it is
// recorded as missed the moment it is due.
func TestAJitterPastTheCeilingIsNotLateness(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(), func(o *Options) {
		o.Jitter, o.CatchupMin, o.CatchupMax = time.Hour, time.Minute, time.Minute
	})
	due := tickAt(9, 0, 0).Add(h.s.jitterFor(seatScopeID("qa"), "smoke"))
	if early := tickAt(9, 0, 0).Add(2 * h.s.RetentionFloor()); !due.After(early) { //fixedwait:stated instants the case names
		t.Fatalf("the fixture's offset puts the fire at %v, want it past the ceiling", due)
	}
	h.seed(due.Add(-10 * time.Second))
	if got := h.tick(due.Add(5 * time.Second)); got != 1 {
		t.Fatalf("Tick = %d on the schedule's own offset, want its fire", got)
	}
}

func TestJitterIsStableAcrossNodesAndDistinctBetweenSchedules(t *testing.T) {
	t.Parallel()
	// Deterministic, because two nodes computing different offsets would put
	// their windows out of step and let a fire fall between them. And spread,
	// because an offset that collapsed to one value would not smooth
	// anything.
	a := build(t, roleOrg(), func(o *Options) { o.Jitter = time.Minute })
	b := build(t, roleOrg(), func(o *Options) { o.Jitter = time.Minute })
	if a.s.jitterFor("qa", "smoke") != b.s.jitterFor("qa", "smoke") {
		t.Fatal("two schedulers computed different offsets for one schedule")
	}
	seen := map[time.Duration]struct{}{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		seen[a.s.jitterFor("qa", name)] = struct{}{}
	}
	if len(seen) < 4 {
		t.Fatalf("eight schedules produced %d distinct offsets — the spread is not spreading", len(seen))
	}
}

func TestNoJitterFiresExactlyOnTheMinute(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	if got := h.s.jitterFor("qa", "smoke"); got != 0 {
		t.Fatalf("offset = %v with jitter off, want 0", got)
	}
}

func TestSubSecondJitterIsNoJitter(t *testing.T) {
	t.Parallel()
	// Quantised to whole seconds. A sub-second window rounds to nothing
	// rather than to a divide-by-zero, and the canonical fire minute is what
	// forms the identity anyway.
	h := build(t, roleOrg(), func(o *Options) { o.Jitter = 500 * time.Millisecond })
	if got := h.s.jitterFor("qa", "smoke"); got != 0 {
		t.Fatalf("offset = %v for a sub-second window, want 0", got)
	}
}

// --- the config-posture gate ----------------------------------------------

func TestAShedTickFiresNothingAndLeavesItsWindowOpen(t *testing.T) {
	t.Parallel()
	// A node that cannot apply the current epoch must not fire the PREVIOUS
	// company's schedules: crons that were edited, seats that were deleted,
	// schedules removed outright. Unlike a delivery there is no queued copy
	// to fall back on, so the tick skips whole.
	h := build(t, roleOrg(), func(o *Options) { o.Admits = func() bool { return false } })
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0", got)
	}
	if got := h.lastTick(); !got.Equal(tickAt(8, 59, 30)) {
		t.Fatalf("lastTick moved to %v — a tick that evaluated nothing must not close a "+
			"window nobody looked at", got)
	}
}

func TestAConvergedNodeCatchesUpTheWindowItShed(t *testing.T) {
	t.Parallel()
	// The consequence of leaving the window open, and the reason it matters.
	admits := false
	h := build(t, roleOrg(), func(o *Options) { o.Admits = func() bool { return admits } })
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("shed Tick = %d, want 0", got)
	}
	admits = true
	if got := h.tick(tickAt(9, 2, 0)); got != 1 {
		t.Fatalf("converged Tick = %d, want 1 — the missed 09:00 fire is inside the window", got)
	}
}

// --- the fleet-singleton duty ---------------------------------------------

func TestANodeWithoutTheDutyFiresNothing(t *testing.T) {
	t.Parallel()
	// Every node enumerating every schedule is pure duplicated work. Not
	// incorrect — the ledger claim means all but one lose the race on every
	// due fire — but it is N walks of the org and N claim round trips per
	// tick to produce one dispatch.
	h := build(t, roleOrg(), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return false, nil }
	})
	h.seed(tickAt(8, 59, 0))
	if got := h.tick(tickAt(9, 0, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := h.ledger.count(); got != 0 {
		t.Fatalf("the ledger saw %d claims, want 0 — the point is not reaching the store", got)
	}
}

// A NODE THAT WINS THE DUTY BACK STARTS AT THE MARK, as one that never held it:
// the holder between judged those days. Mutation: keep the window, and the fires
// that holder settled are judged again, with a schedule added an hour ago recorded
// as missed all through them.
func TestANodeThatWinsTheDutyBackJudgesNothingItDidNotHold(t *testing.T) {
	t.Parallel()
	holds := true
	h := build(t, roleOrg(org.Schedule{Name: "new", Cron: "*/30 * * * *", Task: "x"}), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return holds, nil }
		o.Activated = func() time.Time { return tickAt(6, 0, 0) }
	})
	h.seed(tickAt(6, 59, 55))
	h.tick(tickAt(7, 0, 5))
	holds = false
	if got := h.tick(tickAt(7, 0, 15)); got != 0 || !h.lastTick().IsZero() {
		t.Fatalf("a tick a peer's duty refused sent %d and left a window from %v", got, h.lastTick())
	}
	h.settled(tickAt(8, 59, 58), nil)
	holds = true
	if got := h.tick(tickAt(9, 0, 5)); got != 1 {
		t.Fatalf("Tick = %d on the duty won back, want the 09:00 fire", got)
	}
	if got := h.history(); got != "0700 fired, 0900 fired" {
		t.Fatalf("the history holds %s, want nothing of what the peer judged", got)
	}
}

func TestTheDutyHolderFiresNormally(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return true, nil }
	})
	h.seed(tickAt(8, 59, 0))
	if got := h.tick(tickAt(9, 0, 0)); got != 1 {
		t.Fatalf("Tick = %d, want 1", got)
	}
}

func TestADutyClaimThatFailsFiresNothing(t *testing.T) {
	t.Parallel()
	// Fail closed. An unreadable lease store says nothing about who holds
	// the duty, and firing on that basis puts every node back to racing the
	// ledger claim — the exact duplicated work the duty exists to remove.
	h := build(t, roleOrg(), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) {
			return false, errors.New("lease store unreachable")
		}
	})
	h.seed(tickAt(8, 59, 0))
	if got := h.tick(tickAt(9, 0, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if !h.lastTick().Equal(tickAt(8, 59, 0)) {
		t.Fatalf("lastTick moved to %v, want the window left open", h.lastTick())
	}
}

func TestADutyClaimThatSaysTrueAndAlsoErrorsIsNotTrusted(t *testing.T) {
	t.Parallel()
	// A backend answering (true, err) is confused about its own state, and
	// the safe reading of a confused answer is the same as of an unknown
	// one. The alternative — trusting the boolean — makes a store that
	// returns a zero value beside its error look like a granted duty.
	h := build(t, roleOrg(), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return true, errors.New("half an answer") }
	})
	h.seed(tickAt(8, 59, 0))
	if got := h.tick(tickAt(9, 0, 0)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
}

func TestASingleNodeHasNoDutyToClaim(t *testing.T) {
	t.Parallel()
	// There is no fleet to be a singleton within, so the default must be
	// unchanged from the pre-duty behaviour.
	h := build(t, roleOrg())
	if h.s.duty != nil {
		t.Fatal("a scheduler built with no Duty has one anyway")
	}
	h.seed(tickAt(8, 59, 0))
	if got := h.tick(tickAt(9, 0, 0)); got != 1 {
		t.Fatalf("Tick = %d, want 1", got)
	}
}

// --- the ledger seam ------------------------------------------------------

func TestAnUnreadableLedgerFiresNothing(t *testing.T) {
	t.Parallel()
	// Fail closed, the same polarity as the duty and for a sharper reason:
	// not knowing whether a fire was already claimed has exactly one safe
	// answer, and it is "do not fire".
	h := build(t, roleOrg())
	h.ledger.err = errors.New("store unreachable")
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0", got)
	}
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("published %d tasks on an unreadable ledger, want 0", got)
	}
	// And the fire is not lost: it waits for a tick the store answers.
	h.ledger.err = nil
	if got := h.tick(tickAt(9, 0, 40)); got != 1 {
		t.Fatalf("Tick after recovery = %d, want 1", got)
	}
}

func TestClaimHappensBeforeThePublish(t *testing.T) {
	t.Parallel()
	// Order, not merely presence. A publish that preceded its claim would
	// turn at-most-once into at-least-once, and the only visible difference
	// is under a REFUSED claim — which is what this drives.
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 30))
	before := len(h.q.published)

	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("re-tick = %d, want 0", got)
	}
	if got := len(h.q.published); got != before {
		t.Fatalf("a refused claim still published %d event(s) — the claim does not gate the "+
			"dispatch", got-before)
	}
}

// --- Run ------------------------------------------------------------------

func TestRunTicksUntilItsContextIsDone(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(org.Schedule{Name: "minutely", Cron: "* * * * *", Task: "x"}),
		func(o *Options) { o.Tick = time.Millisecond })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		h.s.Run(ctx)
		close(done)
	}()

	// The first tick is one interval in, deliberately: it is the tick that
	// evaluates catchup, and running it before the rest of the engine is up
	// would dispatch into subscriptions that do not exist yet.
	deadline := time.After(2 * time.Second)
	for h.lastTick().IsZero() {
		select {
		case <-deadline:
			t.Fatal("Run did not tick within 2s")
		case <-time.After(time.Millisecond):
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of its context being cancelled")
	}
}

// --- helpers --------------------------------------------------------------

func requireTopics(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("inbox topics = %v, want %v", got, want)
	}
	seen := map[string]int{}
	for _, g := range got {
		seen[g]++
	}
	for _, w := range want {
		if seen[w] == 0 {
			t.Fatalf("inbox topics = %v, want %v", got, want)
		}
		seen[w]--
	}
}

// seatScopeID is the identity a fixture seat's schedules are keyed under.
func seatScopeID(handle string) string {
	id, _ := org.DeriveAgentID("Acme", handle)
	return id.String()
}

// seatInbox is a fixture seat's mailbox subject.
//
// THROUGH THE ORG, because the scheduler publishes to the subject a seat's ID
// names rather than to one built from its handle. Every fixture here runs in
// the company "Acme", so the id is the one that company derives for that
// handle.
func seatInbox(handle string) string {
	id, _ := org.DeriveAgentID("Acme", handle)
	return topics.AgentInbox(id)
}

// A FIRE FOR A PAUSED SEAT IS SKIPPED, RECORDED AND CLAIMED — the seat asked
// about by its derived ID, which is what a pause is kept on.
//
// Skipped rather than dispatched into the held inbox, because a fire parked
// behind a pause runs whenever somebody resumes the seat — a standup days late,
// one per day it was paused. Claimed under the fire's own identity, so a later
// tick of the same minute (a peer's, or this one's after a resume) does not
// send it after all, and recorded so "why did the standup not run" has an
// answer.
func TestAFireForAPausedSeatIsSkippedPaused(t *testing.T) {
	t.Parallel()
	paused := true
	h := build(t, roleOrg(), func(o *Options) {
		o.Paused = func(seat uuid.UUID) (bool, error) {
			return paused && seat.String() == seatScopeID("qa"), nil
		}
	})
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick = %d, want 0 — a paused seat's fire was dispatched", got)
	}
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("published %d tasks into a paused seat's inbox, want 0", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedPaused || rows[0].TargetHandle != "qa" {
		t.Fatalf("ledger rows = %v, want one skipped_paused row naming qa", rows)
	}

	// Resumed, the SAME minute evaluated again does not fire: the skip
	// spent its claim.
	paused = false
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick after the resume = %d, want 0 — the skipped fire was replayed", got)
	}
}

// AN UNREADABLE PAUSE FIRES: the paused seat's inbox is held by the node that
// runs it, so the fire waits there if the seat turns out to be paused, while a
// fire skipped on a read that failed is a standup lost for a seat nobody
// paused.
func TestAFireOnAnUnreadablePauseIsDispatched(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(), func(o *Options) {
		o.Paused = func(uuid.UUID) (bool, error) { return false, errors.New("not read yet") }
	})
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick = %d, want 1", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeFired {
		t.Fatalf("ledger rows = %v, want one fired row", rows)
	}
}

// A FIRE ON A HELD COMPANY IS RECORDED skipped_held, NEVER skipped_paused:
// nobody paused the seat, and every reader of a pause skip says somebody did
// (ADR-0205). Claimed like a pause skip, so the lift does not replay it, and
// an unreadable hold dispatches, its inbox holding it.
func TestAFireOnAHeldCompanyIsSkippedHeld(t *testing.T) {
	t.Parallel()
	held := true
	var heldErr error
	h := build(t, roleOrg(), func(o *Options) {
		o.Held = func() (bool, error) { return held, heldErr }
		o.Paused = func(uuid.UUID) (bool, error) { return true, nil }
	})
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 || len(h.q.inboxTasks()) != 0 {
		t.Fatalf("Tick = %d with %d tasks sent, want none on a held company", got, len(h.q.inboxTasks()))
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedHeld || rows[0].TargetHandle != "qa" {
		t.Fatalf("ledger rows = %v, want one skipped_held row naming qa", rows)
	}
	held = false
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 30)); got != 0 {
		t.Fatalf("Tick after the lift = %d, want 0: the held fire was replayed", got)
	}

	unread := build(t, roleOrg(), func(o *Options) {
		o.Held = func() (bool, error) { return false, errors.New("not read yet") }
	})
	unread.seed(tickAt(8, 59, 30))
	if got := unread.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("Tick on an unread hold = %d, want 1", got)
	}
}

// A FIRE IS STAMPED ON THE FLEET'S TIME, never the scheduler node's own clock:
// a node two hours behind that fires at 09:00 by the fleet records 09:00, so
// no reader counts its turn settled two hours early (internal/api/queries).
func TestAFireIsStampedOnTheFleetsTimeNotTheSchedulersClock(t *testing.T) {
	t.Parallel()
	// The scheduler's own clock, which ticks it, reads 07:00:30 while the
	// fleet's time is 09:00:30.
	nodeNow, fleetNow := tickAt(7, 0, 30), tickAt(9, 0, 30)
	behind := fleettime.New(func() time.Time { return nodeNow },
		func() (time.Duration, time.Duration, bool) { return -2 * time.Hour, 0, true })
	h := build(t, roleOrg(org.Schedule{Name: "smoke", Cron: "0 7 * * *", Task: "run smoke tests"}),
		func(o *Options) { o.Fleet = behind })
	h.seed(tickAt(6, 59, 30))
	if got := h.tick(nodeNow); got != 1 {
		t.Fatalf("tick fired %d, want the one due", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || !rows[0].FiredAt.Equal(fleettime.StoredStarted(fleetNow)) {
		t.Fatalf("the ledger holds %+v, want one fire stamped %v on the fleet's time", rows, fleetNow)
	}
}
