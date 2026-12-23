package advisordomain_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// observing is a duty's reading of a company that observes what it holds.
type observing struct{ observed []advisor.Observation }

func (o observing) Observe(context.Context, time.Time) (duty.Observed, error) {
	return duty.Observed{Observations: o.observed, Unread: []string{}}, nil
}

func (observing) Signature(context.Context) (duty.Signature, error) {
	return duty.Signature{Setup: "r1"}, nil
}

func (observing) Week(context.Context, time.Time, time.Time) ([]advisor.Metric, []string, error) {
	return []advisor.Metric{{Key: "turns", Label: "Turns", Value: 12, Unit: advisor.UnitTurns}}, []string{}, nil
}

// Holds holds every premise: no finding here states one.
func (observing) Holds(context.Context, advisor.Premise) (bool, error) { return true, nil }

// THE DUTY'S RECORDS ARE ONES THE LOG KEEPS: one tick of the duty, written
// through the domain's own writer, stores a finding about the whole company
// (whose subject is the only one of its kind, so it has no id) beside a seat's,
// and records the run with its start and its end, and on a Monday morning the
// week before's report. Mutation: refuse an empty subject id, or record a run
// with no end, and the log keeps neither.
func TestTheDutysRecordsAreOnesTheLogKeeps(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	window := advisor.Span{From: writerClock.Add(-advisor.Window), To: writerClock}
	company := advisor.Finding{Class: advisor.ClassPickupStillWaiting, Severity: advisor.SeverityNote,
		Actor: advisor.ActorEngine, Source: advisor.SourceEvidence, Area: advisor.AreaWork,
		Subject: advisor.Subject{Kind: advisor.SubjectCompany}, Title: "Agents picked up work and moved none of it.",
		Item: "4 of 10 pickups", Fix: advisor.Fix{Kind: advisor.FixNone, Options: []advisor.Option{}}}
	seat := company
	seat.Class, seat.Subject, seat.Item = advisor.ClassNoopShare, advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev"}, "8 of 20 turns"
	d := &duty.Duty{Log: duty.LogOf(n.reader(), n.writer, n.now),
		Read: observing{observed: []advisor.Observation{advisor.Observe(company, window, "r1"),
			advisor.Observe(seat, window, "r1")}},
		NewID: uuid.NewString, Now: n.now, Zone: func() *time.Location { return time.UTC },
		Fleet: fleettime.New(n.now, nil)}
	if err := d.Step(t.Context()); err != nil {
		t.Fatalf("the tick failed: %v", err)
	}
	r := n.reader()
	live, err := r.NonClosed(t.Context(), stale)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, row := range live {
		kinds[row.SubjectKind] = row.SubjectID
	}
	if len(live) != 2 || kinds["company"] != "" || kinds["seat"] != "dev" {
		t.Errorf("the log keeps %+v, want the company's finding and the seat's", kinds)
	}
	run, found, err := r.LatestRun(t.Context(), stale)
	if err != nil || !found || run.Status != advisordomain.RunDone ||
		!run.StartedAt.Equal(writerClock) || !run.EndedAt.Equal(writerClock) {
		t.Errorf("the latest run is %+v, found %v (%v), want the tick's run recorded done, begun and ended at the writer's clock", run, found, err)
	}
	// A MONDAY MORNING'S TICK writes the week before's report, which the log keeps.
	week, _, _, _ := advisor.ReportWeek(writerClock, time.UTC)
	if _, written, err := r.Report(t.Context(), week, stale); err != nil || !written {
		t.Errorf("the report of %s: written %v (%v), want it kept", week, written, err)
	}
}

// looking is a look that answers each of its findings, and says summary of what
// it spent.
type looking struct{ summary any }

func (looking) Assigned() bool { return true }

func (l looking) Look(_ context.Context, _ time.Time, findings []advisor.Lookable,
	answered func(advisor.Looked)) (any, error) {

	for _, f := range findings {
		out := f.Unclear([]string{"the engine's errors"})
		out.Outcome, out.Cause, out.Advice = advisor.LookByHand, "The disk is full.", "Free room on it."
		answered(out)
	}
	return l.summary, nil
}

