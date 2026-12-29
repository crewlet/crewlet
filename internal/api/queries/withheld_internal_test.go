package queries

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// THE EVENT LOG STAYS OPEN WHILE THE AUDIT LOG IS WITHHELD, the runtime audit's
// rows (`source=operator`) included: the audit log withheld is the identity
// trail and the artifact trail, and the event log is the company's record of
// what ran (ADR-0209). List and axis alike.
//
// Mutation: refuse the runtime audit's source while the audit log is
// withheld, and its read is refused.
func TestTheEventLogStaysOpenWhileTheAuditLogIsWithheld(t *testing.T) {
	t.Parallel()
	held := coord.Withholding{Features: []coord.Feature{coord.FeatureAuditLog}}
	s := Sources{Events: newPagedLog(nil), Withheld: held.Refuse}
	for _, source := range []string{types.OperatorSource, "agent", ""} {
		params := Params{values: map[string]any{"source": source, "bucket": "hour"}}
		if _, err := s.events(t.Context(), params); err != nil {
			t.Errorf("the event log of source %q while the audit log is withheld: %v, want it read", source, err)
		}
		// THE AXIS READS THE SAME FILTERS ([Sources.eventFilters]).
		if _, err := s.eventFilters(t.Context(), params, s.emailWords()); err != nil {
			t.Errorf("the event series' filters of source %q while the audit log is withheld: %v, "+
				"want them read", source, err)
		}
	}
}
