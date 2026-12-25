package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// EngineFailed is a node's engine that can't run, beside [StatusEngineFailed]: how many
// have failed in a row, since when, and when the next is started. NEVER WHY: /health is
// anybody's, and an error names files, addresses and what a document holds.
type EngineFailed struct {
	Tries   int       `json:"tries"`
	Since   time.Time `json:"since"`
	NextTry time.Time `json:"next_try"`
}

// FailedNode is the node whose engine can't run, as its own address has it do what an
// administrator orders: see [engine.FailedNode].
type FailedNode interface {
	Order(ctx context.Context, order engine.NodeOrder) (engine.AwayNode, error)
	// RestartAsked is closed once it was told to restart, whoever told it.
	RestartAsked() <-chan struct{}
}

// failedEngine is the engine a [Boot] stands in for.
type failedEngine struct {
	EngineFailed
	// version is the release that failed, not this process's own, which may be the one
	// before it.
	version string
	// why is its error, told to whoever admin says is an administrator. That one may have the
	// next engine started as well, which node does.
	why   string
	admin func(*http.Request) (iam.Principal, bool)
	node  FailedNode
}

// NewStandIn is the boot surface of node, whose engine can't run, until the next is started
// (ADR-3451): failed is the last that did.
func NewStandIn(bootstrap *config.Bootstrap, nodeID string, failed engineparent.Waiting, node FailedNode) (*Boot, error) {
	return newBoot(bootstrap, nodeID, &failedEngine{
		EngineFailed: EngineFailed{Tries: failed.Tries, Since: failed.Since.UTC(), NextTry: failed.Next.UTC()},
		version:      cmp.Or(failed.Version, version.String()),
		why:          failed.Error,
		admin:        auth.NodeAdmin(bootstrap),
		node:         node,
	})
}

// failing is the engine this stands in for, nil on a node whose engine starts: one that was
// told to restart is starting, and what the last engine failed at may be over.
func (b *Boot) failing() *failedEngine {
	if b.failed == nil {
		return nil
	}
	select {
	case <-b.failed.node.RestartAsked():
		return nil
	default:
		return b.failed
	}
}

// mountOrders has the node take the orders of [App.mountFleetNodes] for itself.
func (b *Boot) mountOrders(mux *http.ServeMux) {
	for _, op := range engine.NodeOps {
		mux.HandleFunc("POST "+fleetNodePath(op)+"{node}",
			func(w http.ResponseWriter, r *http.Request) { b.serveNodeOrder(w, r, op) })
	}
}

// serveNodeOrder answers an administrator who tells this node what to do. IT PASSES ON NO ORDER
// TO ANOTHER, which takes an engine, and says no more to anybody else than every other route.
func (b *Boot) serveNodeOrder(w http.ResponseWriter, r *http.Request, op engine.NodeOp) {
	failed := b.failing()
	if failed == nil || b.stopping.Load() || r.PathValue("node") != b.node {
		b.refuse(w, r)
		return
	}
	caller, admin := failed.admin(r)
	if !admin {
		b.refuse(w, r)
		return
	}
	node, order, ok := nodeOrdered(w, r, op)
	if !ok {
		return
	}
	order.By = iam.ActorFor(caller)
	// WithoutCancel, as [App.serveNodeOrder] has it.
	says, err := failed.node.Order(context.WithoutCancel(r.Context()), order)
	answerNodeOrder(w, r, node, order, says, err)
}

// retryAfter is what is left until the next engine starts.
func (e *failedEngine) retryAfter() time.Duration { return max(time.Until(e.NextTry), time.Second) }

// refusal is what an answer to r, made of node, says of it.
func (e *failedEngine) refusal(node string, r *http.Request) httpjson.Detail {
	why := "why the engine failed is in this node's log, and in this answer to a token of the node's own " +
		"(api.auth.tokens) that holds admin"
	if _, admin := e.admin(r); admin {
		why = e.why
	}
	return httpjson.Detail{
		"detail": why,
		"hint": fmt.Sprintf("the engine has failed %s since %s. It is started again at %s, or at once when an "+
			"administrator restarts the node (`crewlet fleet restart %s`)", words.Count(e.Tries, "time", "times"),
			e.Since.Format(time.RFC3339), e.NextTry.Format(time.RFC3339), node),
		"failed": e.EngineFailed,
	}
}

// page is what a person who opens the dashboard is told of it.
func (e *failedEngine) page() []string {
	return []string{"Its engine has failed " + words.Count(e.Tries, "time", "times") + ". The next try is in " +
		spoken(time.Until(e.NextTry)) + ", and this page opens by itself once one works.",
		"The server's log says why."}
}

// pageAsks is how long that page waits before it asks again: never into the moment the
// next engine takes the listener over, since a browser that finds nobody there gives up.
func (e *failedEngine) pageAsks() time.Duration {
	if left := max(time.Until(e.NextTry), 0); left <= BootRetryAfter {
		return left + BootRetryAfter
	}
	return BootRetryAfter
}
