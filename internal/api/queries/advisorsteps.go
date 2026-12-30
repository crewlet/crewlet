package queries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/store"
)

// maxMarkPages bounds the week of marked reviews read: listing rows with no
// payload, 50 pages of 200, ten thousand reviews that marked a step.
const maxMarkPages = 50

// markedSteps is every problem a turn's review marked in the window before now,
// newest first, read off the phase records' tag, never a payload.
func (s Sources) markedSteps(ctx context.Context, now time.Time) ([]advisor.MarkedStep, error) {
	stream := s.streamOf(s.FleetTime.StartsAgedAt(), now.Add(-advisor.Window), now,
		types.AgentPhaseCompleted{}.EventType(), nil)
	// BY THE MARKS' OWN INDEX, which a type beside them gives up ([store.ListQuery.Marked]).
	stream.q.Marked, stream.q.Type, stream.maxPages = true, "", maxMarkPages
	chart := s.chartHandles()
	var out []advisor.MarkedStep
	for {
		rec, ok, err := stream.next(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		seat, charted := chart[rec.AgentID]
		turn := rec.Tags["turn_id"]
		if !charted || turn == "" {
			continue
		}
		for _, m := range store.MarkedProblems(rec.Tags) {
			out = append(out, advisor.MarkedStep{Seat: seat.handle, Turn: turn, Cause: m.Cause, Problem: m.Problem})
		}
	}
}

// AdvisorStep is one step a finding rests on, as the newest review of its turn
// that marked it did: what it was, the cause the review gave, and why.
type AdvisorStep struct {
	// At is when that review ended.
	At     time.Time `json:"at"`
	TurnID string    `json:"turn_id"`
	// Seat is whose turn it was, empty for one the company no longer has, and
	// Name what it is, or was, called.
	Seat string `json:"seat"`
	Name string `json:"name"`
	runstep.Mark
}

// AdvisorSteps is the steps a finding rests on, newest first: one a turn it
// names, none for a turn that has left the event log.
type AdvisorSteps struct {
	Steps []AdvisorStep `json:"steps"`
	// Turns is how many turns were looked for: a reader holding the finding as it
	// stood before or after this read would count them wrong.
	Turns    int               `json:"turns"`
	Coverage eventfan.Coverage `json:"coverage"`
	// EmailsWithheld says why a step is without what was tried and printed,
	// absent where none is ([emailWords]).
	EmailsWithheld string `json:"emails_withheld,omitempty"`
}

// advisorFindingSteps answers `advisor_finding_steps`: the steps the finding
// `id` names rests on, off its turns' own records, since a finding keeps no word
// a tool printed (ADR-2996). A finding of another class rests on none.
func (s Sources) advisorFindingSteps(ctx context.Context, p Params) (any, error) {
	row, _, err := s.findingRow(ctx, strings.TrimSpace(p.String("id")))
	if err != nil {
		return nil, err
	}
	var o advisor.Observation
	if err = json.Unmarshal(row.Body, &o); err != nil {
		return nil, fmt.Errorf("queries: finding %s does not decode: %w", row.ID, err)
	}
	out := AdvisorSteps{Steps: []AdvisorStep{}, Coverage: eventfan.Coverage{Nodes: []eventfan.NodeCoverage{}, Complete: true}}
	if o.Finding.Class != advisor.ClassStepRepeated {
		return out, nil
	}
	// EVERY TURN AT ONCE, five at most: a node that does not answer costs one
	// wait, and not one a turn.
	type read struct {
		step     *AdvisorStep
		coverage eventfan.Coverage
		err      error
	}
	out.Turns = len(o.Finding.Records)
	reads := make([]read, len(o.Finding.Records))
	var asked sync.WaitGroup
	words := s.emailWords()
	for i, record := range o.Finding.Records {
		asked.Go(func() {
			reads[i].step, reads[i].coverage, reads[i].err = s.markedStepOf(ctx, words, record.ID, o.Finding.Focus)
		})
	}
	asked.Wait()
	for _, r := range reads {
		if r.err != nil {
			return nil, r.err
		}
		out.Coverage = out.Coverage.And(r.coverage)
		if r.step != nil {
			out.Steps = append(out.Steps, *r.step)
		}
	}
	slices.SortStableFunc(out.Steps, func(a, b AdvisorStep) int { return b.At.Compare(a.At) })
	out.EmailsWithheld = words.note()
	return out, nil
}

// markedStepOf is the step of turn that its newest review marking problem
// marked, the first where it marked several: the mark the turn was counted by.
// Nil where no node holds one.
func (s Sources) markedStepOf(ctx context.Context, words *emailWords, turn, problem string) (*AdvisorStep,
	eventfan.Coverage, error) {

	listing, coverage, err := s.Events.List(ctx, store.ListQuery{TurnID: turn,
		Type: types.AgentPhaseCompleted{}.EventType(), Limit: stopPage})
	if err != nil {
		return nil, coverage, fmt.Errorf("queries: list turn %s's phases: %w", turn, err)
	}
	for _, rec := range listing.Rows {
		if !slices.ContainsFunc(store.MarkedProblems(rec.Tags), func(m store.MarkedProblem) bool { return m.Problem == problem }) {
			continue
		}
		whole, read, err := s.Events.ByID(ctx, rec.ID)
		coverage = coverage.And(read)
		if errors.Is(err, store.ErrNotFound) {
			// ITS NODE LEFT, or the record did, since the listing.
			continue
		}
		if err != nil {
			return nil, coverage, fmt.Errorf("queries: read phase %s: %w", rec.ID, err)
		}
		whole = words.row(ctx, whole)
		var phase types.AgentPhaseCompleted
		if err := json.Unmarshal(whole.Payload, &phase); err != nil {
			return nil, coverage, fmt.Errorf("queries: decode phase %s: %w", rec.ID, err)
		}
		for _, mark := range phase.StepMarks {
			if mark.Problem == problem {
				step := AdvisorStep{At: rec.Time, TurnID: turn, Name: phase.RoleName, Mark: mark}
				if seat, charted := s.chartHandles()[rec.AgentID]; charted {
					step.Seat, step.Name = seat.handle, seat.role
				}
				return &step, coverage, nil
			}
		}
	}
	return nil, coverage, nil
}
