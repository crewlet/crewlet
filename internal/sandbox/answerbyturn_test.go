package sandbox

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redact"
)

// The second way an answer reaches a parked run — named by its turn — and the
// record both ways leave.

// launchWithNoConversation starts a run the way an assignment's or a
// colleague's turn does: with NO conversation, so the chat route can never
// answer it. (A schedule's fire names its schedule's conversation; see
// internal/notify's Derived.)
func launchWithNoConversation(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	box, err := rig.provider.Create(t.Context(), Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: turnID, AgentHandle: "swe", AgentID: sweID, Role: "SWE",
		Harness: "claude-code", TraceID: "tr-1", CreatedAt: rig.now,
		Requester: "ada",
	}, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(t.Context(), turnID, BoxRef{
		SandboxID: box.ID(), CommandID: "cmd-1", Harness: "claude-code",
		PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.suspend(turnID)
	rig.coordinator.countRun("swe", StatusRunning)
}

// parksOnAQuestion finishes the run's job on a question and hands the
// coordinator its completion, which parks it.
func parksOnAQuestion(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	rig.ask(turnID, Ask{Question: "which branch?", To: AskToManager, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion(turnID)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get(turnID); got.Status != StatusAwaiting {
		t.Fatalf("the run is %q after asking, want it parked", got.Status)
	}
}

// givenFor is an operator's answer naming the run alone and no question,
// which no answer this build delivers does.
func givenFor(turnID string) (types.ExecutorAnswerGiven, *events.Event) {
	given := types.ExecutorAnswerGiven{
		TurnID: turnID, Agent: sweID, AgentHandle: "swe", Answer: "use the release branch",
		AnsweredBy: "founder", AnsweredByKind: "human", OperatorID: "pat:founder-token",
	}
	return given, events.New(given, events.TraceContext{})
}

// givenAgainst is an operator's answer to the question the run is waiting on
// now, as answer_executor gives it: the run and its question, off the row.
func givenAgainst(t *testing.T, rig *coordRig, turnID string) (types.ExecutorAnswerGiven, *events.Event) {
	t.Helper()
	run := rig.get(turnID)
	given, _ := givenFor(turnID)
	given.LaunchID = run.LaunchID
	return given, events.New(given, events.TraceContext{})
}

// asksAgain is a resumed turn whose relaunched job parks on a NEW question,
// under a new launch, asked an hour after the first.
func asksAgain(t *testing.T, rig *coordRig) func(context.Context, PendingRun) {
	return func(ctx context.Context, run PendingRun) {
		if _, err := rig.pending.BeginLaunch(ctx, run, Fence{}); err != nil {
			t.Errorf("relaunch: %v", err)
		}
		rig.suspendIn(ctx, run.TurnID)
		relaunched := rig.getIn(ctx, run.TurnID)
		if got, err := rig.pending.RecordAsk(ctx, run.TurnID, relaunched.LaunchID,
			Ask{Question: "which test suite?", To: AskToRequester, Decision: choosing("which test suite?")}); err != nil || got != AskRecorded {
			t.Errorf("the second question = %q, %v, want it recorded", got, err)
		}
		if err := rig.pending.MarkAwaiting(ctx, run.TurnID, Clarification{
			AskedAt: rig.now.Add(time.Hour),
		}); err != nil {
			t.Errorf("the second question: %v", err)
		}
	}
}

// answeredRecords is every executor_answered the coordinator published.
func (r *coordRig) answeredRecords() []types.ExecutorAnswered {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []types.ExecutorAnswered
	for _, p := range r.queue.published {
		if payload, ok := p.event.Data.(*types.ExecutorAnswered); ok {
			if p.topic != topics.Event(payload.EventType()) {
				continue
			}
			out = append(out, *payload)
		}
	}
	return out
}

// THE PARK SAYS WHOM THE QUESTION IS PUT TO, as the chart has it then: the
// harness's label is resolved for the asking run, and the announcement carries
// the seats, that every administrator is asked too, and whether that is a
// fallback. The row carries the label alone.
func TestTheParkSaysWhomTheQuestionIsPutTo(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.audience.resolves(Audience{Handles: []string{"founder", "cto"}, Administrators: true, Fallback: true})
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")

	if asked := rig.audience.questions(); !slices.Equal(asked, []string{"t1/manager"}) {
		t.Fatalf("the resolver was asked %v, want the run's own label once", asked)
	}
	if row := rig.get("t1"); row.Audience != AskToManager {
		t.Errorf("the parked row names %q, want the label the run gave", row.Audience)
	}
	said := rig.questions()
	if len(said) != 1 {
		t.Fatalf("the question was announced %d times, want once", len(said))
	}
	if got := said[0]; !slices.Equal(got.AudienceHandles, []string{"founder", "cto"}) || !got.AudienceFallback ||
		!got.AudienceAdministrators {
		t.Errorf("it was announced as put to %v (administrators %v, fallback %v), want [founder cto] and the "+
			"administrators, as a fallback", got.AudienceHandles, got.AudienceAdministrators, got.AudienceFallback)
	}
}

// A RUN WITH NO CONVERSATION IS ANSWERED BY ITS TURN: no chat reply can reach
// it, so the answer names the run, resumes the suspended turn attributed, and
// the resume is on the record with who gave it.
func TestAnAnswerByTurnResumesARunWithNoConversation(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")

	given, ev := givenAgainst(t, rig, "t1")
	disposition, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev)
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, %v, want consumed", disposition, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered {
		t.Fatalf("run = %q once the answer arrived, want it answered at once: the record "+
			"needs nothing from the seat but its lease", got.Status)
	}
	if rig.fireRetries() != 1 {
		t.Fatal("the recorded answer's resume was not queued")
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("the run was resumed %d times, want once", len(calls))
	}
	if asked := askedOf(calls[0]); asked.By != "founder" || asked.Answer != "use the release branch" ||
		calls[0].Answer != "" {
		t.Errorf("the resumed turn carries the run on with %+v and files %q as its report, "+
			"want the answer attributed to the person who gave it, and no report",
			asked, calls[0].Answer)
	}
	if calls[0].Trigger == nil || calls[0].Trigger.ID != ev.ID {
		t.Error("the resume is not traced to the answer that drove it")
	}
	rig.finished("t1")

	records := rig.answeredRecords()
	if len(records) != 1 {
		t.Fatalf("published %d executor_answered, want one", len(records))
	}
	got := records[0]
	got.AskedAt, got.AudienceHandles, got.LaunchID = time.Time{}, nil, ""
	want := types.ExecutorAnswered{
		Agent: sweID, AgentHandle: "swe", RoleName: "SWE", TurnID: "t1",
		Via: types.AnswerViaOperator, Outcome: types.AnswerResumed,
		AnsweredBy: "founder", AnsweredByKind: "human", OperatorID: "pat:founder-token",
		Question: "which branch?", Decision: choosing("which branch?"),
		Answer: "use the release branch",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("executor_answered = %+v, want %+v", got, want)
	}
	if records[0].LaunchID == "" || records[0].AskedAt.IsZero() {
		t.Errorf("the record names no question it answered: launch %q, asked at %v",
			records[0].LaunchID, records[0].AskedAt)
	}
}

// parksOnADecision is [parksOnAQuestion] for a run that asks a person to
// choose: its ask carries a decision whose options the answer names by id.
func parksOnADecision(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	const question = "which branch?"
	rig.ask(turnID, Ask{Question: question, Decision: choosing(question), To: AskToManager})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion(turnID)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get(turnID); got.Status != StatusAwaiting || got.Decision == nil {
		t.Fatalf("the run is %q with decision %+v after asking, want it parked on its decision",
			got.Status, got.Decision)
	}
}

// AN ANSWER BY TURN THAT CHOOSES IS RECORDED AS THE OPTION IT CHOSE, as the run
// asked it: the option's label and its id, then the person's words. The run
// reads what it offered, never a bare id it would have to look up.
//
// Mutation: record the answer's words alone, and the run never learns what was
// chosen.
func TestAnAnswerByTurnRecordsTheOptionItChose(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnADecision(t, rig, "t1")

	given, _ := givenAgainst(t, rig, "t1")
	given.Choice, given.Answer = "release-2", "  and cut a patch  "
	ev := events.New(given, events.TraceContext{})
	disposition, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev)
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, %v, want consumed", disposition, err)
	}
	if rig.fireRetries() != 1 {
		t.Fatal("the recorded answer's resume was not queued")
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("the run was resumed %d times, want once", len(calls))
	}
	const want = "Chosen option: Target release/2 (`release-2`).\n\nand cut a patch"
	if asked := askedOf(calls[0]); asked.Answer != want || asked.By != "founder" {
		t.Errorf("the run is carried on with %+v, want the answer %q from the person who gave it",
			asked, want)
	}

	// AND THE RECORD THAT OUTLIVES THE RUN SAYS THE SAME (ADR-0068): the
	// question with its options, the choice by id, and the person's words apart
	// from it, as their answered decisions read back.
	rig.finished("t1")
	records := rig.answeredRecords()
	if len(records) != 1 {
		t.Fatalf("published %d executor_answered, want one", len(records))
	}
	got := records[0]
	if got.Outcome != types.AnswerResumed || got.Choice != "release-2" ||
		got.Answer != "and cut a patch" || got.Decision == nil ||
		len(got.Decision.Options) != 2 || got.Question != "which branch?" {
		t.Errorf("executor_answered = %+v, want the question, its decision, the choice "+
			"and the person's own words", got)
	}
}