// A LOOK'S RECORDS ARE ONES THE LOG KEEPS, and they read back as what the look
// was: what it found is on the finding, and its run says which findings it was
// into, whether it failed and whether it spent anything. One whose record does
// not say may have, so it counts as one that did.
//
// Mutations: count a look that spent nothing, or none that does not say; answer
// the refusal of a finding the log no longer holds, and the duty asks for it
// again for good.
func TestALooksRecordsAreOnesTheLogKeeps(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	window := advisor.Span{From: writerClock.Add(-advisor.Window), To: writerClock}
	f := advisor.Finding{Class: advisor.ClassEngineError, Severity: advisor.SeverityBlocks, Actor: advisor.ActorOwner,
		Source: advisor.SourceEvidence, Area: advisor.AreaSetup, Subject: advisor.Subject{Kind: advisor.SubjectCompany},
		Focus: "store_write_failed", Fix: advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}}}
	log := duty.LogOf(n.reader(), n.writer, n.now)
	d := &duty.Duty{Log: log, Read: observing{observed: []advisor.Observation{advisor.Observe(f, window, "r1")}},
		Look:  looking{summary: map[string]any{"input_tokens": 0, "output_tokens": 0, "spent": true}},
		NewID: uuid.NewString, Now: n.now, Zone: func() *time.Location { return time.UTC },
		Fleet: fleettime.New(n.now, nil)}
	if err := d.Step(t.Context()); err != nil {
		t.Fatalf("the tick failed: %v", err)
	}
	d.WaitLook()
	live, err := n.reader().NonClosed(t.Context(), stale)
	if err != nil || len(live) != 1 {
		t.Fatalf("the log keeps %+v (%v), want the finding", live, err)
	}
	if got := live[0].Look; got == nil || got.Outcome != advisordomain.LookByHand || got.Cause != "The disk is full." ||
		got.Advice != "Free room on it." || got.VerdictDigest != live[0].VerdictDigest || got.For != advisor.LookStands ||
		len(got.Read) != 1 || live[0].LookedAt.IsZero() {
		t.Errorf("the finding keeps %+v, want what the look found", got)
	}
	failed := func(model any) string {
		t.Helper()
		run := uuid.NewString()
		if err := log.BeginLook(t.Context(), run, []string{live[0].ID}); err != nil {
			t.Fatal(err)
		}
		if err := log.RecordRun(t.Context(), duty.Run{ID: run, Trigger: duty.TriggerEvent, Kind: advisordomain.RunKindLook,
			StartedAt: fleettime.StoredStarted(writerClock), EndedAt: fleettime.StoredStarted(writerClock),
			Status: duty.RunFailed, Model: model}); err != nil {
			t.Fatal(err)
		}
		return run
	}
	none, silent := failed(map[string]any{"spent": false}), failed(map[string]string{"reason": "stopped"})
	looks, err := log.Looks(t.Context())
	if err != nil || len(looks) != 3 {
		t.Fatalf("the looks are %+v (%v), want the three", looks, err)
	}
	for _, l := range looks {
		first := l.ID != none && l.ID != silent
		if len(l.Findings) != 1 || l.Findings[0] != live[0].ID || l.Began.IsZero() || l.Ended.IsZero() ||
			l.Failed == first || l.Spent != (l.ID != none) {
			t.Errorf("a look reads back as %+v; %s is the one that spent nothing, and it and %s failed", l, none, silent)
		}
	}
	gone := advisor.Looked{ID: advisordomain.EpisodeID(idleKey, writerClock), Key: idleKey, Run: none,
		VerdictDigest: live[0].VerdictDigest, Severity: advisor.SeverityCosts, Outcome: advisor.LookUnclear}
	if err := log.KeepLook(t.Context(), writerClock, gone); err != nil {
		t.Errorf("a look into a finding the log does not hold: %v, want it let go", err)
	}

	// WRITTEN AGAIN AS IT WAS, as where nobody could tell whether the first landed, an answer
	// stands on its finding once.
	_, before := n.finding(live[0].ID)
	again := advisor.Looked{ID: live[0].ID, Key: live[0].Key, Run: looks[0].ID, VerdictDigest: live[0].VerdictDigest,
		Severity: advisor.SeverityBlocks, Outcome: advisor.LookUnclear, Cause: "Nothing it read says."}
	for range 2 {
		if err := log.KeepLook(t.Context(), writerClock, again); err != nil {
			t.Fatal(err)
		}
	}
	if _, after := n.finding(live[0].ID); len(after) != len(before)+1 {
		t.Errorf("its history has %d lines more, want one for the answer written twice", len(after)-len(before))
	}
}

