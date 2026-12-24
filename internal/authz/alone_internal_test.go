package authz

import (
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
)

// NOBODY IS THERE FOR THE ENGINE, so a verb that needs a person present is never its to take,
// whether its row only reads or says it may be taken alone.
//
// Asked of rows made here: every one of the table that needs somebody and reads is on the
// human-only list as well, which refuses the engine first, so a walk over the table would not
// see this go.
//
// Mutation: forget the presence in engineBar, and every row below is the engine's.
func TestAVerbThatNeedsSomebodyPresentIsNeverTheEngines(t *testing.T) {
	t.Parallel()
	engine := iam.Principal{Kind: iam.KindEngine}
	for name, r := range map[string]rule{
		"reads":          {class: ClassAdmin, recency: iam.RecencyAny, assist: AssistRead},
		"is taken alone": {class: ClassAdmin, recency: iam.RecencyAny, assist: AssistApprove, alone: true},
	} {
		for _, presence := range Presences {
			r.presence = presence
			bar, barred := engineBar(engine, "made.here", r)
			if want := presence != PresenceOptional; barred != want || barred && bar.Reason != ReasonNotAlone {
				t.Errorf("a verb that %s, its presence %q: refused the engine %v as %q, want %v", name, presence,
					barred, bar.Reason, want)
			}
		}
	}
}
