package observe_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE LIVE PANEL SPEAKS THE RUN RECORD'S WORDS.
//
// It spoke two of its own, and one of them — `awaiting_input` — is not a word
// the record can write, so the dashboard, which asks "is a person needed?" in
// the record's vocabulary, never once saw a live run that was waiting on
// somebody. This package is the one that sees both vocabularies, so it holds
// them together: every status a run that still owns a box can be in is one a
// live entry carries, spelled identically, and `resumed` — a run whose turn has
// taken its result back — is not.
func TestTheLiveStatusesAreTheRunRecordsWords(t *testing.T) {
	t.Parallel()
	pairs := map[livestate.ExecutorStatus]string{
		livestate.ExecutorLaunching: sandbox.StatusLaunching,
		livestate.ExecutorRunning:   sandbox.StatusRunning,
		livestate.ExecutorAwaiting:  sandbox.StatusAwaiting,
		livestate.ExecutorReseed:    sandbox.StatusReseed,
		livestate.ExecutorAnswered:  sandbox.StatusAnswered,
		livestate.ExecutorFinishing: sandbox.StatusFinishing,
	}
	for live, record := range pairs {
		if string(live) != record {
			t.Errorf("the panel says %q where the record says %q", live, record)
		}
	}
	for _, status := range sandbox.Active {
		valid := livestate.ExecutorStatus(status).Valid()
		if status == sandbox.StatusResumed && valid {
			t.Errorf("%q is a run that is over, and the panel would show it", status)
		}
		if status != sandbox.StatusResumed && !valid {
			t.Errorf("%q is a run in flight the panel cannot carry", status)
		}
	}
	if len(livestate.ExecutorStatuses) != len(sandbox.Active)-1 {
		t.Errorf("the panel carries %v, want every active status but resumed (%v)",
			livestate.ExecutorStatuses, sandbox.Active)
	}
}

func TestARecordRendersAsTheEntryItsRunWouldHaveAnnounced(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 6, 14, 9, 0, 0, 0, time.UTC)
	launched := created.Add(time.Minute)
	written := created.Add(time.Hour)
	item := &types.WorkItem{Backend: "native", ID: "t-1", Key: "ENG-1"}
	runs := []sandbox.PendingRun{
		{
			TurnID: "tn-parked", Role: "Coder", AgentHandle: "coder", Harness: "claude-code",
			SandboxID: "sb-1", Status: sandbox.StatusAwaiting, Owner: "core-2",
			TaskDescription: "Add retry to the webhook client\nand the rest of the brief",
			Label:           "Add retry to the webhook client",
			Question:        "which ceiling?", Audience: "founder,cto,administrators", WorkItem: item,
			LaunchID: "l-1", Launch: sandbox.LaunchRecord{StartedAt: launched},
			CreatedAt: created, UpdatedAt: written,
		},
		{TurnID: "tn-over", Role: "Coder", Status: sandbox.StatusResumed},
	}
	records := recordsOf(t, runs)
	if len(records) != 1 {
		t.Fatalf("records = %+v, want only the run still in flight", records)
	}
	rec := records[0]
	if rec.LaunchID != "l-1" {
		t.Errorf("record names launch %q, want the run's", rec.LaunchID)
	}
	e := rec.Entry
	if e.Status != livestate.ExecutorAwaiting || e.Owner != "core-2" || e.WorkItem == nil ||
		e.WorkItem.Key != "ENG-1" || e.Question != "which ceiling?" || e.Audience != runs[0].Audience {
		t.Errorf("entry = %+v, want the record's facts", e)
	}
	// WHO THE QUESTION IS FOR rides the entry, worked out at this reading, because
	// the panel shows the question to exactly them whatever their reach to the seat
	// that asked.
	if !slices.Equal(e.AudienceHandles, []string{"founder", "cto"}) || !e.AudienceAdministrators {
		t.Errorf("the entry's question is for %v (administrators %v), want founder, cto and the administrators",
			e.AudienceHandles, e.AudienceAdministrators)
	}
	if e.Task != "Add retry to the webhook client" {
		t.Errorf("task = %q, want the label its launch announced", e.Task)
	}
	if e.StartedAt != launched.Format(time.RFC3339Nano) {
		t.Errorf("started at %q, want the launch's own instant", e.StartedAt)
	}
	// Parked with a box and no pause stamp: the box is held all the same,
	// and dated by the park itself — the reaper's reading.
	if e.PausedAt != written.Format(time.RFC3339Nano) {
		t.Errorf("paused at %q, want the held reading %s", e.PausedAt, written)
	}
}

