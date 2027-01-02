package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GateWriter publishes this log's node gates: a node's eviction and its readmission. Its
// own type beside [Book], since a gate names a machine and needs no key: the node gate
// writes every identity-claiming log at once, also where no email was ever sent.
type GateWriter struct {
	publisher *statelog.Publisher
	now       func() time.Time
}

// NewGateWriter builds the node gate's writer over the domain's publisher.
func NewGateWriter(publisher *statelog.Publisher) (*GateWriter, error) {
	if publisher == nil {
		return nil, errors.New("emaildomain: a gate writer needs the log's write authority")
	}
	return &GateWriter{publisher: publisher, now: func() time.Time { return time.Now().UTC() }}, nil
}

// EvictNode installs the gate that drops a node's records on this log, AS the actor who
// ran the gesture, under the operation id the engine's node gate derived. Unjudged here:
// the node gate asks once, before the first log is written, whether the node may be
// evicted.
func (w *GateWriter) EvictNode(ctx context.Context, by iam.Actor, opID, node string, past ...statelog.Position) (statelog.Result, error) {
	return w.gateNode(ctx, by, opID, node, false, past)
}

// ReadmitNode is the eviction's INVERSE COMMIT rather than a delete.
func (w *GateWriter) ReadmitNode(ctx context.Context, by iam.Actor, opID, node string, past ...statelog.Position) (statelog.Result, error) {
	return w.gateNode(ctx, by, opID, node, true, past)
}

// gateNode publishes one eviction record on the node's own subject. A retry is answered by
// the framework from this node's ledger, judged by whether the record its operation landed
// is still in force ([statelog.GateStanding]).
func (w *GateWriter) gateNode(ctx context.Context, by iam.Actor, opID, node string,
	readmit bool, past []statelog.Position) (statelog.Result, error) {

	switch {
	case node == "":
		return statelog.Result{}, invalid("an eviction names no node")
	case opID == "":
		return statelog.Result{}, invalid("the eviction of %s has no operation id: a retry "+
			"under a fresh one would write the gate twice", node)
	case strings.TrimSpace(by.Name) == "" || !by.Kind.Valid():
		return statelog.Result{}, invalid("an eviction names who ran it")
	}
	subject := EvictionSubject(node)
	at := w.now()
	return publish(ctx, w.publisher, statelog.Request{
		Subject: subject.framework(), Scope: subject.scope(), OpID: opID,
		Pattern: statelog.PatternArbitrated, NodeGate: true, Past: past,
		Standing: func(tx *sql.Tx, held statelog.Position) error {
			row, found, err := evictionOf(ctx, tx, node)
			if err != nil {
				return err
			}
			return statelog.GateStanding(opID, node, readmit, held, row, found)
		},
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return stamped(stamp, by, subject, OpEviction, opID, Eviction{
				NodeID: node, EvictedBy: by.Name, EvictedAt: at,
				Readmitted: readmit, Stands: stamp.Stands(readmit), Past: stamp.Past(),
			})
		},
	})
}
