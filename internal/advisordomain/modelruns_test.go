package advisordomain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// THE ADVISOR'S MODEL RUNS, WHOLE OVER THE LOG: the duty, its log and the model's own loop, with
// nothing stood in for but the model and what it reads. Each part has cases of its own; these
// hold what one hands the next.

// played is the Advisor's model, playing prov.
type played struct {
	prov *llmtest.Script
	host *toolsession.Host
	now  func() time.Time
}

func (played) Assigned() bool { return true }

func (p played) Deps(context.Context, *config.Company) (modelpass.Deps, error) {
	return modelpass.Deps{Provider: p.prov, ProviderKey: "p", Host: p.host, Now: p.now}, nil
}

// playing is n's model playing responses as one harness run.
func playing(t *testing.T, n *writeNode, responses ...llmtest.Response) played {
	t.Helper()
	host, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	return played{prov: &llmtest.Script{Runs: []llmtest.Run{{Responses: responses}}}, host: host, now: n.now}
}

// said is one response of the model's, which makes calls.
func said(calls ...llmtest.Call) llmtest.Response {
	return llmtest.Response{Text: "working", Calls: calls}
}

// logged answers what the engine keeps logging, and nothing else.
type logged struct{}

func (logged) Questions() []modelpass.Question {
	return []modelpass.Question{{Name: "engine_errors", Params: "{}", About: "what each server keeps logging",
		Words: "the engine's errors"}}
}

func (logged) Answer(context.Context, string, map[string]any) (any, error) {
	return map[string]any{"errors": []any{map[string]any{"name": "store_write_failed", "times": 14}}}, nil
}

// dutyOf is n's Advisor over a company with nothing to find. ITS CLOCK STANDS A DAY BEHIND THE
// BROKER'S, which stamps what the log takes and which a model's runs are judged by: no slot
// falls between them.
func dutyOf(n *writeNode) *duty.Duty {
	n.clock = time.Now().UTC().Add(-24 * time.Hour)
	return &duty.Duty{Log: duty.LogOf(n.reader(), n.writer, n.now), Read: observing{}, NewID: uuid.NewString,
		Now: n.now, Zone: func() *time.Location { return time.UTC }, Fleet: fleettime.New(n.now, nil)}
}

// WHAT A LOOK CAME TO STANDS ON ITS FINDING, and its run says what it spent, so the finding is
// looked into once: the model is asked again on no later tick. Mutations: name the finding by
// its key where the log knows it by its id, and the answer is let go and the same finding paid
// for again; keep more of a run than the log takes, and the look has no record.
func TestWhatALookCameToStandsOnItsFinding(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	f := advisor.Finding{Class: advisor.ClassEngineError, Severity: advisor.SeverityBlocks, Actor: advisor.ActorOwner,
		Source: advisor.SourceEvidence, Area: advisor.AreaSetup, Subject: advisor.Subject{Kind: advisor.SubjectCompany},
		Focus: "store_write_failed", Title: "A server keeps failing at store_write_failed",
		Fix: advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}}}
	d := dutyOf(n)
	d.Read = observing{observed: []advisor.Observation{advisor.Observe(f,
		advisor.Span{From: n.now().Add(-advisor.Window), To: n.now()}, "r1")}}
	if err := d.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	live, err := n.reader().NonClosed(t.Context(), stale)
	if err != nil || len(live) != 1 {
		t.Fatalf("the log keeps %+v (%v), want the finding", live, err)
	}
	cause, advice := "The disk under store.path is full: 14 writes failed.", "Free room on the disk, or move store.path."
	model := playing(t, n, said(llmtest.Call{Name: modelpass.AnswerTool, Args: fmt.Sprintf(
		`{"finding":%q,"outcome":%q,"cause":%q,"advice":%q}`, live[0].ID, advisor.LookByHand, cause, advice)}),
		said(llmtest.Call{Name: modelpass.DoneTool}))
	d.Look = &modelpass.LookService{Models: model,
		Read: func(_ context.Context, _ time.Time, findings []advisor.Lookable) (modelpass.LookData, error) {
			return modelpass.LookData{Findings: findings, Reads: logged{},
				First: []modelpass.FirstRead{{Name: "engine_errors"}}}, nil
		},
		Bounds: func(*config.Company) modelpass.DeepBounds { return modelpass.DefaultDeepBounds }}
	for range 3 {
		if err := d.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.WaitLook()
		n.advance(duty.LookEvery)
	}
	if asked := len(model.prov.Seen()); asked != 1 {
		t.Errorf("the model was asked %d times about one finding, want once", asked)
	}
	live, err = n.reader().NonClosed(t.Context(), stale)
	if err != nil || len(live) != 1 {
		t.Fatalf("the log keeps %+v (%v), want the finding", live, err)
	}
	if got := live[0].Look; got == nil || got.Outcome != advisordomain.LookByHand || got.Cause != cause ||
		got.Advice != advice || len(got.Read) != 1 || got.Read[0] != "the engine's errors" {
		t.Errorf("the finding keeps %+v, want what the model said of it and what was read", got)
	}
	looks, err := n.reader().Looks(t.Context(), stale)
	if err != nil || len(looks) != 1 || looks[0].Status != advisordomain.RunDone {
		t.Fatalf("the looks are %+v (%v), want one, done", looks, err)
	}
	var run modelpass.LookRun
	if err := json.Unmarshal(looks[0].Model, &run); err != nil {
		t.Fatal(err)
	}
	if run.Answered != 1 || !run.Spent || run.InputTokens != 2*llmtest.DefaultUsage.Input {
		t.Errorf("the look's record is %+v, want its answer and what it spent", run)
	}
}

