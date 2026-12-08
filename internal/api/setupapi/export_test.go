package setupapi

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/iam"
)

// MintState is the begin route's own state, for a case about the callback
// that has no reason to stand a company up to begin one.
func (f *AppFlow) MintState(handle string, by iam.Actor) (string, error) {
	return f.mintState(handle, by)
}

// RequirementCheck is the requirement check's handler, for a case about the
// caller it is handed past the route's own guard.
func (s *Service) RequirementCheck(w http.ResponseWriter, r *http.Request) { s.requirementCheck(w, r) }
