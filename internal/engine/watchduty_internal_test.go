package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/check/reads"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/watch"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE WATCH DUTY IS HELD ONLY WHERE THE FLOW DUTY WOULD BE, WHILE WORK PICKUP
// RUNS ON WORKLET: given back the tick pickup stops, the tracker leaves
// Worklet or the posture stops being live. Mutation: drop the pickup gate.
func TestTheWatchDutyIsHeldOnlyWhereTheFlowDutyWouldBeWhilePickupRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	backend := memory.New()
	running := func(c config.Company) *Company { return &Company{Config: &c} }
	worker := &Engine{profile: placement.NodeProfile{ID: "w", Roles: placement.Roles(placement.RoleWorkers)}}
	worker.epoch.current.Store(running(config.Company{}))
	api := &Engine{profile: placement.NodeProfile{ID: "i", Roles: placement.Roles(placement.RoleIngress)}}
	api.UsePostures(fixedPosture{Live: true})
	workerLease := newLiveLease(backend, watchDutyName, "owner-w", "w", watchDutyTTL)
	apiLease := newLiveLease(backend, watchDutyName, "owner-i", "i", watchDutyTTL)
	holder := func() string {
		t.Helper()
		lease, err := backend.Get(ctx, coord.WorkerResource(watchDutyName))
		if err != nil {
			t.Fatalf("read the lease: %v", err)
		}
		if lease == nil {
			return ""
		}
		return lease.Owner
	}
	if held, err := workerLease.holds(ctx, worker.watchDutyLive()); err != nil || held || holder() != "" {
		t.Fatalf("a worker node with no live projection held the duty %v (%v), the lease is %q",
			held, err, holder())
	}
	var off, jira config.Company
	off.Scheduling.WorkPickup.Enabled = org.Off()
	jira.Tracker.Backend = config.TrackerJira
	for _, step := range []struct {
		what    string
		company config.Company
		live    bool
		want    string
	}{
		{"a live node serving the API, pickup on", config.Company{}, true, "owner-i"},
		{"the same node once pickup is off", off, true, ""},
		{"the same node, pickup on again", config.Company{}, true, "owner-i"},
		{"the same node once the tracker is Jira", jira, true, ""},
		{"the same node, Worklet again", config.Company{}, true, "owner-i"},
		{"the same node once its projection is not live", config.Company{}, false, ""},
	} {
		api.epoch.current.Store(running(step.company))
		api.UsePostures(fixedPosture{Live: step.live})
		held, err := apiLease.holds(ctx, api.watchDutyLive())
		if err != nil || held != (step.want != "") || holder() != step.want {
			t.Fatalf("%s held the duty %v (%v), the lease is %q, want %q", step.what, held, err, holder(), step.want)
		}
	}
	if held, err := workerLease.holds(ctx, worker.watchDutyLive()); err != nil || held {
		t.Fatalf("the worker node took the duty the API node gave back: %v (%v)", held, err)
	}
}

// fakeWatchTracker is a tracker of a few items and their watches.
type fakeWatchTracker struct {
	watches []worklet.Watch
	tasks   map[string]worklet.Task

	records []worklet.WatchRecord
	updates []fakeUpdate
}

// fakeUpdate is one UpdateTask the duty made.
type fakeUpdate struct {
	id, project string
	patch       worklet.TaskPatch
	kind        worklet.ChangeKind
}

func (f *fakeWatchTracker) ActiveWatches(_ context.Context, after string, limit int,
	_ statelog.Freshness) ([]worklet.Watch, error) {
	var out []worklet.Watch
	for _, w := range f.watches {
		if w.ID > after && len(out) < limit {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeWatchTracker) Task(_ context.Context, id string, _ worklet.DetailWants,
	_ statelog.Freshness) (worklet.TaskDetail, error) {
	t, ok := f.tasks[id]
	if !ok {
		return worklet.TaskDetail{}, fmt.Errorf("%w: %s", worklet.ErrNoTask, id)
	}
	return worklet.TaskDetail{Task: t}, nil
}

func (f *fakeWatchTracker) RecordWatch(_ context.Context, _ string, rec worklet.WatchRecord) (worklet.WriteResult,
	error) {
	f.records = append(f.records, rec)
	return worklet.WriteResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied}}, nil
}

