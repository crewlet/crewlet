package builtin

import "github.com/crewlet/crewlet/internal/meet"

// meetReasons is each [meet.Reason] as a model is told it, after "cannot
// join:" or "left:".
var meetReasons = map[meet.Reason]string{
	meet.ReasonPaused:           "it is paused",
	meet.ReasonCompanyHeld:      "the company is on hold",
	meet.ReasonNoTurnEngine:     "no turn of it can run here",
	meet.ReasonOutOfBudget:      "its token budget is spent",
	meet.ReasonModelsAtLimit:    "its models are at a limit",
	meet.ReasonAtCapacity:       "every run it may have at once is on other work",
	meet.ReasonNoRoom:           "there is no room for another of its runs now",
	meet.ReasonBusyOnWork:       "its run on this work cannot take a message now",
	meet.ReasonDepth:            "the chain of calls is at its depth limit",
	meet.ReasonNotReachable:     "your seat may not call it",
	meet.ReasonUnavailable:      "Crewlet could not tell whether it can join",
	meet.ReasonNoNode:           "no node runs it now",
	meet.ReasonEnded:            "its turn ended",
	meet.ReasonLost:             "its run was lost",
	meet.ReasonStopped:          "its run was stopped",
	meet.ReasonLeft:             "it chose to",
	meet.ReasonConversationHeld: "a person is holding the conversation its turn would continue",
	meet.ReasonFinishingWork:    "it chose to finish what it is working on first",
	meet.ReasonSavingUsage:      "it chose to keep what is left of its usage for what it is working on",
}

// ReasonSaid is r as a model is told it. Exported for the engine's own
// messages in a meet, so a seat out of it is said one way.
func ReasonSaid(r meet.Reason) string {
	if said, ok := meetReasons[r]; ok {
		return said
	}
	return "Crewlet could not tell why"
}
