package iamdomain_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/store"
)

// THE PUBLISHER HALF OF THE SWEEP, through the real broker. sweep_test.go holds
// the applier to "a position, never a clock"; this holds the positions to coming
// from the one publisher, once, and every node to deleting what it sent,
// whatever its own clock reads.

// the two horizons every case here sweeps at, which are the shipped defaults.
var defaultHorizons = iamdomain.Horizons{
	Changes:  400 * 24 * time.Hour,
	Sessions: 90 * 24 * time.Hour,
}

// TWO NODES WITH SKEWED CLOCKS DELETE IDENTICAL ROWS: the position decides.
//
// Node A publishes with its clock ninety-five days past the broker's (the
// session trail past its horizon, the change trail not) and applies on a batch
// clock of 2023; node B applies the SAME log a year later. They must end
// byte-for-byte alike, and the control is that something was deleted: two
// untouched estates would pass on a publisher that published nothing.
func TestTwoNodesWithSkewedClocksDeleteIdenticalRows(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	peer := newFollower(t, "node-b", brokerAt.Add(365*24*time.Hour))

	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// THE FIRST PASSWORD LINK OPEN PAST EVERY SWEEP HERE (they run at the wall
		// clock): a lapsed link is a credential the sweep collects, making its
		// bucket due for a reason no case names.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	live := rig.openSession(person, wall.Add(365*24*time.Hour))
	ended := rig.openSession(person, wall.Add(365*24*time.Hour))
	rig.closeSession(person, ended, "logout")
	lapsed := rig.openSession(person, wall.Add(time.Hour))

	sweeper := rig.sweeper(wall.Add(95 * 24 * time.Hour))
	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		var err error
		report, err = sweepOn(t.Context(), sweeper, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	peer.follow(rig)

	// THE CONTROL FIRST: something was due, published and deleted.
	if len(report.Published) == 0 {
		t.Fatalf("the sweep published nothing (plan %+v) — the session trail "+
			"is ninety-five days old against a ninety-day horizon", report.Plan)
	}
	for _, node := range []struct {
		name string
		db   store.ReplicatedHandle
	}{{"node-a", rig.db}, {"node-b", peer.db}} {
		if n := countRows(t, node.db, `SELECT COUNT(*) FROM iam_history
			WHERE class = 'session'`); n != 0 {
			t.Errorf("%s kept %d session-trail rows past their horizon", node.name, n)
		}
		if n := countRows(t, node.db, `SELECT COUNT(*) FROM iam_history
			WHERE class = 'change'`); n == 0 {
			t.Errorf("%s swept the change trail, which is a year inside its "+
				"four-hundred-day horizon", node.name)
		}
		lineages := strings.Join(columnOf(t, node.db,
			`SELECT lineage FROM iam_sessions ORDER BY lineage`), ",")
		if lineages != live {
			t.Errorf("%s holds sessions %q, want only the live one %q — the "+
				"ended session (%s) and the one past its deadline (%s) are a week "+
				"past presentable", node.name, lineages, live, ended, lapsed)
		}
	}

	// AND THE TWO NODES AGREE, which is the whole of the claim.
	if a, b := estateOf(t, rig.db), estateOf(t, peer.db); a != b {
		t.Fatalf("two nodes a year apart on their batch clocks hold different "+
			"estates after one sweep:\n node-a: %s\n node-b: %s", a, b)
	}
}

// A BUCKET IS SWEPT ONCE SOMETHING IN IT IS A SLACK PAST ITS HORIZON, and not
// before. Twelve hours past, the tick publishes NOTHING; a day and an hour past,
// the one bucket holding the rows gets exactly one record, and planning again at
// the same instant finds nothing due, because that record took everything past
// the horizon.
func TestABucketIsSweptOnlyOnceItIsASlackPastItsHorizon(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// Open past every sweep here, for the case above's reason.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	rig.openSession(person, wall.Add(365*24*time.Hour))
	rig.drain()
	end, err := rig.log.End(t.Context())
	if err != nil {
		t.Fatalf("End: %v", err)
	}

	early := rig.sweeper(wall.Add(defaultHorizons.Sessions + 12*time.Hour))
	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		report, err = sweepOn(t.Context(), early, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if report.Plan.Sessions == 0 {
		t.Fatal("the plan found no session row past its horizon, so this case " +
			"is not exercising the slack at all")
	}
	if len(report.Plan.Due) != 0 || len(report.Published) != 0 {
		t.Fatalf("twelve hours past the horizon the tick published %v (due %v) — "+
			"a bucket is swept a slack past its horizon, or this publisher "+
			"writes a record per bucket per tick", report.Published, report.Plan.Due)
	}
	if after, _ := rig.log.End(t.Context()); after != end {
		t.Fatalf("the log moved from %d to %d on a tick with nothing due", end, after)
	}

	late := rig.sweeper(wall.Add(defaultHorizons.Sessions + 25*time.Hour))
	if err := rig.during(func() error {
		report, err = sweepOn(t.Context(), late, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	want := iamdomain.BucketOf(person)
	if len(report.Published) != 1 || report.Published[0] != want {
		t.Fatalf("a day and an hour past the horizon the tick published %v, "+
			"want exactly the one bucket holding the rows (%s)",
			report.Published, want)
	}
	again, err := late.PlanSweep(t.Context(), logAt(late.Now()), defaultHorizons)
	if err != nil {
		t.Fatalf("PlanSweep: %v", err)
	}
	if len(again.Due) != 0 {
		t.Errorf("the bucket is still due (%v) at the instant it was swept — the "+
			"record must take everything past the horizon, or the next tick "+
			"publishes again", again.Due)
	}
}

// A PUBLISHER AN HOUR OFF THE LOG RESOLVES THE SAME POSITIONS (ADR-0210): the
// horizons are judged on the log's clock, which stamped every row's
// broker_at, so the publisher's own clock moves no row across a horizon, nor
// the bound on what the broker stamped. Half an hour past the session horizon
// on the log's clock, a publisher an hour behind still finds the rows; half an
// hour short of it, one an hour ahead finds none.
//
// Mutation: resolve the horizons, or Closed, on the writer's Now or its fleet's
// time again, and this is red.
func TestAPublisherAnHourOffTheLogResolvesTheSamePositions(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// Open past every sweep here, for the first case's reason.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	rig.openSession(person, wall.Add(365*24*time.Hour))
	rig.drain()

	for _, c := range []struct {
		name string
		log  time.Time
		skew time.Duration
		past bool
	}{
		{"half an hour past, the publisher an hour behind", wall.Add(defaultHorizons.Sessions + 30*time.Minute), -time.Hour, true},
		{"half an hour short, the publisher an hour ahead", wall.Add(defaultHorizons.Sessions - 30*time.Minute), time.Hour, false},
	} {
		inStep, err := rig.sweeper(c.log).PlanSweep(t.Context(), logAt(c.log), defaultHorizons)
		if err != nil {
			t.Fatalf("%s: PlanSweep in step: %v", c.name, err)
		}
		if past := inStep.Sessions != 0; past != c.past {
			t.Fatalf("%s: in step, the session trail is past its horizon: %v, want %v — the case "+
				"is not straddling the horizon", c.name, past, c.past)
		}
		off, err := rig.sweeper(c.log.Add(c.skew)).PlanSweep(t.Context(), logAt(c.log), defaultHorizons)
		if err != nil {
			t.Fatalf("%s: PlanSweep off the log: %v", c.name, err)
		}
		if off.Sessions != inStep.Sessions || off.Changes != inStep.Changes {
			t.Errorf("%s: resolved sessions below %d and changes below %d, want the in-step %d and %d",
				c.name, off.Sessions, off.Changes, inStep.Sessions, inStep.Changes)
		}
		if !off.Closed.Equal(inStep.Closed) {
			t.Errorf("%s: bounded what the broker stamped at %s, want the in-step %s",
				c.name, off.Closed, inStep.Closed)
		}
	}
}

// THE SWEEP IS ADMIN'S, and using the company's apps is not it: a party using
// every app is refused before anything is read; the control is the node's own
// permission, which the duty publishes with.
func TestTheSweepIsAdmins(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	// NARROWED to the apps: the rig's own party holds every permission,
	// so the gate is exercised by saying which one is missing.
	user := rig.writer.As(principalNamed("ana.user", iam.KindPerson, iam.Apps))
	_, err := sweepOn(t.Context(), user, defaultHorizons)
	if !errors.Is(err, iamdomain.ErrRefused) {
		t.Fatalf("a party using every app swept the trail (err %v) — the "+
			"deployment decides how long its own trail is kept", err)
	}
	// THE LOG'S OWN CLOCK, read off its stream's leader, as the duty reads it.
	if _, err := rig.sweeper(time.Now()).Sweep(t.Context(), rig.log, defaultHorizons); err != nil {
		t.Fatalf("the deployment's own writer was refused: %v", err)
	}
}

// A ZERO HORIZON IS REFUSED, never read as "keep nothing", which would empty
// the trail on the first tick.
func TestAZeroHorizonIsRefused(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	for _, h := range []iamdomain.Horizons{
		{Changes: defaultHorizons.Changes},
		{Sessions: defaultHorizons.Sessions},
	} {
		if _, err := rig.sweeper(time.Now()).PlanSweep(t.Context(), rig.log, h); err == nil {
			t.Errorf("horizons %+v planned a sweep", h)
		}
	}
}

// AN INSTANT THE BROKER STAMPED IS JUDGED ON THE LOG'S CLOCK, WHATEVER THE
// NODE'S OR THE FLEET'S CLOCK READS (ADR-0210): a session's end and an
// invitation's redemption are the stream leader's instants, so the publisher
// bounds them on that leader's clock. A second past the row grace and the slack
// on the log's clock they go though the publisher reads an hour behind; a
// second short they stay though it reads an hour ahead.
//
// Mutation: bound Closed on the writer's Now or its fleet's time, and both
// cases are red.
func TestAnInstantTheBrokerStampedIsJudgedOnTheLogsClockWhateverTheNodeReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		past time.Duration
		skew time.Duration
		gone bool
	}{
		{"a second past, the publisher an hour behind", time.Second, -time.Hour, true},
		{"a second short, the publisher an hour ahead", -time.Second, time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := uuid.Must(uuid.NewV7()).String()
			wall := time.Now().UTC()
			if err := rig.enrol(iamdomain.Creation{
				PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
				Name: "Sarah Chen", Email: "sarah.chen@example.com",
				Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
				// Open past every sweep here, for TestTwoNodesWithSkewedClocksDeleteIdenticalRows' reason.
				LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
				OpID:          "enrol-sarah", Reason: "the joiner",
			}); err != nil {
				t.Fatalf("enrol: %v", err)
			}
			lineage := rig.openSession(person, wall.Add(365*24*time.Hour))
			rig.closeSession(person, lineage, "logout")
			ended := brokerStamp(t, rig.db, `SELECT ended_at FROM iam_sessions WHERE lineage = '`+lineage+`'`)
			plantRedeemed(t, rig.db, "invite-sarah", ended, iamdomain.BucketOf(person))

			log := ended.Add(iamdomain.SessionRowGrace + iamdomain.SweepSlack + c.past)
			if err := rig.during(func() error {
				_, err := rig.sweeper(log.Add(c.skew)).Sweep(t.Context(), logAt(log), defaultHorizons)
				return err
			}); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			sessions := countRows(t, rig.db, `SELECT COUNT(*) FROM iam_sessions`)
			invites := countRows(t, rig.db, `SELECT COUNT(*) FROM iam_invites`)
			if gone := sessions == 0 && invites == 0; gone != c.gone ||
				(sessions == 0) != (invites == 0) {
				t.Errorf("the sweep left %d ended sessions and %d redeemed invitations, "+
					"want both gone: %v", sessions, invites, c.gone)
			}
		})
	}
}

// A FLEET DEADLINE IS JUDGED ON THE FLEET'S TIME, WHATEVER THE LOG'S CLOCK
// READS: a session's absolute deadline and an invitation's expiry are stamped
// at the fleet's latest by whichever node issued them, so the log's leader, an
// hour off the fleet, moves neither across the row grace.
//
// Mutation: bound Expired on the log's clock, and both cases are red.
func TestAFleetDeadlineIsJudgedOnFleetTimeWhateverTheLogsClockReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		past time.Duration
		skew time.Duration
		gone bool
	}{
		{"a second past, the log an hour behind", time.Second, -time.Hour, true},
		{"a second short, the log an hour ahead", -time.Second, time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := uuid.Must(uuid.NewV7()).String()
			wall := time.Now().UTC().Truncate(time.Millisecond)
			deadline := wall.Add(time.Hour)
			if err := rig.enrol(iamdomain.Creation{
				PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
				Name: "Sarah Chen", Email: "sarah.chen@example.com",
				Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
				// Open past every sweep here, for TestTwoNodesWithSkewedClocksDeleteIdenticalRows' reason.
				LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
				OpID:          "enrol-sarah", Reason: "the joiner",
			}); err != nil {
				t.Fatalf("enrol: %v", err)
			}
			rig.openSession(person, deadline)
			plantExpiring(t, rig.db, "invite-sarah", deadline, iamdomain.BucketOf(person))

			fleet := deadline.Add(iamdomain.SessionRowGrace + iamdomain.SweepSlack + c.past)
			if err := rig.during(func() error {
				_, err := rig.sweeper(fleet).Sweep(t.Context(), logAt(fleet.Add(c.skew)), defaultHorizons)
				return err
			}); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			sessions := countRows(t, rig.db, `SELECT COUNT(*) FROM iam_sessions`)
			invites := countRows(t, rig.db, `SELECT COUNT(*) FROM iam_invites`)
			if gone := sessions == 0 && invites == 0; gone != c.gone ||
				(sessions == 0) != (invites == 0) {
				t.Errorf("the sweep left %d lapsed sessions and %d lapsed invitations, "+
					"want both gone: %v", sessions, invites, c.gone)
			}
		})
	}
}

