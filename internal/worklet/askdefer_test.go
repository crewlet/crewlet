package worklet_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/routing"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// deferOn answers ask on task "not yet" as the person by, until until.
func deferOn(r *roundTrip, opID, task, id, by, ask string, until time.Time,
	reason string) error {

	r.t.Helper()
	askID := ask
	c := worklet.Comment{ID: id, Task: task, Author: by, AuthorKind: worklet.AuthorHuman,
		Body: worklet.DeferralWords(until, reason, time.UTC), Answers: &askID, CreatedAt: r.at,
		Deferral: &worklet.Deferral{Until: until, Reason: reason}}
	held := r.task(r.t, task).Task
	_, err := r.writer.As(by, worklet.AuthorHuman, worklet.Provenance{}).UpdateTask(r.t.Context(),
		opID, task, "ENG", worklet.NoIfMatch, worklet.TaskPatch{Comment: &c}, worklet.ChangeComment,
		worklet.Wake{Kind: worklet.ChangeComment, Before: held, After: held, Comment: &c,
			Thread: worklet.ThreadParties{AnsweredAuthor: "dev"}}.Notify(nil))
	r.drain()
	return err
}

// askOf has the agent dev ask ana a question on task.
func askOf(r *roundTrip, opID, task, id string) {
	r.t.Helper()
	ask := worklet.Comment{ID: id, Task: task, Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "Is the developer account verified yet?", Ask: "ana", Decision: decisionFixture(),
		CreatedAt: r.at}
	held := r.task(r.t, task).Task
	if _, err := r.writer.As("dev", worklet.AuthorAgent, aTurnNobodyWoke()).UpdateTask(r.t.Context(),
		opID, task, "ENG", worklet.NoIfMatch, worklet.TaskPatch{Comment: &ask}, worklet.ChangeComment,
		worklet.Wake{Kind: worklet.ChangeComment, Before: held, After: held, Comment: &ask,
			Thread: worklet.ThreadParties{Asked: "ana"}}.Notify(nil)); err != nil {
		r.t.Fatalf("ask %s: %v", id, err)
	}
	r.drain()
}

func (r *roundTrip) readyAt(handle string, now time.Time) []worklet.ReadyItem {
	r.t.Helper()
	got, err := r.reader.ReadyWork(r.t.Context(), worklet.ReadyWorkQuery{Handle: handle,
		Level: statelog.ReadStale}, now)
	if err != nil {
		r.t.Fatalf("ReadyWork(%s): %v", handle, err)
	}
	return got.Items
}

// A DEFERRED ASK WAITS AND COMES BACK ONCE (ADR-0122). A person's "not yet"
// closes the ask as deferred, in the inbox and the answered list, and sets the
// item's start and wait reason in their words: the item stays out of its
// agent's ready work until then, and is then due with the person as the wait's
// writer, under one start, so the pickup hands it once.
//
// Mutation: drop the wait settleDeferral sets and the item is ready at once;
// drop the deferral from the answer's view and the person reads it answered.
func TestADeferredAskWaitsAndComesBackOnce(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "verify", "dev")
	task := r.task(t, "verify").Task
	inProgress := worklet.StatusInProgress
	if _, err := r.writer.UpdateTask(t.Context(), "op-start", "verify", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Status: &inProgress}, worklet.ChangeStatus,
		worklet.Wake{Kind: worklet.ChangeStatus, Before: task, After: task}.Notify(nil)); err != nil {
		t.Fatalf("start: %v", err)
	}
	r.drain()
	askOf(r, "op-ask", "verify", "c-ask")
	if ids := readyIDsOf(r.readyAt("dev", r.at)); slices.Contains(ids, "verify") {
		t.Fatalf("an item with dev's question open is in dev's ready work: %v", ids)
	}

	until := r.at.Add(48 * time.Hour)
	const reason = "the store review takes two days"
	if err := deferOn(r, "op-later", "verify", "c-later", "ana", "c-ask", until, reason); err != nil {
		t.Fatalf("defer: %v", err)
	}

	// ITS ASKER IS TOLD, NOT WOKEN: the start it set hands the item back.
	wakes := r.wakes(t)
	told := worklet.Candidates(wakes[len(wakes)-1])
	if i := slices.IndexFunc(told, func(c routing.Candidate[worklet.Reason]) bool { return c.Handle == "dev" }); i < 0 ||
		!told[i].InboxOnly || told[i].Reason != worklet.ReasonAnswered {
		t.Errorf("the deferral offers dev %+v, want an answered notice that wakes nobody", told)
	}
	got := r.task(t, "verify").Task
	if got.StartAt == nil || !got.StartAt.Equal(until) || got.WaitReason != reason {
		t.Fatalf("the deferred item starts %v waiting %q, want %s waiting %q", got.StartAt,
			got.WaitReason, until, reason)
	}
	notices := r.inbox(worklet.InboxQuery{Handle: "ana"}).Notices
	if len(notices) == 0 || notices[0].Ask == nil || notices[0].Ask.Open ||
		notices[0].Ask.Deferral == nil || !notices[0].Ask.Deferral.Until.Equal(until) {
		t.Fatalf("ana's inbox reads %+v, want her ask closed as deferred to %s", notices, until)
	}
	answered := r.answered("ana")
	if len(answered.Asks) != 1 || answered.Asks[0].Answer.Deferral == nil ||
		answered.Asks[0].Answer.Deferral.Reason != reason {
		t.Fatalf("ana's answered list is %+v, want the deferral", answered.Asks)
	}

	if ids := readyIDsOf(r.readyAt("dev", until.Add(-time.Minute))); slices.Contains(ids, "verify") {
		t.Fatalf("a deferred item is ready before its date: %v", ids)
	}
	var starts []time.Time
	for _, at := range []time.Time{until.Add(time.Minute), until.Add(5 * time.Hour)} {
		items := r.readyAt("dev", at)
		i := slices.IndexFunc(items, func(it worklet.ReadyItem) bool { return it.ID == "verify" })
		if i < 0 {
			t.Fatalf("the deferred item is not ready at %s: %v", at, readyIDsOf(items))
		}
		it := items[i]
		want := provenance.Author{Kind: iam.ActorHuman, Seat: "ana"}
		if it.Why != types.PickupDue || it.WaitBy == nil || *it.WaitBy != want || !it.CheckBack {
			t.Errorf("at %s the item is ready because %q, by %+v, check back %v; want due, by ana, "+
				"check back", at, it.Why, it.WaitBy, it.CheckBack)
		}
		starts = append(starts, *it.Start)
	}
	if !starts[0].Equal(starts[1]) || !starts[0].Equal(until) {
		t.Errorf("the due item's start moved between reads (%v), so it would be handed twice", starts)
	}
}

