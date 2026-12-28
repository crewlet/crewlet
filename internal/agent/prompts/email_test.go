package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// WHO CAN'T ANSWER AN EMAIL IS TOLD NOTHING ABOUT IT, and who can hears before the first word
// what the check will ask: that a promise needs a source, what never leaves, and what the
// engine writes itself. Every round that the check asks for keeps somebody waiting.
//
// Mutation: render the section whatever the run is offered, gate it on what a surface merely
// holds, or leave one of the rules out.
func TestTheRulesOfEmailAreToldToWhoCanAnswerOne(t *testing.T) {
	t.Parallel()
	both := []string{toolname.SendEmail, toolname.CloseEmail}
	for name, tc := range map[string]struct {
		offered []string
		told    bool
	}{
		"no email":        {offered: []string{toolname.CallMeet}},
		"only one of two": {offered: both[:1]},
		"email":           {offered: both, told: true},
	} {
		text, ok := slice(BuildExecutor(engineer(), ExecutorInput{AvailableTools: both, OfferedTools: tc.offered}), KeyEmail)
		if ok != tc.told {
			t.Errorf("%s: the rules are told %v, want %v", name, ok, tc.told)
		}
		for _, rule := range []string{"`" + toolname.SendEmail + "`", "`" + toolname.CloseEmail + "`", "plain text", "bears out",
			"password", "advertisement", "company's plans", "a person's to decide", "AI agent of the company"} {
			if tc.told && !strings.Contains(text, rule) {
				t.Errorf("%s: the section says nothing of %q:\n%s", name, rule, text)
			}
		}
	}
}