// A RUN IS NAMED FROM ITS RECORD AS IT WAS ANNOUNCED: by the label its launch
// stored, which for an executor run is its turn's task rather than the
// heading its brief opens with.
func TestARecordIsNamedByTheLabelItsLaunchAnnounced(t *testing.T) {
	t.Parallel()
	run := sandbox.PendingRun{
		TurnID: "tn-1", Status: sandbox.StatusRunning,
		Label: "Ship the login fix", TaskDescription: "## Task\n\nthe turn's task\nand more",
	}
	records := recordsOf(t, []sandbox.PendingRun{run})
	if len(records) != 1 {
		t.Fatalf("records = %+v, want the run in flight", records)
	}
	if got := records[0].Entry.Task; got != run.Label {
		t.Errorf("the run is named %q, want %q", got, run.Label)
	}
}

// A RECORD NAMES THE MEMBER ITS RUN WAS LAUNCHED ON, as the announcement did,
// so a run this process never saw announced is drawn with the entry and model
// it runs on.
func TestARecordNamesTheMemberItsRunWasLaunchedOn(t *testing.T) {
	t.Parallel()
	run := sandbox.PendingRun{
		TurnID: "tn-1", Status: sandbox.StatusRunning,
		Launch: sandbox.LaunchRecord{ProviderKey: "spare", Model: "claude-haiku"},
	}
	records := recordsOf(t, []sandbox.PendingRun{run})
	if len(records) != 1 {
		t.Fatalf("records = %+v, want the run in flight", records)
	}
	if e := records[0].Entry; e.ProviderKey != "spare" || e.Model != "claude-haiku" {
		t.Errorf("the record names %q/%q, want the member the run was launched on",
			e.ProviderKey, e.Model)
	}
}

func TestAReconcileLandsTheRecordAndAFailedReadLandsNothing(t *testing.T) {
	t.Parallel()
	sink := &recordingSink{}
	runs := &fakeRuns{runs: []sandbox.PendingRun{
		{TurnID: "tn-1", Role: "Coder", Status: sandbox.StatusRunning},
	}}
	r := observe.NewSandboxReconciler(runs, byLabel, noneStuck, sink)
	before := time.Now().UTC()
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sink.calls) != 1 || len(sink.calls[0].records) != 1 {
		t.Fatalf("sink got %+v, want the one run", sink.calls)
	}
	// THE READ'S INSTANT IS TAKEN BEFORE THE READ, so a run announced while
	// the listing was in flight is newer than it.
	if sink.calls[0].asOf.Before(before) || sink.calls[0].asOf.After(runs.readAt) {
		t.Errorf("as of %v, want an instant before the read at %v", sink.calls[0].asOf, runs.readAt)
	}

	// An empty answer would clear the panel over a store blip.
	runs.err = errors.New("the coordination store could not be reached")
	if err := r.Reconcile(t.Context()); err == nil {
		t.Error("a failed read was not reported")
	}
	if len(sink.calls) != 1 {
		t.Errorf("a failed read landed %d reconciles, want none", len(sink.calls)-1)
	}
	if observe.NewSandboxReconciler(nil, byLabel, noneStuck, sink) != nil ||
		observe.NewSandboxReconciler(runs, nil, noneStuck, sink) != nil ||
		observe.NewSandboxReconciler(runs, byLabel, nil, sink) != nil ||
		observe.NewSandboxReconciler(runs, byLabel, noneStuck, nil) != nil {
		t.Error("a reconciler was built with nothing to read or nowhere to land it")
	}
}

// noneStuck is a fleet whose nodes can close every run.
func noneStuck(context.Context) (map[string]bool, error) { return nil, nil }

type fakeRuns struct {
	runs   []sandbox.PendingRun
	err    error
	readAt time.Time
}

func (f *fakeRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	f.readAt = time.Now().UTC()
	return slices.Clone(f.runs), f.err
}

type reconcileCall struct {
	records []livestate.ExecutorRecord
	asOf    time.Time
}

type recordingSink struct {
	mu    sync.Mutex
	calls []reconcileCall
}

func (s *recordingSink) ReconcileExecutors(records []livestate.ExecutorRecord, asOf time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, reconcileCall{records, asOf})
}

// landed is how many reconciles landed, and last what the newest of them held.
func (s *recordingSink) landed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *recordingSink) last() []livestate.ExecutorRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return nil
	}
	return s.calls[len(s.calls)-1].records
}

