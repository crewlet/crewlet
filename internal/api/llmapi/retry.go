package llmapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// Still is the window a probe met again.
type Still struct {
	Until    time.Time  `json:"until"`
	ResetsAt *time.Time `json:"resets_at"`
	Window   string     `json:"window"`
	Said     string     `json:"said,omitempty"`
}

// retry serves POST /llm/providers/{key}/retry and `/clear`, neither of which
// takes a body: a retry makes one call on the answering node and clears every
// node's sit-out only if it answered; a clear ends it at once, and every parked
// chain naming the entry probes again.
func (s *Service) retry(mode coord.ModelRetryMode) func(http.ResponseWriter, *http.Request, *types.ModelActed) {
	return func(w http.ResponseWriter, r *http.Request, _ *types.ModelActed) {
		key := r.PathValue("key")
		if !decode(w, r, &struct{}{}, "empty") {
			return
		}
		_, active, ok := s.activeEntry(w, r, key)
		if !ok {
			return
		}
		if active == nil {
			notFound(w, key)
			return
		}
		retried, err := s.engine.RetryModel(r.Context(), key, mode, actor(r))
		switch {
		case errors.Is(err, ErrNoSuchModel):
			notFound(w, key)
			return
		case errors.Is(err, ErrNotSittingOut):
			httpjson.FailWith(w, http.StatusConflict, httpjson.CodeNotSittingOut, map[string]string{
				"detail": "no live node reports " + key + " sitting out"})
			return
		case err != nil:
			s.fail(w, "retry the model", err)
			return
		}
		var still *Still
		if sit := retried.Still; sit != nil {
			still = &Still{Until: sit.Until, Window: sit.Window, Said: sit.Said}
			if !sit.ResetsAt.IsZero() {
				at := sit.ResetsAt
				still.ResetsAt = &at
			}
		}
		answer := map[string]any{"cleared": retried.Cleared, "node": retried.Node, "still": still}
		if retried.Failed != "" {
			// A PROBE THAT FAILED FOR ANOTHER REASON clears nothing, and says
			// why, so the person tests the model rather than retrying again.
			answer["failed"] = retried.Failed
		}
		httpjson.Write(w, http.StatusOK, answer)
	}
}
