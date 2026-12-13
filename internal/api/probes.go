package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/version"
)

// The probe surface: what a node WITHOUT the ingress role serves on api.port.
// An orchestrator must restart a wedged node and wait on rollouts, so it
// carries /health and /ready and nothing else; port 0 binds nothing. The tool
// bridge and OTLP receiver (`/otlp/`) are served to THIS HOST'S LOOPBACK ALONE
// ([mcpbridge.FromLoopback], never a header), absent to anybody else: a
// `direct` box dials them here (cmd/crewlet's boxHostURL), as a seat pool may
// have no route to the fleet's address (CREWLET_MCP_BRIDGE_URL).
//
// /health is liveness through a drain ([ProbeHealth]). /ready means DOING ITS
// WORK: broker link up, presence lease held, and where seats publish, the
// latest placement pass admitted, plus all the full /ready refuses on, through
// one [judgeReadiness] so reasons never diverge.

// WorkState is what a node without the ingress role must hold to be doing its
// work, as [ProbeRuntime.Work] reads it.
type WorkState struct {
	// Broker is nil while this node reaches the fleet's broker, and names
	// what is down otherwise — see engine.Engine.BrokerLink.
	Broker error

	// Presence is whether this node holds its presence lease: whether its
	// fleet can see it at all.
	Presence bool

	// Admission is whether seat admission applies here — a node running
	// seats in a mode that publishes — and Admitted whether its latest
	// placement pass was admitted to claim. Admitted means nothing where
	// Admission is false.
	Admission bool
	Admitted  bool
}

// ProbeRuntime is what the probe surface asks the engine.
//
// A SEAM OF ITS OWN rather than [NodeRuntime], because the probe surface asks
// for less — no tool catalogue — and one thing more, [ProbeRuntime.Work], which
// the full surface's /ready deliberately never reads.
type ProbeRuntime interface {
	// Snapshot and Fleet are [NodeRuntime]'s, with its contracts.
	Snapshot(ctx context.Context) RuntimeState
	Fleet(ctx context.Context) FleetState

	// Configured reports whether a company revision is active here.
	Configured() bool

	// Work is this node's [WorkState]. It does no I/O: a probe asks it on
	// every call, and each of its facts is something the engine already
	// tracks.
	Work() WorkState
}

// ProbeHealth is what /health answers on a node without the ingress role.
//
// THE NODE'S HALF OF [Health], field for field and under the same names, so a
// script reading one reads the other. What it leaves out describes a dashboard
// this node does not serve: the connected clients, the history floors its
// reads would be paged against, and the projection it never seeds. What it
// adds is the roles, because a probe body that does not say what the node is
// leaves its reader to guess why it holds no seats.
type ProbeHealth struct {
	Status       string   `json:"status"`
	Node         string   `json:"node"`
	Roles        []string `json:"roles"`
	Configured   bool     `json:"configured"`
	Version      string   `json:"version"`
	StartedAt    string   `json:"started_at"`
	Queue        string   `json:"queue"`
	InFlight     int      `json:"in_flight"`
	ShuttingDown bool     `json:"shutting_down"`
	Posture      string   `json:"posture"`
	AppliedEpoch int64    `json:"applied_epoch"`
	Seats        []string `json:"seats"`

	// ConfigAttempt is [Health]'s, absent on the same terms.
	ConfigAttempt *ConfigAttempt `json:"config_attempt,omitempty"`

	// IdentityDutySeconds is [Health]'s, always an object on the same
	// terms: a node without the ingress role may still hold the workers
	// role that arms the identity estate's duties, and this is where an
	// operator reads that it did.
	IdentityDutySeconds map[string]float64 `json:"identity_duty_seconds"`

	// The four below are [Health]'s, omitted on the same terms.
	StallLagSeconds *float64           `json:"stall_lag_seconds,omitempty"`
	UnprovenSeconds map[string]float64 `json:"unproven_seconds,omitempty"`
	Nodes           *int               `json:"nodes,omitempty"`
	Alarms          *HealthAlarms      `json:"alarms,omitempty"`
}

// ProbeOptions builds the probe surface.
type ProbeOptions struct {
	// Bootstrap is this node's Tier A, for the guard every listener here
	// stands behind. Required.
	Bootstrap *config.Bootstrap

	// FleetTime is the fleet's time that guard proves a credential on
	// ([auth.New]). Required: the engine's FleetTime().
	FleetTime fleettime.Clock

	// Runtime answers the probes. Required.
	Runtime ProbeRuntime

	// NodeID is the name this node's engine runs under. Required.
	NodeID string

	// Roles are this node's roles, as its presence lease advertises them.
	Roles []string

	// QueueBackend names the event queue's backend, for display.
	QueueBackend string

	// Bridge and OtelReceiver are the two routes a box on this node's own
	// host dials — the tool bridge and the telemetry receiver — served to
	// this host's loopback alone. Nil serves that route to nobody, and is
	// what a node that runs no seats, and so launches no box, is given.
	Bridge       *mcpbridge.Bridge
	OtelReceiver *sandbox.OtelReceiver
}

