package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
)

// "RESTART" AND "TRY AGAIN" ON AN MCP SERVER, FLEET-WIDE. Each node runs its
// own instances, so what is asked of one node is a [coord.MCPRestart] record per
// server or seat, watched by every node like the model retries
// (modelretry.go). On an ask it has not applied, a node acts on every instance
// it runs whose state began BEFORE the ask ([Engine.applyMCPRestart] dates it):
// a serving session ends and starts anew, on a restart alone
// ([coord.MCPRestartAll]); a down instance is tried now, its schedule started
// again; a seat's child whose first start failed (no bridge keeps it) gets a
// pass now. Only a node that proves it holds a record's seat acts on it
// (mcpsupervise.go). The apply removing its server or seat deletes a record
// ([Engine.clearRemovedMCPRestarts]).

// The refusals of a restart request, each naming what the person can change.
var (
	// ErrNoMCPServer is a server the active configuration does not declare.
	ErrNoMCPServer = errors.New("engine: no such MCP server in the active configuration")
	// ErrMCPServerOff is a server the configuration turns off: nothing runs
	// it, so there is nothing to restart until it is turned back on.
	ErrMCPServerOff = errors.New("engine: the MCP server is turned off, so nothing runs it")
	// ErrMCPSeatOnShared is a seat named for a shared server, which runs one
	// instance for the company rather than one per seat.
	ErrMCPSeatOnShared = errors.New("engine: a shared MCP server runs one instance for the company, " +
		"not one per seat: restart it without naming a seat")
	// ErrNoAgentSeat is a seat the active organization does not have.
	ErrNoAgentSeat = errors.New("engine: no such agent seat")
	// ErrMCPSeatNotGranted is a seat the server is not granted to, which has
	// no instance of it to restart.
	ErrMCPSeatNotGranted = errors.New("engine: the seat is not granted the MCP server, so it has no instance of it")
)

// MCPRestartResult is what a restart request recorded.
type MCPRestartResult struct {
	// Server is the server, and Seat the seat's handle for one seat's
	// instance ("" for every instance).
	Server string
	Seat   string
	// At is when the request was asked for, by this node's clock: shown,
	// never judged; every node dates the ask by the record's age.
	At time.Time
	// Node is the node that took the request.
	Node string
}

// mcpRestarts is this node's watched copy of the restart records: the last
// ask it applied per entry, and the watch's lifetime.
type mcpRestarts struct {
	mu      sync.Mutex
	applied map[string]uuid.UUID

	cancel context.CancelFunc
	done   chan struct{}
}

