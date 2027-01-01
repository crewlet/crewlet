package worklet_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE CHECKS THAT NEED THE WORLD ([ValidateDecisionAt]): a task reference is
// stored as the task's ID, a page must exist, and a failed lookup is the node's
// failure rather than a refusal of the decision.
func TestValidateDecisionResolvesTasksAndRequiresPages(t *testing.T) {
	t.Parallel()
	lookup := fakeEvidence{
		tasks: map[string]worklet.CitedTask{
			"ENG-7": {ID: "task-uuid-7", Keys: []string{"ENG-7"}},
		},
		pages: map[string]string{"KB/Audit plan": "page-uuid-1"},
	}
	d := *decisionFixture()
	d.Evidence = []decision.Evidence{
		{Kind: decision.EvidenceTask, Ref: "ENG-7", Label: "the audit"},
		{Kind: decision.EvidencePage, Ref: "KB/Audit plan"},
	}
	got, err := worklet.ValidateDecision(t.Context(), d, worklet.AuthorAgent, lookup, nil)
	if err != nil {
		t.Fatalf("a decision citing a real task and page was refused: %v", err)
	}
	if got.Evidence[0].Ref != "task-uuid-7" {
		t.Errorf("the task reference is stored as %q, want the id", got.Evidence[0].Ref)
	}
	// A PAGE BY ITS ID TOO: a rename retires its title-address.
	if got.Evidence[1].Ref != "page-uuid-1" {
		t.Errorf("the page reference is stored as %q, want the id", got.Evidence[1].Ref)
	}
	if d.Evidence[0].Ref != "ENG-7" {
		t.Error("ValidateDecision rewrote its caller's evidence in place")
	}

	for name, c := range map[string]struct {
		evidence decision.Evidence
		invalid  bool
	}{
		"an unknown task": {decision.Evidence{Kind: decision.EvidenceTask, Ref: "ENG-404"}, true},
		"a missing page":  {decision.Evidence{Kind: decision.EvidencePage, Ref: "page-2"}, true},
		"a lookup down":   {decision.Evidence{Kind: decision.EvidencePage, Ref: "boom"}, false},
	} {
		d := *decisionFixture()
		d.Evidence = []decision.Evidence{c.evidence}
		_, err := worklet.ValidateDecision(t.Context(), d, worklet.AuthorAgent, lookup, nil)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if errors.Is(err, worklet.ErrInvalid) != c.invalid {
			t.Errorf("%s: %v marked invalid %v, want %v", name, err,
				errors.Is(err, worklet.ErrInvalid), c.invalid)
		}
	}
}

