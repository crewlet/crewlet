package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// WHO CAN'T ANSWER AN EMAIL IS TOLD NOTHING ABOUT IT, and who can hears before the first word
// what the check will ask: that a promise needs a source, what never leaves, whom it may write to
// first, and what the engine writes itself. Every round that the check asks for keeps somebody waiting.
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
			"password", "advertisement", "company's plans", "a person's to decide", "AI agent of the company",
			"the company's own work needs it", "never to win a customer", "who asked you for it"} {
			if tc.told && !strings.Contains(text, rule) {
				t.Errorf("%s: the section says nothing of %q:\n%s", name, rule, text)
			}
		}
	}
}

// WHAT THE COMPANY'S SETTINGS TELL AN AGENT IS WHAT ITS EMAIL MAY REST ON, all of it, as its
// prompt has it: a rule that is missing here is one that the check takes for made up. Of its
// colleagues nothing is among it, since nobody outside is told who they are.
//
// Mutation: leave a section out, or add the roster.
func TestTheCompanysWordsAreWhatAnEmailMayRestOn(t *testing.T) {
	t.Parallel()
	s := engineer()
	company, seat, unit := s.Org, s.Role, s.unit()
	company.Mission, company.Vision, company.Policies = "Lamps for all.", "Light by 2030.", []string{"Returns are free for 30 days."}
	seat.Goal, seat.Backstory = "Answer within a day.", "Ten years of lamps."
	seat.Responsibilities, seat.BehavioralGuidelines = []string{"Refunds up to 50 euros."}, []string{"Say you, not Sir."}
	unit.Purpose, unit.Goals = "Look after customers.", []string{"No email waits for two days."}
	words := CompanyWords(s)
	for _, told := range []string{company.Mission, company.Vision, company.Policies[0], seat.Goal, seat.Backstory,
		seat.Responsibilities[0], seat.BehavioralGuidelines[0], unit.Purpose, unit.Goals[0]} {
		if !strings.Contains(words, told) {
			t.Errorf("the company's words lack %q:\n%s", told, words)
		}
	}
	if manager := s.manager(); manager == nil || strings.Contains(words, manager.Name) {
		t.Errorf("the company's words name a colleague, %v:\n%s", manager, words)
	}
	if words := CompanyWords(Seat{}); words != "" {
		t.Errorf("of no seat the company says %q", words)
	}
}