// A RUNNING RUN SHOWS ITS QUESTION ONLY WHILE IT WAITS ON A PERSON: put while
// the run is held, its question and audience ride the entry and it waits; one
// recorded on its way to a park waits on nobody yet, so nothing of it shows
// (ADR-0213).
//
// Mutation: blank a held run's put question, or show one not yet put.
func TestARunningRunShowsItsQuestionOnlyOncePut(t *testing.T) {
	t.Parallel()
	running := func(turn string, put bool) sandbox.PendingRun {
		return sandbox.PendingRun{
			TurnID: turn, Role: "Coder", AgentHandle: "coder", Status: sandbox.StatusRunning, LaunchID: "l-" + turn,
			Question: "which ceiling?", Audience: "cto",
			Questions: []decision.Question{{ID: "1", Question: "which ceiling?"}},
			Hold:      &sandbox.RunHold{Launch: "l-" + turn, Put: put},
		}
	}
	records := recordsOf(t, []sandbox.PendingRun{running("tn-put", true), running("tn-asking", false)})
	byTurn := map[string]livestate.ExecutorEntry{}
	for _, rec := range records {
		byTurn[rec.Entry.TurnID] = rec.Entry
	}
	if e := byTurn["tn-put"]; e.Status != livestate.ExecutorRunning || !e.QuestionWaits ||
		e.Question != "which ceiling?" || len(e.Questions) != 1 || !slices.Equal(e.AudienceHandles, []string{"cto"}) {
		t.Errorf("the held run's entry = %+v, want it running with its put question waiting", e)
	}
	if e := byTurn["tn-asking"]; e.QuestionWaits || e.Question != "" || e.Questions != nil || e.AudienceHandles != nil {
		t.Errorf("the run on its way to a park reads %+v, want no question shown", e)
	}
}

// A QUESTION KEEPS ITS NAME, AND STAYS PUT, WHILE ITS RUN GOES ON IN A MEET BESIDE IT: the
// job at work shows it under the job that asked it, and the moments between two jobs read as
// waiting for the person who has it, never as a run that is over.
//
// Mutations, each red: name the question by the job at work; leave a run between two jobs
// out; keep in one that is over.
func TestAQuestionStaysPutWhileItsRunGoesOnInAMeet(t *testing.T) {
	t.Parallel()
	beside := func(turn, status string) sandbox.PendingRun {
		return sandbox.PendingRun{
			TurnID: turn, Role: "Coder", AgentHandle: "coder", Status: status, LaunchID: "l-2",
			Question: "which ceiling?", Audience: "cto",
			Hold: &sandbox.RunHold{Launch: "l-2", AskedIn: "l-1", Put: true},
		}
	}
	records := recordsOf(t, []sandbox.PendingRun{beside("tn-meet", sandbox.StatusRunning),
		beside("tn-between", sandbox.StatusResumed),
		{TurnID: "tn-over", AgentHandle: "coder", Status: sandbox.StatusResumed, LaunchID: "l-9"}})
	got := map[string]livestate.ExecutorEntry{}
	for _, rec := range records {
		got[rec.Entry.TurnID] = rec.Entry
	}
	for turn, status := range map[string]livestate.ExecutorStatus{
		"tn-meet": livestate.ExecutorRunning, "tn-between": livestate.ExecutorAwaiting} {
		if e := got[turn]; e.Status != status || !e.QuestionWaits || e.LaunchID != "l-2" || e.AskedIn != "l-1" ||
			e.Question != "which ceiling?" || !slices.Equal(e.AudienceHandles, []string{"cto"}) {
			t.Errorf("%s reads %+v, want it %s with l-1's question waiting", turn, e, status)
		}
	}
	if e, listed := got["tn-over"]; listed {
		t.Errorf("a run that is over is listed as %+v", e)
	}
}

