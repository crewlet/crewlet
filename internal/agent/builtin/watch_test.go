package builtin_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	enginewatch "github.com/crewlet/crewlet/internal/watch"
	"github.com/crewlet/crewlet/internal/worklet"
)

// watchNow is the clock every watch case reads.
var watchNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// watchFleet is the fleet's time at watchNow on a node with no measure of its
// skew.
func watchFleet() fleettime.Clock { return fleettime.New(func() time.Time { return watchNow }, nil) }

// fakeWatcher is the engine's watch side: the bounds a check is held to, the
// pickup switch, the running counts, and every record it was handed.
type fakeWatcher struct {
	mu        sync.Mutex
	bounds    check.Bounds
	pickupOff bool
	bySeat    int
	all       int
	watches   map[string]worklet.Watch
	records   []worklet.WatchRecord
	opIDs     []string
}

func newFakeWatcher() *fakeWatcher {
	return &fakeWatcher{
		bounds: check.Bounds{
			Probes: check.Probes{{Integration: "github", Name: "workflow_run",
				Params: []check.ProbeParam{{Name: "repo", Bound: true},
					{Name: "workflow", Pattern: regexp.MustCompile(`^[A-Za-z0-9._-]+$`)}},
				Fields: []string{"conclusion"}, Credential: "an installation token",
				Permission: "Actions (Read)", Calls: 1, Said: "the latest run"}},
			Values: map[string]map[string][]string{"github": {"repo": {"acme/web"}}},
		},
		watches: map[string]worklet.Watch{},
	}
}

// as is the watch side resolved for one actor, as [builtin.WorkDeps.Watches].
func (f *fakeWatcher) as(builtin.Actor) builtin.WorkWatcher { return f }

func (f *fakeWatcher) WatchBounds(context.Context) (check.Bounds, error) { return f.bounds, nil }

func (f *fakeWatcher) WatchPickup() bool { return !f.pickupOff }

func (f *fakeWatcher) WatchCounts(context.Context, string) (int, int, error) {
	return f.bySeat, f.all, nil
}

func (f *fakeWatcher) Watch(_ context.Context, id string) (worklet.Watch, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.watches[id]
	return w, ok, nil
}

func (f *fakeWatcher) RecordWatch(_ context.Context, opID string,
	rec worklet.WatchRecord) (worklet.WriteResult, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, rec)
	f.opIDs = append(f.opIDs, opID)
	return worklet.WriteResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied,
		Position: statelog.Position{Stream: "S", Generation: 1, Seq: uint64(10 + len(f.records))}}}, nil
}

func (f *fakeWatcher) Now() time.Time { return watchNow }

// watchSpec is a check the fake's bounds hold.
func watchSpec() map[string]any {
	return map[string]any{"kind": "vendor_probe", "integration": "github", "probe": "workflow_run",
		"target": map[string]any{"repo": "acme/web", "workflow": "deploy.yml"},
		"cond":   map[string]any{"op": "equals", "value": "success"}}
}

// watchArgs is a registration the fake's bounds and the caps admit.
func watchArgs() map[string]any {
	return map[string]any{"item": "ENG-1", "check": watchSpec(), "every": 5,
		"until": "2026-12-02T09:00:00Z"}
}

// watchRig is a seat's registry with the watch wired, over an ENG-1 that the
// turn's seat (eng) holds in progress, decided by chart.
func watchRig(t *testing.T, chart authz.Chart) (*tools.Registry, *fakeTracker, *fakeWatcher) {
	t.Helper()
	return watchRigOn(t, chart, watchFleet())
}

