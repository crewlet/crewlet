package prompts

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// THE MEET CONTRACT IS TOLD ONLY TO A RUN OFFERED THE CALL IT NAMES: what to
// weigh before writing to a colleague rather than meeting, and why. A run offered
// only the tools used inside a meet, as at the depth limit, reads none of it: each
// message and each answer of those tools says how a meet goes on. It asks for no
// mark in a colleague's words: whether to meet is weighed, never read off a text.
//
// Mutation: gate the section on the surface's universe (AvailableTools), render
// it whatever the offer, drop when to meet, or tell a run to meet whoever marks a
// question open to one, and this goes red.
func TestTheMeetContractIsToldOnlyToARunOfferedTheCall(t *testing.T) {
	t.Parallel()
	inside := []string{toolname.SpeakInMeet, toolname.WaitInMeet, toolname.AnswerMeetOutcome}
	every := append(slices.Clone(inside), toolname.CallMeet)
	for name, tc := range map[string]struct {
		offered []string
		told    bool
	}{
		"offered none":    {},
		"inside a meet":   {offered: inside},
		"may call a meet": {offered: every, told: true},
	} {
		text, ok := slice(BuildExecutor(engineer(), ExecutorInput{AvailableTools: every, OfferedTools: tc.offered}),
			KeyMeet)
		if ok != tc.told {
			t.Errorf("%s: the meet section renders %v, want %v", name, ok, tc.told)
		}
		if tc.told && (!strings.Contains(text, MeetWhen) || !strings.Contains(MeetWhen, "`"+toolname.CallMeet+"`") ||
			strings.Contains(text, "open to a meet")) {
			t.Errorf("%s: the section does not say when to call a meet, or asks for a mark:\n%s", name, text)
		}
		for _, reason := range []string{"written answer waits for your turn to end and theirs to run",
			"comes back within your turn", "asking or answering"} {
			if tc.told && !strings.Contains(text, reason) {
				t.Errorf("%s: the section gives no reason to meet, without %q:\n%s", name, reason, text)
			}
		}
	}
}

// THE MEET CONTRACT'S MEASURE IS THE SECTION A RUN THAT MAY CALL READS:
// internal/engine's launch floor test charges MeetContractTokens beside a minimal
// seat's tools, so a measure of less than the prompt sends would leave the floor
// short. The section's text is compared, not its tokens: the separators around it
// are its neighbours' as much as its own.
//
// Mutation: add a part under the meet's heading that meetSection does not return,
// or answer a figure of its own from MeetContractTokens, and this goes red.
func TestTheMeetContractsMeasureIsTheSectionARunThatMayCallReads(t *testing.T) {
	t.Parallel()
	text, ok := slice(BuildExecutor(engineer(), ExecutorInput{OfferedTools: []string{toolname.CallMeet}}), KeyMeet)
	if !ok {
		t.Fatal("a run offered call_meet reads no meet section")
	}
	if got, want := strings.Trim(meetContract(), "\n"), strings.Trim(text, "\n"); got != want {
		t.Errorf("the meet contract measured is\n%s\nand the section the run reads is\n%s", got, want)
	}
	if got, want := MeetContractTokens(), approxTokens(meetContract()); got != want {
		t.Errorf("MeetContractTokens answers %d, and the contract measures %d", got, want)
	}
}