// AN ANSWER BY TURN CHOOSING WHAT THE QUESTION DOES NOT OFFER IS SPENT, NOT
// RECORDED: `answer_executor` checked it against another question. Nothing is
// resumed, the question stays open, and the record tells the person.
//
// Mutation: record the answer whatever its choice, and the run resumes on an
// option it never offered.
func TestAnAnswerByTurnChoosingWhatWasNotOfferedIsSpentUnrecorded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnADecision(t, rig, "t1")

	given, _ := givenAgainst(t, rig, "t1")
	given.Choice = "develop"
	ev := events.New(given, events.TraceContext{})
	disposition, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("AnswerByTurn = %q, %v, want not_mine", disposition, err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("the run is %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
	if rig.fireRetries() != 0 || len(rig.resumer.calls()) != 0 {
		t.Fatal("an answer choosing an option nobody offered resumed the run")
	}
	records := rig.answeredRecords()
	// UNDER ITS OWN OUTCOME: the run was waiting, so "not awaiting" would
	// misstate why the answer was not used.
	if len(records) != 1 || records[0].Outcome != types.AnswerUnoffered {
		t.Fatalf("recorded %+v, want one unoffered", records)
	}

	// And the question still takes an answer that chooses what it offers.
	given, _ = givenAgainst(t, rig, "t1")
	given.Choice = "main"
	ev = events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
		t.Fatalf("an offered choice after it = %q, %v, want consumed", d, err)
	}
}