// watchRigOn is watchRig on a node whose fleet's time is fleet.
func watchRigOn(t *testing.T, chart authz.Chart, fleet fleettime.Clock) (*tools.Registry, *fakeTracker,
	*fakeWatcher) {
	t.Helper()
	trk, w := newFakeTracker(), newFakeWatcher()
	item := trk.tasks["ENG-1"]
	item.Task.Assignee, item.Task.Status = "eng", worklet.StatusInProgress
	trk.tasks["ENG-1"] = item
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{
		Work: builtin.WorkDeps{Reader: trk, Writer: trk.as, Watches: w.as,
			Now: func() time.Time { return watchNow }, Fleet: fleet},
		Authorize: builtin.Decide(chart, fleettime.New(nil, nil)),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	return reg, trk, w
}

// A REGISTRATION IS REFUSED, NAMING WHAT TO CHANGE, and writes nothing.
func TestAWatchIsRefusedSayingWhatToChange(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(*fakeTracker, *fakeWatcher)
		args  func(map[string]any)
		class tools.Refusal
		says  string
	}{
		{"an item somebody else holds", func(trk *fakeTracker, _ *fakeWatcher) {
			item := trk.tasks["ENG-1"]
			item.Task.Assignee = "ops"
			trk.tasks["ENG-1"] = item
		}, nil, tools.RefusalForbidden, "assigned to ops, not to you"},
		{"an item not in progress", func(trk *fakeTracker, _ *fakeWatcher) {
			item := trk.tasks["ENG-1"]
			item.Task.Status = worklet.StatusTodo
			trk.tasks["ENG-1"] = item
		}, nil, tools.RefusalInvalid, "Move it to in_progress"},
		{"work pickup off", func(_ *fakeTracker, w *fakeWatcher) { w.pickupOff = true },
			nil, tools.RefusalUnavailable, "work pickup is off, so nothing would hand the item back"},
		{"a target the company does not hold", nil, func(args map[string]any) {
			args["check"].(map[string]any)["target"] = map[string]any{"repo": "other/web",
				"workflow": "deploy.yml"}
		}, tools.RefusalInvalid, `target.repo "other/web" is not one the company holds`},
		{"a cadence under the kind's least", nil, func(args map[string]any) { args["every"] = 1 },
			tools.RefusalInvalid, "every 1m0s is shorter than a vendor_probe check's 5m0s"},
		{"a seat at its cap", func(_ *fakeTracker, w *fakeWatcher) { w.bySeat = enginewatch.MaxPerSeat },
			nil, tools.RefusalConflict, "Stop a watch you no longer need"},
		{"an agent check", nil, func(args map[string]any) {
			args["check"] = map[string]any{"kind": "agent", "seat": "qa", "ask": "Is it live?"}
		}, tools.RefusalInvalid, "an agent check costs its seat a model turn"},
		{"an until past the longest watch", nil, func(args map[string]any) {
			args["until"] = "2027-01-30T09:00:00Z"
		}, tools.RefusalInvalid, "more than 14 days ahead"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reg, trk, w := watchRig(t, chartRefuses)
			if c.setup != nil {
				c.setup(trk, w)
			}
			args := watchArgs()
			if c.args != nil {
				c.args(args)
			}
			got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, args)
			if !got.Failed || tools.RefusalOf(got) != c.class || !strings.Contains(got.Output, c.says) {
				t.Errorf("answered %v %q, want a %s refusal saying %q", tools.RefusalOf(got),
					got.Output, c.class, c.says)
			}
			if len(w.records) != 0 || len(trk.patched) != 0 {
				t.Errorf("the refused registration wrote %d watch records and %d patches",
					len(w.records), len(trk.patched))
			}
		})
	}
}

// A WATCH'S END IS CONVERTED AT RECEIPT: the until an agent names is read
// against this node's clock and recorded as that long on the fleet's time, so
// a node an hour ahead whose measure corrects it records the end an hour
// sooner on the fleet's time, never the instant as named. Mutation: record
// the named instant, and every node behind ends the watch an hour late.
func TestAWatchsEndIsConvertedAtReceipt(t *testing.T) {
	t.Parallel()
	ahead := fleettime.New(func() time.Time { return watchNow },
		func() (time.Duration, time.Duration, bool) { return time.Hour, time.Second, true })
	reg, trk, w := watchRigOn(t, chartRefuses, ahead)
	if got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, watchArgs()); got.Failed {
		t.Fatalf("the registration failed: %s", got.Output)
	}
	want := ahead.DeadlineIn(48 * time.Hour)
	if len(w.records) != 1 || w.records[0].Until == nil || !w.records[0].Until.Equal(want) {
		t.Fatalf("the definition is %+v, want its end at %s on the fleet's time", w.records, want.Shown())
	}
	if len(trk.patched) != 1 || trk.patched[0].StartAt == nil || !trk.patched[0].StartAt.Equal(want.Shown()) {
		t.Fatalf("the item's wait is %+v, want it to start at the watch's end", trk.patched)
	}
}

