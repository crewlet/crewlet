package sandbox

import (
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
	Steps   []runstep.Step `json:"steps,omitempty"`
	Dropped int            `json:"dropped,omitempty"`
}

// StepsOfRound is the steps of the run's round, oldest first, and how many more
// its jobs had: none where the record holds another round's.
func (r PendingRun) StepsOfRound() (steps []runstep.Step, dropped int) {
	if r.RoundSteps == nil || r.RoundSteps.Round != r.Round {
		return nil, 0
	}
	return r.RoundSteps.Steps, r.RoundSteps.Dropped
}

// withSteps is the round's steps with those of the run's job among them, as its
// collection read them: result's ([Result.Steps]), added once a job.
func (r PendingRun) withSteps(result Result) *RoundSteps {
	held := r.RoundSteps
	if held != nil && held.Round != r.Round {
		held = nil
	}
	if len(result.Steps) == 0 && result.StepsDropped == 0 || held != nil && held.Job == r.LaunchID {
		return held
	}
	steps, dropped := r.StepsOfRound()
	kept, over := runstep.Keep(slices.Concat(steps, result.Steps))
	return &RoundSteps{Round: r.Round, Job: r.LaunchID, Steps: kept, Dropped: dropped + result.StepsDropped + over}
}