// AN ANSWER BY TURN PAST A PAGE IS REFUSED AS TOO LARGE, AND SAID. The record
// holds it to `answer_executor`'s bound ([MaxAnswerTextBytes]) even off the
// tool: spent unrecorded, the run still waiting, and recorded as `too_large`
// with both sizes and none of its words — never `declined`, which names an
// answer the run held and let go.
//
// Mutation: drop the record's own measure, and the answer is recorded and
// resumes the run.
func TestAnAnswerByTurnPastAPageIsRefusedAsTooLarge(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")

	given, _ := givenAgainst(t, rig, "t1")
	given.Answer = strings.Repeat("a", MaxAnswerTextBytes+1)
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("AnswerByTurn = %q, %v, want the answer spent", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("the run is %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
	if rig.fireRetries() != 0 || len(rig.resumer.calls()) != 0 {
		t.Fatal("an answer past a page resumed the run")
	}
	records := rig.answeredRecords()
	if len(records) != 1 || records[0].Outcome != types.AnswerTooLarge || records[0].Via != types.AnswerViaOperator ||
		records[0].AnswerBytes != MaxAnswerTextBytes+1 || records[0].AnswerMaxBytes != MaxAnswerTextBytes ||
		records[0].Answer != "" || records[0].AnsweredBy != "founder" {
		t.Fatalf("recorded %+v, want one too_large by its giver, with what it said past what an answer "+
			"may and none of its words", records)
	}
}

// AN ANSWER BY TURN IS MEASURED AS ITS AUTHOR GAVE IT, as `answer_executor`
// measured it: trimmed and before redaction. A redaction marker can outgrow
// the secret it replaces, so a page the tool accepted would otherwise be
// refused after its giver was told it was taken. It is still recorded redacted.
//
// Mutation: measure the answer redacted, or untrimmed, and the page is
// refused as too large.
func TestAnAnswerByTurnIsMeasuredAsItsAuthorGaveIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")

	const secret = `password=""`
	page := strings.Repeat("a", MaxAnswerTextBytes-len(secret)-1) + " " + secret
	if len(page) != MaxAnswerTextBytes || len(redact.Secrets(page)) <= MaxAnswerTextBytes {
		t.Fatalf("the premise: a page (%d bytes) that its redaction takes past the page (%d bytes)",
			len(page), len(redact.Secrets(page)))
	}
	given, _ := givenAgainst(t, rig, "t1")
	given.Answer = "\n  " + page + "  \n"
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, %v, want a page as its author gave it recorded", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered && got.Status != StatusResumed {
		t.Fatalf("the run is %q, want it answered", got.Status)
	}
	for _, r := range rig.answeredRecords() {
		if r.Outcome == types.AnswerTooLarge {
			t.Fatalf("recorded %+v: a page as its author gave it was refused as too large", r)
		}
	}
}

// AN ANSWER TO A RUN SOMEBODY ALREADY ANSWERED IS NOT ITS. The record is the
// chat route's compare-and-set, so the question is not answered twice, and the
// late answerer is told so on the record.
func TestAnAnswerByTurnToARunAlreadyAnsweredIsNotMine(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	late, lateEv := givenAgainst(t, rig, "t1")
	// READ BEFORE THE OTHER ANSWER WAS RECORDED, the race the record exists
	// for: this answer saw the question open.
	stale := rig.get("t1")
	rig.resumer.failWith(errors.New("the first answer's resume is still being retried"))
	first, firstEv := givenAgainst(t, rig, "t1")
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), first, firstEv); err != nil || d != AnswerConsumed {
		t.Fatalf("the first answer = %q, %v, want it recorded", d, err)
	}
	rig.coordinator.pending = &staleOnce{PendingStore: rig.coordinator.pending, snapshot: stale}

	disposition, err := rig.coordinator.AnswerByTurn(t.Context(), late, lateEv)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("AnswerByTurn = %q, %v, want not_mine", disposition, err)
	}
	records := rig.answeredRecords()
	if len(records) != 1 || records[0].Outcome != types.AnswerNotAwaiting {
		t.Fatalf("recorded %+v, want one not_awaiting", records)
	}
	if got := rig.get("t1"); got.Answer == nil || !slices.Equal(got.Answer.EventIDs, []string{firstEv.ID.String()}) {
		t.Errorf("the run's answer is %+v, want the first one still recorded", got.Answer)
	}
}

