package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// fleetEvents collects the fleet events r's queue carries.
type fleetEvents struct {
	mu   sync.Mutex
	full []types.LLMFleetFull
	room []types.LLMFleetRoom
}

func watchFleet(t *testing.T, r *limitedRig) *fleetEvents {
	t.Helper()
	w := &fleetEvents{}
	for _, typ := range []string{"llm_fleet_full", "llm_fleet_room"} {
		if err := r.q.Subscribe(t.Context(), topics.Event(typ), "test-"+typ,
			func(_ context.Context, ev *events.Event) queue.Result {
				w.mu.Lock()
				defer w.mu.Unlock()
				if p, ok := events.DataAs[*types.LLMFleetFull](ev); ok && p != nil {
					w.full = append(w.full, *p)
				}
				if p, ok := events.DataAs[*types.LLMFleetRoom](ev); ok && p != nil {
					w.room = append(w.room, *p)
				}
				return queue.Ack()
			}); err != nil {
			t.Fatalf("Subscribe %s: %v", typ, err)
		}
	}
	return w
}

func (w *fleetEvents) seen() ([]types.LLMFleetFull, []types.LLMFleetRoom) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.full), slices.Clone(w.room)
}

// A SEAT ON A FLEET WITH NO MEMBER WAITS, AND A MEMBER JOINING RELEASES IT:
// its inbox is held with no probe to arm, since no call can end the wait,
// nothing is published as a park (the seat reads the fleet's "No members
// yet"), and the apply that adds a member lifts the hold, so the held mail
// runs once.
//
// Mutation: drop the dispatcher's empty-fleet branch, and the delivery is
// NAKed into the same refusal instead of held.
func TestASeatOnAnEmptyFleetWaitsUntilAMemberJoins(t *testing.T) {
	t.Parallel()
	model := &limitedModel{}
	r := newLimitedRig(t, chain.Member{Key: "default", Provider: model})
	model.now = r.clock
	empty := true
	r.parkRig.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		if empty {
			return turn.Result{}, fmt.Errorf("runner: review: %w", &phase.EmptyFleetError{Fleet: "default-fleet"})
		}
		return turn.Result{}, nil
	}
	r.parkRig.mu.Unlock()

	first := r.send(t)
	if !slices.Contains(r.holds(), pauseReasonProvider) {
		t.Fatalf("holds = %v, want the seat held on its inbox", r.holds())
	}
	if got := r.alarms.live(); len(got) != 0 {
		t.Errorf("%d alarms armed, want none: no call can answer an empty fleet", len(got))
	}
	if refusal, held := r.e.providerParkRefusal("lead"); !held || !refusal.Until.IsZero() ||
		refusal.Reason != emptyFleetReason("default-fleet") {
		t.Errorf("resume refusal = %+v (%v), want the empty fleet's, with no instant", refusal, held)
	}

	// The renew that resumes the quiesced attachment hands it nothing while held.
	r.renew(t)
	if got := r.runs(); got != 1 {
		t.Fatalf("%d turns ran during the hold, want the one that met the empty fleet", got)
	}
	r.parkRig.mu.Lock()
	empty = false
	r.parkRig.mu.Unlock()
	next := leadCompany(t, "100000000", "0")
	next.Models = newEmptyRegistry(t)
	r.e.epoch.current.Store(next)
	r.e.reconcileProviderParks(t.Context(), next)
	if slices.Contains(r.holds(), pauseReasonProvider) {
		t.Fatalf("the apply that added a member left the hold: %v", r.holds())
	}
	if got := r.workedIDs(); !slices.Equal(got, []uuid.UUID{first, first}) {
		t.Errorf("turns ran on %v, want the held delivery again, once", got)
	}
	if got := r.parks(); len(got) != 0 {
		t.Errorf("published %d parks, want none for an empty fleet", len(got))
	}
	if got := r.releases(); len(got) != 0 {
		t.Errorf("published %d releases, want none for an empty fleet", len(got))
	}
}

