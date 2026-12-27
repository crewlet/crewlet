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
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT ONE NODE LOGGED is the `node_log` question, which any node answers for any other, and a node whose
// engine is down for itself. `crewlet fleet log` is a client.

const nodeLogPath = "/fleet/log/{node}"

// reasonNoLog is a node that keeps no copy of its log, in a [queries.NotFound].
const reasonNoLog = "no_log"

// nodeLogs asks the fleet's nodes what they logged, for the registry.
type nodeLogs struct{ nodes FleetNodeControl }

func (n nodeLogs) NodeLog(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error) {
	says, err := n.nodes.Log(ctx, node, q)
	return says, nodeLogRefusal(node, err)
}

// nodeLogRefusal is err, which kept what node logged from being read, in the registry's words. The codes are an
// order's to the node ([RenderNodeRefusal]), which say the same of it here, and each of them is over soon: only a log
// that the node itself can't read stays so.
func nodeLogRefusal(node string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nodelog.ErrInvalid):
		return fmt.Errorf("%w: %w", queries.ErrBadParams, err)
	case errors.Is(err, nodelog.ErrNotKept):
		return &queries.NotFound{Reason: reasonNoLog, Detail: node + " keeps no copy of its log, because its store is in memory."}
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
		unserved = &stream.Unserved{Code: httpjson.CodeNodeLogUnread, Detail: err.Error()}
	}
	return fmt.Errorf("%w: %w", queries.ErrUnavailable, unserved)
}

// saidOf is what a refusal says and then what to do about it, for an answer with room for one of the two.
func saidOf(refusal FleetRefusal) string {
	detail, _ := refusal.Fields["detail"].(string)
	hint, _ := refusal.Fields["hint"].(string)
	return strings.TrimSpace(httpjson.Sentence(detail) + " " + httpjson.Sentence(hint))
}

// serveNodeLog answers an administrator with what this node logged.
func (b *Boot) serveNodeLog(w http.ResponseWriter, r *http.Request) {
	if _, admin := b.ownAdmin(r); !admin {
		b.refuse(w, r, true)
		return
	}
	q, err := queries.NodeLogQuery(queries.FromQuery(r.URL.Query()))
	if err == nil {
		var says nodelog.Answer
		if says, err = b.standIn.node.Log(r.Context(), q); err == nil {
			writeJSON(w, http.StatusOK, queries.NodeLog{Node: b.node, Answer: says})
			return
		}
		err = nodeLogRefusal(b.node, err)
	}
	writeQueryError(w, r, "node_log", err)
}
