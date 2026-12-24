package advisor

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
)

// ClassTurnFailed is the owner's: work that ended on a failed turn, again and
// again for one cause the engine recorded.
const ClassTurnFailed Class = "turn.failed"

const (
	// minFailedTurns is three a week: one is a slip, and two can be chance.
	minFailedTurns = 3
	// outageSpan is how far apart the first and the last failure stand where a
	// wait ends the cause: half a day, longer than an outage usually lasts, since
	// one that is over leaves nothing to change.
	outageSpan = 12 * time.Hour
)

// FailedTurn is the turn one piece of work in the window ended on, which failed:
// whose it was, when it ended, and the kind it failed with.
type FailedTurn struct {
	Seat, Turn, Kind string
	At               time.Time
}

// failure is what the Advisor says of one kind of failed turn: how the headline
// ends, what Ask Crewlet reads first, and whether a wait can end it.
type failure struct {
	because, look string
	passes        bool
}

// failures is every kind of failed turn a finding is raised for, by the word the
// engine records: a turn's own ([types.AgentTurnCompleted.ErrorKind]), its last
// run's ([types.ExecutorCollected.ErrorKind]) where the rounds ran out on one
// that failed, or why its run was lost ([types.ExecutorFailed.Reason]). A
// provider's and a sandbox's words are spelled out, since this package imports
// neither. A kind missing here is somebody else's to say or nobody's:
// internal/api/queries' TestEveryKindOfFailureIsSortedOnce says whose each is.
var failures = map[string]failure{
	string(types.GuardRequestRefused): {because: "their model's provider refused the request",
		look: "the provider's own message, which says what it refused: often one tool's definition or a model setting"},
	string(types.GuardDepthCap): {because: "the work had passed through too many agents",
		look: "who handed the work to whom, and `turn_engine.delegation_depth_limit`"},
	string(types.GuardScheduledTimeout): {because: "their schedule's time limit ran out",
		look: "what the job spent its time on, and the schedule's `timeout_seconds`"},
	types.ExecutorFailureDeadline: {because: "their schedule's time limit ran out before the work was reviewed",
		look: "what held the review up, such as a usage limit, a spent budget or a pause, and the schedule's " +
			"`timeout_seconds`"},
	types.ExecutorErrorLaunchFailed: {because: "their runs broke off before they finished", passes: true,
		look: "the error each turn's last run ended with"},
	types.ExecutorFailureCollect: {because: "their sandbox could not be read once its run had finished", passes: true,
		look: "the host or cluster their sandboxes run on, and what each run had pushed before it was lost"},
	types.ExecutorFailureRelaunchFailed: {because: "the next run of their work could not be started", passes: true,
		look: "the error each launch ended with, and whether the coordination store and the sandboxes' host answered then"},
	types.ExecutorErrorContextExhausted: {because: "their work no longer fit the model's context",
		look: "what filled it: a long conversation, a large answer from a tool, or a model with a small context"},
	types.ExecutorErrorResumeRefused: {because: "their harness refused to go on with its own session",
		look: "the harness's own message, and whether another release of it takes the session"},
	"server": {because: "their model gave no usable answer", passes: true,
		look: "the error each turn ended with, and whether the agents have a fallback on another account or vendor"},
	"timeout": {because: "something they waited for did not answer in time", passes: true,
		look: "what each turn waited for, and the `timeout_seconds` of its model's entry"},
	"profile_drift": {because: "Crewlet could not read their harness's answers",
		look: "which release of the harness is installed, and whether a newer Crewlet reads it"},
	"oversize": {because: "their instructions are longer than their harness keeps",
		look: "how long each agent's instructions are, and what in them can go or move to a page it reads"},
	"fatal": {because: "the server could not start their model's harness",
		look: "the error each turn ended with, such as a harness that is missing or a directory it cannot write"},
	"sandbox_setup_unavailable": {because: "a download their sandbox's setup makes did not answer", passes: true,
		look: "the commands in `providers.sandbox.setup`, and whether the image can hold what they download"},
	"sandbox_provider_unavailable": {because: "the runtime their sandboxes run on did not answer", passes: true,
		look: "that runtime or cluster, and the error each turn ended with"},
}

// RaisesFailure reports whether a turn that failed with kind counts towards a
// finding of [ClassTurnFailed].
func RaisesFailure(kind string) bool {
	_, raised := failures[kind]
	return raised
}

// FailureKinds is every kind [ClassTurnFailed] is raised for, sorted.
func FailureKinds() []string { return slices.Sorted(maps.Keys(failures)) }

// turnFailed is one finding per kind [minFailedTurns] pieces of work ended on,
// the seats whose work it was inside it. A kind a wait can end is raised only
// where its failures stand [outageSpan] apart.
func turnFailed(c *config.Company, ev Evidence) []Finding {
	byKind := map[string][]FailedTurn{}
	for _, t := range ev.Failures {
		if RaisesFailure(t.Kind) {
			byKind[t.Kind] = append(byKind[t.Kind], t)
		}
	}
	var out []Finding
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		failed, said := byKind[kind], failures[kind]
		slices.SortStableFunc(failed, func(a, b FailedTurn) int { return b.At.Compare(a.At) })
		if len(failed) < minFailedTurns ||
			(said.passes && failed[0].At.Sub(failed[len(failed)-1].At) < outageSpan) {
			continue
		}
		seats, turns := map[string]int64{}, make([]string, 0, len(failed))
		for _, t := range failed {
			seats[t.Seat]++
			turns = append(turns, t.Turn)
		}
		many := turnsOfAgents(int64(len(turns)), int64(len(seats)))
		f := stallFinding(ClassTurnFailed, AreaSetup, Subject{Kind: SubjectCompany}, many,
			[]Fact{{Key: "turns", Value: int64(len(turns))}, {Key: "seats", Value: int64(len(seats))}},
			recordsOf(RecordTurn, turns),
			Fix{Kind: FixAskCrewlet, Options: []Option{},
				Sentence:  "Let Ask Crewlet read what the turns ended on and draft the change that stops it.",
				Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
				Prompt: fmt.Sprintf("In the last 7 days %s failed because %s (`%s`). Read the turns this finding "+
					"names and what each of them ended on. Look first at %s. Tell me what causes it, and draft the "+
					"change to the company's settings that stops it. If no setting can stop it, tell me exactly what "+
					"I have to do. Show me the change before making it.", many, said.because, kind, said.look)})
		f.Focus = kind
		f.Seats = seatShares(c, seats, UnitTurns)
		out = append(out, f)
	}
	return out
}

// turnsOfAgents is how many turns a finding is about, and whose.
func turnsOfAgents(turns, seats int64) string {
	return countSaid(int(turns), "turn", "turns") + " of " + countSaid(int(seats), "agent", "agents")
}
