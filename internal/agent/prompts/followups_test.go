package prompts

import (
	"testing"

	"github.com/crewlet/crewlet/internal/toolname"
)

// A RUN IS SENT TO SCHEDULE_FOLLOWUP ONLY WHERE IT HOLDS IT: the section that
// says a run comes back to work later with the tool, and that its harness's
// own scheduling is off, renders as its own section for a surface holding
// `schedule_followup` and not at all for one without it, so no seat is sent
// to a tool it lacks, and a seat that has it is told before searching for it.
//
// Mutation: render it ungated, or drop it → red.
func TestTheFollowUpsSectionRendersOnlyWhereTheRunHoldsTheTool(t *testing.T) {
	t.Parallel()
	const heading = "## Coming back to work later"
	without := BuildExecutor(engineer(), ExecutorInput{AvailableTools: []string{toolname.SubmitWork}})
	excludes(t, without.Text, heading, "`"+toolname.ScheduleFollowUp+"`")
	if _, ok := slice(without, KeyFollowUps); ok {
		t.Errorf("a surface without %s carries a %q section", toolname.ScheduleFollowUp, KeyFollowUps)
	}

	with := BuildExecutor(engineer(), ExecutorInput{
		AvailableTools: []string{toolname.SubmitWork, toolname.ScheduleFollowUp}})
	section, ok := slice(with, KeyFollowUps)
	if !ok {
		t.Fatalf("a surface holding %s carries no %q section", toolname.ScheduleFollowUp, KeyFollowUps)
	}
	contains(t, section, heading, "`"+toolname.ScheduleFollowUp+"`", "scheduling, cron and loop tools are off")
}
