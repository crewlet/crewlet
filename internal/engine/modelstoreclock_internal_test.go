package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/statelog"
)

// askedAt is the instant a person asked, on the true clock, in every case here.
var askedAt = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// clockedRetryNode is a node on fleet whose own clock reads *at, with the plan
// entry's two windows held: a plan-wide one opened at wide and one scoped to
// its model opened at scoped, each in force for hours. No watch runs: a case
// hands it each record as the watch would.
func clockedRetryNode(t *testing.T, fleet coord.Fleet, at *time.Time, wide, scoped time.Time) (*Engine, *harness.Provider) {
	t.Helper()
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus"})
	e := epochEngine(c)
	e.backends = &Backends{Fleet: fleet}
	e.clock = func() time.Time { return *at }
	p := planOf(t, c)
	p.Plan().Hold(harness.SitOut{Since: wide, Until: wide.Add(5 * time.Hour), Window: llm.LimitSession})
	p.Plan().Hold(harness.SitOut{Since: scoped, Until: scoped.Add(5 * time.Hour), Window: llm.LimitModel,
		Model: "opus"})
	return e, p
}

// heldWindows reports which of p's two windows are in force at at.
func heldWindows(p *harness.Provider, at time.Time) (wide, scoped bool) {
	for _, out := range p.Plan().State(at).SittingOut {
		if out.Model == "" {
			wide = true
		} else {
			scoped = true
		}
	}
	return wide, scoped
}

// askRetry puts a clear of the plan entry on fleet and reads it back as a watch
// would hand it over: with the register's stamp.
func askRetry(t *testing.T, fleet coord.Fleet) coord.ModelRetry {
	t.Helper()
	if _, err := fleet.PutModelRetry(t.Context(), coord.ModelRetry{Key: "plan", Mode: coord.RetryClear,
		Ask: uuid.New(), By: person.Name, ByKind: person.Kind, OperatorID: person.OperatorID}); err != nil {
		t.Fatalf("PutModelRetry: %v", err)
	}
	r, found, err := fleet.ModelRetry(t.Context(), "plan")
	if err != nil || !found || r.StoredAt.IsZero() {
		t.Fatalf("the retry read back as %+v (found %v, %v), want it stamped", r, found, err)
	}
	return r
}

// A RETRY CLEARS WHAT WAS OPENED BEFORE THE ASK ON EVERY NODE'S OWN CLOCK: each
// node carries the ask onto its clock as the instant it heard the record less
// the record's age on the register's clock, and compares that only with the
// instants its own windows opened at. So nodes an hour ahead of the register,
// an hour behind and on it each clear the window opened a minute before the ask
// and keep the one opened a minute after, though they hear it ten minutes on.
//
// Mutation: clear at the register's stamp itself, at the hearing with no age,
// or at the hearing plus the age, and a node goes red.
func TestARetryClearsWhatWasOpenedBeforeTheAskOnEveryNodesOwnClock(t *testing.T) {
	t.Parallel()
	store := askedAt
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return store }
	r := askRetry(t, fleet)
	store = askedAt.Add(10 * time.Minute)
	for name, skew := range map[string]time.Duration{
		"a node an hour ahead": time.Hour, "a node an hour behind": -time.Hour, "a node on time": 0,
	} {
		at := askedAt.Add(10*time.Minute + skew)
		e, p := clockedRetryNode(t, fleet, &at, askedAt.Add(skew-time.Minute), askedAt.Add(skew+time.Minute))
		e.applyModelRetry(t.Context(), r)
		if wide, scoped := heldWindows(p, at); wide || !scoped {
			t.Errorf("%s holds the window opened before the ask: %v, after it: %v; want only the later",
				name, wide, scoped)
		}
	}
}

// A NODE THAT HEARS LATE KEEPS WHAT IT OPENED AFTER THE ASK: a watch lost for an
// hour delivers the record an hour on, and the window this node opened half an
// hour after the ask is a vendor's word the person never saw, so it stands.
//
// Mutation: clear at the hearing with no age, and this is red.
func TestANodeThatHearsLateKeepsWhatItOpenedAfterTheAsk(t *testing.T) {
	t.Parallel()
	store := askedAt
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return store }
	r := askRetry(t, fleet)
	store = askedAt.Add(time.Hour)
	at := store
	e, p := clockedRetryNode(t, fleet, &at, askedAt.Add(-time.Minute), askedAt.Add(30*time.Minute))
	e.applyModelRetry(t.Context(), r)
	if wide, scoped := heldWindows(p, at); wide || !scoped {
		t.Errorf("an hour late, the node holds the window opened before the ask: %v, half an hour "+
			"after it: %v; want only the later", wide, scoped)
	}
}

