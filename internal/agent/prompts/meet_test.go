package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// THE MEET CONTRACT IS TOLD ONLY TO A RUN OFFERED THE TOOLS IT NAMES. A run
// offered none of the meet tools reads no meet section; one offered the tools
// used inside a meet reads how to read a colleague's message and how a meet
// ends; only one offered `call_meet` too reads what to weigh before writing
// rather than meeting and what to do when a meet cannot start. A surface that
// holds `call_meet` for a rebuild without offering it, as at the depth limit,
// is told nothing of calling. No section tells a run to act on a mark in a
// colleague's words: whether to meet is weighed, never read off the text.
//
// Mutation: gate the section on the surface's universe (AvailableTools), render
// the call's paragraphs whatever the offer, drop when to meet, or tell a run
// to meet whoever marks a question open to one, and this goes red.
func TestTheMeetContractIsToldOnlyToARunOfferedTheToolsItNames(t *testing.T) {
	t.Parallel()
	every := append(MeetTools(), toolname.CallMeet)
	for name, tc := range map[string]struct {
		in            ExecutorInput
		section, call bool
	}{
		"offered none":    {in: ExecutorInput{AvailableTools: every}},
		"inside a meet":   {in: ExecutorInput{AvailableTools: every, OfferedTools: MeetTools()}, section: true},
		"may call a meet": {in: ExecutorInput{AvailableTools: every, OfferedTools: every}, section: true, call: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text, ok := slice(BuildExecutor(engineer(), tc.in), KeyMeet)
			if ok != tc.section {
				t.Fatalf("the meet section renders %v, want %v", ok, tc.section)
			}
			if !ok {
				return
			}
			if !strings.Contains(text, MeetWeigh) || !strings.Contains(text, "`"+toolname.AnswerMeetOutcome+"`") {
				t.Errorf("the section does not say how a message is read and how a meet ends:\n%s", text)
			}
			for _, want := range []string{"`" + toolname.CallMeet + "`", MeetWhen,
				"write your question where you would without a meet"} {
				if strings.Contains(text, want) != tc.call {
					t.Errorf("the section says %q %v, want %v:\n%s", want, !tc.call, tc.call, text)
				}
			}
			if strings.Contains(text, "open to a meet") {
				t.Errorf("the section asks for a mark to be written or obeyed in a colleague's words:\n%s", text)
			}
		})
	}
}

// THE MEET CONTRACT'S MEASURE IS THE SECTION A RUN OFFERED EVERY MEET TOOL
// READS: internal/engine's launch floor test charges MeetContractTokens beside
// a minimal seat's tools, so a measure of less than the prompt sends would
// leave the floor short. The section's text is compared, not its tokens: the
// separators around it are its neighbours' as much as its own.
//
// Mutation: measure the contract without `call_meet`, add a part under the
// meet's heading that meetSection does not return, or answer a figure of its
// own from MeetContractTokens, and this goes red.
func TestTheMeetContractsMeasureIsTheSectionARunOfferedEveryMeetToolReads(t *testing.T) {
	t.Parallel()
	every := append(MeetTools(), toolname.CallMeet)
	text, ok := slice(BuildExecutor(engineer(), ExecutorInput{AvailableTools: every, OfferedTools: every}), KeyMeet)
	if !ok {
		t.Fatal("a run offered every meet tool reads no meet section")
	}
	if got, want := strings.Trim(meetContract(), "\n"), strings.Trim(text, "\n"); got != want {
		t.Errorf("the meet contract measured is\n%s\nand the section the run reads is\n%s", got, want)
	}
	if got, want := MeetContractTokens(), approxTokens(meetContract()); got != want {
		t.Errorf("MeetContractTokens answers %d, and the contract measures %d", got, want)
	}
}