// A QUESTION ASKED WHILE THE RUN WAS HELD OPEN GOES OUT ONCE AND IS ANSWERED ONCE,
// BY TURN AS IN CHAT: an answer before it is put is nobody's; once put, the
// first is the held job's, recorded with the run at work and said by its hold
// as its agent's next turn, never a resume; a second finds it answered (ADR-0213).
//
// Mutations: take an answer before the put; let a second land; resume the run.
func TestAQuestionAskedWhileHeldIsAnsweredOnceByTurn(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	report := func(choose bool) (answer HoldAnswer) {
		t.Helper()
		if _, ok, err := rig.pending.StepHold(t.Context(), "t1", rig.get("t1").LaunchID,
			func(h RunHold, now coord.StoreNow[coord.InRuns]) RunHold {
				if choose {
					h = h.Choose(HoldKeepOpen, nil, 0, now)
				}
				h, answer = h.Next(atRest(0, subWork), testCheck, now)
				return h
			}); !ok || err != nil {
			t.Fatalf("the report = %v, %v", ok, err)
		}
		return answer
	}
	if got := report(true); got.Do != HoldWait {
		t.Fatalf("the premise: held, the box is told %+v", got)
	}
	rig.ask("t1", Ask{Question: "which branch?", To: AskToManager, Decision: choosing("which branch?")})
	early, earlyEv := givenAgainst(t, rig, "t1")
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), early, earlyEv); err != nil || d != AnswerNotMine {
		t.Fatalf("an answer before the put = %q, %v, want it refused", d, err)
	}
	if got := rig.answeredRecords(); len(got) != 1 || got[0].Outcome != types.AnswerNotAwaiting {
		t.Errorf("the early answer is recorded as %+v, want not_awaiting", got)
	}
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	if got := report(false); got.Do != HoldWait {
		t.Fatalf("its agent at rest with work running, the box is told %+v, want it held", got)
	}
	var dispositions []AnswerDisposition
	for range 2 {
		given, givenEv := givenAgainst(t, rig, "t1")
		d, err := rig.coordinator.AnswerByTurn(t.Context(), given, givenEv)
		if err != nil {
			t.Fatal(err)
		}
		dispositions = append(dispositions, d)
	}
	rig.fireRetries()
	if got := rig.get("t1"); dispositions[0] != AnswerConsumed || dispositions[1] == AnswerConsumed ||
		got.Status != StatusRunning || !got.JobHold().Answered || len(rig.resumer.calls()) != 0 {
		t.Fatalf("the answers were %v, the run left %q answered %v and resumed %d times; want the first the "+
			"held job's, the run at work", dispositions, got.Status, got.JobHold().Answered, len(rig.resumer.calls()))
	}
	if got := report(false); got.Do != HoldSay || got.Why != WhyAnswered {
		t.Errorf("at rest the box is told %+v, want the answer said", got)
	}
	if asked := rig.questions(); len(asked) != 1 || asked[0].Question != "which branch?" {
		t.Errorf("asked %+v, want the question out once", asked)
	}
}

// staleOnce answers its first Get with a snapshot taken earlier, as a read that
// lost a race to another writer does, and every later one from the store.
type staleOnce struct {
	PendingStore
	snapshot PendingRun
	read     bool
}

func (s *staleOnce) Get(ctx context.Context, turnID string) (PendingRun, bool, error) {
	if !s.read {
		s.read = true
		return s.snapshot, true, nil
	}
	return s.PendingStore.Get(ctx, turnID)
}

// TWO ANSWERS TO ONE QUESTION RESUME THE RUN ONCE. Two answers (or a retry
// racing its first try) contend for one record and the loser is spent, not
// resumed or handed back; one answer delivered twice is that one answer. Two
// SEPARATED BY A RELAUNCH, after which the run parked on a new question: the
// second still answers the FIRST question and is spent as `not_awaiting`,
// never resuming the run with it as the new question's answer.
func TestTwoAnswersByTurnResumeOnce(t *testing.T) {
	t.Parallel()
	t.Run("two answers at once", func(t *testing.T) {
		rig := newCoordRig(t)
		launchWithNoConversation(t, rig, "t1")
		parksOnAQuestion(t, rig, "t1")
		one, oneEv := givenAgainst(t, rig, "t1")
		other, otherEv := givenAgainst(t, rig, "t1")

		var wg sync.WaitGroup
		dispositions := make([]AnswerDisposition, 2)
		for i, answer := range []struct {
			given types.ExecutorAnswerGiven
			ev    *events.Event
		}{{one, oneEv}, {other, otherEv}} {
			wg.Go(func() {
				d, err := rig.coordinator.AnswerByTurn(t.Context(), answer.given, answer.ev)
				if err != nil {
					t.Errorf("AnswerByTurn: %v", err)
				}
				dispositions[i] = d
			})
		}
		wg.Wait()
		rig.fireRetries()

		if n := len(rig.resumer.calls()); n != 1 {
			t.Fatalf("two answers resumed the run %d times, want exactly once", n)
		}
		slices.Sort(dispositions)
		if !slices.Equal(dispositions, []AnswerDisposition{AnswerConsumed, AnswerNotMine}) {
			t.Fatalf("dispositions = %v, want one consumed and one not_mine", dispositions)
		}
	})
	t.Run("one answer delivered twice", func(t *testing.T) {
		rig := newCoordRig(t)
		launchWithNoConversation(t, rig, "t1")
		parksOnAQuestion(t, rig, "t1")
		rig.resumer.failWith(errors.New("transient"))
		given, ev := givenAgainst(t, rig, "t1")
		for range 2 {
			if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
				t.Fatalf("AnswerByTurn = %q, %v, want consumed: the redelivery is the answer it already is", d, err)
			}
		}
		rig.resumer.failWith(nil)
		rig.fireRetries()
		if n := len(rig.resumer.calls()); n != 1 {
			t.Fatalf("one answer delivered twice resumed the run %d times, want once", n)
		}
	})
	t.Run("separated by a relaunch", func(t *testing.T) {
		rig := newCoordRig(t)
		launchWithNoConversation(t, rig, "t1")
		parksOnAQuestion(t, rig, "t1")
		first, firstEv := givenAgainst(t, rig, "t1")
		late, lateEv := givenAgainst(t, rig, "t1")

		rig.resumer.during = asksAgain(t, rig)
		if d, err := rig.coordinator.AnswerByTurn(t.Context(), first, firstEv); err != nil || d != AnswerConsumed {
			t.Fatalf("the first answer = %q, %v, want it to resume the run", d, err)
		}
		rig.fireRetries()
		rig.resumer.during = nil
		second := rig.get("t1")
		if second.Status != StatusAwaiting || second.LaunchID == first.LaunchID {
			t.Fatalf("run = %q under %q, want it parked on a NEW question", second.Status, second.LaunchID)
		}

		if d, err := rig.coordinator.AnswerByTurn(t.Context(), late, lateEv); err != nil || d != AnswerNotMine {
			t.Fatalf("the late answer to the first question = %q, %v, want not_mine", d, err)
		}
		if n := len(rig.resumer.calls()); n != 1 {
			t.Fatalf("the run was resumed %d times, want once: the late answer was given against a "+
				"question the run is no longer waiting on", n)
		}
		if got := rig.get("t1"); got.Status != StatusAwaiting || got.LaunchID != second.LaunchID {
			t.Fatalf("run = %q under %q, want the second question still waiting", got.Status, got.LaunchID)
		}
		var outcomes []types.AnswerOutcome
		for _, r := range rig.answeredRecords() {
			outcomes = append(outcomes, r.Outcome)
		}
		if !slices.Equal(outcomes, []types.AnswerOutcome{types.AnswerResumed, types.AnswerNotAwaiting}) {
			t.Fatalf("outcomes = %v, want resumed then not_awaiting", outcomes)
		}
	})
}