// startMCPRestarts opens the restart watch and keeps it open until
// stopMCPRestarts.
func (e *Engine) startMCPRestarts(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil {
		return
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.restarts.cancel, e.restarts.done = cancel, make(chan struct{})
	go func() {
		defer close(e.restarts.done)
		watchRecords(loopCtx, "mcp_restart", e.backends.Fleet.WatchMCPRestarts,
			func(u coord.MCPRestartUpdate) bool { return u.Current },
			func(ctx context.Context, u coord.MCPRestartUpdate) {
				if u.Restart != nil {
					e.applyMCPRestart(ctx, *u.Restart)
					return
				}
				e.restarts.mu.Lock()
				delete(e.restarts.applied, u.Entry)
				e.restarts.mu.Unlock()
			})
	}()
}

// stopMCPRestarts ends the watch and waits for it.
func (e *Engine) stopMCPRestarts() {
	if e.restarts.cancel == nil {
		return
	}
	e.restarts.cancel()
	<-e.restarts.done
}

// applyMCPRestart restarts what a restart record asks this node to restart,
// once per ask.
//
// THE ASK IS DATED ON THIS NODE'S CLOCK, never by the asker's At: the instant
// it heard the record, read right after the register's clock, less the
// record's age on that clock (ADR-0210). It is compared only with when this
// node's own instances began, so the cutoff errs toward the ask by at most the
// read's round trip, and a node that hears late keeps what it started since.
// An unread clock takes the age as none: the cutoff is the hearing, which also
// restarts what began since the ask, the way the person asked; the watch would
// not deliver the record twice for a later try.
func (e *Engine) applyMCPRestart(ctx context.Context, r coord.MCPRestart) {
	entry := r.Entry()
	e.restarts.mu.Lock()
	if last, seen := e.restarts.applied[entry]; seen && last == r.Ask {
		e.restarts.mu.Unlock()
		return
	}
	if e.restarts.applied == nil {
		e.restarts.applied = map[string]uuid.UUID{}
	}
	e.restarts.applied[entry] = r.Ask
	e.restarts.mu.Unlock()

	var held *seatChildren
	if r.Seat != uuid.Nil {
		// THE SEAT'S HOLDER ALONE acts on it (the block atop this file).
		if held = e.seatChildrenOf(r.Seat); held == nil || !held.held() {
			return
		}
	}
	var age time.Duration
	storeNow, err := coord.ReadStoreNow[coord.InPositions](ctx, e.backends.Fleet)
	// This node's receipt, read once beside the store's clock and never stored
	// or judged elsewhere (fleettime's package doc):
	//fleettime:local
	heard := e.now()
	if err != nil {
		log.WarnContext(ctx, "mcp_restart_age_unread", "server", r.Server, "error", err, "age_unread", true,
			"detail", "the register's clock could not be read, so the restart ends what this node "+
				"started before it heard it, what began since the ask included")
	} else {
		age = r.StoredAt.Age(storeNow)
	}
	asked := heard.Add(-age)
	start := func(b *mcp.Bridge, instance string) mcp.RestartOutcome {
		return b.RestartBefore(instance, asked, "restarted at the request of "+r.By)
	}
	detail := "a restart of this server was asked for: every instance this node " +
		"runs whose state began before the request was restarted, or tried now if it was down"
	if r.Mode == coord.MCPRestartDown {
		start = func(b *mcp.Bridge, instance string) mcp.RestartOutcome { return b.RetryBefore(instance, asked) }
		detail = "another try of this server was asked for: every instance of it that was down here " +
			"before the request was tried now, and those serving were left alone"
	}
	var done []mcp.RestartOutcome
	if held == nil {
		if e.mcp != nil {
			done = append(done, start(e.mcp, r.Server))
		}
		for _, s := range e.heldSeatChildren() {
			done = append(done, e.restartSeatChild(s, r.Server, asked, start))
		}
	} else {
		done = append(done, e.restartSeatChild(held, r.Server, asked, start))
	}
	restarted := slices.ContainsFunc(done, func(o mcp.RestartOutcome) bool {
		return o == mcp.RestartedNow || o == mcp.RetriedNow
	})
	if !restarted {
		return
	}
	attrs := []any{"server", r.Server, "mode", string(r.Mode), "ask", r.Ask.String(),
		"asked", asked.UTC().Format(time.RFC3339), "age", age.String(), "by", r.By,
		"by_kind", string(r.ByKind), "restarted", count(done, mcp.RestartedNow),
		"retried", count(done, mcp.RetriedNow), "detail", detail}
	if r.Seat != uuid.Nil {
		attrs = append(attrs, "seat_id", r.Seat.String())
	}
	log.InfoContext(ctx, "mcp_restart_applied", attrs...)
}

// count is how many of outcomes are o.
func count(outcomes []mcp.RestartOutcome, o mcp.RestartOutcome) int {
	n := 0
	for _, got := range outcomes {
		if got == o {
			n++
		}
	}
	return n
}

// heldSeatChildren is every seat this node holds children for, now.
func (e *Engine) heldSeatChildren() []*seatChildren {
	e.mcpMu.Lock()
	defer e.mcpMu.Unlock()
	out := make([]*seatChildren, 0, len(e.seatMCP))
	for _, s := range e.seatMCP {
		out = append(out, s)
	}
	return out
}

// seatChildrenOf is the children this node holds for the seat whose agent id
// is seat, nil where it holds none: a seat the active organization does not
// have, or one held elsewhere.
func (e *Engine) seatChildrenOf(seat uuid.UUID) *seatChildren {
	c := e.Company()
	if c == nil || c.Org == nil {
		return nil
	}
	role := c.Org.AgentSeatByID(seat)
	if role == nil {
		return nil
	}
	e.mcpMu.Lock()
	defer e.mcpMu.Unlock()
	return e.seatMCP[role.Handle()]
}

// restartSeatChild does what was asked of one seat's child of server, if its
// state began before asked: start on the seat's bridge where the bridge keeps
// it, and otherwise (a first start that failed, which the seat's runner retries)
// a pass now that starts a new retry series.
func (e *Engine) restartSeatChild(s *seatChildren, server string, asked time.Time,
	start func(*mcp.Bridge, string) mcp.RestartOutcome) mcp.RestartOutcome {

	for _, instance := range s.bridge.Servers() {
		if mcp.ServerName(instance) == server {
			return start(s.bridge, instance)
		}
	}
	e.mcpMu.Lock()
	failedBefore := slices.ContainsFunc(e.mcpSeats[s.handle], func(o mcpOutcome) bool {
		return o.server == server && o.err != nil && o.since.Before(asked)
	})
	e.mcpMu.Unlock()
	if !failedBefore {
		return mcp.RestartAbsent
	}
	// ON THE SEAT'S OWN GOROUTINE, as its retry runs: a pass waits out its
	// children's starts, and the watch delivering this record must not wait
	// with it. The lease's context ends it with the seat.
	go e.convergeSeat(s.lease, s, true)
	return mcp.RetriedNow
}

// RestartMCPServer asks every node to start the server name again now: every
// instance of it, or with seat (a handle) that seat's instance on the node
// holding the seat, those serving too or only those that are down (mode). It
// writes the request and returns; each node acts on what it runs as it hears it
// ([Engine.applyMCPRestart]), this one included.
//
// [ErrNoMCPServer] for a server the active configuration does not declare,
// [ErrMCPServerOff] for one it turns off, and with a seat [ErrMCPSeatOnShared],
// [ErrNoAgentSeat] or [ErrMCPSeatNotGranted]. Any other error is a store that
// could not be written.
func (e *Engine) RestartMCPServer(ctx context.Context, name, seat string, mode coord.MCPRestartMode,
	by iam.Actor) (MCPRestartResult, error) {

	c := e.Company()
	if c == nil || c.Config == nil {
		return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrNoMCPServer, name)
	}
	i := slices.IndexFunc(c.Config.MCPServers, func(s config.MCPServer) bool { return s.Name == name })
	if i < 0 {
		return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrNoMCPServer, name)
	}
	server := &c.Config.MCPServers[i]
	if !server.IsEnabled() {
		return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrMCPServerOff, name)
	}
	target := uuid.Nil
	if seat = strings.TrimSpace(seat); seat != "" {
		if server.IsShared() {
			return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrMCPSeatOnShared, name)
		}
		role := c.Org.AgentSeatByHandle(seat)
		if role == nil {
			return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrNoAgentSeat, seat)
		}
		if !server.Grants(role) {
			return MCPRestartResult{}, fmt.Errorf("%w: %q is not granted %q", ErrMCPSeatNotGranted, seat, name)
		}
		id, ok := c.Org.AgentIDFor(role)
		if !ok {
			return MCPRestartResult{}, fmt.Errorf("%w: %q", ErrNoAgentSeat, seat)
		}
		target = id
	}
	if e.backends == nil || e.backends.Fleet == nil {
		return MCPRestartResult{}, errors.New("engine: this node has no coordination store to tell the fleet")
	}
	stored, err := e.backends.Fleet.PutMCPRestart(ctx, coord.MCPRestart{
		Server: name, Seat: target, Mode: mode, At: e.now(), Ask: uuid.New(), By: by.Name, ByKind: by.Kind,
		OperatorID: by.OperatorID,
	})
	if err != nil {
		return MCPRestartResult{}, err
	}
	return MCPRestartResult{Server: name, Seat: seat, At: stored.At, Node: e.selfNode()}, nil
}

