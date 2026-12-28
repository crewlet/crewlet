package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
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

// EngineStopped is a node's engine that somebody stopped, beside [StatusEngineStopped]: since
// when. NEVER WHO, for the same reason.
type EngineStopped struct {
	Since time.Time `json:"since"`
}

// DownNode is the node whose engine is down, as its own address has it do what an
// administrator orders: see [engine.DownNode].
type DownNode interface {
	Order(ctx context.Context, order engine.NodeOrder) (engine.AwayNode, error)
	// Settings is what the node's settings file says, and Change has the node change that.
	Settings(ctx context.Context) (engine.NodeSettings, error)
	Change(ctx context.Context, change engine.SettingsChange) (engine.SettingsChanged, error)
	// Log is what the node logged.
	Log(ctx context.Context, q nodelog.Query) (nodelog.Answer, error)
	Programs(ctx context.Context) (machine.Programs, error)
	// Asked is closed once it was told to start its engine, or to start none any more, whoever
	// told it, and Stays is who has it start none.
	Asked() <-chan struct{}
	Stays() *engineparent.Stopped
}

// standIn is what a [Boot] knows of the engine it stands in for.
type standIn struct {
	node DownNode
	// failed is the last engine's failure, nil for one that was stopped.
	failed *engineFailure
	// admins may read why it is down, and have the next engine started, which node does.
	admins auth.NodeAdmins
}

// NewStandIn is the boot surface of node, whose engine is down as told says, until the next is
// started (ADR-3451, ADR-3625).
func NewStandIn(bootstrap *config.Bootstrap, nodeID string, told engineparent.Waiting, node DownNode) (*Boot, error) {
	in := &standIn{node: node, admins: auth.NodeAdminsOf(bootstrap)}
	if told.Stopped == nil {
		in.failed = &engineFailure{
			EngineFailed: EngineFailed{Tries: told.Tries, Since: told.Since.UTC(), NextTry: told.Next.UTC()},
			version:      cmp.Or(told.Version, version.String()),
			why:          told.Error,
		}
	}
	return newBoot(bootstrap, nodeID, in)
}

// whyDown is why the node's engine is down, for each answer to say in its own way. admin is
// whether it is said to an administrator of the node's own, who alone is told all of it.
type whyDown interface {
	// health has what /health answers say so, and code is what every other answer calls it.
	health(body *BootHealth)
	code() httpjson.Code
	// refusal is what an answer to a route of node says of it.
	refusal(node string, admin bool) httpjson.Detail
	// retryAfter is how long a caller had better wait before it asks again, and pageAsks a page.
	retryAfter() time.Duration
	pageAsks() time.Duration
	// page has the page a person opens say so.
	page(view *bootView, admin bool)
}

// down is why the engine this stands in for is down, nil on a node whose engine starts: once
// somebody has it started, what kept the last one from running may be over.
func (b *Boot) down() whyDown {
	if b.standIn == nil {
		return nil
	}
	asked := false // READ FIRST: what it was told by then, Stays says as well.
	select {
	case <-b.standIn.node.Asked():
		asked = true
	default:
	}
	by, failed := b.standIn.node.Stays(), b.standIn.failed
	switch {
	case by != nil:
		return engineStop{by}
	case asked || failed == nil:
		return nil
	}
	return failed
}

// mountOrders has the node take the orders of [App.mountFleetNodes] for itself, say its settings and change them,
// and say what it logged and what runs on its machine.
func (b *Boot) mountOrders(mux *http.ServeMux) {
	mux.HandleFunc("GET "+nodeLogPath, func(w http.ResponseWriter, r *http.Request) { b.serveNodeLook(w, r, "node_log", b.ownLog) })
	mux.HandleFunc("GET "+nodeProgramsPath,
		func(w http.ResponseWriter, r *http.Request) { b.serveNodeLook(w, r, "node_programs", b.ownPrograms) })
	mux.HandleFunc("GET "+nodeSettingsPath, b.serveNodeSettings)
	mux.HandleFunc("PATCH "+nodeSettingsPath, b.changeNodeSettings)
	for _, op := range engine.NodeOps {
		mux.HandleFunc("POST "+fleetNodePath(op)+"{node}",
			func(w http.ResponseWriter, r *http.Request) { b.serveNodeOrder(w, r, op) })
	}
}

// ownAdmin is the administrator that r asks this node's process as, for the node it answers for. IT
// PASSES NOTHING ON TO ANOTHER NODE, which takes an engine; and once it is told to go, or its engine is
// started, whoever comes after it is to be asked.
func (b *Boot) ownAdmin(r *http.Request) (iam.Principal, bool) {
	if b.down() == nil || b.stopping.Load() || r.PathValue("node") != b.node {
		return iam.Principal{}, false
	}
	return b.standIn.admins.Caller(r)
}

// serveNodeOrder answers an administrator who tells this node what to do, and says no more to anybody
// else than every other route.
func (b *Boot) serveNodeOrder(w http.ResponseWriter, r *http.Request, op engine.NodeOp) {
	caller, admin := b.ownAdmin(r)
	if !admin {
		b.refuse(w, r, true)
		return
	}
	node, order, ok := nodeOrdered(w, r, op)
	if !ok {
		return
	}
	order.By = iam.ActorFor(caller)
	// WithoutCancel, as [App.serveNodeOrder] has it.
	says, err := b.standIn.node.Order(context.WithoutCancel(r.Context()), order)
	answerNodeOrder(w, r, node, order, says, err)
}

