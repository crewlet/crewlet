package observe

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// RunLister is the durable record of the fleet's executors. Satisfied by
// *sandbox.CoordStore.
type RunLister interface {
	ListActive(ctx context.Context) ([]sandbox.PendingRun, error)
}

// Audiences says whom a run's question is for, as the chart has it now.
// Satisfied by [sandbox.AudienceResolver]'s AudienceOf.
type Audiences func(run sandbox.PendingRun) (sandbox.Audience, error)

// StuckEndings says which runs, by turn id, are over and can't be closed, as the nodes
// holding their seats say it, each with whether its seat's inbox waits for it. Satisfied by *engine.Engine's EndingsStuck.
type StuckEndings func(ctx context.Context) (map[string]bool, error)

// SandboxSink is where a reconcile lands. Satisfied by api/stream.Service,
// which pushes the sandbox set when the reconcile moved it.
type SandboxSink interface {
	ReconcileExecutors(records []livestate.ExecutorRecord, asOf time.Time)
}

// SandboxReconciler reads the durable run record back over the live projection's
// running-runs set: once at boot, and every [livestate.ReconcileInterval] after.
//
// The lifecycle events keep that set current to the moment, but the stream is
// lossy both ways and the set is in memory: a process that came up mid-run
// never saw its runs start, and a completion that never arrived left a run on
// the panel for good. The record in the coordination store is the truth about
// which runs exist — every node opens it, so every node's panel is the fleet's
// — and this is what puts the panel back in step with it. See
// [livestate.LiveState.ReconcileExecutors] for which of the two wins when.
type SandboxReconciler struct {
	runs      RunLister
	audiences Audiences
	stuck     StuckEndings
	sink      SandboxSink
	now       func() time.Time
	loop      periodic

	// reading holds one pass at a time, and lastStuck, under it, is what stuck last answered.
	reading   sync.Mutex
	lastStuck map[string]bool
}

// NewSandboxReconciler builds a reconciler, or nil for a node with no run record
// or no projection — which a nil reconciler's methods treat as nothing to do.
func NewSandboxReconciler(runs RunLister, audiences Audiences, stuck StuckEndings, sink SandboxSink) *SandboxReconciler {
	if runs == nil || audiences == nil || stuck == nil || sink == nil {
		return nil
	}
	return &SandboxReconciler{
		runs: runs, audiences: audiences, stuck: stuck, sink: sink,
		loop: periodic{interval: livestate.ReconcileInterval, soon: make(chan struct{}, 1)},
		now:  func() time.Time { return time.Now().UTC() },
	}
}

// Reconcile reads the record once and lands it.
//
// THE READ'S INSTANT IS TAKEN BEFORE THE READ, and on the clock the projection
// stamps what it learns with: a run whose start arrived while the listing was
// in flight is newer than the read, and the projection keeps it.
//
// A record that could not be read changes nothing and is returned: an empty
// listing would read as "no run is in flight" and clear the panel over a
// store blip.
//
// THE RUNS NEVER WAIT FOR WHICH OF THEM ARE STUCK, a read that can be silent alone: they land
// with what it last said, and once more where it now says otherwise. Its error is returned too.
func (r *SandboxReconciler) Reconcile(ctx context.Context) error {
	if r == nil {
		return nil
	}
	// ONE AT A TIME: the boot's seed and the loop both call it, and a pass that waits for a
	// silent read may not land its older listing over the other's.
	r.reading.Lock()
	defer r.reading.Unlock()
	asOf := r.now()
	var stuck map[string]bool
	var stuckErr error
	read := make(chan struct{})
	go func() {
		defer close(read)
		// No longer than an interval, so that one left silent never puts the next pass off.
		bounded, cancel := context.WithTimeout(ctx, livestate.ReconcileInterval)
		defer cancel()
		stuck, stuckErr = r.stuck(bounded)
	}()
	runs, runsErr := r.runs.ListActive(ctx)
	var audiencesErr error
	if runsErr == nil {
		var records []livestate.ExecutorRecord
		records, audiencesErr = SandboxRecords(runs, r.audiences, r.lastStuck)
		r.sink.ReconcileExecutors(records, asOf)
	}
	<-read
	if stuckErr == nil && !maps.Equal(stuck, r.lastStuck) {
		r.lastStuck = stuck
		if runsErr == nil {
			records, _ := SandboxRecords(runs, r.audiences, stuck) // whose error the first landing met
			r.sink.ReconcileExecutors(records, asOf)
		}
	}
	if runsErr != nil {
		runsErr = fmt.Errorf("observe: reading the runs in flight: %w", runsErr)
	}
	if stuckErr != nil {
		stuckErr = fmt.Errorf("observe: reading which runs can't be closed: %w", stuckErr)
	}
	return errors.Join(runsErr, audiencesErr, stuckErr)
}

// Start runs the reconcile every interval until Stop, the first one interval
// from now — the boot's own reconcile is the caller's, made before the node
// hands its listener the API surface (`crewlet run`'s serveAPI), so the first
// snapshot a socket gets already holds the fleet's runs.
func (r *SandboxReconciler) Start(ctx context.Context) {
	if r == nil {
		return
	}
	// WARN, and try again next interval: what a failed read costs is a panel
	// as stale as its events left it, and the next read repairs it.
	r.loop.start(ctx, r.Reconcile, func(ctx context.Context, err error) {
		log.WarnContext(ctx, "sandbox_panel_not_reconciled", "error", err,
			"hint", "what the error names stays as it was last read: for the runs in flight, the "+
				"running-runs panel shows what the events said since; for the ones that can't be closed, a "+
				"seat's state can be behind. Both are read again next interval")
	})
}

