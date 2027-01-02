package sandbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/textcut"
)

// # A harness's passes after the turn
//
// Some harnesses work on after their agent's turn ends (a memory pass, a skill
// review): the harness's work, never the agent's, which the turn's answer does
// not wait on. So a job has three phases: WORKING (the agent's turn, held as
// ADR-0213 says), FINISHING (the harness's passes alone) and OVER. A runner
// whose box can say so ([PassRunner]) writes a marker as its job enters
// FINISHING; its poll answers [JobFinishing], the answer is collected and the
// turn resumed at once, and the box runs on until the passes end or reach
// their bound. A second collection carries what they wrote and spent. See
// ADR-2865.

// HarnessPass is a harness pass that runs after its agent's turn: a named string,
// so one a newer box names is a value this build shows as it reads, never a
// panic.
type HarnessPass string

const (
	// PassMemory folds the session into the seat's memory (Qwen Code's
	// managed dream, Codex's memories, Hermes Agent's curator, OpenCode's
	// daily tidy-up).
	PassMemory HarnessPass = "memory"
	// PassSkillReview writes a skill the session taught (Qwen Code's auto
	// skill).
	PassSkillReview HarnessPass = "skill_review"
)

// HarnessPasses are the passes this build names.
var HarnessPasses = []HarnessPass{PassMemory, PassSkillReview}

// Valid reports whether p is a pass this build names.
func (p HarnessPass) Valid() bool { return slices.Contains(HarnessPasses, p) }

// NamedPasses is passes as the engine takes them from a box: those this build
// names, each once, in their order. A box's file is one its agent could write
// too, and the row's budget holds only named passes (rowbytes.go).
func NamedPasses(passes []HarnessPass) []HarnessPass {
	var named []HarnessPass
	for _, p := range passes {
		if p.Valid() && !slices.Contains(named, p) {
			named = append(named, p)
		}
	}
	return named
}

// PassesMax bounds the passes a marker or the box's record of them lists: no runner
// runs more than two, and a box's file is no list to read without end.
const PassesMax = 8

// PassWhyMax bounds the sentence the engine gives for ending a job's passes
// ([RunPasses.Why]): a line a person reads beside the outcome, and a share of
// the row's budget (rowbytes.go), never the ending's whole detail.
const PassWhyMax = 200

// PassOutcome is how one pass ended.
type PassOutcome string

const (
	// PassDone is a pass that finished by itself.
	PassDone PassOutcome = "done"
	// PassCut is one its bound ended: the harness's own timeout, the passes'
	// bound, the turn's cap or its deadline, or its node's stop.
	PassCut PassOutcome = "cut"
	// PassCrashed is one that failed, or whose harness went mid-pass: only that
	// pass is lost.
	PassCrashed PassOutcome = "crashed"
	// PassStopped is one a person's stop ended.
	PassStopped PassOutcome = "stopped"
	// PassLost is one that went with the engine that watched it, or with its
	// box's host: what it wrote is not read.
	PassLost PassOutcome = "lost"
)

// PassOutcomes are the five.
var PassOutcomes = []PassOutcome{PassDone, PassCut, PassCrashed, PassStopped, PassLost}

// Valid reports whether o is an outcome this build names.
func (o PassOutcome) Valid() bool { return slices.Contains(PassOutcomes, o) }

// PassMark is what a job's box says as the job enters FINISHING
// ([PassRunner.PassMark]): the exit status the harness will end with, the passes
// it runs, and the bound it holds them to, which the engine caps at the
// runner's ([PassRunner.PassBound]).
type PassMark struct {
	Code   int
	Passes []HarnessPass
	Bound  time.Duration
}

// PassEnd is how one pass ended, as the box recorded it: named
// values only, since a file in the box is one its agent could write too.
type PassEnd struct {
	Pass    HarnessPass `json:"pass"`
	Outcome PassOutcome `json:"outcome"`
}

// PassReport is how a job's passes ended as its box recorded them, read by the
// collection at OVER ([Result.Passes]): nil where the job ran none, or its box
// left no record of them (the harness went before it wrote it).
type PassReport struct {
	Passes []PassEnd `json:"passes,omitempty"`
	// Unread is why the box's record could not be read, in the engine's words:
	// how they ended is then unknown, never the run's failure, whose answer
	// went out before it.
	Unread string `json:"unread,omitempty"`
}