// EVERY MEMBER OF A FLEET AT ITS LIMIT IS ONE WAIT: the seat parks on the
// fleet's walk with one probe at the earliest room, llm_fleet_full names who
// waits and the member with the first room, and the probe's answer publishes
// llm_fleet_room naming the member that answered and the seats it releases.
func TestAFleetAtItsLimitSaysWhoWaitsAndWhenItHasRoom(t *testing.T) {
	t.Parallel()
	const firstRoom = 20 * time.Minute
	soon, later := parkedAt.Add(firstRoom), parkedAt.Add(3*time.Hour)
	a, b := &limitedModel{reset: later}, &limitedModel{reset: soon}
	r := newLimitedRig(t, chain.Member{Key: "a", Provider: a}, chain.Member{Key: "b", Provider: b})
	a.now, b.now = r.clock, r.clock
	w := watchFleet(t, r)
	ledger := fleet.NewLedger(r.clock)
	picks := ledger.Walk(fleet.Fleet{Key: "opus", Strategy: fleet.Balanced, Threshold: 5, Members: []fleet.Member{
		{Key: "b", Plan: true, State: fleet.Limit, Until: soon},
		{Key: "a", Plan: true, State: fleet.Limit, Until: later},
	}}, fleet.Job{Fleet: "opus", Subject: "lead", Job: "execute"})
	walk, err := chain.New([]chain.Member{{Key: "b", Provider: b}, {Key: "a", Provider: a}},
		chain.Options{Fleet: picks})
	if err != nil {
		t.Fatalf("chain.New: %v", err)
	}
	r.parkRig.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		_, err := walk.Complete(context.Background(), llm.Request{})
		return turn.Result{}, err
	}
	r.parkRig.mu.Unlock()

	r.send(t)
	alarms := r.alarms.live()
	if len(alarms) != 1 || alarms[0].wait != firstRoom {
		t.Fatalf("alarms = %+v, want one probe at the earliest room, 20 minutes away", alarms)
	}
	full, _ := w.seen()
	if len(full) != 1 || full[0].Fleet != "opus" || !slices.Equal(full[0].Waiting, []string{"lead"}) ||
		full[0].FirstRoomMember != "b" || full[0].FirstRoomAt == nil || !full[0].FirstRoomAt.Equal(soon) {
		t.Fatalf("llm_fleet_full = %+v, want opus with lead waiting and b's room at %v", full, soon)
	}

	r.at(soon.Add(time.Second))
	alarms[0].fire()
	_, room := w.seen()
	if len(room) != 1 || room[0].Fleet != "opus" || room[0].Member != "b" ||
		!slices.Equal(room[0].Released, []string{"lead"}) {
		t.Fatalf("llm_fleet_room = %+v, want b answering for opus and releasing lead", room)
	}
	if slices.Contains(r.holds(), pauseReasonProvider) {
		t.Errorf("the hold outlived the room: %v", r.holds())
	}
}

// A HELPER ON A FLEET RUNS ON ITS PICK: Ask Crewlet set to `fleet:<key>` takes
// the balancer's pick among the members this node builds a helper's run of,
// records it as the helper's home under the key the Fleets answer reads, and
// carries the pick's decision record; a read takes nothing, and a fleet with
// no member refuses as the seat's would.
func TestAHelperOnAFleetRunsOnItsPick(t *testing.T) {
	t.Parallel()
	now := parkedAt
	ledger := fleet.NewLedger(func() time.Time { return now })
	used := map[string]float64{"a": 0.40, "b": 0.10}
	entries := []phase.Entry{{Key: "a", Provider: &limitedModel{now: time.Now}},
		{Key: "b", Provider: &limitedModel{now: time.Now}}}
	reg, err := phase.NewFleetRegistry(entries, map[string]phase.Fleet{
		"opus":  {Strategy: fleet.Balanced, Threshold: 5, Members: []string{"a", "b"}},
		"empty": {Strategy: fleet.Balanced, Threshold: 5},
	}, phase.Balance{Ledger: ledger, Signals: func(key string) fleet.Signals {
		u := used[key]
		return fleet.Signals{Kind: fleet.KindPlan, Readings: []fleet.Reading{{
			LimitReading: llm.LimitReading{Window: llm.LimitSession, State: llm.LimitOK, Used: &u}, Seen: now}}}
	}})
	if err != nil {
		t.Fatalf("NewFleetRegistry: %v", err)
	}
	c := &Company{Models: reg, Helpers: map[string]llm.Provider{"a": entries[0].Provider, "b": entries[1].Provider}}
	job := fleet.Job{Fleet: "opus", Subject: "assistant", Job: "assistant"}

	read, err := helperPick(c, c.Helpers, "assistant.model", "fleet:opus", "assistant", false)
	if err != nil || read.key != "b" || ledger.Home(job) != "" {
		t.Fatalf("a read = %q, %v, home %q; want b, the least used, and nothing taken", read.key, err, ledger.Home(job))
	}
	run, err := helperPick(c, c.Helpers, "assistant.model", "fleet:opus", "assistant", true)
	if err != nil || run.key != "b" || ledger.Home(job) != "b" {
		t.Fatalf("a turn's pick = %q, %v, home %q; want b taken as the helper's home", run.key, err, ledger.Home(job))
	}
	if run.fleet.Fleet != "opus" || run.fleet.FleetReason != string(fleet.ReasonLowestShare) ||
		run.fleet.ShareAtPick == nil || *run.fleet.ShareAtPick != 10 {
		t.Errorf("decision = %+v, want opus, lowest share, at 10", run.fleet)
	}
	if pinned, err := helperPick(c, c.Helpers, "assistant.model", "a", "assistant", true); err != nil ||
		pinned.key != "a" || pinned.fleet.Fleet != "" {
		t.Errorf("a pinned helper = %+v, %v; want a with no decision", pinned, err)
	}
	var empty *phase.EmptyFleetError
	if _, err := helperPick(c, c.Helpers, "assistant.model", "fleet:empty", "assistant", true); !errors.As(err, &empty) {
		t.Errorf("a helper on an empty fleet = %v, want its EmptyFleetError", err)
	}
}

