package setupapi

import (
	"net/http"
)

// RequirementCheck is the requirement check's handler, for a case about the
// caller it is handed past the route's own guard.
func (s *Service) RequirementCheck(w http.ResponseWriter, r *http.Request) { s.requirementCheck(w, r) }
