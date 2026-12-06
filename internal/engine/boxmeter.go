package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/schedule"
)

// THE COMPANY'S KUBERNETES BOXES ARE COUNTED BY ONE NODE AT A TIME (ADR-0197):
// the box meter reads every box pod and its resource metrics and raises each
// box's figures in the coordination store ([sandbox.KubeBoxes.Meter]), which
// the usage totals add to the copy's meters.

// boxMeterDutyName is the fleet singleton the meter claims, on the
// `worker:{duty}` lease ([Engine.workerDuty]). Two holders would count nothing
// twice, since every figure is raised to what a pod's record or a sample says
// rather than added to, so the lease only spares the API server a second
// reader.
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
	m := &boxMeter{}
	if !e.boxMeter.CompareAndSwap(nil, m) {
		return
	}
	m.loop = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		e.meterBoxes(ctx, claim)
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
// where this node holds the duty.
func (e *Engine) meterBoxes(ctx context.Context, claim schedule.DutyFunc) {
	meterManager(ctx, e.sandboxManager(), claim)
}

// meterManager meters manager's kubernetes backend, where it has one and
// claim says this node holds the duty.
func meterManager(ctx context.Context, manager *sandbox.Manager, claim schedule.DutyFunc) {
	if manager == nil {
		return
	}
	provider, err := manager.Provider(sandbox.Kubernetes)
	if err != nil {
		return
	}
	boxes, ok := provider.(*sandbox.KubeBoxes)
	if !ok {
		return
	}
	if claim != nil {
		switch held, err := claim(ctx); {
		case err != nil:
			if ctx.Err() == nil {
				log.WarnContext(ctx, "box_meter_duty_unclaimed", "error", err.Error())
			}
			return
		case !held:
			return
		}
	}
	if err := boxes.Meter(ctx); err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "box_meter_pass_failed", "error", err.Error(), "detail", "the next pass counts "+
			"what this one missed: box time from each pod's record, CPU and memory from the next sample")
	}
}