// THE LOG'S CLOCK IS READ ONCE PER TICK: every bucket's record carries the one
// reading the plan made, so sixty-four records never hold sixty-four instants
// of a clock that moves between them.
//
// Mutation: read the log's clock again for each bucket's record, and this is
// red.
func TestTheLogsClockIsReadOncePerTick(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// Open past every sweep here, for TestTwoNodesWithSkewedClocksDeleteIdenticalRows' reason.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	lineage := rig.openSession(person, wall.Add(365*24*time.Hour))
	rig.closeSession(person, lineage, "logout")

	at := wall.Add(defaultHorizons.Sessions + 2*iamdomain.SweepSlack)
	log := &readsOf{at: at}
	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		var err error
		report, err = rig.sweeper(at).Sweep(t.Context(), log, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(report.Published) == 0 {
		t.Fatalf("the tick published nothing (plan %+v), so it cannot show how "+
			"often a record reads the clock", report.Plan)
	}
	if n := log.reads.Load(); n != 1 {
		t.Errorf("one tick publishing %d records read the log's clock %d times, want once",
			len(report.Published), n)
	}
}

// NO LOG CLOCK, NO CLOSED: a tick that cannot read the identity log's clock
// resolves no horizon and no bound on what the log stamped, so those rows wait
// for a tick that reads it; nothing stands in for the clock (ADR-0210). The
// fleet's deadlines are still collected, the record still says it judges what
// the log stamped, and the error is returned.
//
// Mutation: fall back to the fleet's time for Closed, and the ended session is
// collected.
func TestAnUnreadLogClockBoundsNothingTheLogStamped(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// Open past every sweep here, for TestTwoNodesWithSkewedClocksDeleteIdenticalRows' reason.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	ended := rig.openSession(person, wall.Add(365*24*time.Hour))
	rig.closeSession(person, ended, "logout")
	lapsed := rig.openSession(person, wall.Add(time.Hour))

	fleet := wall.Add(defaultHorizons.Sessions + 2*iamdomain.SweepSlack)
	var (
		report iamdomain.SweepReport
		swept  error
	)
	if err := rig.during(func() error {
		report, swept = rig.sweeper(fleet).Sweep(t.Context(), logUnread{}, defaultHorizons)
		return nil
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if !errors.Is(swept, errLogUnread) {
		t.Errorf("the sweep returned %v, want the log's clock it could not read", swept)
	}
	plan := report.Plan
	if !plan.Closed.IsZero() || plan.Changes != 0 || plan.Sessions != 0 {
		t.Errorf("with no log clock the plan bounds Closed at %s and the trail below "+
			"changes %d and sessions %d, want none", plan.Closed, plan.Changes, plan.Sessions)
	}
	if len(report.Published) == 0 {
		t.Fatalf("the tick published nothing (plan %+v), but a session is a week "+
			"past its fleet deadline", plan)
	}
	if got := strings.Join(columnOf(t, rig.db,
		`SELECT lineage FROM iam_sessions ORDER BY lineage`), ","); got != ended {
		t.Errorf("the sweep left sessions %q, want only the ended one %s (the one "+
			"past its deadline, %s, is collected on fleet time)", got, ended, lapsed)
	}
	if needs := rig.lastNeeds(); !slices.Equal(needs, []string{"Sweep.Closed"}) {
		t.Errorf("a sweep that read no log clock names %q, so a build that does not "+
			"read Closed would collect what the log stamped against Expired", needs)
	}
}

// --- helpers ---------------------------------------------------------------- //

// sweeper is this rig's writer acting as the node, with its clock at `now` and
// its fleet's time there too, unmeasured: the instant the case set is both
// edges.
func (r *writeRig) sweeper(now time.Time) *iamdomain.Writer {
	w := r.writer.As(principalNamed("node-a", iamdomain.NodeKind, []iam.Grant{iam.GrantAdmin}))
	w.Now = func() time.Time { return now }
	w.Fleet = fleetAt(now)
	return w
}

// sweepOn is w's sweep with the log's clock at w's own instant: a publisher in
// step with the log.
func sweepOn(ctx context.Context, w *iamdomain.Writer, h iamdomain.Horizons) (iamdomain.SweepReport, error) {
	return w.Sweep(ctx, logAt(w.Now()), h)
}

// logAt is an identity log whose clock reads at.
type logAt time.Time

func (l logAt) Clock(context.Context) (time.Time, error) { return time.Time(l), nil }

// errLogUnread is what [logUnread] answers.
var errLogUnread = errors.New("the identity log's leader did not answer")

// logUnread is an identity log whose clock cannot be read.
type logUnread struct{}

func (logUnread) Clock(context.Context) (time.Time, error) { return time.Time{}, errLogUnread }

// lastNeeds is the versioned fields the newest record on the rig's log names,
// as the framework reads them.
func (r *writeRig) lastNeeds() []string {
	r.t.Helper()
	last, err := r.log.End(r.t.Context())
	if err != nil {
		r.t.Fatalf("read the log's end: %v", err)
	}
	_, payload, _, ok, err := r.log.At(r.t.Context(), last)
	if err != nil || !ok {
		r.t.Fatalf("read record %d: %v (present %v)", last, err, ok)
	}
	body, verdict := r.verifier.Open(payload)
	if verdict != recordseal.Verified {
		r.t.Fatalf("record %d did not verify: %s", last, verdict)
	}
	env, err := iamdomain.Domain{}.Envelope(body)
	if err != nil {
		r.t.Fatalf("envelope record %d: %v", last, err)
	}
	return env.Needs
}

// readsOf is an identity log whose clock reads at and counts its readings.
type readsOf struct {
	at    time.Time
	reads atomic.Int32
}

func (l *readsOf) Clock(context.Context) (time.Time, error) {
	l.reads.Add(1)
	return l.at, nil
}

// brokerStamp reads the one millisecond instant query answers: a column the
// applier stamped from the broker.
func brokerStamp(t *testing.T, db store.ReplicatedHandle, query string) time.Time {
	t.Helper()
	var ms int64
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), query).Scan(&ms)
	}); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	if ms <= 0 {
		t.Fatalf("%q holds no instant", query)
	}
	return time.UnixMilli(ms).UTC()
}

