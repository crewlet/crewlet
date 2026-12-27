package queries

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodelog"
)

// NodeLogs is what each node of the fleet logged, by the copy each keeps itself — see
// [engine.FleetNodes.Log]. A node that can't be asked is [ErrNotFound] or [ErrUnavailable].
type NodeLogs interface {
	NodeLog(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error)
}

// NodeLog is what one node logged in a window.
type NodeLog struct {
	Node string `json:"node"`
	nodelog.Answer
}

// nodeLog answers `node_log`: what `node=` logged, as [NodeLogQuery] reads the rest.
func (s Sources) nodeLog(ctx context.Context, p Params) (any, error) {
	node := strings.TrimSpace(p.String("node"))
	if node == "" {
		return nil, badParams("node", node, nil)
	}
	q, err := NodeLogQuery(p)
	if err != nil {
		return nil, err
	}
	// THE ENGINE ASKS FOR THE ADVISOR'S MODEL, which is told of nobody (advisordeep.go), and whoever isn't known is told
	// no more than it.
	by, how := iam.From(ctx)
	q.Sentences = how != iam.Resolved || by.Kind == iam.KindEngine
	says, err := s.NodeLogs.NodeLog(ctx, node, q)
	if err != nil {
		return nil, err
	}
	return NodeLog{Node: node, Answer: says}, nil
}

// NodeLogQuery is what p asks of a node's log: the lines from `since=` until `until=`, the last hour by default,
// that are at least at `level=` and hold every word of `q=`, the newest `limit=` of them. Exported for the surface
// of a node whose engine is down, which has no registry.
func NodeLogQuery(p Params) (nodelog.Query, error) {
	q := nodelog.Query{Words: p.String("q")}
	if raw := p.String("level"); raw != "" {
		if q.Level = logging.Level(raw); !slices.Contains(nodelog.Levels, q.Level) {
			return q, badParams("level", raw, names(nodelog.Levels))
		}
	}
	var err error
	if q.Since, err = instantParam(p, "since"); err != nil {
		return q, err
	}
	if q.Until, err = instantParam(p, "until"); err != nil {
		return q, err
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return q, fmt.Errorf("%w: since (%s) must be before until (%s)", ErrBadParams, p.String("since"), p.String("until"))
	}
	if p.Has("limit") {
		n, whole := p.WholeInt("limit")
		if !whole || n < 1 || n > nodelog.MaxLines {
			return q, badParams("limit", p.String("limit"), []string{"a whole number from 1 to " + strconv.Itoa(nodelog.MaxLines)})
		}
		q.Limit = int(n)
	}
	return q, nil
}
