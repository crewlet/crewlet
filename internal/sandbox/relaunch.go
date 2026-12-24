package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/origin"
	"github.com/crewlet/crewlet/internal/redact"
)

// RunRelaunch is a job reserved on a claim ([PendingStore.ReserveLaunch]). The
// row stays the claim it is until the job is about to start, so whoever finds it
// given up gives it back as they would any claim; an older build does too, reading
// no mark.
type RunRelaunch struct {
	// Launch is the job's name.
	Launch string `json:"launch"`

	// Continues says the job carries the claimed round on
	// ([PendingRun.Continues]): what a person answered is then its brief's to
	// tell, which no job heard before this one starts.
	Continues bool `json:"continues,omitempty"`

	// Box is the box of an earlier job the launch began to prepare for this one
	// ([PendingStore.MarkRelaunchBox]), "" for none: what that job left there is
	// being cleared, so no other job continues in it.
	Box string `json:"box,omitempty"`
}

// ErrLaunchWithdrawn refuses a reserved job its claim no longer names: the claim
// was given back, or taken again by another attempt.
var ErrLaunchWithdrawn = errors.New("sandbox: the run no longer names the job this launch reserved")

// relaunching reports whether the run is a claim whose next job is on its way:
// its row still names the job before and that job's box.
func (r PendingRun) relaunching() bool { return r.Status == StatusResumed && r.Relaunch != nil }

// launching reports whether a launch of the run is under way: its row opened
// for the job, or still the claim the job is reserved on.
func (r PendingRun) launching() bool { return r.Status == StatusLaunching || r.relaunching() }

// answerUnheard reports whether a claim that took its answer never got it to a
// job: the relaunch that tells it was reserved and not opened.
func (r PendingRun) answerUnheard() bool { return r.relaunching() && r.Relaunch.Continues }

// claimedRound reports whether the run is a claim of its job's completion: no
// parked answer drove it, nor the end of a wait.
func (r PendingRun) claimedRound() bool {
	return r.Status == StatusResumed && !claimedWaitOver(r) && (r.Answer == nil || !r.Answer.parked())
}

// withdraw takes a reserved job off the row, with the wait it was in and the box
// the row names where that job's launch had begun to prepare it ([RunRelaunch.Box]).
func (r *PendingRun) withdraw() {
	if r.Relaunch != nil && r.Relaunch.Box != "" && r.Relaunch.Box == r.SandboxID {
		r.boxReclaimed()
	}
	r.relaunched()
}

// relaunched takes the reserved job off the row, its box left as it is named: the
// job is opened in it, and a box named anew would be dated anew ([PendingRun.nameBox]).
func (r *PendingRun) relaunched() {
	if r.Relaunch != nil {
		r.Relaunch, r.RoomWaitSince = nil, time.Time{}
	}
}

// boxReleased takes the box off the row, with its date, its command and its
// pause: a pause stamp naming no box is a paused box the reaper seeks every tick
// and never finds.
func (r *PendingRun) boxReleased() {
	r.SandboxID, r.CommandID, r.PausedAt = "", "", time.Time{}
	r.BoxSince = coord.Stored[coord.InRuns]{}
}

// boxReclaimed takes a box that is gone off the row, with the room it held.
func (r *PendingRun) boxReclaimed() {
	r.boxReleased()
	r.BoxRoom = BoxRoom{}
}

// ReserveLaunch names a relaunch's job on the claim it is made under and
// changes nothing else of the row. See the contract on [PendingStore].
func (s *CoordStore) ReserveLaunch(ctx context.Context, run PendingRun, fence Fence) (_ PendingRun, _ bool,
	err error) {

	defer origin.Stamp(&err)
	handed, err := s.readHanded(ctx, run.TurnID)
	if err != nil {
		return PendingRun{}, false, fmt.Errorf("sandbox: reserve a launch of run %s: %w", run.TurnID, err)
	}
	// DATED BEFORE THE WRITE, so before the box and every checkout in it
	// ([PendingRun.BoxSince]).
	now, err := s.RunsNow(ctx)
	if err != nil {
		return PendingRun{}, false, fmt.Errorf("sandbox: read the clock run %s's box is dated by: %w", run.TurnID, err)
	}
	run.CodeLaunch, run.Reserved, run.Box = run.CodeFloor, "", nil
	run.LaunchID, run.Launch = uuid.NewString(), launchRecordOf(run.Launch, s.clock())
	r := launchReset{run: run, fence: fence, handed: handed}
	held, reserved, err := s.mutateFenced(ctx, run.TurnID, fence, func(existing *PendingRun) bool {
		r.passes = false
		if existing.Status != StatusResumed {
			return false
		}
		if existing.passesRunning() {
			r.passes = true
			return false
		}
		existing.withdraw() // One given up under this claim, with the wait it was in.
		existing.Relaunch = &RunRelaunch{Launch: run.LaunchID, Continues: run.Continues}
		return true
	})
	switch {
	case err != nil:
		return PendingRun{}, false, fmt.Errorf("sandbox: reserve a launch of run %s: %w", run.TurnID, err)
	case r.passes:
		return PendingRun{}, false, fmt.Errorf("sandbox: reserve a launch of run %s: %w", run.TurnID, ErrPassesRunning)
	case !reserved:
		return PendingRun{}, false, nil
	}
	if !s.reset(&held, &r) {
		return PendingRun{}, false, fmt.Errorf("sandbox: reserve a launch of run %s: %w", run.TurnID, r.refused())
	}
	held.Prior, held.LaunchOpened = r.prior, coord.StoredOn[coord.InRuns](now.Shown())
	// WHERE THE JOB'S CALLS ARE NUMBERED FROM, off the log as the opening will
	// leave it. Read, not opened: a claim given back keeps its round's calls.
	record, found, err := s.runs.SandboxRunPart(ctx, run.TurnID, coord.RunLog)
	if err != nil {
		return PendingRun{}, false, fmt.Errorf("sandbox: read the log of run %s: %w", run.TurnID, err)
	}
	if found {
		var log BridgeLog
		if err := json.Unmarshal(record.Value, &log); err != nil {
			return PendingRun{}, false, fmt.Errorf("sandbox: decode the log of run %s: %w", run.TurnID, err)
		}
		next, _ := log.opened(run.LaunchID, r.opening)
		held.OpenedAfter = next.LastSeq()
	}
	return held, true, nil
}

