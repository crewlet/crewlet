package prompts

import (
	"strings"
	"testing"
)

// A CUT-OFF LIST IS SAID TRUE OF ONE A READING THINNED TOO. A brief whose session
// was read leaves out the calls found in it, so the header of a cut-off list
// says the session may show some, that a call shown both is one call, and never
// that these are every call since the point.
//
// Mutation: say the calls are every one since the point, or that the session
// does not hold them, and this goes red.
func TestACutOffListIsSaidTrueOfOneAReadingThinnedToo(t *testing.T) {
	t.Parallel()
	for _, said := range []string{"## Calls this run made that the session above may not show",
		"shown both above and here is ONE call, made once", "ALREADY RAN"} {
		if !strings.Contains(calledSinceHeader, said) {
			t.Errorf("the header does not say %q:\n%s", said, calledSinceHeader)
		}
	}
	for _, unsaid := range []string{"every call", "they are", "past the point it ends", "\u2014"} {
		if strings.Contains(calledSinceHeader, unsaid) {
			t.Errorf("the header says %q:\n%s", unsaid, calledSinceHeader)
		}
	}
}

// A SUBAGENT'S CALLS ARE TOLD UNDER ITS NAME, in their own section after the
// calls after the point and before those shown again and the late ones: per
// subagent a heading (its agent id alone where nameless), its calls, and, after
// a successful `submit_work`, that it does not stand. No call listed, no
// heading; none at all, no section. The header claims nothing of the session,
// never that a call is shown twice.
//
// Mutation: drop the section, place it anywhere else, head a nameless subagent
// with an empty name, or drop a subagent's submission line, and this goes red.
func TestASubagentsCallsAreToldUnderItsName(t *testing.T) {
	t.Parallel()
	const (
		owed   = "- slack_history({\"channel\":\"C0\"}) → success (read)"
		listed = "- slack_post({\"text\":\"hi\"}) → success"
		first  = "- jira_create({\"summary\":\"one\"}) → success"
		second = "- submit_work({\"outcome\":\"delivered\"}) → success"
		shown  = "- slack_post({\"text\":\"held\"}) → success"
		late   = "- jira_create({\"summary\":\"the late one\"}) → success"
	)
	got := CalledAfter(AfterSave{HeldSubmission: true, Owed: owed, Calls: listed, Interrupted: true,
		Subagents: []SubagentCalls{{Agent: "a1", Name: `"survey the repo"`, Calls: first},
			{Agent: "b2", Calls: ""}, {Agent: "c3", Calls: second, Submission: true}},
		Shown: shown, Late: late})
	want := strings.Join([]string{heldSubmission, owedHeader + "\n" + owed, calledSinceHeader + "\n" + listed,
		subagentsHeader + "\n\n### Subagent a1: \"survey the repo\"\n" + first + "\n\n### Subagent c3\n" + second +
			"\n" + earlierSubmission,
		shownAgainHeader + "\n" + shown, lateCallsHeader + "\n" + late}, "\n\n")
	if got != want {
		t.Errorf("a brief with subagents' calls is told:\n%s\nwant:\n%s", got, want)
	}
	if got := CalledAfter(AfterSave{Late: late, Subagents: []SubagentCalls{{Agent: "b2"}}}); strings.Contains(got,
		subagentsHeader) {
		t.Errorf("a brief with no subagent's call listed is told the section:\n%s", got)
	}
	for _, unsaid := range []string{"ONE call", "shown both", "\u2014"} {
		if strings.Contains(subagentsHeader, unsaid) {
			t.Errorf("the subagents' header says %q:\n%s", unsaid, subagentsHeader)
		}
	}
}
