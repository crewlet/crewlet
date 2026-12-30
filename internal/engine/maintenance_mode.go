package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A node in maintenance mode starts every broker and no publisher: the exclusion is
// structural, not observed. It keeps its presence lease and serves what it holds, and
// withholds seats ([Engine.seatsAdmitted]), writers ([Engine.writeSide]), the object
// collector and the move of the files ([Engine.startNativeCollector]) and every
// appending read ([statelog.RefuseMaintenance]).

// ErrNotPublishing is an operator gesture that appends a record to a state log
// (an eviction, a readmission, a reanchor) asked of a node in a mode that
// publishes nothing. It wraps a sentence naming the mode and the gesture.
//
// Refused for a linearizable read's reason ([statelog.RefuseMaintenance]): the
// mode holds the logs still, whoever asks.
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
		"this node runs in %s mode, which adds nothing. Run it on a node in normal "+
		"mode, or here once this one is (`crewlet run` without -mode)", gesture, mode),
		Err: ErrNotPublishing}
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
// check per surface is a list, and the surface it forgets publishes in a mode
// that doesn't.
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