// PassRunner is a [Runner] whose box says when its job enters FINISHING.
// OPTIONAL: a runner without it ends its job as its harness exits, passes and
// all.
type PassRunner interface {
	// PassBound is the most the passes may run, from the marker: the harness's own
	// timeout for its longest pass with a stated margin.
	PassBound() time.Duration
	// PassMark reads the marker the job wrote entering FINISHING; ok false
	// where there is none, or none this build reads, which leaves the job
	// WORKING as its poll says.
	PassMark(ctx context.Context, box Sandbox, handle RunHandle) (mark PassMark, ok bool, err error)
}

// RunPasses is a job's passes after its turn as its row keeps them: from when
// its box's host found the job FINISHING to the collection at OVER that carries
// what they wrote and spent.
type RunPasses struct {
	// Launch is the job the passes are; another job's are none
	// ([PendingRun.JobPasses]).
	Launch string        `json:"launch"`
	Passes []HarnessPass `json:"passes,omitempty"`

	// Since is when the host first found the job FINISHING, and Until the end
	// of its bound ([PassRunner.PassBound]), both on the store's clock, so a
	// restarted host times them as the first did.
	Since coord.Stored[coord.InRuns] `json:"since,omitzero"`
	Until coord.Stored[coord.InRuns] `json:"until,omitzero"`

	// Hastened is what Until was brought forward for ([PendingStore.HastenPasses]),
	// so an end at it is said as that; empty for the bound their harness gave.
	Hastened PassHaste `json:"hastened,omitempty"`

	// Over is how the passes ended, the row's verdict: done by themselves, or
	// ended by the engine (their bound, a stop, a loss), with Why its sentence
	// for it; empty while they run. THE FIRST END STANDS ([PendingStore.EndPasses]).
	Over PassOutcome `json:"over,omitempty"`
	Why  string      `json:"why,omitempty"`

	// Answer is what the turn's answer, read while the passes ran, spent
	// ([PendingStore.RecordAnswerRead]): the launch's record waits for the
	// collection at OVER, and a collection that cannot read the box (lost with
	// its host) publishes it as the part of the job's spend that is known.
	Answer *ReadSpend `json:"answer,omitempty"`

	// Verdict is how the run ended, as the same read judged it, which its
	// record states whatever the passes did after ([AnswerVerdict]); nil where no
	// claim read the answer while they ran.
	Verdict *AnswerVerdict `json:"verdict,omitempty"`

	// Collected says the collection at OVER read the box; what it charged is
	// the run's mark ([PendingRun.Charge]).
	Collected bool `json:"collected,omitempty"`

	// CollectedAt is when that collection was recorded, on its node's clock as an
	// ending's own time is ([RecordedEnding.At]): when an ending that waited on
	// the passes could first go on. Zero where a claim took them with the answer.
	CollectedAt time.Time `json:"collected_at,omitzero"`

	// Collector is the collection under way, which alone reads the box,
	// charges and publishes ([PendingStore.ClaimPasses]); nil when none is.
	Collector *PassCollector `json:"collector,omitempty"`

	// Extra is every key of the passes this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// pastBound is the engine's sentence for passes cut at Until: the bound their
// harness gave them, or the time what they were hastened for left them.
func (p RunPasses) pastBound() string {
	switch p.Hastened {
	case HasteForMail:
		return passesForMail
	case HasteForRoom:
		return passesForRoom
	}
	return passesPastBound
}

// PassHaste is what a job's passes are brought forward for
// ([PendingStore.HastenPasses]).
type PassHaste string

const (
	// HasteForMail is a message waiting on a run whose turn is over, or whose
	// frame waits on the passes.
	HasteForMail PassHaste = "mail"
	// HasteForRoom is a launch waiting for room on the node while the turn's
	// answer goes unclaimed ([Waiter.hastenForRoom]).
	HasteForRoom PassHaste = "room"
)

// Valid reports whether h is a reason this build names.
func (h PassHaste) Valid() bool { return h == HasteForMail || h == HasteForRoom }

// hastens reports whether run is one whose passes h brings forward.
func (h PassHaste) hastens(run *PendingRun) bool {
	switch h {
	case HasteForMail:
		return run.Status == StatusFinishing || run.Status == StatusResumed
	case HasteForRoom:
		return run.Status == StatusRunning && run.Ending == nil
	}
	return false
}

// PassCollector is a collection's claim on a job's passes: the coordinator
// making it (its incarnation) and the seat's lease it holds, which a newer
// lease outranks as it outranks a claim of the run ([PendingStore.ClaimForResume]).
type PassCollector struct {
	ID    string `json:"id"`
	Owner string `json:"owner,omitempty"`
	Epoch int64  `json:"epoch,omitempty"`
}

// MarshalJSON writes the passes with the keys a later build added.
func (p RunPasses) MarshalJSON() ([]byte, error) {
	type plain RunPasses
	return marshalCarrying(plain(p), wireKeys(reflect.TypeFor[RunPasses]()), p.Extra)
}

// UnmarshalJSON reads the passes and keeps the keys this build does not know.
func (p *RunPasses) UnmarshalJSON(raw []byte) error {
	type plain RunPasses
	q := plain(*p)
	extra, err := unmarshalCarrying(raw, &q, wireKeys(reflect.TypeFor[RunPasses]()))
	if err != nil {
		return err
	}
	*p = RunPasses(q)
	p.Extra = extra
	return nil
}

// ReadSpend is what one read of a job found it had spent, as its [Result] said.
type ReadSpend struct {
	InputTokens      int `json:"input_tokens,omitempty"`
	OutputTokens     int `json:"output_tokens,omitempty"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	Turns            int `json:"turns,omitempty"`

	// Gap is how the figures fall short of what the job spent ([Result.SpendGap]).
	Gap types.SpendGap `json:"gap,omitempty"`
}

// spendOf is what result says its job spent.
func spendOf(result Result) ReadSpend {
	return ReadSpend{InputTokens: result.InputTokens, OutputTokens: result.OutputTokens,
		CacheReadTokens: result.CacheReadTokens, CacheWriteTokens: result.CacheWriteTokens, Turns: result.Turns,
		Gap: result.SpendGap}
}

// AnswerRead is what a claim's read of its turn's answer, while the job's
// passes run, recorded ([PendingStore.RecordAnswerRead]).
type AnswerRead struct {
	// Charge is what the launch's charges have counted ([PendingRun.Charge]).
	Charge ChargedMark
	// Spend is what the answer's read found spent ([RunPasses.Answer]), and
	// Verdict how it found the run ended ([RunPasses.Verdict]).
	Spend   ReadSpend
	Verdict AnswerVerdict
}

// JobPasses is the passes of the job the run holds now, nil for none or another
// job's.
func (r PendingRun) JobPasses() *RunPasses {
	if r.Passes == nil || r.Passes.Launch == "" || r.Passes.Launch != r.LaunchID {
		return nil
	}
	return r.Passes
}

// collectsWhole reports whether a claim of run's turn answer takes its job's
// passes with it: they are over already, or the run holds what a park or a hold
// waits on (a question, a held call, a person's hold, a withdrawn question, an
// answer kept for a held run), whose read must end the job as an ordinary
// collection does, so a hold never opens while the passes run (ADR-2865).
func (r PendingRun) collectsWhole() bool {
	p := r.JobPasses()
	if p == nil || p.Collected {
		return false
	}
	return p.Over != "" || r.asksAnything() || r.JobHold().personAsked() || r.JobHold().Withdrawn != "" ||
		r.AnsweredHeld()
}

// losePasses ends the passes the run's job still runs with the job itself, lost
// to cause: over, and collected, since nothing will read their box. An end
// recorded before stands.
func (r *PendingRun) losePasses(cause LossCause) {
	if !r.passesRunning() {
		return
	}
	lost := *r.JobPasses()
	if lost.Over == "" {
		lost.Over, lost.Why = PassLost, textcut.Within(cause.Why(), PassWhyMax)
	}
	lost.Collected = true
	r.Passes = &lost
}

// passesRunning reports whether the run's job has passes its box still runs:
// found FINISHING and not yet collected at OVER.
func (r PendingRun) passesRunning() bool {
	p := r.JobPasses()
	return p != nil && !p.Collected
}
