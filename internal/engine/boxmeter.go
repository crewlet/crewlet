package engine

import (
	"cmp"
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE COMPANY'S KUBERNETES BOXES ARE COUNTED BY ONE NODE AT A TIME (ADR-0197):
// the box meter reads every box pod and its resource metrics and raises each
// box's figures in the coordination store ([sandbox.KubeBoxes.Meter]), which
// the usage totals add to the copy's meters. That node alone says what they use
// together now ([Engine.sayBoxPods]).

// boxMeterDutyName is the fleet singleton the meter claims, on the
// `worker:{duty}` lease ([Engine.workerDuty]). Two holders count nothing twice:
// every figure is raised to what a pod's record or a sample says rather than
// added to, and a pass that read the pods before another changed a shard
// files nothing there ([coord.BoxMeterShard.Stale]). The lease spares the API
// server a second reader, and a holder whose pass fails gives it back, so a
// node that cannot read the boxes does not keep the duty from one that can.
const boxMeterDutyName = "box-meter"

// boxMeterDutyTTL is three passes, the ratio every singleton here uses.
const boxMeterDutyTTL = 3 * sandbox.KubeMeterInterval

// boxMeter is the meter's loop on this node.
type boxMeter struct {
	loop *loop
}

// startBoxMeter arms the box meter on a node that runs the sandbox, once; the
// loop claims the duty each pass and meters only where the company reaches the
// kubernetes cell.
func (e *Engine) startBoxMeter(ctx context.Context) {
	if e.sandbox.Load() == nil || !e.profile.RunsWorkers() || e.boxMeter.Load() != nil {
		return
	}
	claim := e.workerDuty(boxMeterDutyName, boxMeterDutyTTL)
	var release func(context.Context) (bool, error)
	if claim != nil && e.backends != nil && e.backends.Coord != nil && e.node != nil {
		release = releaseDuty(e.backends.Coord, boxMeterDutyName, e.node.Owner())
	}
	m := &boxMeter{}
	if !e.boxMeter.CompareAndSwap(nil, m) {
		return
	}
	sitOut := false
	m.loop = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		// A failed pass gives the lease back and sits out the next tick, so
		// a peer may take the duty.
		if sitOut {
			sitOut = false
			return sandbox.KubeMeterInterval
		}
		if e.meterBoxes(ctx, claim) && release != nil {
			if _, err := release(ctx); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "box_meter_duty_not_released", "error", err.Error())
			}
			sitOut = true
		}
		return sandbox.KubeMeterInterval
	})
}

// stopBoxMeter ends the meter's loop, waiting out a pass in flight. Nil-safe.
func (e *Engine) stopBoxMeter() {
	if m := e.boxMeter.Swap(nil); m != nil && m.loop != nil {
		m.loop.stop()
	}
}

// meterBoxes is one pass: the current manager's kubernetes backend metered,
// where this node holds the duty, and what it read said. It reports whether the
// pass failed.
func (e *Engine) meterBoxes(ctx context.Context, claim schedule.DutyFunc) bool {
	var roster sandbox.NodeRoster
	if e.backends != nil && e.backends.Coord != nil {
		roster = nodeRoster{e}
	}
	pods, failed := meterManager(ctx, e.sandboxManager(), claim, roster)
	e.sayBoxPods(pods)
	return failed
}

// sayBoxPods says what the boxes on Kubernetes use together: to the fleet on this
// node's status record ([Engine.statusRecordRows]), and to a collector by its
// gauges. Nil, from a pass that read none, WITHDRAWS both, at once: a node the duty has
// left would go on saying its last reading beside the new holder's.
func (e *Engine) sayBoxPods(pods *coord.BoxPods) {
	if was := e.boxPods.Swap(pods); (was == nil) != (pods == nil) {
		e.statusRowsMoved()
	}
	g := machineGauges{e.metrics}
	now := cmp.Or(pods, &coord.BoxPods{})
	for purpose, open := range map[string]int{"run": now.Runs, "check": now.Checks, "question": now.Questions} {
		g.say(metrics.BoxPodsOpen, whenMeasured(pods != nil, float64(open)), metrics.Attrs{"for": purpose})
	}
	g.say(metrics.BoxPodsCPUUsed, now.Cores, nil)
	g.sayBytes(metrics.BoxPodsMemoryUsed, now.Memory, nil)
	quota := cmp.Or(now.Quota, &coord.BoxQuota{})
	for resource, taken := range map[string]*coord.QuotaTaken{"pods": quota.Pods,
		"requests.cpu": quota.RequestsCores, "requests.memory": quota.RequestsMemory,
		"limits.cpu": quota.LimitsCores, "limits.memory": quota.LimitsMemory} {
		share := cmp.Or(taken, &coord.QuotaTaken{}).Share()
		g.say(metrics.BoxPodsQuotaTaken, whenMeasured(taken != nil, share), metrics.Attrs{"resource": resource})
	}
}

// kubeCellMeter is the kubernetes cell's meter pass ([sandbox.KubeBoxes.Meter],
// [sandbox.KubeHomes.Meter]).
type kubeCellMeter interface {
	Meter(ctx context.Context, roster sandbox.NodeRoster) (*coord.BoxPods, error)
}

// meterManager meters manager's kubernetes backend, where it has one and
// claim says this node holds the duty, sweeping the boxes of nodes roster
// says left the fleet. It answers what the boxes use together, nil where the
// pass read none, and whether the pass failed.
func meterManager(ctx context.Context, manager *sandbox.Manager, claim schedule.DutyFunc,
	roster sandbox.NodeRoster) (pods *coord.BoxPods, failed bool) {
	if manager == nil {
		return nil, false
	}
	provider, err := manager.Provider(sandbox.Kubernetes)
	if err != nil {
		return nil, false
	}
	boxes, ok := provider.(kubeCellMeter)
	if !ok {
		return nil, false
	}
	if claim != nil {
		switch held, claimErr := claim(ctx); {
		case claimErr != nil:
			if ctx.Err() == nil {
				log.WarnContext(ctx, "box_meter_duty_unclaimed", "error", claimErr.Error())
			}
			return nil, false
		case !held:
			return nil, false
		}
	}
	pods, err = boxes.Meter(ctx, roster)
	if err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "box_meter_pass_failed", "error", err.Error(), "detail", "the next pass counts "+
			"what this one missed: box time from each pod's record, CPU and memory from the next sample; the "+
			"duty is given back for a peer to take")
	}
	return pods, err != nil
}