// probes serves the probe surface.
type probes struct {
	runtime      ProbeRuntime
	nodeID       string
	roles        []string
	queueBackend string
}

// Probes is the HTTP handler of a node without the ingress role: /health and
// /ready, and, to this host's loopback alone, the routes its own boxes dial
// ([ProbeOptions.Bridge], [ProbeOptions.OtelReceiver]).
//
// It is wrapped in the same guard and security headers as the full [App], so a
// request for any other path is refused or answered 404 exactly as the full
// surface would answer an unknown path, never served by a bare mux. Every
// route it serves is exempt from that guard by path, as it is there: the
// boxes' routes authenticate by the signed token in their own path.
func Probes(opts ProbeOptions) (http.Handler, error) {
	switch {
	case opts.Bootstrap == nil:
		return nil, errors.New("api: the probe surface needs the node's Tier A")
	case opts.Runtime == nil:
		return nil, errors.New("api: the probe surface needs the engine runtime it reports on")
	case opts.NodeID == "":
		return nil, errors.New("api: the probe surface needs the node id its answers name")
	case opts.FleetTime.IsZero():
		return nil, errors.New("api: ProbeOptions.FleetTime is unset: its guard proves a credential " +
			"on the fleet's time; pass the engine's FleetTime()")
	}
	p := &probes{
		runtime: opts.Runtime, nodeID: opts.NodeID,
		roles: slices.Clone(opts.Roles), queueBackend: opts.QueueBackend,
	}
	if p.roles == nil {
		p.roles = []string{}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /health", http.HandlerFunc(p.serveHealth))
	mux.Handle("GET /ready", http.HandlerFunc(p.serveReady))
	if opts.Bridge != nil || opts.OtelReceiver != nil {
		// THE BOXES' ROUTES ON A MUX OF THEIR OWN, behind the host check as
		// a whole: a caller off this host meets the absence of everything
		// under both prefixes, whatever its method or path — never the
		// inner mux's 405 for a route that exists, which would tell the
		// network what is mounted here.
		own := http.NewServeMux()
		mountBridge(own, opts.Bridge)
		mountOTLP(own, opts.OtelReceiver)
		boxes := thisHostAlone(httpjson.Mux(own))
		mux.Handle(mcpbridge.PathPrefix, boxes)
		mux.Handle(auth.OTLPPrefix, boxes)
	}
	// NO CSRF GATE HERE: the probes are reads, and the boxes' routes are a
	// server's calls, which the full surface's check does not judge either
	// ([auth.Public]), so there is no cross-site request for a check to
	// refuse.
	return pagepolicy.Apply(auth.New(opts.Bootstrap, opts.FleetTime).Middleware(httpjson.Mux(mux)),
		servedOverHTTPS(opts.Bootstrap, false)), nil
}

// thisHostAlone serves next to a caller on this host's loopback, and answers
// any other as the route's absence ([httpjson.NoRoute]): the routes a node's
// own boxes dial, on the listener of a node that publishes nothing but its
// probes. See the notes at the top of this file.
//
// ABSENT RATHER THAN FORBIDDEN, because a 403 tells whoever scans the port
// that something is mounted behind it, and to the network this listener
// serves the probes and nothing else.
func thisHostAlone(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mcpbridge.FromLoopback(r) {
			httpjson.NoRoute(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (p *probes) serveHealth(w http.ResponseWriter, r *http.Request) {
	// ALWAYS 200 while the process is alive, through a drain, for the
	// reason [App.serveHealth] gives.
	writeJSON(w, http.StatusOK, p.health(r.Context()))
}

func (p *probes) serveReady(w http.ResponseWriter, r *http.Request) {
	work := p.runtime.Work()
	body, status := judgeReadiness(p.nodeID, p.runtime.Configured(),
		p.runtime.Snapshot(r.Context()), &work)
	writeJSON(w, status, body)
}

// health builds the probe surface's /health body, from the same reads and the
// same derivations as [App.health].
func (p *probes) health(ctx context.Context) ProbeHealth {
	configured := p.runtime.Configured()
	state, fleet := readNode(ctx, p.runtime)
	body := ProbeHealth{
		Status:        healthStatus(state, configured),
		Node:          p.nodeID,
		Roles:         p.roles,
		Configured:    configured,
		Version:       version.String(),
		StartedAt:     state.StartedAt,
		Queue:         p.queueBackend,
		InFlight:      state.InFlight,
		ShuttingDown:  state.ShuttingDown,
		Posture:       state.Posture,
		AppliedEpoch:  state.AppliedEpoch,
		ConfigAttempt: state.ConfigAttempt,
		Seats:         heldSeats(state),

		IdentityDutySeconds: identityDutySeconds(state),
	}
	body.StallLagSeconds, body.UnprovenSeconds = stallAndStranded(state)
	body.Nodes, body.Alarms = fleetCounts(fleet)
	return body
}
