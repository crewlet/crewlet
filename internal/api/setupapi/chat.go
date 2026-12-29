package setupapi

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// workingStatus is when an agent shows that it is working on a message, asked
// among the settings of an app that shows it. The answer is the company's own
// (`chat.typing_status`) and counts on every chat its agents are written to on.
// The field has the name of its place: no setting of a module's can, since that
// holds a dot.
func workingStatus(chat config.Chat) setup.Requirement {
	req := setup.Requirement{
		Field:      "chat.typing_status",
		Label:      "Working indicator",
		Kind:       setup.KindChoice,
		ConfigPath: "chat.typing_status",
		Choices:    workingStatuses(),
		// PRESELECTED, because a required-looking picker reading "Choose
		// one" over a field that already has an answer asks a question the
		// engine has already settled. It is the first choice for the same
		// reason it is the default.
		Default: string(config.StatusAlways),
		Hint:    vendortext.Plain("Whether an agent shows that it is working before it answers."),
	}
	req.Present, req.Resolved, req.Stored = setup.Plain(string(chat.TypingStatus))
	return req
}

// workingStatuses are the answers, from the config package's own list so a
// value it accepts and a value this offers can never diverge.
func workingStatuses() []setup.Choice {
	labels := map[config.WorkingStatus]string{
		config.StatusAlways:    "On every message it takes up",
		config.StatusAddressed: "Only where somebody is waiting on this agent",
	}
	out := make([]setup.Choice, 0, len(config.WorkingStatuses))
	for _, status := range config.WorkingStatuses {
		label := labels[status]
		if label == "" {
			label = string(status)
		}
		out = append(out, setup.Choice{Value: string(status), Label: label})
	}
	return out
}