func (f *fakeWatchTracker) UpdateTask(_ context.Context, _, id, project string, _ uint64, patch worklet.TaskPatch,
	kind worklet.ChangeKind, _ *worklet.Notify) (worklet.WriteResult, error) {
	f.updates = append(f.updates, fakeUpdate{id: id, project: project, patch: patch, kind: kind})
	return worklet.WriteResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied}}, nil
}

// fakeRunProber answers every workflow run with one conclusion.
type fakeRunProber struct {
	conclusion string
	runs       int
}

func (p *fakeRunProber) Holds(context.Context, string) (bool, error) { return true, nil }

func (p *fakeRunProber) Run(context.Context, string, map[string]string) (check.Observation, error) {
	p.runs++
	return check.Observation{Values: map[string]string{"conclusion": p.conclusion},
		Said: "The latest run of deploy.yml finished."}, nil
}

// dueWatch is a watch of item that is due at now, on a workflow run that last read
// as failed.
func dueWatch(now time.Time, fleet fleettime.Clock, id, item string) worklet.Watch {
	spec, _ := json.Marshal(check.Spec{Kind: check.KindVendorProbe, Integration: "hub", Probe: "workflow_run",
		Target: map[string]string{"repo": "acme/web", "workflow": "deploy.yml"},
		Cond:   check.Condition{Op: check.OpEquals, Value: "success"}})
	first := &worklet.WatchResult{Outcome: string(check.OutcomeFailed), Digest: "an earlier reading",
		At: now.Add(-time.Hour)}
	return worklet.Watch{ID: id, Task: item, Seat: "sre", Check: spec, Every: 300, Until: fleet.DeadlineIn(time.Hour),
		WakeOn: worklet.WakeOnChange, Said: "watching hub workflow run of acme/web", First: first, Last: first}
}

// hubReads is what a tick reads with where the company has p at hub.
func hubReads(p check.Prober) reads.Reads {
	return reads.Reads{Probers: map[string]check.Prober{"hub": p}, Probes: check.Probes{{Integration: "hub",
		Name: "workflow_run", Params: []check.ProbeParam{{Name: "repo", Bound: true}, {Name: "workflow", Bound: true}},
		Fields: []string{"conclusion"}, Calls: 1}}}
}

// A TICK RUNS ONLY THE DUE WATCHES OVER THE TRACKER: a changed one records,
// wakes its item at now and ends, one whose item left in progress ends unread,
// and a run kept for no running watch is dropped. Mutation: skip the sweep.
func TestATickRunsTheDueWatchesOverTheTracker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fleet := fleettime.New(func() time.Time { return now }, nil)
	watchOn := func(id, item string) worklet.Watch { return dueWatch(now, fleet, id, item) }
	tracker := &fakeWatchTracker{
		watches: []worklet.Watch{watchOn("w-a", "item-a"), watchOn("w-b", "item-b"), watchOn("w-c", "item-c")},
		tasks: map[string]worklet.Task{
			"item-a": {ID: "item-a", Project: "WEB", Status: worklet.StatusInProgress},
			"item-b": {ID: "item-b", Project: "WEB", Status: worklet.StatusInProgress},
			"item-c": {ID: "item-c", Project: "WEB", Status: worklet.StatusDone},
		},
	}
	runs := memory.NewFleet()
	notDue, _ := json.Marshal(watch.Run{Last: now.Add(-3 * time.Minute), Next: fleet.DeadlineIn(2 * time.Minute),
		Backoff: 1})
	for id, value := range map[string][]byte{"w-b": notDue, "w-gone": []byte(`{}`)} {
		if err := runs.PutWatchRun(ctx, id, value); err != nil {
			t.Fatal(err)
		}
	}
	prober := &fakeRunProber{conclusion: "success"}
	tick := watchTick{reader: tracker, writer: tracker, runs: runs, now: func() time.Time { return now },
		fleet: fleet, rand: rand.New(rand.NewPCG(1, 2)),
		reads: func(context.Context) (reads.Reads, error) { return hubReads(prober), nil }}

	tally, swept, err := tick.run(ctx)
	if err != nil || tally != (watch.Tally{Run: 1, Changed: 1, Woke: 1, Ended: 1}) || swept != 1 || prober.runs != 1 {
		t.Fatalf("the tick ran %+v, swept %d, probed %d times (%v), want one run, change, wake and end "+
			"unread, one swept and one probe", tally, swept, prober.runs, err)
	}
	if len(tracker.updates) != 1 {
		t.Fatalf("the tick made %d updates, want the one wake", len(tracker.updates))
	}
	woke := tracker.updates[0]
	if woke.id != "item-a" || woke.project != "WEB" || woke.kind != worklet.ChangeFields ||
		woke.patch.StartAt == nil || !woke.patch.StartAt.Equal(now) || woke.patch.WaitReason == nil ||
		!strings.HasPrefix(*woke.patch.WaitReason, "Watch: ") {
		t.Errorf("the wake was %+v, want item-a's start moved to now with the watch's words", woke)
	}
	var said []string
	for _, r := range tracker.records {
		said = append(said, r.Watch+" "+string(r.Event)+" "+string(r.End))
	}
	if want := []string{"w-a changed ", "w-a ended woke", "w-c ended left"}; !slices.Equal(said, want) {
		t.Errorf("the tick recorded %q, want %q", said, want)
	}
	kept, err := runs.WatchRuns(ctx)
	if err != nil || len(kept) != 1 || string(kept["w-b"]) != string(notDue) {
		t.Errorf("the runs kept after the tick are %q (%v), want w-b's alone, as it was", kept, err)
	}
}

