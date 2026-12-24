package advisor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// ClassEngineError is the owner's: something in the engine keeps failing, under the name
// of the error it logs.
const ClassEngineError Class = "engine.error"

// EngineError is one error the fleet keeps logging: its fixed name, how often it came
// within the last hour, on how many nodes, and the alarms it is put down to, sorted.
type EngineError struct {
	Name         string
	Lines, Nodes int
	ExplainedBy  []string
}

// engineError is one finding per name, so that dismissing one that is known to come back
// hides no other. What the lines said is left to the finding's page and to whoever looks
// into it: the words can quote whoever answered, and a prompt a person sends is not where
// somebody else's words go. One put down to an alarm that stands is that alarm's to find.
func engineError(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, e := range ev.Errors {
		if len(e.ExplainedBy) > 0 {
			continue
		}
		f := stallFinding(ClassEngineError, AreaSetup, Subject{Kind: SubjectCompany}, e.Name,
			[]Fact{{Key: "error_lines", Value: int64(e.Lines)}, {Key: "error_nodes", Value: int64(e.Nodes)}}, nil,
			Fix{Kind: FixAskCrewlet, Options: []Option{},
				Sentence:  "Let Ask Crewlet find what causes it and draft the change that stops it.",
				Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
				Prompt: fmt.Sprintf("Crewlet keeps logging the error `%s`: %s in the last hour, on %s. Read what "+
					"each server said of it, in the engine's errors of the last hour, and what changed in the day "+
					"before it began. Tell me what causes it, and draft the change that stops it: to the company's "+
					"settings, or to a server's own. If no setting can stop it, tell me exactly what I have to do. "+
					"Show me the change before making it.", e.Name,
					countSaid(e.Lines, "time", "times"), countSaid(e.Nodes, "server", "servers"))})
		f.Focus = e.Name
		out = append(out, f)
	}
	return out
}

// cutExplained marks on answer each error put down to an alarm ([Cut]): it goes on, so the
// finding it had before the alarm was raised stays, and no other opens beside the alarm's.
func cutExplained(answer *Answer, ev Evidence) {
	var said []words.Said
	for _, e := range ev.Errors {
		if len(e.ExplainedBy) == 0 {
			continue
		}
		answer.Partial = append(answer.Partial, Cut{Key: Key(Finding{Class: ClassEngineError,
			Subject: Subject{Kind: SubjectCompany}, Focus: e.Name})})
		by := make([]words.Said, len(e.ExplainedBy))
		for i, kind := range e.ExplainedBy {
			by[i] = words.Said(kind)
		}
		said = append(said, words.Said(fmt.Sprintf("%s (%s)", e.Name, words.And(by))))
	}
	if len(said) > 0 {
		answer.Silent = append(answer.Silent, Silence{Class: ClassEngineError, Reason: fmt.Sprintf("Put down to an "+
			"alarm that stands: %s.", words.And(said))})
	}
}
