package statelog

import (
	"fmt"
	"time"
)

// Rewind is a log that ends below rows the fleet holds, as after a broker
// restored from an older copy: the applier runs on with nothing to apply, so it
// is no [Halt], and what this node refuses over it lasts until somebody chooses
// which history the fleet keeps.
type Rewind struct {
	// Self is this node, and Node the one whose rows reach furthest of those it
	// knows: itself or a peer.
	Self, Node string

	// At is Node's checkpoint, Last the log's end when it was last read.
	At   Position
	Last uint64

	// Diverged is Node reporting that the log holds another record at At, which
	// it does once something wrote past the restore.
	Diverged bool

	// Ahead is this node's own rows being past the end, so it refuses reads and
	// writes alike; false is a peer's alone, over which it refuses writes.
	Ahead bool

	// For is how long this node has refused over it.
	For time.Duration
}

// Rewound is the log's end below rows the fleet holds as of now: this node's own
// ([Runner.ObserveEnd]), or a peer's ([Runner.ObserveTruncation]). False while
// another verdict stands on this node's rows, which has its own alarm or its own
// repair ([Runner.Halted]).
//
// The one that reaches FURTHEST is named, since re-anchoring any other gives up
// the records only it holds.
func (r *Runner) Rewound(now time.Time) (Rewind, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreign != nil || r.passed != nil || r.diverged != nil || r.stopped != nil ||
		r.ahead == nil && r.truncated == nil {
		return Rewind{}, false
	}
	at := r.cursor
	at.Stream = r.spec.Name
	out := Rewind{Self: r.nodeID, Node: r.nodeID}
	since := now
	if r.ahead != nil {
		out.Ahead, out.Last, since = true, r.ahead.last, r.ahead.since
		at.Seq = r.ahead.at.Seq
	}
	if t := r.truncated; t != nil {
		if !out.Ahead || t.Seq > at.Seq {
			out.Node, out.Last, out.Diverged = t.Peer, t.Last, t.Diverged
			at.Seq = t.Seq
		}
		if t.since.Before(since) {
			since = t.since
		}
	}
	out.At, out.For = at, now.Sub(since)
	return out, true
}

// said is the rewind as the alarm says it on its log's line: that nothing was
// deleted, what the log lacks, what this node refuses, and what ends it.
func (w Rewind) said() string {
	whose := "node " + w.Node
	if w.Node == w.Self {
		whose = "this node"
		if w.Self != "" {
			whose += ", " + w.Self + ","
		}
	}
	lacks := fmt.Sprintf("the log %s ends at %d and %s has rows up to %d", w.At.Stream, w.Last, whose, w.At.Seq)
	if w.Diverged {
		lacks = fmt.Sprintf("the log %s holds another record at %d than %s applied there", w.At.Stream,
			w.At.Seq, whose)
	}
	refuses := "This node refuses to write to it"
	if w.Ahead {
		refuses = "This node answers nothing from its copy of it"
	}
	return fmt.Sprintf("no node's rows were deleted, but %s, as after a broker restored from an older copy. "+
		"%s. To keep those rows, run `crewlet retention reanchor -stream %s` on the node that has them, "+
		"before anything else writes to the log", lacks, refuses, w.At.Stream)
}