// AN ASK IS APPLIED ONCE, AND EVERY OTHER ASK IS APPLIED: a re-watch delivers
// the record it holds again, which clears nothing a second time (a window held
// since from a report before the ask, as a probe's sibling hands over, stands);
// and a new ask is applied even where the register stamped it earlier than the
// last, as a failover to a leader behind does.
//
// Mutation: apply an ask again, or skip one stamped no later than the last
// applied, and this is red.
func TestAnAskIsAppliedOnce(t *testing.T) {
	t.Parallel()
	store := askedAt
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return store }
	first := askRetry(t, fleet)
	at := askedAt
	e, p := clockedRetryNode(t, fleet, &at, askedAt.Add(-time.Minute), askedAt.Add(30*time.Second))
	e.applyModelRetry(t.Context(), first)
	p.Plan().Hold(harness.SitOut{Since: askedAt.Add(-30 * time.Second), Until: askedAt.Add(5 * time.Hour),
		Window: llm.LimitSession})
	e.applyModelRetry(t.Context(), first)
	if wide, _ := heldWindows(p, at); !wide {
		t.Fatal("the ask heard again cleared a window held since it was applied")
	}
	store = askedAt.Add(-time.Hour)
	second := askRetry(t, fleet)
	if !second.StoredAt.Before(first.StoredAt) {
		t.Fatalf("the premise: the second ask is stamped %v, before the first's %v", second.StoredAt, first.StoredAt)
	}
	e.applyModelRetry(t.Context(), second)
	if wide, scoped := heldWindows(p, at); wide || !scoped {
		t.Errorf("a new ask stamped earlier holds the window opened before it: %v, after it: %v; "+
			"want only the later", wide, scoped)
	}
}

// unreadClock is a fleet whose register's clock cannot be read, its twin
// embedded under [memoryFleet] so the Fleet method stays promoted.
type unreadClock struct{ *memoryFleet }

func (unreadClock) StoreClock(context.Context, coord.BucketClock) (time.Time, error) {
	return time.Time{}, errors.New("the register's leader is not answering")
}

// A RETRY HEARD WHILE THE REGISTER'S CLOCK CANNOT BE READ CLEARS AT THE HEARING:
// the record's age is taken as none, so the node clears what it opened before it
// heard the record, those since the ask included, which is the way the person
// asked; the watch will not deliver it again for a later try.
//
// Mutation: leave the ask unapplied on an unread clock, and this is red.
func TestARetryHeardOnAnUnreadClockClearsAtTheHearing(t *testing.T) {
	t.Parallel()
	store := askedAt
	backing := coordmemory.NewFleet()
	backing.Clock = func() time.Time { return store }
	r := askRetry(t, backing)
	at := askedAt.Add(10 * time.Minute)
	e, p := clockedRetryNode(t, unreadClock{backing}, &at, askedAt.Add(-time.Minute), askedAt.Add(time.Minute))
	e.applyModelRetry(t.Context(), r)
	if wide, scoped := heldWindows(p, at); wide || scoped {
		t.Errorf("an unread clock left the windows held (plan-wide %v, scoped %v), want both cleared", wide, scoped)
	}
}

// statusReader is node-a reading node-b's model row: node-b live on leases, its
// row stamped on fleet's clock, node-a's own clock reading *at.
func statusReader(t *testing.T, fleet *coordmemory.Fleet, at *time.Time, rows ...coord.ModelStatus) *Engine {
	t.Helper()
	leases := coordmemory.New()
	epoch := liveNode(t, leases, "node-b")
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-b", Epoch: epoch,
		At: *at, Models: rows}); err != nil {
		t.Fatalf("node-b's record: %v", err)
	}
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus"})
	e := epochEngine(c)
	e.backends, e.testNode = &Backends{Coord: leases, Fleet: fleet}, "node-a"
	e.clock = func() time.Time { return *at }
	return e
}