// plantRedeemed writes an invitation the broker stamped redeemed at `at`.
func plantRedeemed(t *testing.T, db store.ReplicatedHandle, id string, at time.Time, b iamdomain.Bucket) {
	t.Helper()
	plantInvite(t, db, id, at.UnixMilli(), 0, b)
}

// plantExpiring writes an open invitation whose fleet deadline is `deadline`.
func plantExpiring(t *testing.T, db store.ReplicatedHandle, id string, deadline time.Time, b iamdomain.Bucket) {
	t.Helper()
	plantInvite(t, db, id, 0, deadline.UnixMilli(), b)
}

func plantInvite(t *testing.T, db store.ReplicatedHandle, id string, redeemed, expires int64,
	b iamdomain.Bucket) {

	t.Helper()
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO iam_invites
				(id, email_blind, redeemed_at, expires_at, bucket, created_at,
				 version, document)
			VALUES (?, ?, ?, ?, ?, 1, 1, x'')`, id, "blind-"+id, redeemed,
			expires, int64(b))
		return err
	}); err != nil {
		t.Fatalf("plant invitation %s: %v", id, err)
	}
}

// openSession opens one session for a person and applies it.
func (r *writeRig) openSession(person string, expires time.Time) string {
	r.t.Helper()
	lineage := uuid.Must(uuid.NewV7()).String()
	proof := r.proved(person)
	if err := r.during(func() error {
		_, err := r.writer.OpenSession(r.t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person, AbsoluteExpiresAt: fleettime.StoredDeadline(expires),
			OpID: "session:" + lineage, Proof: proof,
		})
		return err
	}); err != nil {
		r.t.Fatalf("open a session: %v", err)
	}
	return lineage
}

// closeSession ends one of person's sessions and applies it.
func (r *writeRig) closeSession(person, lineage, reason string) {
	r.t.Helper()
	if err := r.during(func() error {
		_, err := r.writer.CloseSession(r.t.Context(), lineage, person, reason,
			"close:"+lineage)
		return err
	}); err != nil {
		r.t.Fatalf("close a session: %v", err)
	}
}

// follower is a second node: its own store and applier, fed the log another
// node writes, on a batch clock of its own.
type follower struct {
	t        *testing.T
	db       store.ReplicatedHandle
	applier  *iamdomain.Applier
	now      time.Time
	consumed uint64
}

func newFollower(t *testing.T, nodeID string, now time.Time) *follower {
	t.Helper()
	db := openNodeEstate(t, "the second node's store")
	return &follower{t: t, db: db, applier: iamdomain.NewApplier(nodeID, nil), now: now}
}

// follow applies whatever the rig's log holds past what this node has.
func (f *follower) follow(rig *writeRig) {
	f.t.Helper()
	consumed, err := applyLog(f.t, rig.log, rig.verifier, f.db, f.applier,
		f.consumed, f.now, nil)
	f.consumed = consumed
	if err != nil {
		f.t.Fatalf("the second node could not follow the log: %v", err)
	}
}

// estateOf renders the replicated rows a sweep touches, in key order, as one
// string two nodes either agree on or do not.
func estateOf(t *testing.T, db store.ReplicatedHandle) string {
	t.Helper()
	var out []string
	for _, query := range []string{
		`SELECT id || '|' || class || '|' || bucket || '|' || version
		   FROM iam_history ORDER BY id`,
		`SELECT lineage || '|' || person_id || '|' || ended_at || '|' ||
		        absolute_expires_at || '|' || version
		   FROM iam_sessions ORDER BY lineage`,
		`SELECT id || '|' || stage || '|' || login || '|' || version
		   FROM iam_people ORDER BY id`,
		`SELECT id || '|' || redeemed_at || '|' || expires_at
		   FROM iam_invites ORDER BY id`,
		`SELECT id || '|' || person_id || '|' || created_at || '|' ||
		        revoked_at || '|' || expires_at || '|' || version
		   FROM iam_credentials ORDER BY id`,
	} {
		out = append(out, strings.Join(columnOf(t, db, query), ";"))
	}
	return strings.Join(out, "\n")
}

// columnOf reads one text column out of a node's replicated estate.
func columnOf(t *testing.T, db store.ReplicatedHandle, query string) []string {
	t.Helper()
	var out []string
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), query)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				return err
			}
			out = append(out, value)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return out
}

// countRows reads one count out of a node's replicated estate.
func countRows(t *testing.T, db store.ReplicatedHandle, query string) int {
	t.Helper()
	var n int
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), query).Scan(&n)
	}); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// A SESSION ANOTHER NODE STAMPED IS NEVER SWEPT EARLY: a sweeping node whose
// clock runs forty minutes ahead of the fleet's, measured within two seconds,
// collects a session whose absolute deadline another node stamped only once
// the fleet's time, at its earliest, is the row grace and the slack past it.
// On its own clock the row is forty minutes overdue, and still kept.
//
// Mutation: bound the sweep at the latest the fleet's time can be, or at the
// node's own clock, and the first sweep collects the row two seconds early.
func TestASessionAnotherNodeStampedIsNeverSweptEarly(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	wall := time.Now().UTC().Truncate(time.Second)
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com",
		Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		// Open past every sweep here, for TestTwoNodesWithSkewedClocksDeleteIdenticalRows' reason.
		LinkExpiresAt: fleettime.StoredDeadline(wall.Add(365 * 24 * time.Hour)),
		OpID:          "enrol-sarah", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	deadline := wall.Add(time.Hour)
	lineage := rig.openSession(person, deadline)
	const ahead, within = 40 * time.Minute, 2 * time.Second
	sweepAt := func(fleet time.Time) string {
		t.Helper()
		raw := fleet.Add(ahead)
		clock := fleettime.New(func() time.Time { return raw },
			func() (time.Duration, time.Duration, bool) { return ahead, within, true })
		if err := rig.during(func() error {
			w := rig.sweeper(raw)
			w.Fleet = clock
			_, err := w.Sweep(t.Context(), logAt(raw), defaultHorizons)
			return err
		}); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		return strings.Join(columnOf(t, rig.db, `SELECT lineage FROM iam_sessions`), ",")
	}
	over := deadline.Add(iamdomain.SessionRowGrace + iamdomain.SweepSlack)
	if held := sweepAt(over.Add(within - time.Second)); held != lineage {
		t.Fatalf("a second short of the bound on the fleet's earliest time the sweep left %q, want %s kept",
			held, lineage)
	}
	if held := sweepAt(over.Add(within + time.Minute)); held != "" {
		t.Errorf("a minute past the bound on the fleet's earliest time the sweep kept %q", held)
	}
}