// AN ASK IS DEFERRED AT MOST THREE TIMES RUNNING (ADR-0122). The fourth "not
// yet" to the same person on the same item is refused in words saying to
// answer it or move the item; an answer ends the run. A date under an hour or
// over 90 days ahead, a deferral by an agent, and one beside a choice are
// refused.
//
// Mutation: count from zero and the fourth lands; let an answer extend the
// run and a deferral after it is refused.
func TestAnAskIsDeferredAtMostThreeTimes(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "verify", "dev")
	const reason = "waiting on the vendor"

	askOf(r, "op-ask-0", "verify", "c-ask-0")
	for name, until := range map[string]time.Time{
		"under an hour ahead":   r.at.Add(59 * time.Minute),
		"over 90 days ahead":    r.at.Add(worklet.MaxDeferral + time.Hour),
		"already past":          r.at.Add(-time.Hour),
		"exactly the zero time": {},
	} {
		if err := deferOn(r, "op-bad-"+name, "verify", "c-bad", "ana", "c-ask-0", until,
			reason); err == nil {
			t.Errorf("a deferral %s was written", name)
		}
	}
	askID := "c-ask-0"
	byAgent := worklet.Comment{ID: "c-agent", Task: "verify", Author: "cy", AuthorKind: worklet.AuthorAgent,
		Body: "later", Answers: &askID, CreatedAt: r.at,
		Deferral: &worklet.Deferral{Until: r.at.Add(48 * time.Hour), Reason: reason}}
	if _, err := r.writer.As("cy", worklet.AuthorAgent, aTurnNobodyWoke()).UpdateTask(t.Context(),
		"op-agent", "verify", "ENG", worklet.NoIfMatch, worklet.TaskPatch{Comment: &byAgent},
		worklet.ChangeComment, nil); err == nil {
		t.Error("an agent's deferral was written")
	}
	withChoice := byAgent
	withChoice.ID, withChoice.Author, withChoice.AuthorKind, withChoice.Choice = "c-choice", "ana",
		worklet.AuthorHuman, decisionFixture().Options[0].ID
	if _, err := r.writer.As("ana", worklet.AuthorHuman, worklet.Provenance{}).UpdateTask(t.Context(),
		"op-choice", "verify", "ENG", worklet.NoIfMatch, worklet.TaskPatch{Comment: &withChoice},
		worklet.ChangeComment, nil); err == nil {
		t.Error("a deferral beside a choice was written")
	}
	r.drain()
	if c := r.remarkOn("verify", "c-ask-0"); c.Answers != nil || c.Resolved {
		t.Fatal("a refused deferral closed the question")
	}

	for i := range worklet.MaxDeferralsRunning {
		if i > 0 {
			askOf(r, "op-ask-"+itoa(i), "verify", "c-ask-"+itoa(i))
		}
		if err := deferOn(r, "op-later-"+itoa(i), "verify", "c-later-"+itoa(i), "ana",
			"c-ask-"+itoa(i), r.at.Add(48*time.Hour), reason); err != nil {
			t.Fatalf("deferral %d: %v", i+1, err)
		}
		r.at = r.at.Add(time.Minute)
	}
	askOf(r, "op-ask-4", "verify", "c-ask-4")
	err := deferOn(r, "op-later-4", "verify", "c-later-4", "ana", "c-ask-4", r.at.Add(48*time.Hour), reason)
	switch said := caveat.RefusalOf(err); {
	case err == nil:
		t.Fatal("a fourth deferral running was written")
	case !errors.Is(err, worklet.ErrInvalid) || said != caveat.DeferredTooOften(worklet.MaxDeferralsRunning):
		t.Errorf("the fourth deferral was refused with %v, want the person's words", err)
	case !strings.Contains(said.Person(), "Answer it, or move the item"):
		t.Errorf("the refusal reads %q", said.Person())
	}

	// AN ANSWER ENDS THE RUN: the next question may be put off again.
	answerOn(t, r, "op-answer", "verify", "c-answer", "ana", "c-ask-4", "", "It is verified.", r.at)
	askOf(r, "op-ask-5", "verify", "c-ask-5")
	if err := deferOn(r, "op-later-5", "verify", "c-later-5", "ana", "c-ask-5",
		r.at.Add(48*time.Hour), reason); err != nil {
		t.Errorf("a deferral after an answer was refused: %v", err)
	}
}

func readyIDsOf(items []worklet.ReadyItem) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}