// Soon has the loop read the record again now rather than an interval from the
// last read: for a company published, whose chart says anew whom every waiting
// question is for.
func (r *SandboxReconciler) Soon() {
	if r == nil {
		return
	}
	select {
	case r.loop.soon <- struct{}{}:
	default: // one is asked for already
	}
}

// Stop ends the loop and waits for it.
func (r *SandboxReconciler) Stop() {
	if r == nil {
		return
	}
	r.loop.stop()
}

// SandboxRecords renders the durable runs as the projection's records.
//
// A run whose status is not one a live entry carries is left out: `resumed` is a
// run whose turn has already taken its result back, so it is over rather than
// in flight. BUT ONE BETWEEN TWO JOBS WITH ITS QUESTION STILL PUT waits, as the
// person it asked sees it. AND ONE WHOSE ENDING IS DECIDED is said whatever its
// status, as a run to be closed ([livestate.RunEnding]), as is one in stuck; not
// one whose harness is at its passes, which leave the seat free.
//
// WHOM A QUESTION IS FOR IS WORKED OUT HERE, from the chart as it stands
// (audiences). One that can't be told leaves its run with nobody asked, so its
// question is shown to whoever reads the seat's body alone, and is the error.
func SandboxRecords(runs []sandbox.PendingRun, audiences Audiences, stuck map[string]bool) (
	[]livestate.ExecutorRecord, error) {
	var untold error
	out := make([]livestate.ExecutorRecord, 0, len(runs))
	for _, run := range runs {
		status := livestate.ExecutorStatus(run.Status)
		if run.Status == sandbox.StatusResumed && run.QuestionWaits() {
			status = livestate.ExecutorAwaiting
		}
		var ending *livestate.RunEnding
		holds, waits := stuck[run.TurnID]
		if waits || (run.Ending != nil && run.Status != sandbox.StatusFinishing) {
			ending = &livestate.RunEnding{Stuck: waits, HoldsInbox: holds}
			if run.Ending != nil {
				ending.At = isoOrEmpty(run.Ending.At)
			}
		}
		if ending == nil && !status.Valid() {
			continue
		}
		started := run.Launch.StartedAt
		entry := livestate.ExecutorEntry{
			TurnID: run.TurnID, Role: run.Role, AgentHandle: run.AgentHandle,
			AgentID: run.AgentID, Harness: run.Harness, SandboxID: run.SandboxID,
			// THE MEMBER THAT TOOK THE JOB, as the launch recorded it.
			ProviderKey: run.Launch.ProviderKey, Model: run.Launch.Model,
			// The label the announcement carried, kept on the record for
			// exactly this: an entry this process never saw announced is
			// named as the one it did see would have been.
			Task:      run.Label,
			Emails:    run.EmailsHeld(),
			Status:    status,
			StartedAt: isoOrEmpty(started),
			Question:  run.Question, QuestionContext: run.QuestionContext,
			Decision: run.Decision, Questions: run.Questions, Audience: run.Audience,
			WorkItem: run.WorkItem,
			Owner:    run.Owner,
			LaunchID: run.LaunchID,
			HeldCall: heldCallOf(run.HeldCall),
		}
		// A RUNNING RUN'S QUESTION is a person's to answer only once it is put
		// and while it is unanswered (ADR-0213): one recorded on its way to a
		// park, or answered and not yet taken, waits on nobody.
		if entry.QuestionWaits = run.QuestionWaits(); entry.QuestionWaits {
			entry.AskedIn = run.QuestionJob()
		}
		if status == livestate.ExecutorRunning && !run.AwaitsHeldAnswer(run.LaunchID) {
			entry.Question, entry.QuestionContext, entry.Decision, entry.Audience = "", "", nil, ""
			entry.Questions = nil
		}
		// A reader it is put to is shown the question whatever their reach to the
		// seat that asked ([livestate.ExecutorEntry.For]).
		if entry.Question != "" {
			audience, err := audiences(run)
			if err != nil {
				untold = fmt.Errorf("observe: whom the question of run %s is for: %w", run.TurnID, err)
			}
			entry.AudienceHandles, entry.AudienceAdministrators = audience.Handles, audience.Administrators
		}
		// HELD, NOT STAMPED — the reading the pause reaper acts on and the
		// `executors` board draws, so a parked run whose pause instant
		// never reached its row still reads as held.
		if held, ok := run.HeldSince(); ok {
			entry.PausedAt = isoOrEmpty(held)
		}
		out = append(out, livestate.ExecutorRecord{Entry: entry, LaunchID: run.LaunchID, Ending: ending})
	}
	return out, untold
}

func isoOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// heldCallOf is a run's held call in the live entry's shape, nil for none.
func heldCallOf(held *sandbox.HeldCall) *livestate.HeldCall {
	if held == nil {
		return nil
	}
	return &livestate.HeldCall{
		ID: held.ID, Server: held.Server, Tool: held.Tool, Raw: held.Raw, Digest: held.Digest,
		HeldAt: isoOrEmpty(held.HeldAt),
	}
}
