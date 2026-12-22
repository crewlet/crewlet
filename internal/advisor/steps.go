package advisor

import (
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/runstep"
)

// ClassStepRepeated is the owner's: one step of the agents' runs that went wrong
// alike in several turns, as the turns' reviews marked it ([runstep.Mark]).
const ClassStepRepeated Class = "step.repeated"

// minMarkedTurns is three turns a week: of the 95 problems 220 sessions met, 74
// were met in one session and 8 in two, which is a slip and a coincidence.
const minMarkedTurns = 3

// MarkedStep is one problem a turn's review marked: which it is
// ([runstep.Mark.Problem]) and the cause the review gave.
type MarkedStep struct {
	Seat, Turn string
	Cause      runstep.Cause
	Problem    string
}

// stepRepeated is one finding per problem that [minMarkedTurns] turns' reviews
// or more put down to the setup or the agent, the seats it went wrong on inside
// it. A turn counts once, under the cause THE NEWEST OF ITS REVIEWS to mark the
// problem gave: that one judged the most of its work, and it is the one the
// finding's page shows. The finding holds no word of a step: those are read off
// the turns it names.
func stepRepeated(c *config.Company, ev Evidence) []Finding {
	type tally struct {
		turns []string // newest first, as the marks are
		seats map[string]int64
		by    map[runstep.Cause]int64
	}
	type met struct{ problem, turn string }
	problems, spoken := map[string]*tally{}, map[met]bool{}
	for _, m := range ev.Marks {
		if spoken[met{m.Problem, m.Turn}] {
			continue
		}
		spoken[met{m.Problem, m.Turn}] = true
		if m.Cause != runstep.CauseSetup && m.Cause != runstep.CauseAgent {
			continue
		}
		t := problems[m.Problem]
		if t == nil {
			t = &tally{seats: map[string]int64{}, by: map[runstep.Cause]int64{}}
			problems[m.Problem] = t
		}
		t.turns = append(t.turns, m.Turn)
		t.seats[m.Seat]++
		t.by[m.Cause]++
	}
	var out []Finding
	for _, problem := range slices.Sorted(maps.Keys(problems)) {
		t := problems[problem]
		if len(t.turns) < minMarkedTurns {
			continue
		}
		turns, seats := int64(len(t.turns)), int64(len(t.seats))
		setup, agent := t.by[runstep.CauseSetup], t.by[runstep.CauseAgent]
		f := stallFinding(ClassStepRepeated, AreaSetup, Subject{Kind: SubjectCompany}, turnsOfAgents(turns, seats),
			[]Fact{{Key: "turns", Value: turns}, {Key: "seats", Value: seats},
				{Key: "setup_turns", Value: setup}, {Key: "agent_turns", Value: agent}},
			recordsOf(RecordTurn, t.turns),
			Fix{Kind: FixAskCrewlet, Options: []Option{},
				Sentence:  "Read the steps with Ask Crewlet, and let it draft the change that stops them.",
				Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
				Prompt: fmt.Sprintf("In the last 7 days the same step went wrong in %s, and %s. Read this finding's "+
					"steps, and the turns they are from where the steps say too little. Tell me what causes it, and "+
					"draft the change to the company's settings that stops it: an instruction, a tool, an access, a "+
					"model or a limit. If no setting can stop it, tell me exactly what I have to do. Show me the "+
					"change before making it.", turnsOfAgents(turns, seats), pointedTo(setup, agent, seats))})
		f.Focus = problem
		f.Seats = seatShares(c, t.seats, UnitTurns)
		out = append(out, f)
	}
	return out
}

// pointedTo is what the reviews of a step's turns put it down to.
func pointedTo(setup, agent, seats int64) string {
	agents := "the agent"
	if seats > 1 {
		agents = "the agents"
	}
	switch {
	case agent == 0:
		return "their reviews point to the setup"
	case setup == 0:
		return "their reviews point to " + agents
	}
	return fmt.Sprintf("%d of their reviews point to the setup and %d to %s", setup, agent, agents)
}