// A SIT-OUT IS JUDGED ON THE STATUS BUCKET'S CLOCK: a window a writer an hour
// off the store left ninety minutes to is in force until ninety minutes of the
// bucket's clock pass from its row's stamp, to the second, for "retry now"'s
// check and for the model alarms, whatever the writer's Until or the reader's
// own clock says. The alarm's window is restated on the reader's clock, so it
// ends there when it ends on the bucket's.
//
// Mutation: judge Until against the reader's clock at either site, or restate
// the window at the writer's Until, and this is red.
func TestASitOutIsJudgedOnTheStatusBucketsClock(t *testing.T) {
	t.Parallel()
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		for when, sitting := range map[time.Duration]bool{
			90*time.Minute - time.Second: true, 90*time.Minute + time.Second: false,
		} {
			stamped := askedAt
			fleet := coordmemory.NewFleet()
			fleet.Clock = func() time.Time { return stamped }
			writer := stamped.Add(skew)
			reader := stamped.Add(-skew)
			e := statusReader(t, fleet, &reader, coord.ModelStatus{Key: "plan", SignIn: "token",
				SittingOut: &coord.ModelSitOut{Until: writer.Add(90 * time.Minute), Since: writer,
					Left: 90 * time.Minute, Window: "weekly"}})
			stamped, reader = askedAt.Add(when), askedAt.Add(when-skew)

			got, err := e.fleetSitsOut(t.Context(), "plan")
			if err != nil || got != sitting {
				t.Errorf("writer %v off, %v after the stamp: retry now reads it sitting out %v (%v), want %v",
					skew, when, got, err, sitting)
			}
			var r statelog.Reading
			e.entriesReading(t.Context(), reader, &r)
			out := conditionOf(t, r.Models, "plan").SittingOut
			if (out != nil) != sitting {
				t.Errorf("writer %v off, %v after the stamp: the alarm's window is %+v, want one: %v",
					skew, when, out, sitting)
				continue
			}
			if out != nil && !out.Until.Equal(reader.Add(90*time.Minute-when)) {
				t.Errorf("writer %v off: the alarm's window ends %v, want the reader's now plus what is left", skew, out.Until)
			}
			raised := false
			for _, a := range statelog.Evaluate(r) {
				raised = raised || a.Kind == statelog.KindLLMLimit
			}
			if raised != sitting {
				t.Errorf("writer %v off, %v after the stamp: llm_limit raised %v, want %v", skew, when, raised, sitting)
			}
		}
	}
}

// THE LATEST WINDOW ACROSS NODES IS THE ONE WITH THE MOST LEFT on the bucket's
// clock, never the one whose writer named the latest instant: a writer two hours
// ahead naming a window thirty minutes from its own now ends it before one with
// an hour left on a writer on time.
//
// Mutation: pick the latest across nodes by Until, and this is red.
func TestTheLatestWindowAcrossNodesIsTheOneWithTheMostLeft(t *testing.T) {
	t.Parallel()
	stamped := askedAt
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return stamped }
	reader := askedAt
	ahead := askedAt.Add(2 * time.Hour)
	e := statusReader(t, fleet, &reader, coord.ModelStatus{Key: "plan", SignIn: "token",
		SittingOut: &coord.ModelSitOut{Until: ahead.Add(30 * time.Minute), Since: ahead, Left: 30 * time.Minute,
			Window: "session"}})
	epoch := liveNode(t, e.backends.Coord, "node-c")
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-c", Epoch: epoch,
		At: askedAt, Models: []coord.ModelStatus{{Key: "plan", SignIn: "token",
			SittingOut: &coord.ModelSitOut{Until: askedAt.Add(time.Hour), Since: askedAt, Left: time.Hour,
				Window: "weekly"}}}}); err != nil {
		t.Fatalf("node-c's record: %v", err)
	}
	var r statelog.Reading
	e.entriesReading(t.Context(), reader, &r)
	out := conditionOf(t, r.Models, "plan").SittingOut
	if out == nil || out.Window != "weekly" || !out.Until.Equal(reader.Add(time.Hour)) {
		t.Errorf("the entry's window = %+v, want node-c's weekly one, an hour from the reader's now", out)
	}
}

