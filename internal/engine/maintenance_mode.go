package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A node in maintenance mode starts every broker and no publisher, so that the
// company's files can be moved to another store with nothing adding to them
// (objectsmigrate.go): the exclusion is structural, not observed. This file owns
// what tells the move who may still publish: a node in normal mode writes its
// admission before the first publisher starts ([Engine.admit]) and withdraws it
// once the last has ended ([Engine.withdraw]), and one in maintenance mode
// withdraws that of a process before it that ended ([Engine.supersede]). It
// keeps its presence lease, and withholds seats ([Engine.seatsAdmitted]),
// writers ([Engine.writers]), the object collector
// ([Engine.startNativeCollector]) and every appending read
// ([statelog.RefuseMaintenance]).

// ErrNotPublishing is an operator gesture that appends a record to a state log
// (an eviction, a readmission, a reanchor) asked of a node in a mode that
// publishes nothing. It wraps a sentence naming the mode and the gesture.
//
// Refused for a linearizable read's reason ([statelog.RefuseMaintenance]): the
// mode holds the logs still while the company's files are moved, whoever asks.
var ErrNotPublishing = errors.New("engine: this node publishes nothing in its mode")

// appends refuses gesture, naming the mode and the way back, unless this
// node's mode publishes.
func (s *stateLog) appends(gesture string) error {
	if s.mode.Publishes() {
		return nil
	}
	return NotPublishing(gesture, s.mode)
}

// NotPublishing is [ErrNotPublishing] for gesture asked of a node in mode, told
// to the operator who asked ([statelog.Told]): what the mode refuses and the
// way back.
func NotPublishing(gesture string, mode statelog.MaintenanceMode) error {
	return &statelog.Telling{Say: fmt.Sprintf("%s adds a record to the logs, and "+
		"this node runs in %s mode, which adds nothing while the company's files "+
		"are moved to another store. Run it once the fleet is back in normal mode "+
		"(`crewlet run` without -mode)", gesture, mode), Err: ErrNotPublishing}
}

// handshake is a boot's half of it, run before any publisher starts: in normal
// mode this process admits itself ([Engine.admit]), and in maintenance mode it
// withdraws its previous process's admission ([Engine.supersede]). The boot's one
// call, so no maintenance boot can skip that.
func (e *Engine) handshake(ctx context.Context) error {
	// A boot in service reads nothing for a rare key: a data node's own admission
	// replaces it, and a node without data looks once it has booted.
	e.leftAdmission = !e.profile.HoldsData()
	if !e.Mode().Publishes() {
		e.leftAdmission = e.supersede(ctx)
	}
	return e.admit(ctx)
}

// supersede withdraws the admission that another process of this node left: a
// crash never ran [Engine.withdraw], and an admission has no age. Only once neither
// the node's presence nor the record of the nodes away says that this process runs
// ([whereabouts.lives]). It reports whether one may be left.
//
// ONLY A LATER PROCESS OF THE SAME NODE DOES THIS: nobody else can tell which of
// the two is the later. Being later is no proof that the one before ended, since a
// second process under a live node's id boots the same way, so what a boot leaves
// is looked at again ([Engine.goOnSuperseding]). Conditional on the process read,
// never a newer claim. One that can't be read or withdrawn stands in the move's way
// by name.
func (e *Engine) supersede(ctx context.Context) (left bool) {
	if e.backends == nil || e.backends.Fleet == nil {
		return false
	}
	held, found, err := heldAdmission(ctx, e.backends.Fleet, e.id)
	if err == nil && (!found || held.Incarnation == e.incarnation) {
		return false
	}
	var at whereabouts
	if err == nil {
		at, err = e.whereIs(ctx, e.id)
	}
	if err == nil && at.lives(held.Incarnation) {
		log.WarnContext(ctx, "admission_not_superseded", "node", e.id,
			"previous", held.Incarnation, "mode", e.Mode(),
			"detail", "the process this node's admission names may still be running "+
				"and publishing, so the admission stays, and the company's files aren't "+
				"moved for good while it does; this process looks again, and withdraws it "+
				"once that one is gone")
		return true
	}
	if err == nil {
		err = e.backends.Fleet.ForgetAdmission(ctx, e.id, held.Incarnation)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "admission_not_superseded", "node", e.id,
				"previous", held.Incarnation, "err", err,
				"detail", "an admission a previous process of this node left may "+
					"still stand, and the company's files aren't moved for good while it "+
					"does; this process looks again")
		}
		return true
	}
	log.InfoContext(ctx, "admission_superseded", "node", e.id,
		"previous", held.Incarnation, "admitted_at", held.At, "mode", e.Mode(),
		"detail", "a previous process of this node ended without withdrawing "+
			"its admission; this process withdraws it, so it no longer stands in "+
			"the way of moving the company's files")
	return false
}

// goOnSuperseding looks again for the admission that this node's boot may have left,
// until none is. As often as a lease is renewed: that of a process that crashed stands
// for the rest of its term.
func (e *Engine) goOnSuperseding(ctx context.Context) {
	if e.leftAdmission {
		e.superseding = startRetry(ctx, e.LeaseTTL()/3, e.supersede)
	}
}