// A TASK'S LABEL IS WHAT FOLLOWS ITS KEY, current or former; a key that only
// starts like it (GP-2 of GP-20, GP-20 of GP-20-b) is the label's own words.
// The cases are the dashboard's too (`lib/work.ts`'s labelAfterKey), read from
// one file so the two cannot drift.
//
// Mutation: store the label as written and every stripping case fails.
func TestATaskEvidenceLabelIsStoredWithoutTheKeyTheLinkSays(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "evidence_labels.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Keys  []string `json:"keys"`
		Cases []struct {
			Label string `json:"label"`
			Want  string `json:"want"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Cases) < 10 {
		t.Fatalf("the shared table holds %d cases, so this certifies nothing", len(table.Cases))
	}
	lookup := fakeEvidence{tasks: map[string]worklet.CitedTask{
		"GP-20": {ID: "task-20", Keys: table.Keys},
	}}
	for _, c := range table.Cases {
		d := *decisionFixture()
		d.Evidence = []decision.Evidence{{Kind: decision.EvidenceTask, Ref: "GP-20", Label: c.Label}}
		got, err := worklet.ValidateDecision(t.Context(), d, worklet.AuthorAgent, lookup, nil)
		if err != nil {
			t.Fatalf("%q: refused: %v", c.Label, err)
		}
		if got.Evidence[0].Label != c.Want {
			t.Errorf("the label %q is stored as %q, want %q", c.Label, got.Evidence[0].Label, c.Want)
		}
	}
}

// A CHOICE MUST NAME AN OPTION OF THE ASK IT ANSWERS, checked in the write's
// own snapshot against the ask's row; one answering a question that offered
// nothing is told to answer in the body.
func TestAChoiceMustNameAnOptionOfTheAskItAnswers(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "decide", "ana")
	askOn(t, r, "op-ask", "decide", worklet.Comment{
		ID: "c-ask", Task: "decide", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "Friday?", Ask: "ana", Decision: decisionFixture(), CreatedAt: wednesday,
	})
	askOn(t, r, "op-plain", "decide", worklet.Comment{
		ID: "c-plain", Task: "decide", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "which region?", Ask: "ana", CreatedAt: wednesday,
	})

	answer := func(opID, id, answers, choice string) error {
		_, err := r.writer.UpdateTask(t.Context(), opID, "decide", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
				ID: id, Task: "decide", Author: "ana", AuthorKind: worklet.AuthorHuman,
				Body: choseWords(choice, "because"), Answers: &answers, Choice: choice, CreatedAt: wednesday,
			}}, worklet.ChangeComment, nil)
		return err
	}
	err := answer("op-bad", "c-bad", "c-ask", "wait")
	if !errors.Is(err, worklet.ErrInvalid) || !strings.Contains(err.Error(), `it offers "ship" or "hold"`) {
		t.Fatalf("a choice the ask did not offer: %v — want invalid, listing "+
			"the options", err)
	}
	err = answer("op-none", "c-none", "c-plain", "ship")
	if !errors.Is(err, worklet.ErrInvalid) || !strings.Contains(err.Error(), "carries no decision") {
		t.Fatalf("a choice on an ask that offered none: %v", err)
	}
	// AND THE THREAD READ REFUSES IT TOO, before anything is published.
	if _, err := r.reader.Thread(t.Context(), worklet.ThreadQuery{
		Task: "decide", Answers: "c-ask", Author: "ana", Choice: "wait",
	}, statelog.Freshness{Level: statelog.ReadStale}); !errors.Is(err, worklet.ErrInvalid) {
		t.Fatalf("the thread read passed a choice the ask did not offer: %v", err)
	}
	// A choice on a comment that answers nothing is refused before the
	// publish: a choice is an answer.
	if _, err := r.writer.UpdateTask(t.Context(), "op-loose", "decide", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
			ID: "c-loose", Task: "decide", Author: "ana",
			AuthorKind: worklet.AuthorHuman, Body: "ship", Choice: "ship",
			CreatedAt: wednesday,
		}}, worklet.ChangeComment, nil); !errors.Is(err, worklet.ErrInvalid) {
		t.Fatalf("a choice answering nothing: %v", err)
	}

	thread, err := r.reader.Thread(t.Context(), worklet.ThreadQuery{
		Task: "decide", Answers: "c-ask", Author: "ana", Choice: "hold",
	}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("the thread read refused a choice the ask offers: %v", err)
	}
	if thread.AnswersDecision == nil || thread.AnswersDecision.Question != decisionFixture().Question {
		t.Fatalf("the thread read carries %+v, want the ask's decision", thread.AnswersDecision)
	}
	if err := answer("op-good", "c-good", "c-ask", "hold"); err != nil {
		t.Fatalf("a choice the ask offers was refused: %v", err)
	}
	r.drain()
	detail, err := r.reader.Task(t.Context(), "decide",
		worklet.DetailWants{Comments: true}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read the thread: %v", err)
	}
	var sawAsk, sawChoice bool
	for _, c := range detail.Comments {
		switch c.ID {
		case "c-ask":
			sawAsk = c.Decision != nil && len(c.Decision.Options) == 2
		case "c-good":
			sawChoice = c.Choice == "hold"
		case "c-bad", "c-none", "c-loose":
			t.Errorf("the refused comment %s landed", c.ID)
		}
	}
	if !sawAsk || !sawChoice {
		t.Errorf("the thread does not carry the decision (%v) and the choice "+
			"(%v) it was written with: %+v", sawAsk, sawChoice, detail.Comments)
	}
}

// A DECISION IS SET ONLY WHEN THE QUESTION IS ASKED, never on a remark and
// never changed after (decision.go's file comment): an edit carries the stored
// one whole, and a post naming a remark already on the thread is answered from
// that row with nothing published, whatever decision it carries.
func TestADecisionRidesOnlyTheAskAndNeverChanges(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "fixed", "ana")
	write := func(opID string, c worklet.Comment) error {
		c.Task, c.Author, c.AuthorKind, c.CreatedAt = "fixed", "dev", worklet.AuthorAgent, wednesday
		_, err := r.writer.UpdateTask(t.Context(), opID, "fixed", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Comment: &c}, worklet.ChangeComment, nil)
		r.drain()
		return err
	}
	stored := func(id string) *decision.Decision {
		t.Helper()
		detail, err := r.reader.Task(t.Context(), "fixed", worklet.DetailWants{Comment: id},
			statelog.Freshness{Level: statelog.ReadStale})
		if err != nil || len(detail.Comments) != 1 {
			t.Fatalf("read comment %s: %v (%d)", id, err, len(detail.Comments))
		}
		return detail.Comments[0].Decision
	}
	if err := write("op-remark", worklet.Comment{ID: "c-r", Body: "fyi",
		Decision: decisionFixture()}); !errors.Is(err, worklet.ErrInvalid) {
		t.Fatalf("a decision on a comment that asks nobody: %v", err)
	}
	if err := write("op-ask", worklet.Comment{ID: "c-a", Body: "Friday?", Ask: "ana",
		Decision: decisionFixture()}); err != nil {
		t.Fatalf("ask: %v", err)
	}
	// AN EDIT CORRECTS THE WORDS and keeps the decision as asked.
	dev := r.writer.As("dev", worklet.AuthorAgent, worklet.Provenance{WrittenFor: types.ForTurn(nil)})
	if _, err := dev.EditComment(t.Context(), "op-edit", "fixed", "ENG", "c-a",
		"Friday, then?", nil); err != nil {
		t.Fatalf("an edit of the question was refused: %v", err)
	}
	r.drain()
	if got := stored("c-a"); !reflect.DeepEqual(got, decisionFixture()) {
		t.Errorf("after an edit of its words the decision is %+v", got)
	}
	// A POST OF THE QUESTION AGAIN, with the decision changed or dropped, is
	// answered by the row it names and changes nothing.
	changed := decisionFixture()
	changed.Options[1].Label = "Ship Monday"
	for name, d := range map[string]*decision.Decision{"changed": changed, "dropped": nil} {
		end := r.logEnd(t)
		if err := write("op-"+name, worklet.Comment{ID: "c-a", Body: "Friday?",
			Ask: "ana", Decision: d}); err != nil {
			t.Errorf("a re-post that %s the decision: %v, want it answered by the row", name, err)
		}
		if now := r.logEnd(t); now != end {
			t.Errorf("a re-post that %s the decision published", name)
		}
		if got := stored("c-a"); !reflect.DeepEqual(got, decisionFixture()) {
			t.Errorf("a re-post that %s the decision left it %+v", name, got)
		}
	}
	// Nor can a remark acquire one after the fact.
	if err := write("op-plain", worklet.Comment{ID: "c-p", Body: "which?", Ask: "ana"}); err != nil {
		t.Fatalf("plain ask: %v", err)
	}
	if err := write("op-late", worklet.Comment{ID: "c-p", Body: "which?", Ask: "ana",
		Decision: decisionFixture()}); err != nil {
		t.Errorf("a re-post of an existing ask carrying a decision: %v", err)
	}
	if got := stored("c-p"); got != nil {
		t.Errorf("an existing ask acquired the decision %+v", got)
	}
}

// AN AGENT'S DECISION NAMES THE OPTION IT RECOMMENDS AND WHY, at the writer
// every comment passes through (ADR-0100), so a surface that skips the asking
// tool is held to it too; a person's may leave it out.
//
// Mutation: hold every author to the shape alone in validDecision, and the
// agent's unrecommended decision lands.
func TestAnAgentsDecisionRecommendsOneOptionAndSaysWhy(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "rec", "ana")
	unrecommended := decisionFixture()
	unrecommended.Recommended, unrecommended.Rationale = "", ""
	write := func(opID, id string, author worklet.AuthorKind) error {
		_, err := r.writer.UpdateTask(t.Context(), opID, "rec", "ENG", worklet.NoIfMatch,
			worklet.TaskPatch{Comment: &worklet.Comment{ID: id, Task: "rec", Author: "dev",
				AuthorKind: author, Body: "Friday?", Ask: "ana", Decision: unrecommended,
				CreatedAt: wednesday}}, worklet.ChangeComment, nil)
		return err
	}
	err := write("op-agent", "c-agent", worklet.AuthorAgent)
	if !errors.Is(err, worklet.ErrInvalid) ||
		!strings.Contains(err.Error(), "decision.recommended is empty") ||
		!strings.Contains(err.Error(), "decision.rationale is empty") {
		t.Fatalf("an agent's decision with no recommendation: %v, want both named", err)
	}
	if err := write("op-person", "c-person", worklet.AuthorHuman); err != nil {
		t.Fatalf("a person's decision with no recommendation was refused: %v", err)
	}
}

// A SECOND ANSWER TO ONE ASK IS REFUSED, naming who answered and when, in the
// write's own snapshot: the thread read runs before the publish, so two answers
// at once both pass it, and the second would land without closing the ask.
// This writes the second answer straight at the writer, past any thread read,
// as a racing answer arrives.
func TestASecondAnswerToOneAskIsRefused(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "once", "ana")
	askOn(t, r, "op-ask", "once", worklet.Comment{
		ID: "c-ask", Task: "once", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "Friday?", Ask: "ana", Decision: decisionFixture(), CreatedAt: wednesday,
	})
	answered := wednesday.Add(time.Hour)
	answer := func(opID, id string, at time.Time) error {
		answers := "c-ask"
		_, err := r.writer.UpdateTask(t.Context(), opID, "once", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
				ID: id, Task: "once", Author: "ana", AuthorKind: worklet.AuthorHuman,
				Body: choseWords("ship", "yes"), Answers: &answers, Choice: "ship", CreatedAt: at,
			}}, worklet.ChangeComment, nil)
		r.drain()
		return err
	}
	if err := answer("op-first", "c-first", answered); err != nil {
		t.Fatalf("the first answer: %v", err)
	}
	// A RETRY OF THE SAME ANSWER is not a second one: refusing it would
	// report a success as a failure.
	if err := answer("op-first-again", "c-first", answered); err != nil {
		t.Fatalf("a retried answer was refused as a second one: %v", err)
	}

	err := answer("op-second", "c-second", answered.Add(time.Minute))
	var already *worklet.AlreadyAnsweredError
	if !errors.As(err, &already) || !errors.Is(err, worklet.ErrAlreadyAnswered) {
		t.Fatalf("the second answer: %v — want already answered", err)
	}
	if already.By != "ana" || !already.At.Equal(answered) {
		t.Errorf("the refusal names %q at %v, want ana at %v", already.By,
			already.At, answered)
	}
	if !strings.Contains(err.Error(), "ana") ||
		!strings.Contains(err.Error(), answered.Format(time.RFC3339)) {
		t.Errorf("the sentence %q does not say who answered and when", err)
	}
	detail, err := r.reader.Task(t.Context(), "once",
		worklet.DetailWants{Comments: true}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read the thread: %v", err)
	}
	for _, c := range detail.Comments {
		if c.ID == "c-second" {
			t.Error("the second answer landed beside the first")
		}
	}

	// AND THE THREAD READ SAYS THE SAME, so a tool refuses before publishing.
	_, err = r.reader.Thread(t.Context(), worklet.ThreadQuery{
		Task: "once", Answers: "c-ask", Author: "ana", Comment: "c-third",
	}, statelog.Freshness{Level: statelog.ReadStale})
	if !errors.As(err, &already) || already.By != "ana" {
		t.Fatalf("the thread read: %v — want already answered by ana", err)
	}
}

// THE ANSWER'S CARD LEADS WITH THE CHOICE, by its label, because its words do
// ([worklet.ChoiceWords]): the id tells the asker nothing, and a card led by
// the note could lose the choice at the cap.
func TestTheAnswerExcerptNamesTheChoice(t *testing.T) {
	t.Parallel()
	answers := "c-ask"
	wake := func(body, choice string, asked *decision.Decision) string {
		n := worklet.Wake{
			Kind: worklet.ChangeComment,
			Comment: &worklet.Comment{ID: "c-ans", Body: body, Answers: &answers,
				Choice: choice},
			AnswersDecision: asked,
		}.Notify(nil)
		if n == nil {
			t.Fatal("an answer woke nobody")
		}
		return n.Excerpt
	}
	if got := wake(choseWords("ship", "the audit can wait"), "ship", decisionFixture()); got != "Chose “Ship Friday”: the audit can wait" {
		t.Errorf("the excerpt is %q", got)
	}
	if got := wake(choseWords("hold", ""), "hold", decisionFixture()); got != "Chose “Hold for the audit”" {
		t.Errorf("a choice with no note reads %q", got)
	}
	if got := wake(choseWords("ship", strings.Repeat("because ", 200)), "ship", decisionFixture()); !strings.HasPrefix(got, "Chose “Ship Friday”: because") ||
		len(got) > worklet.MaxExcerpt {
		t.Errorf("a long answer's excerpt is %d bytes and reads %.40q…", len(got), got)
	}
	if got := wake("eu-west-1", "", nil); got != "eu-west-1" {
		t.Errorf("an answer without a choice reads %q", got)
	}
}

// AN ANSWER THAT CHOSE SAYS WHAT IT CHOSE, in its own words, for every reader:
// one naming its option by id alone read as an empty comment to the agents
// reading the item, who then asked the question again. The writer holds it,
// whoever posts: a choosing answer that does not open with its option's label
// is refused, as is any new comment with no words, and an edit keeps the
// choice it made.
func TestAnAnswerThatChoseSaysWhatItChose(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "decide", "ana")
	askOn(t, r, "op-ask", "decide", worklet.Comment{
		ID: "c-ask", Task: "decide", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "Friday?", Ask: "ana", Decision: decisionFixture(), CreatedAt: wednesday,
	})
	answer := func(opID, id, body, choice string) error {
		answers := "c-ask"
		_, err := r.writer.UpdateTask(t.Context(), opID, "decide", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
				ID: id, Task: "decide", Author: "ana", AuthorKind: worklet.AuthorHuman,
				Body: body, Answers: &answers, Choice: choice, CreatedAt: wednesday,
			}}, worklet.ChangeComment, nil)
		return err
	}
	for name, body := range map[string]string{
		"no words":          "",
		"only the note":     "the audit can wait",
		"another option":    choseWords("hold", ""),
		"the label, unsaid": "Ship Friday",
	} {
		if err := answer("op-"+name, "c-"+name, body, "ship"); !errors.Is(err, worklet.ErrInvalid) {
			t.Errorf("%s: an answer choosing ship that reads %q gave %v, want it refused", name, body, err)
		}
	}
	if _, err := r.writer.UpdateTask(t.Context(), "op-empty", "decide", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
			ID: "c-empty", Task: "decide", Author: "ana", AuthorKind: worklet.AuthorHuman,
			Body: "  ", CreatedAt: wednesday,
		}}, worklet.ChangeComment, nil); !errors.Is(err, worklet.ErrInvalid) {
		t.Errorf("a remark with no words gave %v, want it refused", err)
	}
	if err := answer("op-good", "c-good", choseWords("ship", "the audit can wait"), "ship"); err != nil {
		t.Fatalf("an answer saying what it chose was refused: %v", err)
	}
	r.drain()
	detail, err := r.reader.Task(t.Context(), "decide",
		worklet.DetailWants{Comments: true}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read the task: %v", err)
	}
	var stored *worklet.Comment
	for i := range detail.Comments {
		if detail.Comments[i].ID == "c-good" {
			stored = &detail.Comments[i]
		}
	}
	if stored == nil || stored.Body != "Chose “Ship Friday”: the audit can wait" {
		t.Fatalf("the answer reads %+v on the thread, want what it chose in words", stored)
	}

	// The round trip's writer is ana, the answer's author.
	edit := func(opID, body string) error {
		_, err := r.writer.EditComment(t.Context(), opID, "decide", "ENG", "c-good", body, nil)
		return err
	}
	if err := edit("op-edit-drop", "the audit can wait a week"); !errors.Is(err, worklet.ErrInvalid) {
		t.Errorf("an edit dropping the choice gave %v, want it refused", err)
	}
	if err := edit("op-edit-keep", choseWords("ship", "the audit can wait a week")); err != nil {
		t.Errorf("an edit keeping the choice was refused: %v", err)
	}
}

// AN ASK ROW CARRIES ITS DECISION, and the call that answers it carries the
// recommendation as the choice — a reader who agrees sends it as written.
func TestAnAskRowCarriesItsDecision(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "asked", "ana")
	askOn(t, r, "op-ask", "asked", worklet.Comment{
		ID: "c-1", Task: "asked", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "Friday?", Ask: "ana", Decision: decisionFixture(), CreatedAt: wednesday,
	})
	got := r.myWork("ana")
	if len(got.AskedOfMe) != 1 {
		t.Fatalf("asked_of_me is %+v, want the one ask", got.AskedOfMe)
	}
	row := got.AskedOfMe[0]
	if row.Decision == nil || row.Decision.Recommended != "ship" || len(row.Decision.Options) != 2 {
		t.Fatalf("the ask row carries %+v, want its decision", row.Decision)
	}
	if !row.Open {
		t.Error("an ask waiting on an answer is not open")
	}
	if !strings.Contains(row.Answer, `choice: "ship"`) || !strings.Contains(row.Answer, `answers: "c-1"`) {
		t.Errorf("the answering call %q does not carry the recommendation", row.Answer)
	}
}

// AN ASK'S ROW SAYS THAT IT CARRIES AN ACT, by its kind and the option whose
// choice approves it, in every list that holds asks, and never its digest: a
// screen shows the whole question before it sends that option (ADR-0125). The
// answering call of a row whose question was left out names no option there,
// since nobody has read in it what one approves.
//
// Mutation: leave the act out of the row, and a screen sends the approving
// option off a list; name the recommended option as the approving one, and it
// reviews the wrong choice; recommend on a question left out, and a reader who
// sends the call as written approves what it was not shown.
func TestAnAskRowSaysThatItCarriesAnAct(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	digest := strings.Repeat("ab", 32)
	// ANOTHER OPTION THAN THE RECOMMENDED "ship", so that neither passes for the other.
	act := &delegated.Act{Kind: delegated.KindSSHOperate, Approve: "hold", Host: "api-1", Digest: digest}
	long := strings.Repeat("a line of the command\n", 500)
	for i, c := range []worklet.Comment{
		{ID: "c-plain", Body: "no act. " + long},
		{ID: "c-left-out", Body: "left out. " + long, Act: act},
		{ID: "c-whole", Body: "whole. " + long, Act: act},
	} {
		c.Task, c.Author, c.AuthorKind = "on-"+c.ID, "dev", worklet.AuthorAgent
		c.Ask, c.Decision = "jane", decisionFixture()
		c.CreatedAt = wednesday.Add(time.Duration(i) * time.Minute)
		assign(t, r, c.Task, "dev")
		askOn(t, r, "op-"+c.ID, c.Task, c)
	}
	check := func(where string, row worklet.AskRow) {
		t.Helper()
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		want := &worklet.AskAct{Kind: delegated.KindSSHOperate, Approve: "hold"}
		if row.Comment == "c-plain" {
			want = nil
		}
		if !reflect.DeepEqual(row.Act, want) || strings.Contains(string(raw), digest) {
			t.Errorf("%s: the ask %s carries the act %+v, want %+v and never its digest", where,
				row.Comment, row.Act, want)
		}
	}
	mine := r.myWork("jane").AskedOfMe
	waiting := r.decisions("jane").Asks
	if len(mine) != 3 || len(waiting) != 3 {
		t.Fatalf("jane has %d asks in my_work and %d in decisions, want her three", len(mine), len(waiting))
	}
	for i, row := range mine {
		check("my_work", row)
		check("decisions", waiting[i])
		if left := row.Body == ""; left != (row.Comment != "c-whole") {
			t.Fatalf("my_work left the body of %s out: %v; the fixture holds the newest alone whole",
				row.Comment, left)
		}
		if offers := strings.Contains(row.Answer, `choice: "ship"`); offers != (row.Comment != "c-left-out") {
			t.Errorf("my_work's answering call for %s names the recommended option: %v (%s)",
				row.Comment, offers, row.Answer)
		}
		if !strings.Contains(waiting[i].Answer, `choice: "ship"`) {
			t.Errorf("decisions, which carries %s whole, offers %q", row.Comment, waiting[i].Answer)
		}
	}
	answerOn(t, r, "op-answer", "on-c-whole", "c-answer", "jane", "c-whole", "ship",
		choseWords("ship", ""), wednesday)
	closed := r.answered("jane").Asks
	if len(closed) != 1 {
		t.Fatalf("jane answered %d asks, want the one", len(closed))
	}
	check("answered", closed[0].Ask)
}

// choseWords is the body of an answer choosing the fixture's option id, a note
// after it ([worklet.ChoiceWords]); an id the fixture does not offer stands for
// its own label.
func choseWords(id, note string) string {
	label := id
	if option, ok := decisionFixture().Option(id); ok {
		label = option.Label
	}
	return worklet.ChoiceWords(label, note)
}

// decisionFixture is a fresh well-formed decision the caller may change.
func decisionFixture() *decision.Decision {
	return &decision.Decision{
		Question: "Ship on Friday or hold for the audit?",
		Options: []decision.Option{
			{ID: "ship", Label: "Ship Friday"},
			{ID: "hold", Label: "Hold for the audit", Detail: "about a week"},
		},
		Recommended: "ship",
		Rationale:   "The audit reviews last quarter's code.",
		Role:        decision.RoleApprover,
	}
}

type fakeEvidence struct {
	tasks map[string]worklet.CitedTask
	pages map[string]string
	// own is the addresses this engine handed out, by the artifact each names.
	own map[string]string
}

func (f fakeEvidence) OwnArtifact(ref string) (string, bool) {
	id, ok := f.own[ref]
	return id, ok
}

func (f fakeEvidence) Task(_ context.Context, ref string) (worklet.CitedTask, error) {
	if task, ok := f.tasks[ref]; ok {
		return task, nil
	}
	return worklet.CitedTask{}, fmt.Errorf("resolve %s: %w", ref, worklet.ErrNoTask)
}

func (f fakeEvidence) PageID(_ context.Context, ref string) (string, bool, error) {
	if ref == "boom" {
		return "", false, errors.New("doclet: read: database is locked")
	}
	id, ok := f.pages[ref]
	return id, ok, nil
}

// A DECISION'S SHAPE AND ITS EVIDENCE ARE CHECKED IN ONE PASS (ADR-0059): a
// malformed decision citing a missing task is told both at once, under
// `decision.` for a work item's ask and under no prefix for an executor's.
//
// Mutation: return on the shape's refusal before the evidence is looked up,
// and the missing task is not named.
func TestADecisionsShapeAndEvidenceAreCheckedInOnePass(t *testing.T) {
	t.Parallel()
	d := *decisionFixture()
	d.Recommended = "neither"
	d.Evidence = []decision.Evidence{{Kind: decision.EvidenceTask, Ref: "ENG-404"}}
	lookup := fakeEvidence{tasks: map[string]worklet.CitedTask{}, pages: map[string]string{}}
	for prefix, wants := range map[string][]string{
		decision.FieldPrefix: {`decision.recommended is "neither"`,
			`decision.evidence[0].ref names the work item "ENG-404"`},
		"": {`recommended is "neither"`, `evidence[0].ref names the work item "ENG-404"`},
	} {
		_, err := worklet.ValidateDecisionAt(t.Context(), d, worklet.AuthorAgent, lookup, prefix, nil)
		if !errors.Is(err, worklet.ErrInvalid) {
			t.Fatalf("prefix %q: ValidateDecisionAt = %v, want a refusal", prefix, err)
		}
		for _, want := range wants {
			if !strings.Contains(worklet.Sentence(err), want) {
				t.Errorf("prefix %q: the refusal does not say %q: %s", prefix, want, worklet.Sentence(err))
			}
		}
		if prefix == "" && strings.Contains(worklet.Sentence(err), "decision.") {
			t.Errorf("a top-level decision is named under decision.: %s", worklet.Sentence(err))
		}
	}
}

// ONLY AN APPROVER CHOOSES AN ACT'S APPROVING OPTION (ADR-0125): that choice is
// refused unless the poster decided the person may approve the act's kind; the
// other option, or an ask with no act, needs nothing more; an act naming an
// option its decision does not offer is refused at the ask.
//
// Mutation: drop the check in the answer's settle, and anybody the question
// reaches approves a production command with one press.
func TestOnlyAnApproverChoosesAnActsApprovingOption(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "decide", "ana")
	act := &delegated.Act{Kind: delegated.KindSSHOperate, Approve: "ship", Host: "api-1",
		Digest: strings.Repeat("ab", 32)}
	askOn(t, r, "op-act", "decide", worklet.Comment{
		ID: "c-act", Task: "decide", Author: "dev", AuthorKind: worklet.AuthorAgent,
		Body: "run it?", Ask: "ana", Decision: decisionFixture(), Act: act, CreatedAt: wednesday,
	})
	answer := func(ctx context.Context, opID, id, choice string) error {
		answers := "c-act"
		_, err := r.writer.UpdateTask(ctx, opID, "decide", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
				ID: id, Task: "decide", Author: "ana", AuthorKind: worklet.AuthorHuman,
				Body: choseWords(choice, "ok"), Answers: &answers, Choice: choice, CreatedAt: wednesday,
			}}, worklet.ChangeComment, nil)
		return err
	}
	if err := answer(t.Context(), "op-unadmitted", "c-1", "ship"); !errors.Is(err, worklet.ErrInvalid) ||
		!strings.Contains(err.Error(), "signed in again recently") {
		t.Fatalf("an approving choice nobody admitted: %v, want it refused", err)
	}
	if err := answer(delegated.WithApproval(t.Context(), delegated.KindSSHOperate), "op-admitted", "c-2",
		"ship"); err != nil {
		t.Fatalf("an approver's approving choice was refused: %v", err)
	}
	bad := *act
	bad.Approve = "launch"
	if _, err := r.writer.UpdateTask(t.Context(), "op-bad-act", "decide", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Comment: &worklet.Comment{ID: "c-bad", Task: "decide", Author: "dev",
			AuthorKind: worklet.AuthorAgent, Body: "run it?", Ask: "ana", Decision: decisionFixture(),
			Act: &bad, CreatedAt: wednesday}}, worklet.ChangeComment, nil); !errors.Is(err, worklet.ErrInvalid) {
		t.Fatalf("an act approving by an option its decision does not offer: %v", err)
	}
}

// A URL THIS ENGINE HANDED OUT FOR ONE OF ITS ARTIFACTS IS CITED AS THE ARTIFACT
// (ADR-0160), even over http; any other http address is still refused.
// Mutation: drop the resolution, and the engine's own link is refused.
func TestAnArtifactLinkThisEngineHandedOutIsCitedAsTheArtifact(t *testing.T) {
	t.Parallel()
	const id = "0f2a6c3e-6b1d-4e0a-9d6f-2b4c8a1e7f30"
	art, err := artifacts.ParseID(id)
	if err != nil {
		t.Fatal(err)
	}
	own := art.Link("http://crewlet.test")
	lookup := fakeEvidence{own: map[string]string{own: id}}
	d := *decisionFixture()
	d.Evidence = []decision.Evidence{{Kind: decision.EvidenceURL, Ref: own, Label: "version 8"}}
	got, err := worklet.ValidateDecision(t.Context(), d, worklet.AuthorAgent, lookup, nil)
	if err != nil {
		t.Fatalf("a decision citing the engine's own artifact link was refused: %v", err)
	}
	if want := (decision.Evidence{Kind: decision.EvidenceArtifact, Ref: id, Label: "version 8"}); got.Evidence[0] != want {
		t.Errorf("the evidence is stored as %+v, want %+v", got.Evidence[0], want)
	}
	if d.Evidence[0].Kind != decision.EvidenceURL {
		t.Error("ValidateDecision rewrote its caller's evidence in place")
	}

	d.Evidence = []decision.Evidence{{Kind: decision.EvidenceURL,
		Ref: art.Link("http://elsewhere.test")}}
	if _, err := worklet.ValidateDecision(t.Context(), d, worklet.AuthorAgent, lookup, nil); !errors.Is(err, worklet.ErrInvalid) ||
		!strings.Contains(err.Error(), "https://") {
		t.Errorf("another host's http address answered %v, want the https refusal", err)
	}
}
