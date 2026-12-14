package observe

import (
	"context"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/store"
)

// TurnSink is where a turn reconcile lands. Satisfied by api/stream.Service,
// which pushes the seats the reconcile moved.
type TurnSink interface {
	ReconcileTurns(turns []store.Turn)
}

// TurnReconciler reads each agent seat's newest turns back over the live
// projection's turn panel every [livestate.ReconcileInterval], as
// [SandboxReconciler] does the runs panel.
//
// The stream resumes where it stopped, so it loses an event only when the
// broker no longer holds it or the stream was replaced, and then the seeds are
// read again; but a turn's end can reach the store after that read (a node
// without `data` hands its events over in batches), and nothing would read it
// again. This does, so such an end is drawn within one interval. See
// [livestate.LiveState.ReconcileTurns] for why a read never puts a turn back.
type TurnReconciler struct {
	history      FleetHistory
	organization func() *org.Organization
	sink         TurnSink
	loop         periodic
}

// NewTurnReconciler builds a reconciler, or nil for a node with no fleet
// history or no projection, which a nil reconciler's methods treat as nothing
// to do. The org is asked at every read, as [HistorySeed] asks it.
func NewTurnReconciler(history FleetHistory, organization func() *org.Organization, sink TurnSink) *TurnReconciler {
	if history == nil || organization == nil || sink == nil {
		return nil
	}
	return &TurnReconciler{history: history, organization: organization, sink: sink,
		loop: periodic{interval: livestate.ReconcileInterval}}
}

// Reconcile reads every agent seat's newest turns once and lands them. A seat
// whose read failed is left as it is and its error returned: every seat read
// still lands, since a seat missing from the read says nothing of its turns.
func (r *TurnReconciler) Reconcile(ctx context.Context) error {
	if r == nil {
		return nil
	}
	floorAt, at := r.history.AskedAt()
	turns, _, asked, err := seedTurns(ctx, r.history, agentSeats(r.organization()), floorAt, at)
	if asked {
		r.sink.ReconcileTurns(turns)
	}
	return err
}

// Start runs the reconcile every interval until Stop, the first one interval
// from now: the boot seed read the turns just before.
func (r *TurnReconciler) Start(ctx context.Context) {
	if r == nil {
		return
	}
	// WARN, and try again next interval: a failed read leaves the panel as the
	// events drew it, and the next read repairs it.
	r.loop.start(ctx, r.Reconcile, func(ctx context.Context, err error) {
		log.WarnContext(ctx, "turn_panel_not_reconciled", "error", err,
			"hint", "the seats' turns show what the events said; "+
				"the turn record is read again next interval")
	})
}

// Stop ends the loop and waits for it.
func (r *TurnReconciler) Stop() {
	if r == nil {
		return
	}
	r.loop.stop()
}