// A VENDOR'S RATE LIMIT IS TOLD FROM ITS OTHER REFUSALS: a module's vendor that asks
// to wait, or a 429 from a vendor whose client keeps the status, however wrapped, and
// never a refusal of the credential.
func TestAVendorsRateLimitIsToldFromItsOtherRefusals(t *testing.T) {
	t.Parallel()
	limited := http.StatusTooManyRequests
	for err, want := range map[error]bool{
		fmt.Errorf("check: probe: %w", &googleauth.APIError{Status: limited}): true,
		&googleauth.APIError{Status: http.StatusForbidden}:                    false,
		errors.New("gitlab: 429 Too Many Requests, said in words only"):       false,
	} {
		if got := watchRateLimited(err); got != want {
			t.Errorf("watchRateLimited(%v) = %v, want %v", err, got, want)
		}
	}
}

// A TICK BUILDS WHAT ITS CHECKS READ WITH ONCE, however many watches are due, and
// not at all where none is: building it resolves every integration's credential.
// Mutation: build it for each watch, or before the first check.
func TestATickBuildsItsReadsOnceAndOnlyForADueWatch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fleet := fleettime.New(func() time.Time { return now }, nil)
	working := map[string]worklet.Task{
		"item-a": {ID: "item-a", Project: "WEB", Status: worklet.StatusInProgress},
		"item-b": {ID: "item-b", Project: "WEB", Status: worklet.StatusInProgress},
	}
	for _, c := range []struct {
		watches           []worklet.Watch
		wantRun, wantRead int
	}{
		{nil, 0, 0},
		{[]worklet.Watch{dueWatch(now, fleet, "w-a", "item-a"), dueWatch(now, fleet, "w-b", "item-b")}, 2, 1},
	} {
		tracker := &fakeWatchTracker{watches: c.watches, tasks: working}
		prober, built := &fakeRunProber{conclusion: "success"}, 0
		tick := watchTick{reader: tracker, writer: tracker, runs: memory.NewFleet(),
			now: func() time.Time { return now }, fleet: fleet, rand: rand.New(rand.NewPCG(1, 2)),
			reads: func(context.Context) (reads.Reads, error) { built++; return hubReads(prober), nil }}
		if tally, _, err := tick.run(t.Context()); err != nil || tally.Run != c.wantRun || built != c.wantRead {
			t.Errorf("%d due watches: ran %d and built the reads %d times (%v), want %d and %d",
				len(c.watches), tally.Run, built, err, c.wantRun, c.wantRead)
		}
	}
}