// A SIGN-IN'S WINDOWS OUTLIVE THE NODE'S RESTART: what a heartbeat keeps in the
// node's own file, an apply on a fresh registry of sign-ins reads back into the
// same sign-in's plan, so a fleet balances on its members' last reports; a
// reading kept is never older than one the plan already holds.
//
// Mutation: drop the recall from the apply, and the restarted plan holds
// nothing.
func TestASignInsWindowsOutliveTheNodesRestart(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	dir := t.TempDir()
	company := func(plans *harness.Plans) *Company {
		t.Helper()
		cfg := &config.Company{Providers: config.Providers{LLM: map[string]config.LLMProvider{
			"plan": {Harness: "claude-code", Model: "opus", StateDir: dir,
				Auth:      config.HarnessAuth{Mode: config.AuthAPIKey, APIKey: "${PLAN_KEY}"},
				Overrides: map[string]any{"binary": filepath.Join(dir, "no-cli-here")}},
		}}}
		models, err := buildProviders(cfg, config.NewResolver(config.MapSource{"PLAN_KEY": "sk-ant-api03-a"}),
			plans, nil, nil)
		if err != nil {
			t.Fatalf("buildProviders: %v", err)
		}
		return &Company{Models: models}
	}
	planOf := func(c *Company) *harness.Plan {
		p, _ := c.Models.Provider("plan")
		return p.(*harness.Provider).Plan()
	}
	heard := time.Now().Add(-5 * time.Minute).UTC().Truncate(time.Microsecond)
	used := 0.42
	before := company(harness.NewPlans([]byte("a fleet key")))
	planOf(before).Observe([]llm.LimitReading{{Window: llm.LimitSession, Hours: 5, State: llm.LimitOK,
		Used: &used}}, heard)
	e := &Engine{backends: &Backends{Store: db}}
	e.keepReadings(t.Context(), before)

	restarted := &Engine{backends: &Backends{Store: db}}
	after := company(harness.NewPlans([]byte("a fleet key")))
	restarted.recallReadings(t.Context(), after)
	limits := planOf(after).State(time.Now()).Limits
	if len(limits) != 1 || limits[0].Used == nil || *limits[0].Used != used || !limits[0].Seen.Equal(heard) ||
		limits[0].Hours != 5 {
		t.Fatalf("recalled windows = %+v, want the session window at 42%% heard at %v", limits, heard)
	}

	newer := 0.6
	planOf(after).Observe([]llm.LimitReading{{Window: llm.LimitSession, State: llm.LimitOK, Used: &newer}},
		heard.Add(time.Minute))
	restarted.recallReadings(t.Context(), after)
	if got := planOf(after).State(time.Now()).Limits; len(got) != 1 || *got[0].Used != newer {
		t.Errorf("a recall replaced a newer reading: %+v", got)
	}
}

