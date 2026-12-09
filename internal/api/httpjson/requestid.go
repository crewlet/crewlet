package httpjson

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/logging"
)

// RequestIDs gives every request an id and answers it in [RequestIDHeader]:
// the caller's (or a proxy's) where it is one token
// ([logging.ValidRequestID]), else a minted UUID. The id is bound onto the
// request's context, so every line logged through it carries `request_id`.
// Wrapped around every listener the engine serves, once.
func RequestIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestIDHeader)
		if !logging.ValidRequestID(id) {
			id = uuid.NewString()
		}
		w.Header().Set(RequestIDHeader, id)
		next.ServeHTTP(w, r.WithContext(logging.WithRequestID(r.Context(), id)))
	})
}