// stopSuperseding ends that.
func (e *Engine) stopSuperseding() {
	if e.superseding != nil {
		e.superseding.stop()
	}
}

// heldAdmission is the admission a node holds, or none. Unreadable is an
// error and never an absence: a key nobody could read may be a publisher's.
func heldAdmission(ctx context.Context, fleet coord.AdmissionRecords, node string) (
	coord.Admission, bool, error) {

	admissions, err := fleet.Admissions(ctx)
	if err != nil {
		return coord.Admission{}, false, err
	}
	for _, a := range admissions {
		if a.NodeID == node {
			return a, true, nil
		}
	}
	return coord.Admission{}, false, nil
}

// admit writes this node's admission, before any publisher starts: whoever moves
// the company's files goes by those that stand ([Engine.stillStoring]).
func (e *Engine) admit(ctx context.Context) error {
	if e.backends == nil || e.backends.Fleet == nil || e.mode != statelog.ModeNormal {
		return nil
	}
	if !e.profile.HoldsData() {
		// No state-log publisher to admit: its seats write through a data
		// node admitted in its own right, and an admission here would be
		// waited on for ever.
		return nil
	}
	admission := coord.Admission{
		NodeID: e.id, Incarnation: e.incarnation, At: time.Now().UTC(),
	}
	if err := e.backends.Fleet.PutAdmission(ctx, admission); err != nil {
		// Refused: an unwritten admission is a publisher that nobody can see.
		return fmt.Errorf("engine: record this node's admission before starting "+
			"publishers: without it the company's files could be moved to another "+
			"store while this node still adds to them: %w", err)
	}
	return nil
}

// withdraw removes this node's admission, conditional on this incarnation so a
// late call never removes a replacement's. On an orderly stop it runs after
// publishers drain, never before: the key says this process may be publishing.
//
// It has a share of its own ([Engine.admissionShare]), not a step of the
// stop's allowance ([seat.StopBudget]): every step there falls back to a lease
// lapsing, and an admission has no TTL (an expiring one would hide a
// publisher), so a missed one stays until a restart under the same id, which
// `admission_not_withdrawn` tells the operator.
func (e *Engine) withdraw(ctx context.Context) error {
	if e.backends == nil || e.backends.Fleet == nil || e.mode != statelog.ModeNormal {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.admissionShare())
	defer cancel()
	return e.backends.Fleet.ForgetAdmission(ctx, e.id, e.incarnation)
}

// admissionShare is the part of a stop's coordination time reserved for
// [Engine.withdraw]: a third of the stop's allowance ([seat.StopAllowance]) of
// this node's lease TTL, five seconds at the shipped 45 s; the steps on the
// allowance get the other two thirds ([Engine.stopping]). Carved out of the
// allowance, not added beside it, so a stop against a silent store still
// spends one allowance in total. A third because the withdrawal is two round
// trips (a leader read and a conditional purge), and five seconds is what the
// JetStream client gives a request with no deadline of its own.
func (e *Engine) admissionShare() time.Duration {
	return seat.StopAllowance(e.LeaseTTL()) / 3
}

// seatsAdmitted is the seat host's claim gate: whether this node may take on a
// new seat now. Never in a mode that does not publish: a seat is the first
// publisher there is, and the host runs in every mode to renew presence, so
// the claim gate is where the mode is enforced. Otherwise it is hydration
// ([Engine.StateLogHydrated]): a node whose copy is behind claims nothing new.
func (e *Engine) seatsAdmitted(ctx context.Context) bool {
	return e.mode.Publishes() && e.StateLogHydrated(ctx)
}

// writeSides are this node's own write authorities over the estate, one per
// domain a surface writes: Worklet's writer, Doclet's and Chatlet's stores,
// and Gitlet's committer (pushes), change writer (changes' conversations),
// checks writer, marks (a person's code notices) and store (the repositories'
// reconcile and retention). A nil one is a domain this node does not write.
type writeSides struct {
	tracker   *worklet.Writer
	pages     *doclet.Store
	chat      *chatlet.Store
	committer *gitlet.Committer
	changes   *gitlet.ChangeWriter
	checks    *gitlet.ChecksWriter
	marks     *gitlet.Marks
	code      *gitlet.Store
}

// writeSide is this node's own write authorities, each nil where the runtime
// does not run that domain natively, and all nil in a mode that does not
// publish.
//
// The one gate for every write this node's copy makes (a seat's tools, the
// operator's MCP, the purge route, the applies, the chat prune, Gitlet's
// committer deciding a peer's push, the estate server writing for a peer) and,
// through [Engine.writers], for the router's writer: for [New]'s reason, a
// check per surface is a list, and the surface it forgets publishes during a
// move.
func (e *Engine) writeSide() writeSides {
	n := e.native.Load()
	if n == nil || !e.mode.Publishes() {
		return writeSides{}
	}
	return writeSides{tracker: n.writer, pages: n.pages, chat: n.chat,
		committer: n.committer, changes: n.changeWriter, checks: n.checksWriter,
		marks: n.marks, code: n.codeStore}
}

// Mode is what this node started for.
func (e *Engine) Mode() statelog.MaintenanceMode {
	if e.mode == "" {
		return statelog.ModeNormal
	}
	return e.mode
}
