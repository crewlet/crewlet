package sandbox

import (
	"encoding/json"
	"slices"

	"github.com/crewlet/crewlet/internal/runstep"
)

// RoundSteps is the steps of a round's jobs that failed or were made over and
// over ([runstep]), as the run's record keeps them for the round's review
// ([PendingRun.RoundSteps]): a round is one review however many jobs carry it
// on, and each job's stream holds that job alone. THE ROUND IS STAMPED because
// a node of an older build relaunching a new round carries the section without
// clearing it, so a reader takes it only for the row's own round
// ([PendingRun.StepsOfRound]).
type RoundSteps struct {
	Round string `json:"round"`
	// Job is the newest job whose steps are among them, so a job collected
	// again adds none twice.
	Job string `json:"job"`
	// Steps are oldest first, each job's after the job's before it, and Dropped
	// how many more the jobs had ([runstep.Keep]).
	Steps   []KeptStep `json:"steps,omitempty"`
	Dropped int        `json:"dropped,omitempty"`
	// Extra is every key of the section this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// KeptStep is one step as the run's record keeps it.
type KeptStep struct {
	runstep.Step
	// Extra is every key of the step this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// StepsOfRound is the steps of the run's round, oldest first, and how many more
// its jobs had: none where the record holds another round's.
func (r PendingRun) StepsOfRound() (steps []runstep.Step, dropped int) {
	if r.RoundSteps == nil || r.RoundSteps.Round != r.Round {
		return nil, 0
	}
	for _, s := range r.RoundSteps.Steps {
		steps = append(steps, s.Step)
	}
	return steps, r.RoundSteps.Dropped
}

// withSteps is the round's steps with those of the run's job among them, as its
// collection read them: result's ([Result.Steps]), added once a job, each saying
// what ran it, since a round's jobs may run as two harnesses.
func (r PendingRun) withSteps(result Result) *RoundSteps {
	held := r.RoundSteps
	if held != nil && held.Round != r.Round {
		held = nil
	}
	if len(result.Steps) == 0 && result.StepsDropped == 0 || held != nil && held.Job == r.LaunchID {
		return held
	}
	next := RoundSteps{Round: r.Round}
	if held != nil {
		next = *held
	}
	steps := slices.Clone(next.Steps)
	for _, s := range result.Steps {
		s.Harness, s.Release, s.RunIn = r.Harness, result.HarnessVersion, r.Placement
		steps = append(steps, KeptStep{Step: s})
	}
	kept, over := runstep.Keep(steps)
	next.Job, next.Steps, next.Dropped = r.LaunchID, kept, next.Dropped+result.StepsDropped+over
	return &next
}
