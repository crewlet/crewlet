package checkrun

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// TestALogItsRedactionRefusedIsCountedRefused holds a kept log to one answer
// for each refusal of its redaction stream, a stretch decided early or a stage
// handed more than its bound: not kept, saying so, and counted refused
// ([metrics.CodeChecksWithheld]), never warned of as a log the store could
// not take. Neither is reachable from a box's output here: the stream refuses
// only past bounds a case cannot set from outside internal/redact.
//
// Mutation: leave either refusal's case out of logUnkept.
func TestALogItsRedactionRefusedIsCountedRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		why  string
	}{
		{"decided early", redact.ErrDecidedEarly, "its text could not be redacted in one pass"},
		{"a stage past its bound", redact.ErrStageBound, "a stage of its redaction was handed more than its bound"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec, err := metrics.New()
			if err != nil {
				t.Fatal(err)
			}
			a := attemptOf(gitlet.CheckDef{}, "web", nil)
			a.r.o.Metrics = rec
			why := a.logUnkept(t.Context(), 1<<20, fmt.Errorf("reading the log: %w", c.err))
			counted := map[string]uint64{}
			for _, s := range rec.Read() {
				if s.Name == metrics.CodeChecksWithheld {
					counted[s.Attrs["piece"]+"/"+s.Attrs["reason"]] += s.Total
				}
			}
			if !strings.HasPrefix(why, "its log was not kept: ") || !strings.HasSuffix(why, c.why) ||
				len(counted) != 1 || counted["log/refused"] != 1 {
				t.Errorf("a log its redaction refused (%s) is unkept as %q, counting %v; want it not kept, "+
					"saying %q, and counted refused once", c.name, why, counted, c.why)
			}
		})
	}
}
