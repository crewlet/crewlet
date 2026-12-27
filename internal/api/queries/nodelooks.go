package queries

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
)

// NodeLooks is what goes on inside each node of the fleet, as the node itself says it — see
// [engine.FleetNodes]. A node that can't be asked is [ErrNotFound] or [ErrUnavailable].
type NodeLooks interface {
	NodeLog(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error)
	NodePrograms(ctx context.Context, node string) (machine.Programs, error)
	NodeProfile(ctx context.Context, node string) (selfprofile.Profile, error)
}

// NodeLog is what one node logged in a window.
type NodeLog struct {
	Node string `json:"node"`
	nodelog.Answer
}

// NodePrograms is what runs on one node's machine.
type NodePrograms struct {
	Node string `json:"node"`
	machine.Programs
}

// nodePrograms answers `node_programs`: what runs on the machine of `node=`, and how much of it each program takes.
func (s Sources) nodePrograms(ctx context.Context, p Params) (any, error) {
	node, err := nodeAsked(p)
	if err != nil {
		return nil, err
	}
	says, err := s.NodeLooks.NodePrograms(ctx, node)
	if err != nil {
		return nil, err
	}
	return NodePrograms{Node: node, Programs: says}, nil
}

// NodeProfile is what one node's engine is busy with.
type NodeProfile struct {
	Node string `json:"node"`
	selfprofile.Profile
}

// nodeProfile answers `node_profile`: what the engine of `node=` is busy with, and what it waits for.
func (s Sources) nodeProfile(ctx context.Context, p Params) (any, error) {
	node, err := nodeAsked(p)
	if err != nil {
		return nil, err
	}
	says, err := s.NodeLooks.NodeProfile(ctx, node)
	if err != nil {
		return nil, err
	}
	return NodeProfile{Node: node, Profile: says}, nil
}

// nodeAsked is the node that p names.
func nodeAsked(p Params) (string, error) {
	node := strings.TrimSpace(p.String("node"))
	if node == "" {
		return "", badParams("node", node, nil)
	}
	return node, nil
}

// nodeLog answers `node_log`: what `node=` logged, as [NodeLogQuery] reads the rest.
func (s Sources) nodeLog(ctx context.Context, p Params) (any, error) {
	node, err := nodeAsked(p)
	if err != nil {
		return nil, err
	}
	q, err := NodeLogQuery(p)
	if err != nil {
		return nil, err
	}
	// THE ENGINE ASKS FOR THE ADVISOR'S MODEL, which is told of nobody (advisordeep.go), and whoever isn't known is told
	// no more than it.
	by, how := iam.From(ctx)
	q.Sentences = how != iam.Resolved || by.Kind == iam.KindEngine
	says, err := s.NodeLooks.NodeLog(ctx, node, q)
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