// serveNodeSettings answers an administrator with this node's settings.
func (b *Boot) serveNodeSettings(w http.ResponseWriter, r *http.Request) {
	if _, admin := b.ownAdmin(r); !admin {
		b.refuse(w, r, true)
		return
	}
	says, err := b.standIn.node.Settings(r.Context())
	answerNodeSettings(w, r, says, err)
}

// changeNodeSettings has an administrator change this node's settings, as [App.changeNodeSettings] does. ANY OF THEM: who
// is one here may change what only a person does there as well ([App.trusts]).
func (b *Boot) changeNodeSettings(w http.ResponseWriter, r *http.Request) {
	caller, admin := b.ownAdmin(r)
	if !admin {
		b.refuse(w, r, true)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	asked, ok := settingsAskedOf(w, r)
	if !ok {
		return
	}
	asked.change.By, asked.change.Trusted = iam.ActorFor(caller), true
	// WithoutCancel, as [App.serveNodeOrder] has it.
	out, err := b.standIn.node.Change(context.WithoutCancel(r.Context()), asked.change)
	answerSettingsChange(w, r, asked, out, err, renderChangeRefusal(asked.node, err, asked.patch, authz.Decision{Allowed: true}))
}

// engineFailure is an engine that can't run.
type engineFailure struct {
	EngineFailed
	// version is the release that failed, not this process's own, which may be the one
	// before it, and why its error.
	version, why string
}

func (e *engineFailure) health(body *BootHealth) {
	body.Status, body.Version, body.Failed = StatusEngineFailed, e.version, &e.EngineFailed
}

func (e *engineFailure) code() httpjson.Code { return httpjson.CodeEngineFailed }

func (e *engineFailure) refusal(node string, admin bool) httpjson.Detail {
	why := "why the engine failed is in this node's log, and in this answer to a token of the node's own " +
		"(api.auth.tokens) that holds admin"
	if admin {
		why = e.why
	}
	return httpjson.Detail{
		"node":   node,
		"detail": why,
		"hint": fmt.Sprintf("the engine has failed %s since %s. It is started again at %s, or at once when an "+
			"administrator has it started (`crewlet fleet start %s`)", words.Count(e.Tries, "time", "times"),
			e.Since.Format(time.RFC3339), e.NextTry.Format(time.RFC3339), node),
		"failed": e.EngineFailed,
	}
}

// retryAfter is what is left until the next engine starts.
func (e *engineFailure) retryAfter() time.Duration { return max(time.Until(e.NextTry), time.Second) }

// pageAsks is that as well, but never into the moment the next engine takes the listener over,
// since a browser that finds nobody there gives up.
func (e *engineFailure) pageAsks() time.Duration {
	if left := max(time.Until(e.NextTry), 0); left <= BootRetryAfter {
		return left + BootRetryAfter
	}
	return BootRetryAfter
}

func (e *engineFailure) page(view *bootView, admin bool) {
	view.Title = "Crewlet can't start on this server"
	view.Says = []string{"Its engine has failed " + words.Count(e.Tries, "time", "times") + ". The next try is in " +
		spoken(time.Until(e.NextTry)) + ", and this page opens by itself once one works."}
	view.Offer, view.Gives = "Show why", "It shows you why the engine can't start, and lets you start it now."
	if admin {
		view.Why, view.Version = e.why, e.version
	} else {
		view.Says = append(view.Says, "The server's log says why.")
	}
}

// StoppedRetryAfter is the Retry-After of a node that was stopped. WHEN SOMEBODY STARTS IT IS
// ANYBODY'S GUESS: one that asks once a minute finds it back within one.
const StoppedRetryAfter = time.Minute

// engineStop is an engine that somebody stopped.
type engineStop struct{ *engineparent.Stopped }

func (e engineStop) health(body *BootHealth) {
	body.Status, body.Stopped = StatusEngineStopped, &EngineStopped{Since: e.Since.UTC()}
}

func (e engineStop) code() httpjson.Code { return httpjson.CodeEngineStopped }

func (e engineStop) refusal(node string, admin bool) httpjson.Detail {
	who := "somebody"
	if admin {
		who = e.By
	}
	return httpjson.Detail{
		"node": node,
		"detail": fmt.Sprintf("%s stopped this node at %s, and nothing starts it by itself", who,
			e.Since.UTC().Format(time.RFC3339)),
		"hint": fmt.Sprintf("ask another node, or have an administrator start this one (`crewlet fleet start %s`)",
			node),
		"stopped": EngineStopped{Since: e.Since.UTC()},
	}
}

func (e engineStop) retryAfter() time.Duration { return StoppedRetryAfter }

func (e engineStop) pageAsks() time.Duration { return BootRetryAfter }

func (e engineStop) page(view *bootView, admin bool) {
	view.Title = "Crewlet is stopped on this server"
	view.Says = []string{"It stays so until an administrator starts it. Open Crewlet on another server, or here " +
		"once this one is started."}
	view.Offer, view.Gives = "Continue", "It lets you start this server again."
	if admin {
		view.Says = []string{e.By + " stopped it " + ago(time.Since(e.Since)) + ". It stays so until somebody starts it."}
	}
}
