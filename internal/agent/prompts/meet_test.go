package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// THE MEET CONTRACT IS TOLD ONLY TO A RUN OFFERED THE TOOLS IT NAMES. A run
// offered none of the meet tools reads no meet section; one offered the tools
// used inside a meet reads how to read a colleague's message and how a meet
// ends; only one offered `call_meet` too reads how to call one, what to do when
// it cannot start, and to call before answering a question open to a meet. A
// surface that holds `call_meet` for a rebuild without offering it, as at the
// depth limit, is told nothing of calling.
//
// Mutation: gate the section on the surface's universe (AvailableTools), or
// render the call's paragraphs whatever the offer, and this goes red.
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
			if !strings.Contains(text, MeetMessageRule) || !strings.Contains(text, "`"+toolname.AnswerMeetOutcome+"`") {
				t.Errorf("the section does not say how a message is read and how a meet ends:\n%s", text)
			}
			for _, want := range []string{"`" + toolname.CallMeet + "`", "say it is open to a meet",
				"call that meet before you answer in writing"} {
				if strings.Contains(text, want) != tc.call {
					t.Errorf("the section says %q %v, want %v:\n%s", want, !tc.call, tc.call, text)
				}
			}
		})
	}
}
