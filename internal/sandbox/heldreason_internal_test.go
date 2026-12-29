package sandbox

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A DENIAL BY DELEGATES REACHES THE RUN AS THEIR WORDS, naming each who gave a reason,
// and nobody else's answer does: a person's is their instruction, an allow and the
// engine's own answer hold only the engine's sentence, and a seat's withdrawal is its
// own.
//
// Mutation: leave the label out, or label by the choice alone.
func TestADelegatesDenialIsLabelledAsTheirs(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", LaunchID: "launch-1", AgentHandle: "swe", HeldCall: &HeldCall{ID: "held-1",
		Delegation: &HeldDelegation{Rule: 1, Delegates: []string{"security", "ops"},
			Given: []HeldVerdict{{By: "security", Reason: "no"}, {By: "ops", Reason: "nor I"}}}}}
	theirs := provenance.DelegatedAnswer("security", "ops")
	agent := string(iam.ActorAgent)
	for name, c := range map[string]struct {
		words AnswerWords
		want  *provenance.Label
	}{
		"delegates deny":     {AnswerWords{Text: "no nor I", Choice: HeldDeny, By: "ops", ByKind: agent}, &theirs},
		"delegates allow":    {AnswerWords{Text: "Decided.", Choice: HeldOnce, By: "ops", ByKind: agent}, nil},
		"a person denies":    {AnswerWords{Text: "no", Choice: HeldDeny, By: "founder", ByKind: string(iam.ActorHuman)}, nil},
		"the engine answers": {AnswerWords{Text: "Merged.", Choice: HeldDeny, By: "engine", ByKind: string(iam.ActorSystem)}, nil},
		"the seat withdraws": {AnswerWords{Text: "not needed", Choice: HeldDeny, By: "swe", ByKind: agent}, nil},
	} {
		if asked := (&Coordinator{}).askedWith(run, c.words); !reflect.DeepEqual(asked.Label, c.want) {
			t.Errorf("%s: labelled %+v, want %+v", name, asked.Label, c.want)
		}
	}
}