// AN INVESTIGATION TWO SERVERS RAN IS ONE RUN, which says what both spent: the first stops
// part of the way, and the second reads off the log where it stood, answers what was open
// and records it under the first's id. Mutation: keep what a run spent out of its checkpoint, and
// the second has the whole of its bounds again.
func TestAnInvestigationTwoServersRanIsOneRun(t *testing.T) {
	t.Parallel()
	log := openAdvisorLog(t)
	first, second := newWriteNode(t, log, "data-1"), newWriteNode(t, log, "data-2")
	was, down := 10.0, "down"
	stats := []advisor.Stat{
		{Key: "waiting_items", Label: "Items waiting to start", Value: 30, Unit: advisor.UnitItems, Was: &was, Better: &down},
		{Key: "waiting_hours", Label: "Hours work waited", Value: 20, Unit: advisor.UnitHours, Was: &was, Better: &down},
	}
	investigating := func(m played) *modelpass.DeepService {
		return &modelpass.DeepService{Models: m, Read: func(context.Context, time.Time) (modelpass.DeepData, error) {
			company, err := config.ParseCompanyDocument([]byte("name: Acme\n"))
			return modelpass.DeepData{Data: modelpass.Data{Company: company}, Snapshot: advisor.Snapshot{Stats: stats},
				Reads: logged{}}, err
		}}
	}

	verdict := func(item, note string, stat int) llmtest.Call {
		return llmtest.Call{Name: modelpass.VerdictTool, Args: fmt.Sprintf(`{"id":%q,"verdict":"confirmed","note":%q,`+
			`"numbers":[{"label":"What waits","from":"snapshot.stats[%d].value"}]}`, item, note, stat)}
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	thinking, ended := make(chan struct{}), make(chan struct{})
	d := dutyOf(first)
	d.Deep = investigating(playing(t, first,
		said(llmtest.Call{Name: modelpass.SnapshotTool}, verdict("A1", "30 items wait against 10", 0)),
		llmtest.Response{Text: "thinking", Writing: func() { close(thinking); <-ctx.Done() }}))
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	go func() { d.WaitDeep(); close(ended) }()
	select {
	case <-thinking:
	case <-ended:
		t.Fatal("the first server's run ended by itself")
	}
	stop()
	<-ended

	second.drain()
	unowned, err := second.reader().Unowned(t.Context(), stale)
	if err != nil || len(unowned) != 1 {
		t.Fatalf("the runs nobody holds are %+v (%v), want the first server's", unowned, err)
	}
	next := dutyOf(second)
	model := playing(t, second, said(llmtest.Call{Name: modelpass.SnapshotTool},
		verdict("A2", "work waited 20 hours against 10", 1),
		llmtest.Call{Name: modelpass.SubmitTool, Args: `{"findings":[]}`}))
	next.Deep = investigating(model)
	if err := next.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	next.WaitDeep()
	row, found, err := second.reader().Run(t.Context(), unowned[0].Run, stale)
	if err != nil || !found || row.Status != advisordomain.RunDone || row.Kind != advisordomain.RunKindDeep {
		t.Fatalf("the run is recorded as %+v, found %v (%v), want it done under the id it began with; the model "+
			"was answered %+v", row, found, err, model.prov.Results())
	}
	var run modelpass.DeepRun
	if err := json.Unmarshal(row.Model, &run); err != nil {
		t.Fatal(err)
	}
	if one := llmtest.DefaultUsage.Input + llmtest.DefaultUsage.Output; run.Resumed != 1 || run.TokensBefore != one ||
		run.InputTokens+run.OutputTokens != one {
		t.Errorf("the run's record is %+v, want one answer kept and what each server spent", run)
	}
	if left, err := second.reader().Unowned(t.Context(), stale); err != nil || len(left) != 0 {
		t.Errorf("the runs nobody holds are %+v (%v), want none", left, err)
	}
}