// AN ANSWER THAT NAMES NO QUESTION IS SPENT, NOT RESUMED WITH: the run may
// have moved on to a question its giver never saw. It is spent with the reason,
// not handed back (no retry supplies what it lacks), and the run keeps waiting.
func TestAnAnswerByTurnNamingNoQuestionIsSpentUnread(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	store := &refusingStore{inner: rig.coordinator.pending}
	rig.coordinator.pending = store

	unnamed, ev := givenFor("t1")
	d, err := rig.coordinator.AnswerByTurn(t.Context(), unnamed, ev)
	if d != AnswerNotMine || !errors.Is(err, errAnswerNamesNoQuestion) {
		t.Fatalf("an answer naming no question = %q, %v, want it spent with the reason", d, err)
	}
	if n := len(rig.resumer.calls()); n != 0 {
		t.Fatalf("resumed %d times with an answer that names no question", n)
	}
	if calls := store.calls(); len(calls) != 0 {
		t.Fatalf("the store was asked %v: an answer naming no question is refused before "+
			"the run is read", calls)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("run %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
}

// THE DESK WILL NOT DELIVER ONE: the seat's holder would only spend it, so it
// is refused before anything is read or published. The same answer naming its
// question is then delivered, so the refusal is the missing question alone.
func TestTheAnswerDeskRefusesAnAnswerNamingNoQuestion(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	store := &refusingStore{inner: rig.pending}
	desk := AnswerDesk{Pending: store, Queue: rig.queue}
	given, _ := givenFor("t1")
	before := rig.queue.count()
	if _, err := desk.Deliver(t.Context(), given); err == nil {
		t.Fatal("the desk delivered an answer that names no question")
	}
	if rig.queue.count() != before {
		t.Fatal("the desk published an answer it refused")
	}
	if calls := store.calls(); len(calls) != 0 {
		t.Fatalf("the store was asked %v: an answer naming no question is refused before "+
			"the run is read", calls)
	}
	given.LaunchID = "launch-1"
	if _, err := desk.Deliver(t.Context(), given); err != nil {
		t.Fatalf("the desk refused an answer naming its question: %v", err)
	}
}

// A RUN THAT IS NOT WAITING IS NOT ANSWERED, and a run that is gone is gone:
// neither is resumed or handed back (nothing to retry for), and each is
// recorded with what it found.
func TestAnAnswerByTurnToARunNotWaitingIsSpentAndSaysWhy(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "running")

	given, ev := givenAgainst(t, rig, "running")
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("answering a running job = %q, %v, want not_mine", d, err)
	}
	given, _ = givenFor("never-was")
	given.LaunchID = "launch-of-a-run-long-over"
	ev = events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("answering a run with no record = %q, %v, want not_mine", d, err)
	}
	if n := len(rig.resumer.calls()); n != 0 {
		t.Fatalf("resumed %d times", n)
	}
	var outcomes []types.AnswerOutcome
	for _, r := range rig.answeredRecords() {
		outcomes = append(outcomes, r.Outcome)
	}
	if !slices.Equal(outcomes, []types.AnswerOutcome{types.AnswerNotAwaiting, types.AnswerGone}) {
		t.Fatalf("outcomes = %v, want not_awaiting then gone", outcomes)
	}
}

// A STORE THAT CANNOT BE READ IS NOT A RUN THAT IS GONE: the answer is handed
// back for the broker's retry, and nothing is announced yet.
func TestAnAnswerByTurnOverAnUnreadableStoreComesBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	rig.coordinator.pending = &refusingStore{inner: rig.coordinator.pending, refuse: []string{"Get"}}

	given, ev := givenAgainst(t, rig, "t1")
	d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev)
	if d != AnswerDeferred || err == nil {
		t.Fatalf("AnswerByTurn over an unreadable store = %q, %v, want deferred with the cause", d, err)
	}
	if records := rig.answeredRecords(); len(records) != 0 {
		t.Fatalf("an answer still owed a retry was announced as %+v", records)
	}
}

