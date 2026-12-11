package queries

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// THE RUNTIME AUDIT IS THE AUDIT LOG'S, refused while it is withheld, list and
// axis alike, and the rest of the event log is read as before; a record this
// node has not read is unavailable, never an answer.
//
// Mutation: drop the source check from the one filter reader, and the runtime
// audit is listed while withheld.
func TestTheRuntimeAuditIsRefusedWhileTheAuditLogIsWithheld(t *testing.T) {
	t.Parallel()
	held := coord.Withholding{Features: []coord.Feature{coord.FeatureAuditLog}}
	s := Sources{Events: newPagedLog(nil), Withheld: held.Refuse}
	for _, ask := range []func(Params) (any, error){
		func(p Params) (any, error) { return s.events(t.Context(), p) },
		func(p Params) (any, error) { return s.eventSeries(t.Context(), p) },
	} {
		_, err := ask(Params{values: map[string]any{"source": types.OperatorSource, "bucket": "hour"}})
		var refused *coord.FeatureWithheldError
		if !errors.As(err, &refused) || refused.Feature != coord.FeatureAuditLog {
			t.Errorf("the runtime audit while withheld: %v, want it refused naming the audit log", err)
		}
	}
	if _, err := s.eventFilters(Params{values: map[string]any{"source": "agent"}}); err != nil {
		t.Errorf("another source while the audit log is withheld: %v, want it read", err)
	}
	unread := Sources{Events: newPagedLog(nil), Withheld: func(coord.Feature) error {
		return coord.ErrUnavailable
	}}
	if _, err := unread.eventFilters(Params{values: map[string]any{"source": types.OperatorSource}}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("the runtime audit before the record is read: %v, want it unavailable", err)
	}
}