// A RUN THAT IS OVER AND NOT CLOSED YET IS SAID AS ONE, whatever its row's status, and one its node
// can't close as that, its ending on the row or not; a run at its harness's passes is neither, since
// those leave its seat free.
//
// Mutations: say nothing of an ending on a resumed run; take a finishing run for one; drop what the
// nodes say of the stuck ones, or say of each that its seat's inbox waits for it.
func TestARunToBeClosedIsSaidWhateverItsStatus(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	run := func(turn, status string, over bool) sandbox.PendingRun {
		out := sandbox.PendingRun{TurnID: turn, AgentHandle: "coder", Status: status, LaunchID: "l-" + turn}
		if over {
			out.Ending = &sandbox.RecordedEnding{ID: "e-" + turn, At: at}
		}
		return out
	}
	sink := &recordingSink{}
	r := observe.NewSandboxReconciler(&fakeRuns{runs: []sandbox.PendingRun{
		run("running", sandbox.StatusRunning, false), run("over", sandbox.StatusRunning, true),
		run("resumed", sandbox.StatusResumed, true), run("back", sandbox.StatusResumed, false),
		run("passes", sandbox.StatusFinishing, true), run("stuck", sandbox.StatusResumed, true),
		run("unread", sandbox.StatusLaunching, false), run("holds", sandbox.StatusResumed, true),
	}}, byLabel, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"stuck": false, "unread": true, "closed since": true, "holds": true}, nil
	}, sink)
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	over := at.Format(time.RFC3339Nano)
	want := map[string]*livestate.RunEnding{"running": nil, "over": {At: over}, "resumed": {At: over},
		"passes": nil, "stuck": {At: over, Stuck: true}, "unread": {Stuck: true, HoldsInbox: true},
		"holds": {At: over, Stuck: true, HoldsInbox: true}}
	got := map[string]*livestate.RunEnding{}
	for _, rec := range sink.last() {
		got[rec.Entry.TurnID] = rec.Ending
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the reconcile said %+v, want %+v", got, want)
	}
}

// THE RUNS LAND WHILE WHICH OF THEM ARE STUCK CAN'T BE READ, as that read last said it: a store
// that is silent for the nodes' status alone holds up no panel, and takes no seat for closed again
// or for at work. Its error comes back all the same, and the next good read lifts it.
//
// Mutations: list the runs once that read has answered; go on with none stuck; keep the error; keep
// what was read first; or ask for as long as the store is silent.
func TestTheRunsLandWhileTheStuckOnesCannotBeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		over := sandbox.PendingRun{TurnID: "over", AgentHandle: "coder", Status: sandbox.StatusRunning, LaunchID: "l-1",
			Ending: &sandbox.RecordedEnding{ID: "e-1", At: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)}}
		silent := errors.New("the coordination store did not answer")
		sink := &recordingSink{}
		var stuck map[string]bool
		var failed error
		before := 0
		r := observe.NewSandboxReconciler(&fakeRuns{runs: []sandbox.PendingRun{over}}, byLabel,
			func(ctx context.Context) (map[string]bool, error) {
				if failed != nil {
					// Silent for as long as it's asked, and nothing else here can go on meanwhile.
					synctest.Wait()
					if sink.landed() == before {
						t.Error("the runs waited for the read that is silent")
					}
					<-ctx.Done()
				}
				return stuck, failed
			}, sink)
		for _, step := range []struct {
			name   string
			stuck  map[string]bool
			failed error
			want   bool
		}{
			{"silent from the start", nil, silent, false},
			{"answering that it is stuck", map[string]bool{"over": true}, nil, true},
			{"silent again", nil, silent, true},
			{"answering that it is not", nil, nil, false},
		} {
			stuck, failed, before = step.stuck, step.failed, sink.landed()
			if err := r.Reconcile(t.Context()); !errors.Is(err, step.failed) {
				t.Errorf("%s: the reconcile answered %v, want %v", step.name, err, step.failed)
			}
			records := sink.last()
			if len(records) != 1 || records[0].Ending == nil || records[0].Ending.Stuck != step.want {
				t.Errorf("%s: landed %+v, want the run that is over, stuck %v", step.name, records, step.want)
			}
		}
	})
}

// byLabel says whom a run's question is for off its label alone, the seats it
// lists and "administrators": how the chart resolves one is the engine's. NOT
// sandboxtest's: its packages register event types of their own, which this
// package's gate counts.
func byLabel(run sandbox.PendingRun) (sandbox.Audience, error) {
	var out sandbox.Audience
	for word := range strings.SplitSeq(run.Audience, ",") {
		switch word {
		case "":
		case "administrators":
			out.Administrators = true
		default:
			out.Handles = append(out.Handles, word)
		}
	}
	return out, nil
}

// recordsOf is runs as the panel's records, none of them stuck.
func recordsOf(t *testing.T, runs []sandbox.PendingRun) []livestate.ExecutorRecord {
	t.Helper()
	records, err := observe.SandboxRecords(runs, byLabel, nil)
	if err != nil {
		t.Fatalf("SandboxRecords: %v", err)
	}
	return records
}
