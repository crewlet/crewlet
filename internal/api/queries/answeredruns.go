package queries

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AN EXECUTOR'S QUESTION, ONCE ANSWERED, IS ONE OF A PERSON'S ANSWERED
// DECISIONS (ADR-0068).
//
// A run asks in the shape a work item's decision is asked, and the person who
// answered reads it back beside their work item asks. The run's own row
// forgets its question, so the account that outlives it is `executor_answered`
// (question, decision, answer), kept by every data node's event log for the
// window ([worklet.AnsweredWindow]). Read from the FLEET's event log, never
// one node's ([FleetEvents]). ONLY ANSWERS THE RUN TOOK (`resumed`): one it
// could not use was not the decision.

// AnsweredRunAsk is one executor's question a person answered, as
// `answered_decisions` lists it beside a work item's ([worklet.AnsweredAsk]):
// the same `at` and `answer`, and the run's ask where a work item's carries
// its `ask`, so the Inbox draws both with one pane. Answers are what they gave
// each of the run's several questions, which no work item's ask has.
type AnsweredRunAsk struct {
	At      time.Time         `json:"at"`
	Run     RunAsked          `json:"run"`
	Answer  worklet.AskAnswer `json:"answer"`
	Answers []decision.Answer `json:"answers,omitempty"`
}

// RunAsked is a run's question as its answer's record states it.
type RunAsked struct {
	TurnID          string              `json:"turn_id"`
	LaunchID        string              `json:"launch_id"`
	AgentHandle     string              `json:"agent_handle"`
	Question        string              `json:"question"`
	QuestionContext string              `json:"question_context"`
	Decision        *decision.Decision  `json:"decision,omitempty"`
	Questions       []decision.Question `json:"questions,omitempty"`
	AskedAt         time.Time           `json:"asked_at"`
	WorkItem        *types.WorkItem     `json:"work_item,omitempty"`

	// Emails is what the run held of its agent's emails, which its question can repeat.
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`
}

// answeredRuns is the run questions handle answered within the window, shown
// to this reader as they see a run's question on the run's board
// ([serialiseRun]): whoever reads the seat's trail, and the person who
// answered it. Newest first, at most [worklet.MaxAnswered], with whether the
// window held more.
//
// SELECTED BY WHO ANSWERED, in the log's own read ([store.ListQuery.AnsweredBy],
// a range seek on schema/0053's index) over the window alone, and only those
// read whole: a listing carries no payload. Read through the tags, every
// answer anyone gave in the window was paged through to keep one person's. By
// who answered, not whom it was put to: a question can go to a whole team, and
// one teammate's answer is that teammate's decision, not everybody's.
func (s Sources) answeredRuns(ctx context.Context, handle string, since time.Time,
) ([]AnsweredRunAsk, bool, error) {
	if s.Events == nil || handle == "" {
		return nil, false, nil
	}
	var (
		out    []AnsweredRunAsk
		before *store.Cursor
	)
	reach := s.runReach(ctx)
	for {
		listing, _, err := s.Events.List(ctx, store.ListQuery{
			Type: types.ExecutorAnswered{}.EventType(), AnsweredBy: handle,
			Since: since, Limit: MaxEventPage, Before: before,
		})
		if err != nil {
			return nil, false, err
		}
		for _, rec := range listing.Rows {
			whole, _, err := s.Events.ByID(ctx, rec.ID)
			if errors.Is(err, store.ErrNotFound) {
				// SWEPT SINCE THE LISTING: nothing left to show.
				continue
			}
			if err != nil {
				return nil, false, err
			}
			item, ok := answeredRunOf(whole)
			if !ok {
				continue
			}
			held := item.run.EmailsHeld()
			if r := reach(item.run); !r.Reads(held) && !r.IsAsked([]string{handle}, false, held) {
				continue
			}
			if len(out) == worklet.MaxAnswered {
				return out, true, nil
			}
			out = append(out, item.AnsweredRunAsk)
		}
		if !listing.More || len(listing.Rows) == 0 {
			return out, false, nil
		}
		last := listing.Rows[len(listing.Rows)-1]
		before = &store.Cursor{Time: last.Time, ID: last.ID}
	}
}

// answeredRunItem is one record read, with the seat its reach is decided by.
type answeredRunItem struct {
	AnsweredRunAsk
	run sandbox.PendingRun
}

// answeredRunOf reads one `executor_answered` record as an answered run
// ask, or false for one that is not: an answer the run did not take, or a
// record from before answers carried their question.
func answeredRunOf(rec store.EventRecord) (answeredRunItem, bool) {
	var e types.ExecutorAnswered
	if json.Unmarshal(rec.Payload, &e) != nil || e.Outcome != types.AnswerResumed ||
		e.Question == "" {
		return answeredRunItem{}, false
	}
	body := e.Answer
	if body == "" && e.Decision != nil {
		// THE OPTION'S LABEL WHERE NOTHING ELSE WAS WRITTEN, as a work
		// item's answer reads ([worklet.AskAnswer.Body]).
		if option, ok := e.Decision.Option(e.Choice); ok {
			body = option.Label
		}
	}
	if body == "" {
		body = decision.Gist(e.Questions, e.Answers)
	}
	return answeredRunItem{
		AnsweredRunAsk: AnsweredRunAsk{
			At: rec.Time.UTC(),
			Run: RunAsked{TurnID: e.TurnID, LaunchID: e.LaunchID, AgentHandle: e.AgentHandle,
				Question: e.Question, QuestionContext: e.QuestionContext, Decision: e.Decision,
				Questions: e.Questions, AskedAt: e.AskedAt.UTC(), WorkItem: e.WorkItem,
				Emails: rec.EmailsHeld()},
			Answer: worklet.AskAnswer{By: e.AnsweredBy, ByKind: worklet.AuthorKind(e.AnsweredByKind),
				At: rec.Time.UTC(), Choice: e.Choice, Body: body},
			Answers: e.Answers,
		},
		// THE SEAT THE RUN WAS AND THE EMAILS IT HELD, which is all that a
		// run's words are shown by.
		run: sandbox.PendingRun{AgentHandle: e.AgentHandle, Emails: rec.EmailsHeld()},
	}, true
}