// AN ANSWER BY TURN WHOSE RESUME FAILED IS THE RUN'S TO RETRY, as a chat
// reply's is: recorded on the run before the resume, so the delivery is spent
// and the coordinator retries the resume, announcing once, by its route, when
// it lands. Handed back to the broker instead, it would be held only by the
// resume's claim, lost if the node stopped before the turn.
func TestAnAnswerByTurnWhoseResumeFailedIsRetriedFromItsRecord(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	rig.resumer.failWith(errors.New("the node lost the seat"))

	given, ev := givenAgainst(t, rig, "t1")
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); d != AnswerConsumed {
		t.Fatalf("AnswerByTurn with a failing resume = %q, %v, want consumed: the answer is recorded", d, err)
	}
	got := rig.get("t1")
	if got.Status != StatusAnswered || got.Answer == nil || got.Answer.Via != types.AnswerViaOperator ||
		!slices.Equal(got.Answer.EventIDs, []string{ev.ID.String()}) {
		t.Fatalf("run %q answer %+v, want the answer by turn recorded on it, owed its resume",
			got.Status, got.Answer)
	}
	if words := openedOn(t, got); words.Via != types.AnswerViaOperator || words.By != "founder" ||
		words.ByKind != "human" || words.OperatorID != "pat:founder-token" {
		t.Fatalf("the recorded answer opens to %+v, want the answer by turn with its author, "+
			"their kind and the credential it came through", words)
	}
	if records := rig.answeredRecords(); len(records) != 0 {
		t.Fatalf("announced %+v for an answer whose resume is still owed", records)
	}

	rig.resumer.failWith(nil)
	if rig.fireRetries() != 1 {
		t.Fatal("nothing was scheduled to retry the recorded answer's resume")
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 || askedOf(calls[0]).Answer != "use the release branch" ||
		askedOf(calls[0]).By != "founder" {
		t.Fatalf("resumed %+v, want the run resumed once with the answer, attributed", calls)
	}
	rig.finished("t1")
	records := rig.answeredRecords()
	if len(records) != 1 || records[0].Via != types.AnswerViaOperator || records[0].Outcome != types.AnswerResumed ||
		records[0].AnsweredBy != "founder" || records[0].AnsweredByKind != "human" ||
		records[0].OperatorID != "pat:founder-token" {
		t.Fatalf("announced %+v, want one operator answer that resumed the run", records)
	}
}

// AN ANSWER BY TURN ITS RUN COULD NOT BE RESUMED WITH IS LET GO OF, and the
// person told: past [MaxAnswerAttempts] the run waits on its question again and
// the answer's copy, back on the seat's control topic, is spent as `declined`.
// It is never recorded against the question again, so it cannot circle the run.
func TestAnAnswerByTurnItsRunCannotTakeIsDeclined(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	rig.resumer.failWith(errors.New("this node cannot decode the conversation"))
	given, ev := givenAgainst(t, rig, "t1")
	if d, _ := rig.coordinator.AnswerByTurn(t.Context(), given, ev); d != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, want the answer recorded", d)
	}
	for range MaxAnswerAttempts {
		rig.fireRetries()
	}
	got := rig.get("t1")
	if got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("run %q answer %+v, want it back on its question with the answer let go of", got.Status, got.Answer)
	}
	handed := rig.handedBack()
	if len(handed) != 1 || handed[0] != declinedCopyID(ev.ID).String() {
		t.Fatalf("handed back %v, want the answer's copy once", handed)
	}
	copied := rig.lastHandedBack(t)
	answer, ok := events.DataAs[*types.ExecutorAnswerGiven](copied)
	if !ok {
		t.Fatalf("the copy handed back is %T, want the answer by turn it was", copied.Data)
	}
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), *answer, copied); err != nil || d != AnswerNotMine {
		t.Fatalf("the copy = %q, %v, want it spent", d, err)
	}
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("the original come round again = %q, %v, want it spent", d, err)
	}
	if n := len(rig.resumer.calls()); n != 0 {
		t.Fatalf("resumed %d times with an answer the run could not take", n)
	}
	var outcomes []types.AnswerOutcome
	for _, r := range rig.answeredRecords() {
		outcomes = append(outcomes, r.Outcome)
	}
	if !slices.Equal(outcomes, []types.AnswerOutcome{types.AnswerDeclined}) {
		t.Fatalf("outcomes = %v, want the person told once, by the copy, that the answer was declined",
			outcomes)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("run %q answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
}

// lastHandedBack is the newest reply handed back to the seat ([handedBackPublication]).
func (r *coordRig) lastHandedBack(t *testing.T) *events.Event {
	t.Helper()
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	for i := len(r.queue.published) - 1; i >= 0; i-- {
		if p := r.queue.published[i]; handedBackPublication(p) {
			return p.event
		}
	}
	t.Fatal("nothing was handed back to the seat")
	return nil
}

// THE CHAT ROUTE RECORDS WHO ANSWERED: a reply on the run's own conversation
// that resumes it is on the record with the route and the sender.
func TestTheChatAnswerPathRecordsWhoAnswered(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	parksOnAQuestion(t, rig, "t1")

	reply := events.New(types.ExternalNotification{
		NotificationSource: "slack", Sender: "Ada", Body: "use main",
	}, events.TraceContext{})
	reply.Timestamp = time.Now().UTC()
	d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main", reply))
	if err != nil || d != AnswerConsumed {
		t.Fatalf("TryResumeFromAnswer = %q, %v", d, err)
	}
	records := rig.answeredRecords()
	if len(records) != 1 {
		t.Fatalf("published %d executor_answered, want one", len(records))
	}
	got := records[0]
	if got.Via != types.AnswerViaChat || got.Outcome != types.AnswerResumed ||
		got.TurnID != "t1" || got.AnsweredBy != reply.Actor() || got.AnsweredBy == "" {
		t.Fatalf("recorded %+v, want a chat resume answered by %q", got, reply.Actor())
	}
	if got.AnsweredByKind != "human" || got.OperatorID != "" {
		t.Errorf("a chat answer is recorded as kind %q via %q, want a person and no "+
			"credential: the chat surface vouched for the sender", got.AnsweredByKind, got.OperatorID)
	}
	if got.WorkItem == nil || *got.WorkItem != rigItem {
		t.Errorf("the record names item %v, want the run's %v", got.WorkItem, rigItem)
	}
}

// A CHAT REPLY THAT REACHED NOTHING IS NOT AN ANSWER, and publishes nothing:
// every message on a seat with a parked run is offered to the match, and a
// record per message would bury the real answers.
func TestAChatMessageThatMatchedNoRunRecordsNothing(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	parksOnAQuestion(t, rig, "t1")

	elsewhere := ConversationRef{Identity: "chat:D9", Partition: "chat:D9"}
	d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(elsewhere, "hello", nil))
	if err != nil || d != AnswerNotMine {
		t.Fatalf("TryResumeFromAnswer = %q, %v, want not_mine", d, err)
	}
	if records := rig.answeredRecords(); len(records) != 0 {
		t.Fatalf("a message that answered nothing was recorded as %+v", records)
	}
}

