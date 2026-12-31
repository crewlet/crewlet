package queries

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
)

// The fleet view's object-store block: where the company's files are kept,
// and what the collector last found (ADR-0026).
//
// Two readers (the dashboard's card, `crewlet objects status`) share one shape,
// [FleetObjects], rendered in one place, [RenderObjects]; the dashboard reads
// the golden `internal/api/testdata/objects_answer.json`.
//
// Read from the fleet's record in the coordination store, never this node, so
// every node answers alike. And only as a report on the store the files are in:
// the record outlives a move of the files, so [engine.ObjectCollection] answers
// another store's report as none, else the card shows the OLD store's audit.

// ObjectsState is which of three things the fleet's record was when the view
// read it.
type ObjectsState string

const (
	// ObjectsUnavailable is a coordination store that would not give the
	// record up. The files are where they were; this answer cannot say
	// what the collector last found.
	ObjectsUnavailable ObjectsState = "unavailable"

	// ObjectsNotYet is a fleet whose collector has not finished a pass on
	// the store the files are in — a new fleet, one with no data node
	// running the duty, or one whose files moved to another store since the
	// collector last reported.
	ObjectsNotYet ObjectsState = "not_yet"

	// ObjectsReported is a record read and rendered: every
	// [ReportedObjects] field is present.
	ObjectsReported ObjectsState = "reported"
)

// ObjectsStates is every state this build renders, in the order the
// dashboard's copy lists them.
func ObjectsStates() []ObjectsState {
	return []ObjectsState{ObjectsUnavailable, ObjectsNotYet, ObjectsReported}
}

// Valid reports whether s is a state this build renders.
func (s ObjectsState) Valid() bool { return slices.Contains(ObjectsStates(), s) }

// FleetObjects is the fleet view's object-store block.
type FleetObjects struct {
	State ObjectsState `json:"state"`
	*ReportedObjects
}

// ReportedObjects is what the collector's last record says.
type ReportedObjects struct {
	// Backend names the store the files are in, as the fleet recorded it:
	// `nats`, or `s3:<endpoint>/<bucket>/<prefix>`.
	Backend string `json:"backend"`

	// Node is the data node that ran the passes below.
	Node string `json:"node"`

	// Collect is the last collection, absent before one has ended; Audit
	// the last audit, absent before one has ended.
	Collect *ObjectCollect `json:"collect,omitempty"`
	Audit   *ObjectAudit   `json:"audit,omitempty"`
}

// ObjectCollect is one collection pass, rendered.
type ObjectCollect struct {
	At         time.Time `json:"at"`
	Completed  bool      `json:"completed"`
	Listed     int       `json:"listed"`
	Aged       int       `json:"aged"`
	Deleted    int       `json:"deleted"`
	Referenced int       `json:"referenced"`

	// Kept is how many objects that no row names it left there for the sake
	// of Held, another company's collector, which is absent where none is.
	Kept int          `json:"kept"`
	Held *ObjectsHeld `json:"held,omitempty"`

	Abandoned  int    `json:"abandoned"`
	Skipped    string `json:"skipped,omitempty"`
	SweepError string `json:"sweep_error,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ObjectsHeld is another company's collector that works in the same place, for
// whose files' sake this company's deletes nothing there, rendered.
type ObjectsHeld struct {
	Left   time.Time `json:"left"`
	Until  time.Time `json:"until"`
	Beside bool      `json:"beside"`
}

// ObjectAudit is the last audit attempt, rendered, and what the last audit to
// run to its end found.
type ObjectAudit struct {
	At         time.Time       `json:"at"`
	Completed  bool            `json:"completed"`
	Referenced int             `json:"referenced"`
	Missing    int             `json:"missing"`
	Damaged    int             `json:"damaged"`
	Unanswered int             `json:"unanswered"`
	Error      string          `json:"error,omitempty"`
	Found      *ObjectFindings `json:"found,omitempty"`
}

// ObjectFindings is what an audit that ran to its end found.
type ObjectFindings struct {
	At           time.Time           `json:"at"`
	Completed    bool                `json:"completed"`
	Referenced   int                 `json:"referenced"`
	Missing      int                 `json:"missing"`
	Damaged      int                 `json:"damaged"`
	Unanswered   int                 `json:"unanswered"`
	MissingFiles []ObjectMissingFile `json:"missing_files,omitempty"`
}

// ObjectMissingFile is one file whose bytes the store cannot give back, and
// what the audit found of it.
type ObjectMissingFile struct {
	Object  objstore.Key    `json:"object"`
	NamedBy string          `json:"named_by"`
	Finding collect.Finding `json:"finding"`
}

// RenderObjects is the one rendering of the collector's record.
func RenderObjects(r engine.CollectionReport) FleetObjects {
	out := &ReportedObjects{Backend: r.Backend, Node: r.Node}
	if c := r.Status.Collect; !c.At.IsZero() {
		out.Collect = &ObjectCollect{
			At: c.At, Completed: c.Completed, Listed: c.Listed, Aged: c.Aged,
			Deleted: c.Deleted, Referenced: c.Referenced, Kept: c.Kept, Abandoned: c.Abandoned,
			Skipped: c.Skipped, SweepError: c.SweepError,
			Error: c.Error,
		}
		if h := c.Held; h != nil {
			out.Collect.Held = &ObjectsHeld{Left: h.Left, Until: h.Until, Beside: h.Beside}
		}
	}
	if a := r.Status.Audit; !a.At.IsZero() {
		out.Audit = &ObjectAudit{
			At: a.At, Completed: a.Completed, Referenced: a.Referenced,
			Missing: a.Missing, Damaged: a.Damaged, Unanswered: a.Unanswered, Error: a.Error,
		}
		if f := a.Found; f != nil {
			found := &ObjectFindings{At: f.At, Completed: f.Completed, Referenced: f.Referenced,
				Missing: f.Missing, Damaged: f.Damaged, Unanswered: f.Unanswered}
			for _, m := range f.MissingFiles {
				found.MissingFiles = append(found.MissingFiles,
					ObjectMissingFile{Object: m.Object, NamedBy: m.NamedBy, Finding: m.Finding})
			}
			out.Audit.Found = found
		}
	}
	return FleetObjects{State: ObjectsReported, ReportedObjects: out}
}

// ObjectsReader is the collector's last report on the object store this node
// agreed with the fleet at boot — [engine.Backends.ObjectCollection] — and
// false when the fleet holds none, a report of another store included.
type ObjectsReader interface {
	ObjectCollection(ctx context.Context) (engine.CollectionReport, bool, error)
}

// objects is the fleet's object store as the fleet view shows it.
//
// THREE STATES NAMED APART, never folded into an empty report: a record the
// store would not give up, a fleet whose collector has not reported on this
// store yet, and a report — because each sends an operator somewhere
// different.
func (s Sources) objects(ctx context.Context) FleetObjects {
	r, found, err := s.Objects.ObjectCollection(ctx)
	switch {
	case err != nil:
		log.Log(ctx, logging.UnreadLevel(ctx), "fleet_objects_unavailable", "error", err)
		return FleetObjects{State: ObjectsUnavailable}
	case !found:
		return FleetObjects{State: ObjectsNotYet}
	}
	return RenderObjects(r)
}
