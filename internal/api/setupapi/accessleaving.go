package setupapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// NO AGENT'S ACCESS CHANGES AT AN INTEGRATION THAT IS BEING DISCONNECTED. The disconnect turns
// every agent there off, so a change taken meanwhile would be lost without a word, and its sync
// could turn an account on again at the vendor that the teardown had just turned off.
//
// EVERY ROUTE THAT CHANGES ONE ASKS HERE, and TestNoAccessChangesDuringADisconnect holds each
// mounted one to it. Reading and planning ask nothing, nor does what only takes away: an account
// removed by hand, and all that is done about an agent that left the company.

// leavingError refuses a change of an agent's access at an integration that is being
// disconnected.
type leavingError struct{ name string }

func (e *leavingError) Error() string { return seataccess.DisconnectingWords(e.name) }

// stays is nil where q's integration is not being disconnected, a [*leavingError] where it is,
// and [ErrAccessUnavailable] where the fleet's record cannot say.
func (s *Service) stays(ctx context.Context, q AccessQuery) error {
	state, err := s.currentState(ctx, q.Kind)
	if err != nil {
		return fmt.Errorf("%w: whether %s is being disconnected: %w", ErrAccessUnavailable, q.Kind, err)
	}
	if seataccess.Disconnecting(q.Company, q.Kind, state) {
		return &leavingError{name: seataccess.KindNameIn(q.Company, q.Kind)}
	}
	return nil
}

// accessStays is [Service.stays] for a request, whose refusal it answers.
func (s *Service) accessStays(w http.ResponseWriter, r *http.Request, q AccessQuery) bool {
	err := s.stays(r.Context(), q)
	var leaving *leavingError
	switch {
	case err == nil:
		return true
	case errors.As(err, &leaving):
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeConflict, map[string]string{
			"detail": leaving.Error(),
			"hint":   "connect it again once it is disconnected, and give the agent its access then",
		})
	default:
		s.accessUnread(w, r, q.Kind, "setup_access_unread", err)
	}
	return false
}