// AN ANSWER IS ROUTED BY THE SEAT'S ID: one reaching a seat that does not hold
// the run is dropped, or it would re-enter another seat's conversation.
func TestAnAnswerByTurnIsMatchedToItsRunBySeatID(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")

	// Against the run's own question, so the seat is the one thing wrong:
	// an answer naming no question is spent before the run is read.
	given, _ := givenAgainst(t, rig, "t1")
	given.Agent = "0198f3a4-0000-7000-8000-000000000002"
	ev := events.New(given, events.TraceContext{})
	disposition, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("AnswerByTurn = %q, %v, want not_mine", disposition, err)
	}
	if n := len(rig.resumer.calls()); n != 0 {
		t.Fatalf("an answer addressed to another seat resumed the run %d times", n)
	}
	if records := rig.answeredRecords(); len(records) != 0 {
		t.Fatalf("a misrouted answer was recorded as %+v, want nothing", records)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Errorf("the run is %q, want it still waiting for its own answer", got.Status)
	}
}

// THE DESK ADDRESSES THE RUN'S OWN SEAT: whatever the caller's copy said, the
// answer goes to the control topic of the row's seat ID, stamped with it, so
// the holder's check against the row passes there alone — and the question
// stays the caller's, never the one the desk's read finds.
func TestTheAnswerDeskDeliversToTheRunsSeatID(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	seat := uuid.MustParse("0198f3a4-1c2b-7d3e-8f40-5a6b7c8d9e0f")
	opened, err := rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: "t9", AgentHandle: "swe", AgentID: seat.String(), Role: "SWE",
		Harness: "claude-code", CreatedAt: rig.now,
	}, Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	desk := AnswerDesk{Pending: rig.pending, Queue: rig.queue}

	given := types.ExecutorAnswerGiven{
		TurnID: "t9", Agent: "a-stale", AgentHandle: "old-handle", Answer: "use main",
		AnsweredBy: "founder", AnsweredByKind: "human", LaunchID: "the-question-the-person-read",
	}
	id, err := desk.Deliver(t.Context(), given)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	rig.queue.mu.Lock()
	defer rig.queue.mu.Unlock()
	var delivered []publication
	for _, p := range rig.queue.published {
		if _, ok := p.event.Data.(*types.ExecutorAnswerGiven); ok {
			delivered = append(delivered, p)
		}
	}
	if len(delivered) != 1 {
		t.Fatalf("published %d answers, want one", len(delivered))
	}
	if delivered[0].event.ID != id {
		t.Errorf("Deliver answered id %s for the delivery %s: the caller reads the run's "+
			"record against it", id, delivered[0].event.ID)
	}
	if want := topics.AgentControl(seat); delivered[0].topic != want {
		t.Errorf("the answer went to %q, want the run's seat's control topic %q: on its "+
			"inbox it waits behind every job that holds the seat and every message before it",
			delivered[0].topic, want)
	}
	got := delivered[0].event.Data.(*types.ExecutorAnswerGiven)
	if got.Agent != seat.String() {
		t.Errorf("the answer is stamped for seat %q, want the row's %q", got.Agent, seat)
	}
	if got.LaunchID != given.LaunchID || got.LaunchID == opened.LaunchID {
		t.Errorf("the answer names question %q, want the caller's %q and never the row's "+
			"current %q", got.LaunchID, given.LaunchID, opened.LaunchID)
	}

	if _, err := desk.Deliver(t.Context(), types.ExecutorAnswerGiven{
		TurnID: "gone", Answer: "x", LaunchID: "x",
	}); err == nil {
		t.Error("an answer to a run that has no row was delivered somewhere")
	}
}

