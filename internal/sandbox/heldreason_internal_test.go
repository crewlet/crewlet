package sandbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A DENIAL BY DELEGATES REACHES THE RUN AS THEIR WORDS, naming each who gave a reason,
// and nobody else's answer does: a person's is their instruction, an allow and the
// engine's own answer hold only the engine's sentence, and a seat's withdrawal is its
// own. OF EACH IT IS KEPT WHAT THEY ARE, so that nobody takes one for a person's word.
//
// Mutation: leave the label out, label by the choice alone, or lose what they are.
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
		c.words.Via = types.AnswerViaOperator
		asked := (&Coordinator{}).askedWith(run, c.words)
		if !reflect.DeepEqual(asked.Label, c.want) {
			t.Errorf("%s: labelled %+v, want %+v", name, asked.Label, c.want)
		}
		if asked.By != c.words.By || string(asked.ByKind) != c.words.ByKind {
			t.Errorf("%s: given by %q, which is %q, want %q and %q", name, asked.By, asked.ByKind, c.words.By, c.words.ByKind)
		}
	}
}

// A CALL IS PUT TO DELEGATES ONLY WITH THE CODE THEY ANSWER WITH, within its bound: held
// without one, a verdict that repeats none would be of the call it was shown.
//
// Mutation: admit a delegation that carries no code.
func TestACallIsPutToDelegatesOnlyWithTheirCode(t *testing.T) {
	t.Parallel()
	for code, admitted := range map[string]bool{"": false, "KRRJAWRR3VQFQPYIXAFM6ZOPVE": true,
		strings.Repeat("K", maxHeldCodeBytes+1): false} {
		held := HeldCall{Act: string(delegated.KindSSHOperate), Delegation: &HeldDelegation{Rule: 1,
			Delegates: []string{"security"}, Digest: strings.Repeat("d", heldDigestBytes), Code: code}}
		refused := slices.ContainsFunc(held.validate(nil), func(err error) bool {
			return strings.HasPrefix(err.Error(), "held_call.delegation ")
		})
		if refused == admitted {
			t.Errorf("a delegation with the code %q is refused: %v, want %v", code, refused, !admitted)
		}
	}
}