// A WAIT IS COUNTED FROM THE ROW'S STAMP, NEVER EARLY: a seat that had waited
// ten minutes when its writer, an hour ahead of the store, built the row has
// waited fifteen once five minutes of the bucket's clock pass, and the wait's
// alarm comes up then and not a second before, whatever the writer's
// ParkedSince says on its clock.
//
// Mutation: date the wait from ParkedSince against the reader's clock, or from
// the stamp without what the writer carried, and this is red.
func TestAWaitIsCountedFromTheRowsStampNeverEarly(t *testing.T) {
	t.Parallel()
	seat := uuid.MustParse("6f1c2a3b-4d5e-5f60-8172-839405a6b7c8")
	for when, waiting := range map[time.Duration]bool{5 * time.Minute: true, 5*time.Minute - time.Second: false} {
		stamped := askedAt
		fleet := coordmemory.NewFleet()
		fleet.Clock = func() time.Time { return stamped }
		writer := askedAt.Add(time.Hour)
		reader := askedAt
		e := statusReader(t, fleet, &reader, coord.ModelStatus{Key: "plan", SignIn: "token",
			SittingOut: &coord.ModelSitOut{Until: writer.Add(time.Hour), Since: writer, Left: time.Hour,
				Window: "weekly"},
			Parked: []coord.ParkedSeat{{Seat: seat, Since: writer.Add(-10 * time.Minute)}}, ParkedCount: 1,
			ParkedSince: writer.Add(-10 * time.Minute), ParkedFor: 10 * time.Minute})
		stamped, reader = askedAt.Add(when), askedAt.Add(when)
		var r statelog.Reading
		e.entriesReading(t.Context(), reader, &r)
		raised := false
		for _, a := range statelog.Evaluate(r) {
			raised = raised || a.Kind == statelog.KindLLMLimitWaiting
		}
		if raised != waiting {
			t.Errorf("%v after the stamp: llm_limit_waiting raised %v, want %v", when, raised, waiting)
		}
	}
}

// modelRowWrites counts the model rows a writer puts on its store.
type modelRowWrites struct {
	*coordmemory.Fleet
	n int
}

func (s *modelRowWrites) PutNodeStatusRow(ctx context.Context, row coord.NodeStatusRow) error {
	if row.Key.Class == coord.NodeStatusModel {
		s.n++
	}
	return s.Fleet.PutNodeStatusRow(ctx, row)
}

// A WINDOW THAT ONLY RUNS DOWN IS NOT REWRITTEN EACH PASS, and a reader judges
// what was written by its stamp: the time left, the wait and every age (the
// answer's, the failure's, a reading's, a home's, a run's) move every pass,
// so they do not decide whether a row moved, and the row stands with the
// spans and the stamp of one write, which together give a reader each to the
// second; a reconcile rewrites them all, and the reader's answer is unchanged.
//
// Mutation: keep the time left, the wait or any age in a row's fingerprint,
// and a pass five seconds on rewrites the row.
func TestAWindowThatOnlyRunsDownIsNotRewrittenEachPass(t *testing.T) {
	t.Parallel()
	var passed time.Duration
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return askedAt.Add(passed) }
	store := &modelRowWrites{Fleet: fleet}
	writerNow := func() time.Time { return askedAt.Add(time.Hour + passed) }
	w := newStatusRecordWriter(store, "node-a", func() (int64, bool) { return 3, true },
		func(context.Context) coord.NodeStatusRecord {
			in := 90*time.Minute - passed
			return coord.NodeStatusRecord{Models: []coord.ModelStatus{{Key: "plan", SignIn: "token",
				SittingOut: &coord.ModelSitOut{Until: askedAt.Add(time.Hour + 90*time.Minute), Since: askedAt,
					Left: 90*time.Minute - passed, Window: "weekly"},
				Parked:      []coord.ParkedSeat{{Seat: uuid.MustParse("3c1e0f52-7a14-4b8e-9d26-5f0a8b7c6d41"), Since: askedAt}},
				ParkedCount: 1, ParkedSince: askedAt, ParkedFor: time.Hour + passed,
				LastAnswer: askedAt, AnsweredAgo: time.Hour + passed,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: askedAt, Ago: time.Hour + passed},
				Limits: []coord.ModelLimit{{Window: "weekly", State: "reached", Seen: askedAt, SeenAgo: time.Hour + passed,
					ResetsAt: askedAt.Add(time.Hour + 90*time.Minute), ResetsIn: &in}},
				Homes: []coord.FleetHome{{Fleet: "opus", Subject: "engineer", Job: "execute", At: askedAt,
					Ago: time.Hour + passed}},
				Running: []coord.FleetRunning{{Fleet: "opus", Subject: "sre", Job: "review", Since: askedAt,
					Ago: time.Hour + passed}}}}}
		}, time.Second, writerNow)
	left := func(step string, want, waited time.Duration) {
		t.Helper()
		records, err := fleet.NodeStatusRecords(t.Context(), coord.NodeStatusRead{Models: true})
		if err != nil || len(records) != 1 || len(records[0].Models) != 1 {
			t.Fatalf("%s: the store reads %+v (%v), want node-a's plan row", step, records, err)
		}
		now, err := coord.ReadStoreNow[coord.InNodeStatus](t.Context(), fleet)
		if err != nil {
			t.Fatalf("%s: ReadStoreNow: %v", step, err)
		}
		if got := records[0].Models[0].SitOutLeft(now); got != want {
			t.Errorf("%s: the row has %v left by the bucket's clock, want %v", step, got, want)
		}
		if got, ok := records[0].Models[0].Waited(now); !ok || got != waited {
			t.Errorf("%s: the row's seat waited %v (%v) by the bucket's clock, want %v", step, got, ok, waited)
		}
		m := records[0].Models[0]
		answered, _ := m.AnswerAge(now)
		failed, _ := m.FailureAge(now)
		limitLeft, _ := m.LimitLeft(m.Limits[0], now)
		if answered != waited || failed != waited || m.LimitAge(m.Limits[0], now) != waited ||
			m.HomeAge(m.Homes[0], now) != waited || m.RunningAge(m.Running[0], now) != waited || limitLeft != want {
			t.Errorf("%s: the row's ages read %v, %v, %v, %v, %v and its reading has %v left by the bucket's "+
				"clock, want %v each and %v", step, answered, failed, m.LimitAge(m.Limits[0], now),
				m.HomeAge(m.Homes[0], now), m.RunningAge(m.Running[0], now), limitLeft, waited, want)
		}
	}
	if !w.pass(t.Context()) || store.n != 1 {
		t.Fatalf("the first pass wrote %d model rows, want 1", store.n)
	}
	passed = 5 * time.Second
	if !w.pass(t.Context()) || store.n != 1 {
		t.Errorf("a pass five seconds on wrote %d model rows, want the first alone", store.n)
	}
	left("five seconds on", 90*time.Minute-5*time.Second, time.Hour+5*time.Second)
	passed += coord.ReconcileInterval
	if !w.pass(t.Context()) || store.n != 2 {
		t.Errorf("a pass a reconcile on wrote %d model rows, want the row rewritten", store.n)
	}
	left("a reconcile on", 90*time.Minute-5*time.Second-coord.ReconcileInterval,
		time.Hour+5*time.Second+coord.ReconcileInterval)
}