// AN ANSWER BY TURN SURVIVES ITS CLAIM'S NODE STOPPING. Recorded on the run
// before the resume claims it, it stays on the row for the seat's next holder
// rather than dying with a claim reaped as an empty tail; that holder resumes
// the run with it, attributed, as it does a chat reply's ([Coordinator.reapTail]).
func TestAnAnswerByTurnOutlivesItsClaimsNode(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	rig.resumer.failWith(errors.New("transient"))
	given, ev := givenAgainst(t, rig, "t1")
	if d, _ := rig.coordinator.AnswerByTurn(t.Context(), given, ev); d != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, want the answer recorded", d)
	}
	launch := rig.get("t1").LaunchID
	// THE NODE CLAIMS THE RUN FOR THE RESUME, AND STOPS before its turn
	// takes the answer.
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", RecordedAnswerTail(launch), rigLease); err != nil || !won {
		t.Fatalf("the dying node's claim = %v, %v", won, err)
	}
	rig.coordinator.Stop()
	if got := rig.get("t1"); got.Answer == nil || got.Answer.Taken() ||
		!slices.Equal(got.Answer.EventIDs, []string{ev.ID.String()}) {
		t.Fatalf("the claimed run's answer is %+v, want the answer by turn on it, untaken", got.Answer)
	}

	next := reaper(t.Context(), t, rig, rig.pending, 2, nil)
	revivedUnder(t, rig, 2, 1)
	if got := openedOn(t, rig.get("t1")); got.Via != types.AnswerViaOperator || got.By != given.AnsweredBy ||
		got.ByKind != given.AnsweredByKind || got.OperatorID != given.OperatorID {
		t.Fatalf("revived answer %+v, want the answer by turn with who gave it", got)
	}
	next.fireRetries()
	resumedOnceWith(t, rig, next, given.Answer)
	if calls := next.resumer.calls(); askedOf(calls[0]).By != given.AnsweredBy {
		t.Fatalf("resumed with %+v, want the answer attributed to %q", askedOf(calls[0]), given.AnsweredBy)
	}
}

// recordLandsThenFails commits an answer's record, then reports failure, as a
// lost reply does.
type recordLandsThenFails struct{ PendingStore }

func (s recordLandsThenFails) RecordAnswer(ctx context.Context, turnID, launch string, answer RecordedAnswer,
	fence Fence,
) (PendingRun, bool, error) {
	if _, ok, err := s.PendingStore.RecordAnswer(ctx, turnID, launch, answer, fence); err != nil || !ok {
		return PendingRun{}, ok, err
	}
	return PendingRun{}, false, errors.New("the coordination store's reply to the record was lost")
}

// resumedOnceHeld asserts the run was resumed exactly once, with the seat's
// inbox held through the resume, and that nothing further is owed.
func resumedOnceHeld(t *testing.T, rig *coordRig, heldDuring *[]bool) {
	t.Helper()
	rig.fireRetries()
	if calls := rig.resumer.calls(); len(calls) != 1 {
		t.Fatalf("resumed %d times, want the run resumed once with the answer its record holds", len(calls))
	}
	if !slices.Equal(*heldDuring, []bool{true}) {
		t.Fatalf("the seat's inbox held during the resumes: %v, want it held through the one", *heldDuring)
	}
	if rig.coordinator.owes("t1") {
		t.Fatal("still owes the answer after resuming with it")
	}
}

// heldThroughResumes records, for each resume, whether the seat's inbox was
// held while it ran.
func heldThroughResumes(rig *coordRig) *[]bool {
	holds := rig.withHold()
	var held []bool
	rig.resumer.during = func(context.Context, PendingRun) { held = append(held, holds.holding("swe")) }
	return &held
}

// AN ANSWER BY TURN WHOSE RECORD LANDED UNSEEN STARTS ITS RESUME WHEN IT COMES
// BACK. The reply was lost, so the delivery was handed back with no resume
// scheduled and nothing holding the seat's mail. The redelivery finds this
// answer on the run, is spent as it, and starts the resume with the seat's
// inbox held; otherwise the answer waits until the seat changes hands.
func TestAnAnswerByTurnWhoseRecordLandedUnseenStartsItsResumeWhenItComesBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnAQuestion(t, rig, "t1")
	heldDuring := heldThroughResumes(rig)
	given, ev := givenAgainst(t, rig, "t1")
	plain := rig.coordinator.pending
	rig.coordinator.pending = recordLandsThenFails{plain}

	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); d != AnswerDeferred || err == nil {
		t.Fatalf("the first delivery = %q, %v, want it handed back with the store's failure", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered || got.Answer == nil ||
		!slices.Contains(got.Answer.EventIDs, ev.ID.String()) {
		t.Fatalf("run %q with answer %+v, want the premise: the record landed", got.Status, got.Answer)
	}
	if calls := rig.resumer.calls(); len(calls) != 0 || rig.coordinator.owes("t1") {
		t.Fatalf("resumed %d times, owes %v, after a record the store reported as failed",
			len(calls), rig.coordinator.owes("t1"))
	}

	rig.coordinator.pending = plain
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); d != AnswerConsumed || err != nil {
		t.Fatalf("the redelivery = %q, %v, want it spent as the answer it already is", d, err)
	}
	resumedOnceHeld(t, rig, heldDuring)
}

// AND THE SAME ON THE CHAT ROUTE: a reply whose record landed unseen comes
// back, is recognised as the run's answer, and starts the resume.
func TestAReplyWhoseRecordLandedUnseenStartsItsResumeWhenItComesBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	heldDuring := heldThroughResumes(rig)
	reply := chatReply(answerOnTheDM, "use main", replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute)))
	plain := rig.coordinator.pending
	rig.coordinator.pending = recordLandsThenFails{plain}

	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply); d != AnswerDeferred || err == nil {
		t.Fatalf("the first delivery = %q, %v, want it handed back with the store's failure", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered || got.Answer == nil {
		t.Fatalf("run %q with answer %+v, want the premise: the record landed", got.Status, got.Answer)
	}
	if calls := rig.resumer.calls(); len(calls) != 0 || rig.coordinator.owes("t1") {
		t.Fatalf("resumed %d times, owes %v, after a record the store reported as failed",
			len(calls), rig.coordinator.owes("t1"))
	}

	rig.coordinator.pending = plain
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply); d != AnswerConsumed || err != nil {
		t.Fatalf("the redelivery = %q, %v, want it spent as the answer it already is", d, err)
	}
	resumedOnceHeld(t, rig, heldDuring)
}