// A DISMISSAL REOPENED RETURNS ON THE NEXT RUN: a person's reopen lifts the
// dismissal's hold, so the duty's next run opens the condition that still
// holds as a new episode.
func TestADismissalReopenedReturnsOnTheNextRun(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	window := advisor.Span{From: writerClock.Add(-advisor.Window), To: writerClock}
	f := advisor.Finding{Class: advisor.ClassNoopShare, Severity: advisor.SeverityNote, Actor: advisor.ActorEngine,
		Source: advisor.SourceEvidence, Area: advisor.AreaWork, Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev"},
		Item: "8 of 20 turns", Fix: advisor.Fix{Kind: advisor.FixNone, Options: []advisor.Option{}}}
	d := &duty.Duty{Log: duty.LogOf(n.reader(), n.writer, n.now),
		Read:  observing{observed: []advisor.Observation{advisor.Observe(f, window, "r1")}},
		NewID: uuid.NewString, Now: n.now, Zone: func() *time.Location { return time.UTC },
		Fleet: fleettime.New(n.now, nil)}
	if err := d.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	live, err := n.reader().NonClosed(t.Context(), stale)
	if err != nil || len(live) != 1 {
		t.Fatalf("live %+v (%v), want the finding open", live, err)
	}
	first := live[0]
	n.move(personCall("ada"), first.Key, dismissal(first.ID, first.Severity, 0))
	if _, err := n.writer.Release(t.Context(), personCall("ada"), first.Key, n.key(first.Key).Version); err != nil {
		t.Fatalf("release: %v", err)
	}
	n.advance(duty.RulePassEvery)
	if err := d.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	live, err = n.reader().NonClosed(t.Context(), stale)
	if err != nil || len(live) != 1 || live[0].ID == first.ID || live[0].SeenBefore != 1 {
		t.Fatalf("live after the reopen %+v (%v), want a new episode that was seen before", live, err)
	}
}

// A RUN WHOSE HOLDER STOPPED IS CLOSED ON THE NEXT TICK, through the log: the
// holder's tick records it interrupted, and a record of it written again (an
// earlier attempt that landed unanswered, or the stopped holder's own) is
// taken as written. Mutation: answer the second record's refusal, and the duty
// keeps it to write again on every tick.
func TestARunWhoseHolderStoppedIsClosedOnTheNextTick(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	orphan := uuid.NewString()
	writeLines(t, n, orphan, fleettime.StoredStarted(writerClock.Add(-48*time.Hour)))
	log := duty.LogOf(n.reader(), n.writer, n.now)
	d := &duty.Duty{Log: log, Read: observing{}, NewID: uuid.NewString, Now: n.now,
		Zone: func() *time.Location { return time.UTC }, Fleet: fleettime.New(n.now, nil)}
	if err := d.Step(t.Context()); err != nil {
		t.Fatalf("the tick failed: %v", err)
	}
	run, found, err := n.reader().Run(t.Context(), orphan, stale)
	if err != nil || !found || run.Status != advisordomain.RunInterrupted || run.Kind != advisordomain.RunKindDeep {
		t.Fatalf("the orphan = %+v, found %v (%v), want it recorded interrupted", run, found, err)
	}
	if err := log.RecordRun(t.Context(), duty.Run{ID: orphan, Trigger: duty.TriggerSchedule,
		StartedAt: fleettime.StoredStarted(writerClock), EndedAt: fleettime.StoredStarted(writerClock),
		Status: duty.RunDone, Kind: advisordomain.RunKindDeep}); err != nil {
		t.Errorf("a second record of a recorded run answered %v, want it taken as written", err)
	}
}

// writeLines writes two of run's progress lines an hour after its start, as a
// holder that stopped left them, each carrying started (none where it is zero).
func writeLines(t *testing.T, n *writeNode, run string, started fleettime.Started) {
	t.Helper()
	for i := range 2 {
		if _, err := n.writer.Progress(t.Context(), engineCall(), advisordomain.RunProgress{Run: run,
			At: writerClock.Add(-47*time.Hour + time.Duration(i)*time.Minute), Step: advisordomain.ProgressNote,
			Text: "reading capacity", Started: started}); err != nil {
			t.Fatal(err)
		}
	}
}

