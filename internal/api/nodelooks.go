package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT GOES ON INSIDE A NODE any node answers for any other (ADR-3876), and a node whose engine is down for
// itself: `node_log` is what it logged, and `node_programs` what runs on its machine. What an engine is busy with,
// `node_profile`, only one that runs can say. `crewlet fleet log`, `programs` and `profile` are clients.

const (
	nodeLogPath      = "/fleet/log/{node}"
	nodeProgramsPath = "/fleet/programs/{node}"
	nodeProfilePath  = "/fleet/profile/{node}"
)

// Why a node has no answer, in a [queries.NotFound]: it keeps no copy of its log, or runs no engine.
const (
	reasonNoLog    = "no_log"
	reasonNoEngine = "no_engine"
)

// nodeLooks asks the fleet's nodes, for the registry.
type nodeLooks struct{ nodes FleetNodeControl }

func (n nodeLooks) NodeLog(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error) {
	says, err := n.nodes.Log(ctx, node, q)
	return says, nodeUnread(node, err)
}

func (n nodeLooks) NodePrograms(ctx context.Context, node string) (machine.Programs, error) {
	says, err := n.nodes.Programs(ctx, node)
	return says, nodeUnread(node, err)
}

func (n nodeLooks) NodeProfile(ctx context.Context, node string) (selfprofile.Profile, error) {
	says, err := n.nodes.Profile(ctx, node)
	return says, nodeUnread(node, err)
}

// nodeUnread is err, which kept what was asked of node from being answered, in the registry's words. The codes are an
// order's to the node ([RenderNodeRefusal]), which say the same of it here, and each of them is over soon: only what
// the node itself can't read stays so.
func nodeUnread(node string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nodelog.ErrInvalid):
		return fmt.Errorf("%w: %w", queries.ErrBadParams, err)
	case errors.Is(err, nodelog.ErrNotKept):
		return &queries.NotFound{Reason: reasonNoLog, Detail: node + " keeps no copy of its log, because its store is in memory."}
	case errors.Is(err, engine.ErrNoEngine):
		return &queries.NotFound{Reason: reasonNoEngine, Detail: node + "'s engine isn't running, so it is busy with nothing. " +
			"What it logged says why."}
	}
	refusal, known := renderNodeUnasked(node, err)
	unserved := &stream.Unserved{Code: refusal.Code, Detail: saidOf(refusal), RetryAfter: statelog.ElectionRetryHint}
	switch {
	case known && refusal.Status == http.StatusNotFound:
		return &queries.NotFound{Reason: string(refusal.Code), Detail: unserved.Detail}
	case !known:
		// A wait that ran out has the registry's own words.
		if classed := queries.ClassifyFailure(err); errors.Is(classed, queries.ErrUnavailable) {
			return classed
		}
		unserved = &stream.Unserved{Code: httpjson.CodeNodeUnread, Detail: err.Error()}
	}
	return fmt.Errorf("%w: %w", queries.ErrUnavailable, unserved)
}

// saidOf is what a refusal says and then what to do about it, for an answer with room for one of the two.
func saidOf(refusal FleetRefusal) string {
	detail, _ := refusal.Fields["detail"].(string)
	hint, _ := refusal.Fields["hint"].(string)
	return strings.TrimSpace(httpjson.Sentence(detail) + " " + httpjson.Sentence(hint))
}

// serveNodeLook answers an administrator with what this node says to the question what, by its own answer to it.
func (b *Boot) serveNodeLook(w http.ResponseWriter, r *http.Request, what string,
	answer func(ctx context.Context, p queries.Params) (any, error)) {

	if _, admin := b.ownAdmin(r); !admin {
		b.refuse(w, r, true)
		return
	}
	says, err := answer(r.Context(), queries.FromQuery(r.URL.Query()))
	if err != nil {
		writeQueryError(w, r, what, err)
		return
	}
	writeJSON(w, http.StatusOK, says)
}

// ownLog is what this node logged, as p asks for it.
func (b *Boot) ownLog(ctx context.Context, p queries.Params) (any, error) {
	q, err := queries.NodeLogQuery(p)
	if err != nil {
		return nil, err
	}
	says, err := b.standIn.node.Log(ctx, q)
	if err != nil {
		return nil, nodeUnread(b.node, err)
	}
	return queries.NodeLog{Node: b.node, Answer: says}, nil
}

// ownPrograms is what runs on this node's machine.
func (b *Boot) ownPrograms(ctx context.Context, _ queries.Params) (any, error) {
	says, err := b.standIn.node.Programs(ctx)
	if err != nil {
		return nil, nodeUnread(b.node, err)
	}
	return queries.NodePrograms{Node: b.node, Programs: says}, nil
}
