package personpush

import (
	"cmp"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// Run is an agent's run parked on a question or on a call or a step somebody approves.
type Run struct {
	sandbox.PendingRun

	// Since is when it came to wait on whoever answers it now, zero where
	// nothing says.
	Since time.Time

	// Asks and Names say whether the reader may be shown what it asks, and the
	// work item it is about.
	Asks, Names bool
}

// Parked is a parked run as the person who answers it is told of it.
func Parked(names Names, run Run) Item {
	on := ""
	if run.Names && run.WorkItem != nil && run.WorkItem.Key != "" {
		on = " on " + run.WorkItem.Key
	}
	// THE AGENT ALWAYS, by its role's name where its seat left the chart.
	who := cmp.Or(names(run.AgentHandle), run.Role, run.AgentHandle)
	// ONE QUESTION, ONE THING: a run asks again on another launch, and holds
	// one call after another on the same one.
	item := Item{Source: SourceRuns, ID: run.TurnID + "/" + run.LaunchID, Group: GroupNeedsYou, At: run.Since,
		Title: who + " needs your answer" + on, Open: addressOf(runAddress, run.TurnID)}
	if run.HeldCall != nil {
		item.ID += "/" + run.HeldCall.ID
	}
	if run.HeldCall != nil || run.HarnessPrompt != nil {
		item.Title = who + " asks for your approval" + on
	}
	if run.Asks {
		item.Text = asked(names, run.PendingRun)
	}
	return item
}

// asked is what a parked run asks, in a line.
func asked(names Names, run sandbox.PendingRun) string {
	// THE ENGINE WORDS A HELD CALL'S QUESTION and a harness's prompt, naming the agent
	// by its handle.
	if run.HeldCall != nil {
		return names.named(run.Question, run.AgentHandle)
	}
	if run.HarnessPrompt != nil {
		return names.named(plain(run.Question), run.AgentHandle)
	}
	if run.Decision != nil {
		if question := plain(run.Decision.Question); question != "" {
			return question
		}
	}
	return opening(run.Question)
}