// AN INTERRUPTED RUN BEGINS AT ITS DEAD HOLDER'S FLEET START, whatever the
// closer's clock reads: the start minted once before the run, carried on its
// lines, and it ends at the closer's own reading. Lines that carry no
// start close as a run of no length at that reading. Mutations:
// read the start as the lines' own instants (MIN(p.at)), or as the closer's
// reading, and the run is shown begun when it was not.
func TestAnInterruptedRunBeginsAtItsDeadHoldersFleetStart(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	orphan, unstarted := uuid.NewString(), uuid.NewString()
	deadStart := fleettime.StoredStarted(writerClock.Add(-48 * time.Hour))
	writeLines(t, n, orphan, deadStart)
	writeLines(t, n, unstarted, fleettime.Started{})
	ahead := func() (time.Duration, time.Duration, bool) { return 6 * time.Hour, time.Second, true }
	d := &duty.Duty{Log: duty.LogOf(n.reader(), n.writer, n.now), Read: observing{}, NewID: uuid.NewString,
		Now: n.now, Zone: func() *time.Location { return time.UTC }, Fleet: fleettime.New(n.now, ahead)}
	if err := d.Step(t.Context()); err != nil {
		t.Fatalf("the tick failed: %v", err)
	}
	closed := advisor.FleetReading(d.Fleet).Started().Shown()
	for run, from := range map[string]time.Time{orphan: deadStart.Shown(), unstarted: closed} {
		got, found, err := n.reader().Run(t.Context(), run, stale)
		if err != nil || !found || got.Status != advisordomain.RunInterrupted ||
			!got.StartedAt.Equal(from) || !got.EndedAt.Equal(closed) {
			t.Errorf("run %s = %+v, found %v (%v), want it interrupted from %v to the close at %v",
				run, got, found, err, from, closed)
		}
	}
}

// A LINE CARRYING ITS RUN'S FLEET START NAMES IT, so a build without the column
// retains the line rather than applies one whose start it would drop. Mutation:
// drop its row from versionedFields and the line names only its op.
func TestALineCarryingItsRunsFleetStartNamesIt(t *testing.T) {
	t.Parallel()
	run := uuid.NewString()
	body, err := rawRecord(advisordomain.RunSubject(run), "data-1", "op-started", advisordomain.OpProgress, sentinel(),
		advisordomain.RunProgress{Run: run, At: writerClock, Text: "reading capacity",
			Started: fleettime.StoredStarted(writerClock)})
	if err != nil {
		t.Fatal(err)
	}
	env, err := advisordomain.DecodeEnvelope(body)
	if want := []string{"Op progress", "RunProgress.Started"}; err != nil || !slices.Equal(env.Needs, want) {
		t.Errorf("a line carrying its run's start names %q (%v), want %q", env.Needs, err, want)
	}
}

// THE DUTY'S PROGRESS LINES KEEP THEIR STEPS: a line the duty writes reaches
// the log with its step, its outcome, its call, its reason and the run's start.
// Mutations: drop the step on the way, and the log refuses every line the run
// writes; drop the start, and a holder closing the run reads none.
func TestTheDutysProgressLinesKeepTheirSteps(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	run := uuid.NewString()
	line := duty.Line{At: writerClock, Step: advisordomain.ProgressRead, Failed: true, Text: "Could not read token spend",
		Detail: "tokens days=7", Why: "the ledger is down"}
	began := fleettime.StoredStarted(writerClock)
	if err := duty.LogOf(n.reader(), n.writer, n.now).Progress(t.Context(), run, began, line); err != nil {
		t.Fatalf("progress: %v", err)
	}
	trail, err := n.reader().RunProgress(t.Context(), run, stale)
	if err != nil || len(trail) != 1 || trail[0].Step != line.Step || !trail[0].Failed ||
		trail[0].Detail != line.Detail || trail[0].Why != line.Why {
		t.Errorf("trail = %+v (%v), want the line with its step", trail, err)
	}
	unowned, err := n.reader().Unowned(t.Context(), stale)
	if err != nil || len(unowned) != 1 || !unowned[0].Started.Equal(began) {
		t.Errorf("unowned = %+v (%v), want the run with its start", unowned, err)
	}
}