// A REFUSAL IS ORDERED AGAINST AN ANSWER BY AGE ON THE STATUS BUCKET'S CLOCK,
// for the "sign-in refused" alarm as for the Models page and the Fleets view
// (coord.SignInRefused): an answer on a writer an hour ahead of the store,
// older than a refusal on a writer on time, leaves the alarm up, and one on a
// writer an hour behind, younger than the refusal, takes it down, whatever
// the two writers' instants say. Two events of one age read refused. The
// order can flip only for events closer than the two rows' writes plus a
// millisecond of rounding, which no clock enters.
//
// Mutation: order the two by their instants, or read a tie as answered, and
// this is red.
func TestARefusalIsOrderedAgainstAnAnswerByAgeOnTheStatusBucketsClock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		skew, ago time.Duration
		refused   bool
	}{
		{"an older answer on a writer an hour ahead", time.Hour, 10 * time.Minute, true},
		{"a younger answer on a writer an hour behind", -time.Hour, 2 * time.Minute, false},
		{"an answer of the refusal's age", time.Hour, 5 * time.Minute, true},
	} {
		stamped := askedAt
		fleet := coordmemory.NewFleet()
		fleet.Clock = func() time.Time { return stamped }
		reader, writer := askedAt.Add(-c.skew), askedAt.Add(c.skew)
		e := statusReader(t, fleet, &reader, coord.ModelStatus{Key: "plan", SignIn: "token", Resolves: true,
			LastAnswer: writer.Add(-c.ago), AnsweredAgo: c.ago})
		epoch := liveNode(t, e.backends.Coord, "node-c")
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-c", Epoch: epoch,
			At: askedAt, Models: []coord.ModelStatus{{Key: "plan", SignIn: "token", Resolves: true,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: askedAt.Add(-5 * time.Minute),
					Ago: 5 * time.Minute, Said: "401"}}}}); err != nil {
			t.Fatalf("node-c's record: %v", err)
		}
		stamped, reader = askedAt.Add(time.Minute), reader.Add(time.Minute)
		var r statelog.Reading
		e.entriesReading(t.Context(), reader, &r)
		m := conditionOf(t, r.Models, "plan")
		if got := !m.RefusedAt.IsZero(); got != c.refused {
			t.Errorf("%s: the sign-in reads refused %v, want %v", c.name, got, c.refused)
		}
		if c.refused && !m.RefusedAt.Equal(askedAt.Add(-5*time.Minute)) {
			t.Errorf("%s: the alarm names the refusal at %v, want its writer's instant shown", c.name, m.RefusedAt)
		}
	}
}
