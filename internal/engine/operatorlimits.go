package engine

import "context"

// peopleLimit is the operator limits' people limit ([coord.OperatorLimits]),
// false where none is set: the directory writer's [iamdomain.PeopleLimit].
func (e *Engine) peopleLimit(ctx context.Context) (int, bool, error) {
	limits, found, err := e.backends.Fleet.OperatorLimits(ctx)
	if err != nil || !found || limits.MaxPeople == nil {
		return 0, false, err
	}
	return *limits.MaxPeople, true, nil
}

// AgentSeatLimit is the operator limits' agent seat limit, false where none
// is set: what a written company document is held to
// ([configapi.AgentSeatLimit]).
func (e *Engine) AgentSeatLimit(ctx context.Context) (int, bool, error) {
	limits, found, err := e.backends.Fleet.OperatorLimits(ctx)
	if err != nil || !found || limits.MaxAgentSeats == nil {
		return 0, false, err
	}
	return *limits.MaxAgentSeats, true, nil
}