// A REGISTRATION IS TWO WRITES: the watch's definition, then the item's wait
// under the watch's words until the watch's end, both by the seat.
func TestARegistrationRecordsTheWatchThenSetsTheItemAside(t *testing.T) {
	t.Parallel()
	reg, trk, w := watchRig(t, chartRefuses)
	got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, watchArgs())
	if got.Failed {
		t.Fatalf("the registration failed: %s", got.Output)
	}
	if len(w.records) != 1 {
		t.Fatalf("the registration recorded %d watch records, want its definition", len(w.records))
	}
	rec := w.records[0]
	until := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	said := "watching github workflow run of acme/web deploy.yml"
	if rec.Event != worklet.WatchRegistered || rec.Task != "i1" || rec.Seat != "eng" ||
		rec.Every != 300 || rec.Until == nil || !rec.Until.Equal(watchFleet().DeadlineIn(48*time.Hour)) ||
		rec.WakeOn != worklet.WakeOnChange || rec.Said != said ||
		!strings.Contains(string(rec.Check), `"repo":"acme/web"`) {
		t.Errorf("the definition is %+v, want eng's watch of i1 every 300s until %s, waking on "+
			"a change, in the engine's words", rec, until)
	}
	if len(trk.patched) != 1 {
		t.Fatalf("the item was patched %d times, want its wait once", len(trk.patched))
	}
	patch := trk.patched[0]
	if patch.StartAt == nil || !patch.StartAt.Equal(until) || patch.WaitReason == nil ||
		*patch.WaitReason != "Watching github workflow run of acme/web deploy.yml" {
		t.Errorf("the item's wait is %v %v, want until %s with the watch's words", patch.StartAt,
			patch.WaitReason, until)
	}
	if n := len(trk.actors); n == 0 || trk.actors[n-1].Handle != "eng" {
		t.Errorf("the wait was written as %v, want the seat", trk.actors)
	}
	answer := answerOf(t, got)
	if answer["id"] != rec.Watch || answer["item"] != "ENG-1" {
		t.Errorf("the answer names %v on %v, want watch %s on ENG-1", answer["id"], answer["item"],
			rec.Watch)
	}
	want := "Watching github workflow run of acme/web deploy.yml every 5 minutes until 2 Dec " +
		"2026, 09:00 UTC; ENG-1 waits until then or until the result changes."
	if answer["said"] != want {
		t.Errorf("the answer says %q, want %q", answer["said"], want)
	}
	if answer["position"] != "S@1:12" {
		t.Errorf("the answer's position is %v, want the later of its two records", answer["position"])
	}

	// AND THE SAME CALL AGAIN NAMES THE SAME WATCH: its id derives from the
	// call's operation, so a re-run turn's registration is answered once.
	again := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, watchArgs())
	if again.Failed || answerOf(t, again)["id"] != rec.Watch {
		t.Errorf("the same call again answered %q, want watch %s", again.Output, rec.Watch)
	}
}

// A WAIT THAT DOES NOT LAND ENDS THE WATCH IT FOLLOWED, so nothing runs for an
// item that is not set aside, and the failure is the answer.
func TestAWatchWhoseWaitDidNotLandIsEndedAgain(t *testing.T) {
	t.Parallel()
	reg, trk, w := watchRig(t, chartRefuses)
	trk.writeErr = fmt.Errorf("%w: the item moved", worklet.ErrState)
	got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, watchArgs())
	if !got.Failed {
		t.Fatalf("a registration whose wait failed answered %q", got.Output)
	}
	if len(w.records) != 2 {
		t.Fatalf("the watch side was handed %d records, want the definition and its end",
			len(w.records))
	}
	ended := w.records[1]
	if ended.Event != worklet.WatchEnded || ended.End != worklet.WatchStopped ||
		ended.By != "eng" || ended.Watch != w.records[0].Watch {
		t.Errorf("the second record is %+v, want watch %s stopped by eng", ended, w.records[0].Watch)
	}
	if w.opIDs[0] == w.opIDs[1] {
		t.Errorf("the end was written under the definition's operation %s", w.opIDs[0])
	}
	if !strings.Contains(got.Output, "ended again") {
		t.Errorf("the failure does not say the watch was ended: %s", got.Output)
	}
}

// A WAIT NOBODY ANSWERED FOR LEAVES THE WATCH RUNNING: it may have landed, and an item
// that waits with no watch waits for nothing. Mutation: end the watch as for a refusal.
func TestAWatchWhoseWaitNobodyAnsweredForRunsOn(t *testing.T) {
	t.Parallel()
	reg, trk, w := watchRig(t, chartRefuses)
	trk.writeErr = fmt.Errorf("%w: data-a", estate.ErrOutcomeUnknown)
	got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool, watchArgs())
	if !tools.UnknownOf(got) || strings.Contains(got.Output, "ended again") {
		t.Errorf("answered %q (%v), want an unknown outcome", got.Output, got.Cause)
	}
	if len(w.records) != 1 {
		t.Errorf("the watch side was handed %+v, want the definition alone", w.records)
	}
}

