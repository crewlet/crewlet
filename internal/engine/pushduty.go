package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/pushduty"
)

// pushDutyName is the lease of the duty that tells people what is new on their
// devices, and pushDutyTTL how long a claim lasts unrenewed.
const (
	pushDutyName = "push-notifications"
	pushDutyTTL  = pushduty.LeaseTTL
)

// PushClaim claims or renews that lease for this node, and gives it back while
// the node is not fit to hold it: in a mode that writes nothing, and while its
// copy of the company's rows is behind ([Engine.seatsAdmitted]), where what
// somebody answered an hour ago waits on them still. A [Engine.liveDuty], since
// it reads what this node's API serves. One caller's to call: it remembers
// whether it holds the lease.
func (e *Engine) PushClaim() func(context.Context) (bool, error) {
	lease := e.liveDuty(pushDutyName, pushDutyTTL)
	return func(ctx context.Context) (bool, error) { return lease.holds(ctx, e.seatsAdmitted(ctx)) }
}
