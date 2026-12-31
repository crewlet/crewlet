package setupapi

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/authz"
)

// RequirementCheck is the requirement check's handler, for a case about the
// caller it is handed past the route's own guard.
func (s *Service) RequirementCheck(w http.ResponseWriter, r *http.Request) { s.requirementCheck(w, r) }

// ChecksEnded returns once every check this node was making has ended, for a case
// about what one left.
func (s *Service) ChecksEnded() { s.checks.running.Wait() }

// ChecksOnTheirWay is how many checks this node is making.
func (s *Service) ChecksOnTheirWay() int {
	s.checks.mu.Lock()
	defer s.checks.mu.Unlock()
	return len(s.checks.making)
}

// RefuseSecretWrites has s refuse `secrets.write` to everybody, whatever else they may do.
func (s *Service) RefuseSecretWrites() {
	guard := s.guard
	s.guard = func(r *http.Request, p authz.Policy) authz.Decision {
		if p.Action == authz.ActionSecretWrite {
			return authz.Decision{Reason: authz.ReasonEverybody}
		}
		return guard(r, p)
	}
}