// MarkRelaunchBox records on a claim that its reserved job's launch begins to
// prepare box, one an earlier job ran in. See the contract on [PendingStore].
func (s *CoordStore) MarkRelaunchBox(ctx context.Context, turnID, launch, box string, fence Fence) (err error) {
	defer origin.Stamp(&err)
	withdrawn := true
	_, _, err = s.mutateFenced(ctx, turnID, fence, func(run *PendingRun) bool {
		if withdrawn = !run.relaunching() || run.Relaunch.Launch != launch; withdrawn {
			return false
		}
		next := *run.Relaunch
		next.Box = box
		run.Relaunch = &next
		return true
	})
	if err == nil && withdrawn {
		err = ErrLaunchWithdrawn
	}
	if err != nil {
		return fmt.Errorf("sandbox: record the box run %s's launch prepares: %w", turnID, err)
	}
	return nil
}

// untake has the answer, or the end of a wait, that the row's claim took be the
// run's again, for the next claim to tell. Never one its agent took while held,
// which no claim gave it and none takes back (ADR-0213).
func (r *PendingRun) untake() {
	if r.Answer != nil && r.Answer.Taken() && !r.JobHold().AnswerTaken {
		answer := *r.Answer
		answer.TakenAt = time.Time{}
		r.Answer = &answer
	}
	if r.WaitOver.Taken() {
		over := *r.WaitOver
		over.TakenAt = time.Time{}
		r.WaitOver = &over
	}
}

// WithdrawLaunch takes a reserved job off the claim it was reserved on. See
// the contract on [PendingStore].
func (s *CoordStore) WithdrawLaunch(ctx context.Context, turnID string, w Withdrawal) (bool, error) {
	_, withdrew, err := s.mutateFenced(ctx, turnID, w.Fence, func(run *PendingRun) bool {
		if run.Relaunch == nil || run.Relaunch.Launch != w.Launch {
			return false
		}
		if w.Unheard && run.answerUnheard() {
			run.untake()
		}
		run.withdraw()
		if w.BoxGone {
			run.boxReclaimed()
		}
		return true
	})
	switch {
	case errors.Is(err, ErrRunEnding):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("sandbox: withdraw run %s's launch: %w", turnID, err)
	}
	return withdrew, nil
}

// KeptOutcome is a collected job's result as its box was read, and whether the
// read ended the job ([Coordinator.boxResult]): what a retry collects once the
// box is gone.
type KeptOutcome struct {
	Launch string `json:"launch"`
	Ended  bool   `json:"ended,omitempty"`
	Result Result `json:"result"`
}

// outcomeOf is result as a retry needs it, fitted and redacted as its record is
// ([fitText]) since it is stored, less the transcript and the session, which the
// first read published and kept.
func outcomeOf(launch string, result Result, ended bool) KeptOutcome {
	result = fitText(result)
	result.Event, result.Limits = redact.Secrets(result.Event), redact.Secrets(result.Limits)
	result.Transcript, result.Captured = "", nil
	return KeptOutcome{Launch: launch, Ended: ended, Result: result}
}

// KeepOutcome keeps a collected job's result beside its row. See the contract on
// [PendingStore].
func (s *CoordStore) KeepOutcome(ctx context.Context, run PendingRun, kept KeptOutcome) error {
	raw, err := json.Marshal(kept)
	switch {
	case err != nil:
		return fmt.Errorf("sandbox: encode run %s's result: %w", run.TurnID, err)
	case len(raw) > RowBytes:
		return fmt.Errorf("sandbox: run %s's result is %d bytes, past the %d the store holds", run.TurnID,
			len(raw), RowBytes)
	}
	_, _, err = s.runs.MutateSandboxRunPart(ctx, run.TurnID, coord.RunResult,
		func(coord.Record, bool) ([]byte, error) { return raw, nil })
	if err != nil {
		return fmt.Errorf("sandbox: keep run %s's result: %w", run.TurnID, err)
	}
	return nil
}

// Outcome reads the result kept of run's job. See the contract on
// [PendingStore].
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
