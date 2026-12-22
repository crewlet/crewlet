package advisor

import "fmt"

// ClassEngineError is the owner's: something in the engine keeps failing, under the name
// of the error it logs.
const ClassEngineError Class = "engine.error"

// EngineError is one error the fleet keeps logging: its fixed name, how often it came
// within the last hour, and on how many nodes.
type EngineError struct {
	Name         string
	Lines, Nodes int
}

// engineError is one finding per name, so that dismissing one that is known to come back
// hides no other. What the lines said is left to the finding's page and to whoever looks
// into it: the words can quote whoever answered, and a prompt a person sends is not where
// somebody else's words go.
func engineError(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, e := range ev.Errors {
		f := stallFinding(ClassEngineError, AreaSetup, Subject{Kind: SubjectCompany}, e.Name,
			[]Fact{{Key: "error_lines", Value: int64(e.Lines)}, {Key: "error_nodes", Value: int64(e.Nodes)}}, nil,
			Fix{Kind: FixAskCrewlet, Options: []Option{},
				Sentence:  "Let Ask Crewlet find what causes it and draft the change that stops it.",
				Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
				Prompt: fmt.Sprintf("Crewlet keeps logging the error `%s`: %s in the last hour, on %s. Read what "+
					"each server said of it, in the engine's errors of the last hour. Tell me what causes it, and "+
					"draft the change that stops it: to the company's settings, or to a server's own. If no setting "+
					"can stop it, tell me exactly what I have to do. Show me the change before making it.", e.Name,
					countSaid(e.Lines, "time", "times"), countSaid(e.Nodes, "server", "servers"))})
		f.Focus = e.Name
		out = append(out, f)
	}
	return out
}