// A RESTARTED NODE RECALLS EVERY READING HEARD: its file does not say which
// node made a reading, so a reading this node made and one it heard alike come
// back heard. It balances on both and publishes neither as its own until it
// reads the sign-in again, and then publishes what it read as its own.
//
// Mutation: recall a reading as this node's own, and this is red.
func TestARestartedNodeRecallsEveryReadingHeard(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	company := readingsCompany(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	used := 0.42
	before := company()
	planOfEntry(before).Observe([]llm.LimitReading{{Window: llm.LimitSession, Hours: 5, State: llm.LimitOK,
		Used: &used}}, now.Add(-5*time.Minute))
	planOfEntry(before).Heard([]harness.Limit{{LimitReading: llm.LimitReading{Window: llm.LimitWeekly, Hours: 168,
		State: llm.LimitOK, Used: &used}, Seen: now.Add(-4 * time.Minute)}})
	(&Engine{backends: &Backends{Store: db}}).keepReadings(t.Context(), before)

	after := company()
	(&Engine{backends: &Backends{Store: db}}).recallReadings(t.Context(), after)
	state := planOfEntry(after).State(now)
	heard := map[llm.LimitWindow]bool{}
	for _, l := range state.Limits {
		heard[l.Window] = l.Heard
	}
	if len(heard) != 2 || !heard[llm.LimitSession] || !heard[llm.LimitWeekly] {
		t.Errorf("recalled heard marks = %v, want both windows heard", heard)
	}
	if row := limitsAt(state.Limits, now); len(row) != 0 {
		t.Errorf("the restarted node publishes %+v, want nothing until it reads", row)
	}

	planOfEntry(after).Observe([]llm.LimitReading{{Window: llm.LimitSession, Hours: 5, State: llm.LimitOK,
		Used: &used}}, now.Add(-time.Minute))
	if row := limitsAt(planOfEntry(after).State(now).Limits, now); len(row) != 1 ||
		row[0].Window != string(llm.LimitSession) {
		t.Errorf("after its own reading the node publishes %+v, want that session window alone", row)
	}
}

// A RECALL NEVER TURNS THIS NODE'S OWN READING HEARD: every apply recalls what
// the node kept, so a running node reads back its own reading at the very
// instant it holds it (the file keeps microseconds, as here). That copy
// replaces nothing, and the node still publishes the reading as its own.
//
// Mutation: let a reading replace one seen at the same instant, and this is red.
func TestARecallNeverTurnsThisNodesOwnReadingHeard(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	now := time.Now().UTC().Truncate(time.Microsecond)
	used := 0.42
	running := readingsCompany(t)()
	planOfEntry(running).Observe([]llm.LimitReading{{Window: llm.LimitSession, Hours: 5, State: llm.LimitOK,
		Used: &used}}, now.Add(-5*time.Minute))
	e := &Engine{backends: &Backends{Store: db}}
	e.keepReadings(t.Context(), running)
	e.recallReadings(t.Context(), running)

	limits := planOfEntry(running).State(now).Limits
	if len(limits) != 1 || limits[0].Heard {
		t.Fatalf("after a recall the plan holds %+v, want its own session window unmarked", limits)
	}
	if row := limitsAt(limits, now); len(row) != 1 || row[0].Window != string(llm.LimitSession) {
		t.Errorf("after a recall the node publishes %+v, want its own session window", row)
	}
}

// A READING OF A WINDOW THAT HAS TURNED OVER LEAVES THE FILE: the vendor names
// a model's window, so nothing else ends the row of a name it stops using.
//
// Mutation: drop the delete, and the turned-over window is recalled too.
func TestAReadingOfAWindowTurnedOverLeavesTheFile(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	company := readingsCompany(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	running := company()
	for model, seen := range map[string]time.Time{
		"zephyr": now.Add(-harness.LongestWindow - time.Minute),
		"opus":   now.Add(-harness.LongestWindow + time.Minute),
		"sonnet": now,
	} {
		planOfEntry(running).Observe([]llm.LimitReading{{Window: llm.LimitModel, Model: model, Hours: 168,
			State: llm.LimitOK}}, seen)
	}
	(&Engine{backends: &Backends{Store: db}, clock: fixedClock(now)}).keepReadings(t.Context(), running)

	after := company()
	(&Engine{backends: &Backends{Store: db}}).recallReadings(t.Context(), after)
	var got []string
	for _, l := range planOfEntry(after).State(now).Limits {
		got = append(got, l.Model)
	}
	slices.Sort(got)
	if want := []string{"opus", "sonnet"}; !slices.Equal(got, want) {
		t.Errorf("recalled the windows of %v, want %v: the third turned over", got, want)
	}
}

// A READING THE FILE DID NOT TAKE IS KEPT AT THE NEXT HEARTBEAT, though nothing
// newer was heard between the two.
//
// Mutation: count a reading kept before its write lands, and nothing is recalled.
func TestAReadingTheFileDidNotTakeIsKeptAtTheNextHeartbeat(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	company := readingsCompany(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	running := company()
	planOfEntry(running).Observe([]llm.LimitReading{{Window: llm.LimitWeekly, Hours: 168, State: llm.LimitOK}}, now)
	e := &Engine{backends: &Backends{Store: db}}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	recalled := func() int {
		after := company()
		(&Engine{backends: &Backends{Store: db}}).recallReadings(t.Context(), after)
		return len(planOfEntry(after).State(now).Limits)
	}
	e.keepReadings(ended, running)
	if n := recalled(); n != 0 {
		t.Fatalf("premise: a write on an ended context kept %d window(s)", n)
	}
	e.keepReadings(t.Context(), running)
	if n := recalled(); n != 1 {
		t.Errorf("the next heartbeat kept %d window(s), want the one the first could not", n)
	}
}

// readingsCompany builds a company of one harness entry on a fresh registry
// of sign-ins each call, as a restarted node's would be.
func readingsCompany(t *testing.T) func() *Company {
	t.Helper()
	dir := t.TempDir()
	return func() *Company {
		t.Helper()
		cfg := &config.Company{Providers: config.Providers{LLM: map[string]config.LLMProvider{
			"plan": {Harness: "claude-code", Model: "opus", StateDir: dir,
				Auth:      config.HarnessAuth{Mode: config.AuthAPIKey, APIKey: "${PLAN_KEY}"},
				Overrides: map[string]any{"binary": filepath.Join(dir, "no-cli-here")}},
		}}}
		models, err := buildProviders(cfg, config.NewResolver(config.MapSource{"PLAN_KEY": "sk-ant-api03-a"}),
			harness.NewPlans([]byte("a fleet key")), nil, nil)
		if err != nil {
			t.Fatalf("buildProviders: %v", err)
		}
		return &Company{Models: models}
	}
}

// planOfEntry is the plan of the entry readingsCompany builds.
func planOfEntry(c *Company) *harness.Plan {
	p, _ := c.Models.Provider("plan")
	return p.(*harness.Provider).Plan()
}

// A SIGN-IN KNOWN BAD BEFORE A CALL TAKES NO WORK, and work in flight is what
// a model row says its entry serves. Once the node's status pass has read its
// entries, an entry nothing signs in (no login on this host) reads signed out
// before any turn tries it, while a key that resolves does not; a job's call in
// flight is published on its entry's row until it ends.
func TestAMembersSignInAndWorkInFlightAreWhatTheNodeKnows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Company{Providers: config.Providers{LLM: map[string]config.LLMProvider{
		"plan": {Harness: "claude-code", Model: "opus", StateDir: filepath.Join(dir, "plan"),
			Overrides: map[string]any{"binary": filepath.Join(dir, "no-cli-here")}},
		"key": {Harness: "claude-code", Model: "opus", StateDir: filepath.Join(dir, "key"),
			Auth:      config.HarnessAuth{Mode: config.AuthAPIKey, APIKey: "${KEY}"},
			Overrides: map[string]any{"binary": filepath.Join(dir, "no-cli-here")}},
	}}}
	ledger := fleet.NewLedger(nil)
	models, err := buildProviders(cfg, config.NewResolver(config.MapSource{"KEY": "sk-ant-api03-x"}),
		harness.NewPlans(nil), ledger, nil)
	if err != nil {
		t.Fatalf("buildProviders: %v", err)
	}
	e := &Engine{ledger: ledger}
	e.epoch.current.Store(&Company{Config: cfg, Models: models})
	e.modelStatus(t.Context())
	for key, want := range map[string]bool{"plan": true, "key": false} {
		p, _ := models.Provider(key)
		got := fleetMember{provider: p.(*harness.Provider), kind: cfg.Providers.LLM[key].FleetKind()}.signals()
		if got.NotSignedIn != want {
			t.Errorf("%s NotSignedIn = %v, want %v", key, got.NotSignedIn, want)
		}
	}

	end := ledger.Begin(fleet.Job{Fleet: "opus", Subject: "engineer", Job: "review"}, "key")
	rowOf := func(key string) coord.ModelStatus {
		for _, row := range e.modelStatus(t.Context()) {
			if row.Key == key {
				return row
			}
		}
		t.Fatalf("no row for %s", key)
		return coord.ModelStatus{}
	}
	if got := rowOf("key").Running; len(got) != 1 || got[0].Subject != "engineer" || got[0].Fleet != "opus" {
		t.Errorf("key's row running = %+v, want engineer's review in opus", got)
	}
	if got := rowOf("plan").Running; len(got) != 0 {
		t.Errorf("plan's row running = %+v, want none", got)
	}
	end()
	if got := rowOf("key").Running; len(got) != 0 {
		t.Errorf("key's row running after the call ended = %+v", got)
	}
}
