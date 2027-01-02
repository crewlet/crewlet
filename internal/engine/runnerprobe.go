package engine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE RUNNER PROBE answers, for each executor cell, "can a box start here, on
// this node, now?" (M13 of the Models design): what the Models page's "where
// it runs" step disables a cell by, and what a person reads when a run did not
// start. Each node probes its own cells and publishes the answer on its status
// record ([coord.NodeStatusRecord.Runners]): readiness is a fact of the node
// (a container runtime on one host, a writable box root on another).
//
// It probes at boot, at every apply (a revision can declare or drop the
// catalogue, or change its image or runtime) and every [runnerProbeInterval], or
// [lacksInterval] while an agent waits for what it finds, never on a read: a page
// polled by every open tab must not multiply daemon round trips. This node alone
// has it, in memory, beside what else the agents need of it (seatlacks.go).

// runnerProbeInterval is how often a node re-probes its cells between applies:
// [sandbox.ConnectGiveUp], so a container daemon that stops between applies
// shows on the Models page no later than its boxes are given up. A probe is a
// temp-file write and one runtime version read bounded by
// [sandbox.CellProbeBudget], cheap enough to run every minute on every node.
const runnerProbeInterval = sandbox.ConnectGiveUp

// runnerProbe is this node's latest cell readiness and the loop that keeps it.
type runnerProbe struct {
	latest atomic.Pointer[coord.RunnerStatus]

	// kick asks the loop to probe now (an apply); buffered by one, so a
	// burst of applies is one probe.
	kick chan struct{}

	cancel context.CancelFunc
	done   chan struct{}

	// probe is the probe itself, [Engine.probeRunners] outside a test.
	probe func(ctx context.Context) *coord.RunnerStatus

	// once makes kick.
	once sync.Once
}

// startRunnerProbe probes once and keeps probing, until stopRunnerProbe, and reads
// what this node lacks of what the company's seats need after each probe and
// between them ([Engine.readLacks]).
func (e *Engine) startRunnerProbe(ctx context.Context) {
	p := &e.runners
	kick := p.kicks()
	probe := p.probe
	if probe == nil {
		probe = e.probeRunners
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p.cancel, p.done = cancel, make(chan struct{})
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(lacksInterval)
		defer ticker.Stop()
		var of *Company // who the last probe was for
		for ticks := 0; ; ticks++ {
			// NEVER ONE COMPANY'S NEEDS BY ANOTHER'S CELLS, where an apply's kick
			// is not heard yet.
			if c := e.Company(); ticks%int(runnerProbeInterval/lacksInterval) == 0 || c != of || e.lacksProbed() {
				of = c
				e.keepRunners(probe(loopCtx))
				e.lacks.path = nil
				e.reportBridgeGaps(loopCtx, of)
			}
			e.readLacks(loopCtx, of)
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
			case <-kick:
				ticks = -1
			}
		}
	}()
}

// keepRunners keeps what a probe found, and has the node's status record say so now where the last one found
// something else: no page then calls a cell not ready that is, as at each start, when the first probe comes
// before this node's API serves.
func (e *Engine) keepRunners(is *coord.RunnerStatus) {
	if was := e.runners.latest.Swap(is); !sameRunners(was, is) {
		e.statusRowsMoved()
	}
}

// sameRunners is whether two probes found the same, whenever each was.
func sameRunners(a, b *coord.RunnerStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	found := func(s coord.RunnerStatus) coord.RunnerStatus {
		s.Direct.CheckedAt, s.Container.CheckedAt, s.Kubernetes.CheckedAt = time.Time{}, time.Time{}, time.Time{}
		return s
	}
	return found(*a) == found(*b)
}

// stopRunnerProbe ends the loop and waits for it.
func (e *Engine) stopRunnerProbe() {
	if e.runners.cancel == nil {
		return
	}
	e.runners.cancel()
	<-e.runners.done
}

// kickRunnerProbe asks for a probe now, without waiting for it. Before the
// loop starts it is remembered, and the loop's first probe answers it.
func (e *Engine) kickRunnerProbe() {
	select {
	case e.runners.kicks() <- struct{}{}:
	default:
	}
}