// clearRemovedMCPRestarts deletes the restart of every server the next
// revision removed, and every seat's restart whose seat it no longer has: a
// restart goes with what it restarted.
func (e *Engine) clearRemovedMCPRestarts(ctx context.Context, next *Company) {
	if next == nil || next.Config == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if err := e.fleetCompany(ctx, next); err != nil {
		log.DebugContext(ctx, "mcp_restarts_not_swept", "reason", err.Error(),
			"detail", "a removed server's restart is cleared by the company the fleet is pointed "+
				"at; this one is not it yet")
		return
	}
	restarts, err := e.backends.Fleet.ListMCPRestarts(ctx)
	if err != nil {
		log.WarnContext(ctx, "mcp_restarts_not_swept", "error", err,
			"detail", "a removed server's restart record stays until the next apply clears it")
		return
	}
	declared := make(map[string]struct{}, len(next.Config.MCPServers))
	for i := range next.Config.MCPServers {
		declared[next.Config.MCPServers[i].Name] = struct{}{}
	}
	for _, r := range restarts {
		_, still := declared[r.Server]
		if still && (r.Seat == uuid.Nil || (next.Org != nil && next.Org.AgentSeatByID(r.Seat) != nil)) {
			continue
		}
		if _, err := e.backends.Fleet.DeleteMCPRestart(ctx, r.Entry(), r.Version); err != nil {
			log.WarnContext(ctx, "mcp_restart_not_cleared", "server", r.Server, "error", err)
		}
	}
}