// A WATCH IS STOPPED BY THE ITEM'S ASSIGNEE, ITS PROJECT'S LEAD OR AN ADMIN,
// and by nobody else.
func TestAWatchIsStoppedByTheAssigneeTheLeadOrAnAdmin(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		assignee string
		chart    authz.Chart
		ctx      func() context.Context
		stops    bool
	}{
		{"the item's assignee", "eng", chartRefuses, colleagueCaller, true},
		{"the project's lead", "ops", chartLeads, colleagueCaller, true},
		{"an administrator", "ops", chartRefuses, everyGrant, true},
		{"a colleague", "ops", chartRefuses, colleagueCaller, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reg, trk, w := watchRig(t, c.chart)
			item := trk.tasks["ENG-1"]
			item.Task.Assignee = c.assignee
			trk.tasks["ENG-1"] = item
			w.watches["w-1"] = worklet.Watch{ID: "w-1", Task: "i1", Seat: c.assignee,
				Said: "watching github workflow run of acme/web deploy.yml"}
			got := callWorkAs(c.ctx(), t, reg, worklet.WatchWorkItemTool,
				map[string]any{"item": "ENG-1", "stop": "w-1"})
			switch {
			case c.stops && got.Failed:
				t.Fatalf("the stop failed: %s", got.Output)
			case c.stops && (len(w.records) != 1 || w.records[0].Event != worklet.WatchEnded ||
				w.records[0].End != worklet.WatchStopped || w.records[0].By != "eng"):
				t.Errorf("the stop recorded %+v, want w-1 ended stopped by eng", w.records)
			case !c.stops && (!got.Failed || !errors.Is(got.Cause, builtin.ErrRefused)):
				t.Errorf("a colleague stopped somebody else's watch: %s", got.Output)
			case !c.stops && len(w.records) != 0:
				t.Errorf("the refused stop wrote %+v", w.records)
			}
		})
	}
}

// A STOP TAKES OFF THE WAIT ITS WATCH SET, so the item is not left waiting on
// a watch that no longer runs; another watch's wait it leaves alone.
func TestAStoppedWatchTakesOffItsOwnWait(t *testing.T) {
	t.Parallel()
	said := "watching github workflow run of acme/web deploy.yml"
	until := watchNow.Add(48 * time.Hour)
	for _, c := range []struct {
		name     string
		other    bool
		released bool
	}{
		{"its own wait", false, true},
		{"a wait another watch shares", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reg, trk, w := watchRig(t, chartRefuses)
			item := trk.tasks["ENG-1"]
			item.Task.StartAt, item.Task.WaitReason = &until, "Watching github workflow run of acme/web deploy.yml"
			running := worklet.Watch{ID: "w-1", Task: "i1", Seat: "eng", Said: said}
			item.Watches = []worklet.Watch{running}
			if c.other {
				item.Watches = append(item.Watches, worklet.Watch{ID: "w-2", Task: "i1", Seat: "eng"})
			}
			trk.tasks["ENG-1"] = item
			w.watches["w-1"] = running
			got := callWorkAs(colleagueCaller(), t, reg, worklet.WatchWorkItemTool,
				map[string]any{"item": "ENG-1", "stop": "w-1"})
			if got.Failed {
				t.Fatalf("the stop failed: %s", got.Output)
			}
			lifted := len(trk.patched) == 1 && trk.patched[0].ClearStart
			if lifted != c.released {
				t.Errorf("the item's wait was taken off: %v (patches %+v), want %v", lifted,
					trk.patched, c.released)
			}
		})
	}
}

// A VERIFIED ANSWER IS THE ASSIGNEE'S, typed and one line, written with who
// answered and when.
func TestAVerifiedAnswerIsTheAssigneesTypedResult(t *testing.T) {
	t.Parallel()
	answer := map[string]any{"outcome": "passed", "evidence": "the variable is set"}
	for _, c := range []struct {
		name     string
		assignee string
		verified map[string]any
		refused  string
	}{
		{"the assignee's answer", "eng", answer, ""},
		{"somebody else's", "ops", answer, "only ENG-1's assignee answers"},
		{"an outcome only the engine gives", "eng",
			map[string]any{"outcome": "error"}, `is not "passed", "failed" or "unknown"`},
		{"evidence over one line", "eng",
			map[string]any{"outcome": "failed", "evidence": "one\ntwo"}, "is one line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			trk := newFakeTracker()
			item := trk.tasks["ENG-1"]
			item.Task.Assignee = c.assignee
			trk.tasks["ENG-1"] = item
			reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as,
				Now: func() time.Time { return watchNow }})
			got := callWork(t, reg, builtin.UpdateWorkItemTool,
				map[string]any{"item": "ENG-1", "verified": c.verified})
			if c.refused != "" {
				if !got.Failed || !strings.Contains(got.Output, c.refused) || len(trk.patched) != 0 {
					t.Errorf("answered %q with %d patches, want a refusal saying %q", got.Output,
						len(trk.patched), c.refused)
				}
				return
			}
			if got.Failed || len(trk.patched) != 1 {
				t.Fatalf("the answer failed or wrote %d patches: %s", len(trk.patched), got.Output)
			}
			v := trk.patched[0].Verified
			if v == nil || v.Outcome != worklet.VerifiedPassed || v.Evidence != "the variable is set" ||
				v.By != "eng" || !v.At.Equal(watchNow) {
				t.Errorf("the patch verifies %+v, want passed by eng at %s with its evidence", v, watchNow)
			}
		})
	}
}