// kicks is the loop's kick channel, made once whichever of an apply and the
// loop's start reaches it first.
func (p *runnerProbe) kicks() chan struct{} {
	p.once.Do(func() { p.kick = make(chan struct{}, 1) })
	return p.kick
}

// runnerStatus is the latest probe, nil before the first.
func (e *Engine) runnerStatus() *coord.RunnerStatus { return e.runners.latest.Load() }

// probeRunners probes every cell of the active revision's providers.sandbox. It asks for
// the fleet's own address ([Engine.askFleet]) where the boxes of one that is ready would go
// by it, so a node whose runs all reach it beside them dials no address of the network's.
func (e *Engine) probeRunners(ctx context.Context) *coord.RunnerStatus {
	var spec *config.SandboxProvider
	c := e.Company()
	if c != nil && c.Config != nil {
		spec = c.Config.Providers.Sandbox
	}
	var container, kube sandbox.Provider
	if m := e.sandboxManager(); m != nil {
		container, _ = m.Provider(sandbox.Container)
		kube, _ = m.Provider(sandbox.Kubernetes)
	}
	asked := false
	unreached := func(cell config.Placement) (fix string, why error) {
		if !asked && e.goesByTheFleet(cell) {
			asked = true
			e.askFleet(ctx)
		}
		if cell == config.PlacementContainer { // One can be made here, as its probe just said.
			e.tryFromContainer(ctx, c)
		}
		return e.toolsOutOfReach(cell)
	}
	return probeCells(ctx, spec, e.resolver(), container, kube, e.boxOwner.host.id, unreached, time.Now().UTC())
}

// probeCells probes each cell when spec configures boxes, and says every cell
// is unconfigured when it does not. env resolves what spec declares, container and
// kube are those cells' backends, nil where none is built, engine this engine's
// id on its host, and unreached what keeps a cell's boxes from their agents' tools.
func probeCells(ctx context.Context, spec *config.SandboxProvider, env *config.Resolver,
	container, kube sandbox.Provider, engine sandbox.EngineID,
	unreached func(config.Placement) (fix string, why error), now time.Time) *coord.RunnerStatus {
	cell := func(p config.Placement, probe func() sandbox.CellProbe) coord.RunnerCell {
		if !slices.Contains(spec.Cells(), p) {
			block := "local"
			if p == config.PlacementKubernetes {
				block = string(p)
			}
			return coord.RunnerCell{State: coord.RunnerUnconfigured, CheckedAt: now,
				Detail: "providers.sandbox declares no " + string(p) + " cell",
				Fix:    "Add providers.sandbox." + block + " to run executors in " + string(p)}
		}
		if spec.Fake {
			return coord.RunnerCell{State: coord.RunnerReady, CheckedAt: now,
				Detail: "providers.sandbox.fake plays every run in process"}
		}
		got := probe()
		out := coord.RunnerCell{State: coord.RunnerNotReady, Detail: got.Detail, Fix: got.Fix, CheckedAt: now}
		if !got.Ready {
			return out
		}
		// A BOX THAT STARTS AND REACHES NO TOOLS RUNS NOTHING: each launch is refused.
		if fix, why := unreached(p); why != nil {
			out.Detail, out.Fix = why.Error(), fix
			return out
		}
		out.State, out.Fix = coord.RunnerReady, ""
		return out
	}
	var local config.LocalSandbox
	if spec != nil && spec.Local != nil {
		local = *spec.Local
	}
	return &coord.RunnerStatus{
		Direct: cell(config.PlacementDirect, func() sandbox.CellProbe {
			return sandbox.ProbeDirect(local.StateDir, engine)
		}),
		Container: cell(config.PlacementContainer, func() sandbox.CellProbe {
			if local.Image == "" {
				return sandbox.CellProbe{Detail: "providers.sandbox.local.image is not set",
					Fix: "Set providers.sandbox.local.image to an image with the harness installed"}
			}
			return sandbox.ProbeContainer(ctx, container, string(local.Runtime), resolveMap(env, local.RuntimeEnv),
				engine)
		}),
		Kubernetes: cell(config.PlacementKubernetes, func() sandbox.CellProbe {
			return sandbox.ProbeKubernetes(ctx, kube)
		}),
	}
}
