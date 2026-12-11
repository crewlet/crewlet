package iamdomain_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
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
// broker_at, so the publisher's own clock moves no row across a horizon.
// Half an hour past the session horizon on the log's clock, a publisher an
// hour behind still finds the rows; half an hour short of it, one an hour
// ahead finds none.
//
// Mutation: resolve the horizons on the writer's Now again, and this is red.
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

// openSession opens one session for a person and applies it.
func (r *writeRig) openSession(person string, expires time.Time) string {
	r.t.Helper()
	lineage := uuid.Must(uuid.NewV7()).String()
	if err := r.during(func() error {
		_, err := r.writer.OpenSession(r.t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person, AbsoluteExpiresAt: fleettime.StoredDeadline(expires),
			OpID: "session:" + lineage,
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
