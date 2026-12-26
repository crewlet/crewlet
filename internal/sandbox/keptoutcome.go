package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
)

// KeptOutcome is what a job came to, as the collection that read its box found it, and whether the
// read ended the job ([Coordinator.boxResult]).
//
// KEPT BESIDE THE RUN'S ROW BEFORE ANYTHING IS MADE OF IT ([Coordinator.jobResult]): only the host of
// a job's box can read it, and what comes of the job may wait long after that, its turn's resume for a
// budget or a model's limit. So every later collection goes by it where the box can't be read any
// more, the job is never recorded as lost ([PendingStore.MarkLost]), and it holds no node that is to
// go ([Waiter.Hosted]).
type KeptOutcome struct {
	Launch string `json:"launch"`
	Ended  bool   `json:"ended,omitempty"`
	// Answer says that only the turn's answer was read, its harness's passes still running
	// ([BoxReadAnswer]): what the job spent then is less than it did in the end.
	Answer bool   `json:"answer,omitempty"`
	Result Result `json:"result"`
}

// ErrOutcomeKept refuses the verdict that a job was lost: its result is kept.
var ErrOutcomeKept = errors.New("sandbox: the job's result was read and is kept, so nothing of it is lost")

// outcomeOf is result as a later collection needs it: redacted, since it is stored, and less the
// transcript and the session, which are the launch's record's and the session's own to keep.
//
// WITHIN THE BOUNDS A COLLECTION HOLDS IT TO ([boundBox], [asRecorded], [fitText]), whatever the box
// or its host made of it: the store refuses a value past its own ([RowBytes]) every time it is given
// one. The notes of what a text leaves out count inside its bound ([carriedPart]), so a collection
// that goes by what is kept cuts nothing a second time.
func outcomeOf(launch string, result Result, ended bool) KeptOutcome {
	result.Transcript, result.Captured = "", nil
	result = asRecorded(boundBox(result))
	result.Text = carriedPart(PartReport, redact.Secrets(result.Text), MaxRunTextBytes, pastRecord(MaxRunTextBytes))
	result.Error = carriedPart(PartFailure, redact.Secrets(result.Error), MaxFailureBytes, pastRecord(MaxRunTextBytes))
	result.Event, result.Limits = redact.Secrets(result.Event), redact.Secrets(result.Limits)
	return KeptOutcome{Launch: launch, Ended: ended, Result: result}
}

// jobOutcome is what a collection has of a job.
type jobOutcome struct {
	result Result
	// ended says that the engine ended the job for the read that found the result.
	ended bool
	// answered says that the box's host answered this collection: it read the box now, or found it
	// gone.
	answered bool
}

// jobResult is what run's job came to: read off its box, and kept before anything is made of it, or
// what an earlier collection kept, where the box is gone or can't be read.
//
// THE BOX FIRST, which holds more than what is kept of it. But nothing is made of what is kept while
// the job works on ([errJobAtWork]), nor where this node cut the read short.
func (c *Coordinator) jobResult(ctx context.Context, run PendingRun, read BoxRead) (jobOutcome, error) {
	result, ended, err := Result{}, false, ErrBoxGone
	if run.HasBox() && (run.Lost == nil || run.Lost.Cause.LeavesBox()) {
		result, ended, err = c.boxResult(ctx, run, read, true)
	}
	switch {
	case err == nil:
		kept := outcomeOf(run.LaunchID, result, ended)
		kept.Answer = read == BoxReadAnswer
		if _, err = c.pending.KeepOutcome(ctx, run, kept); err != nil {
			return jobOutcome{}, &boxAnsweredError{err: storeSilent(ctx, err), end: result.HarnessEnd}
		}
		return jobOutcome{result: result, ended: ended, answered: true}, nil
	case errors.Is(err, errJobAtWork), errors.Is(err, errReadUnstarted), ctx.Err() != nil:
		return jobOutcome{}, err
	}
	kept, found, keptErr := c.pending.Outcome(ctx, run)
	switch {
	case keptErr != nil:
		return jobOutcome{}, storeSilent(ctx, keptErr)
	case !found:
		return jobOutcome{}, err
	}
	if kept.Answer && read != BoxReadAnswer {
		kept.Result.SpendGap, kept.Result.SpendGapWhy = types.SpendCut, types.SpendWhyBoxLost
	}
	return jobOutcome{result: kept.Result, ended: kept.Ended, answered: errors.Is(err, ErrBoxGone)}, nil
}

// KeepOutcome keeps a job's result beside its run's row. See the contract on [PendingStore].
//
// THE ROW IS READ IN THE DECISION: a job's box may be read with no claim of its run
// ([Coordinator.KeepUnclaimed]), so nothing of the job in the row may be taken for granted. A later
// job's result that lands after that read moves the part on, and the decision is made again.
func (s *CoordStore) KeepOutcome(ctx context.Context, run PendingRun, kept KeptOutcome) (bool, error) {
	raw, err := json.Marshal(kept)
	switch {
	case err != nil:
		return false, fmt.Errorf("sandbox: encode run %s's result: %w", run.TurnID, err)
	case len(raw) > RowBytes:
		return false, fmt.Errorf("sandbox: run %s's result is %d bytes, past the %d the store holds", run.TurnID,
			len(raw), RowBytes)
	}
	_, landed, err := s.runs.MutateSandboxRunPart(ctx, run.TurnID, coord.RunResult,
		func(coord.Record, bool) ([]byte, error) {
			row, found, rowErr := s.Get(ctx, run.TurnID)
			if rowErr != nil || !found || row.LaunchID != kept.Launch {
				return nil, rowErr
			}
			return raw, nil
		})
	if err != nil {
		return false, fmt.Errorf("sandbox: keep run %s's result: %w", run.TurnID, err)
	}
	return landed, nil
}

// Outcome reads the result kept of run's job. See the contract on [PendingStore].
func (s *CoordStore) Outcome(ctx context.Context, run PendingRun) (KeptOutcome, bool, error) {
	record, found, err := s.runs.SandboxRunPart(ctx, run.TurnID, coord.RunResult)
	switch {
	case err != nil:
		return KeptOutcome{}, false, fmt.Errorf("sandbox: read run %s's kept result: %w", run.TurnID, err)
	case !found:
		return KeptOutcome{}, false, nil
	}
	var kept KeptOutcome
	if err := json.Unmarshal(record.Value, &kept); err != nil {
		return KeptOutcome{}, false, fmt.Errorf("sandbox: decode run %s's kept result: %w", run.TurnID, err)
	}
	return kept, kept.Launch == run.LaunchID, nil
}
