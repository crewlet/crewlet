package statelog

import "context"

// givesUp is whether a reanchor that guard permitted as plan goes on without records, or may.
//
// BY THE FLAG IT NEEDED, never by a list of what a plan can lose: each loss that somebody has to accept is asked about, so
// one without a flag is refused exactly where there is one. The force flag goes past what nobody could say, so it counts
// wherever it is given. What evicted nodes wrote is given up unasked.
func (in ReanchorInputs) givesUp(plan ReanchorPlan, guard ReanchorGuard) bool {
	if guard.Force || plan.Gone != nil || plan.VoidOfEvicted > 0 || plan.NewestVoid != nil {
		return true
	}
	_, err := PermitReanchor(in, ReanchorGuard{Confirm: guard.Confirm})
	return err != nil
}

// beforeLoss is [ReanchorDeps.BeforeLoss] of a reanchor that gives records up.
func (d ReanchorDeps) beforeLoss(ctx context.Context, in ReanchorInputs, plan ReanchorPlan, guard ReanchorGuard) error {
	if d.BeforeLoss == nil || !in.givesUp(plan, guard) {
		return nil
	}
	return d.BeforeLoss(ctx)
}
