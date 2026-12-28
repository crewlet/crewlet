// Package runner drives a turn's phases (the executor and the reviewer)
// against real models and real tools.
//
// The executor is never a phase of the engine's tool loop: it is the seat's
// harness's own run in a box, launched here with the turn parking behind
// it, and collected back into the same turn for the reviewer (ADR-0066;
// agentrun.go).
//
// THE FIRST REQUEST OF A SESSION A RELAUNCH CONTINUES IS JUDGED IN ITS BOX
// (firstrequest.go): whether the session's harness may compact it before it
// reads the brief, which leaves its model a summary, so it is told as a
// session that may be one. The harness compacts at a point its own catalogue
// and its box's settings set for the run's model, which the runner, writing
// its briefs before any box exists, cannot read and never supposes; so where
// the session's count has a bound it hands the launch both tellings, the held
// one picked and the summarized one beside it, and the launch hands the held
// one only where the box's point proves it whole (internal/sandbox's
// BoxPoint.SendsWhole); where it has none, the summarized one alone. A brief
// told by a reading of what the session holds is judged on its own brief,
// never by the held one's verdict: it drops held calls and may add sections of
// its own, so it is ordered against neither default, and may send whole where
// the held one compacts. A continuation carries its harness's estimate of the
// session's next request for the engine's floor ([Continuation.NextRequest]):
// the job's record's where it holds one, else the newest capture's
// (inPlaceNextRequest).
//
// A SESSION THE RUN STARTED OF ITS OWN IS TOLD ITS TASK AGAIN where it may be a
// summary (leads.go): every launch whose run may start a session on its fresh
// brief hands that brief's task as a lead of its own kind (freshLead,
// [AgentRunRequest.FreshOwn], [Continuation.Fresh]), which the run keeps beside
// its record, and a continuation that may be a summary, told every lead the run
// keeps, tells it under [prompts.FreshTaskAgain]. The turn's ask is told ONCE a
// section (oneAsk): every launch keeps a fresh lead, and a base continuation a
// task lead too, each rendering the ask and its closed rounds' ledger, so told
// each, a summary would be handed that ledger as many times as the turn
// launched. A task lead that opens here tells it, with where the turn began;
// else the newest fresh lead, whose brief rendered the most closed rounds.
//
// It is the wiring between four things that each know nothing about the
// others: the prompt builder, the tool registry, the provider chain, and the
// turn loop's [turn.Phases] contract. Everything here is plumbing plus the one
// rule plumbing cannot express: what happens when the model never gives a
// structured answer at all.
//
// What a structured answer IS, and the three rules for capturing one, are
// [github.com/crewlet/crewlet/internal/agent/structured]'s. What counts as a
// VALID one stays here, in the decoders below, because that belongs to the
// phase doing the asking.
//
// # Where each rule lives
//
// Each rule is stated once, on the declaration that keeps it; the files group
// them. agentrun.go launches and collects the executor's run; resume.go
// re-enters a parked turn and seeds its call log by identity (seedCalls), so
// no call a segment carries moves an operation id a later call derives. A
// round a resume carries on rather than collects (carried: asked.go, lost.go,
// rotated.go, refused.go) relaunches through continued.go, which decides the
// session it continues and what each brief tells it; leads.go retells a
// brief's leads to a session that may lack it, and readalike.go marks the
// calls a session could take for one another. This file reads a submission and
// holds a run at work to what its turn owes, joined.go to the messages that
// joined it, handover.go to a run that can take its work over. phases.go
// builds every phase's surface (seatSnapshot, executorActive) and its notes'
// one source ([SteerSource]); handedskills.go hands the executor its skills as
// its harness's own; recordbytes.go holds a durable record to one message and
// the live frame to its stream.
//
// # A continued session's words and measure
//
// A relaunch that continues a kept capture taken while its job still worked
// ([SessionBasis.WentOn]) tells the session it was saved then, when
// ([SessionBasis.CapturedAt]), and that its run went on past it
// (prompts.SavedSession), in place of the words that say only that it was cut
// off: told those, the run takes the session's end for where its work stopped.
// And each session a relaunch may continue is held to its own measure: a kept
// session to what its own capture measured ([SessionBasis.ContextTokens]),
// never the copy's, and the job's copy in its own box to its newest capture's
// measure, kept or not ([SessionBasis.CopyContext]), or its record's where
// larger. One figure for both would hold one session to what the other sends.
//
// # The order a continuation tells a person's notes in
//
// A continuation tells a session the notes a person sent the turn
// ([Runner.toldNotes]) in the order the run's record placed them, never in
// the order the runner came to hold them ([Runner.inReadOrder]). The two
// differ in three ways. A read this segment made reaches the runner before
// the record has numbered it (Order zero), and the source that recorded it
// says where it is ([Runner.placed]). A lost take's note (a take recorded it
// and its answer was lost, and the take's settle handed it to this brief,
// [steer.Briefing.Orders]) is handed over only once its settle is answered,
// at a later round, after a later take's notes, or at a brief, while the
// record numbered it where the take was made. And a note a hook's serve
// placed waits at that place, which the launch's write reads it at, while a
// later note, correcting it, is read at a later one. Told in the order the
// runner came to hold them, a person's later note, correcting it, was told
// ahead of the note it corrects.
//
// So every note of the brief's fresh ones whose place the record holds
// already, a lost take's or one a hook's serve placed, is told among the
// reads at that place, and the rest of fresh, which the launch's write reads
// after every placed one, follow in their own order. A read the source has
// not placed (the first segment's box keeps no record) keeps its turn, after
// every placed one.
//
// # What a record holds of somebody's words
//
// A phase's durable record (agent_phase_completed) holds its prompts, its
// model's answer and prose, its notes, its failure and each call's arguments
// and answer REDACTED BEFORE THEY ARE CUT (recordredact.go): a credential a
// cut runs across, cut first, leaves a head no rule knows. Its live frame
// shows them redacted before their end is taken (liveredact.go). Only those:
// the model read every answer as it came, as an executor's harness does. A
// call's arguments are redacted as values, each beside its key, never as the
// JSON text, which a redaction can leave no JSON. A cut states the
// redaction's size. An executor run's call whose log kept only an opening of
// its answer, raw, is recorded as the redaction of that opening's settled
// lines (redact.Settled), the rest said by the bytes the log measured past
// them.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/structured"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// The names of the two structured-output tools. A phase ENDS by calling its
// own; that is what turns free prose into a decision the engine can act on.
const (
	SubmitWorkTool   = toolname.SubmitWork
	SubmitReviewTool = toolname.SubmitReview
)

// workPayload is the wire shape of a submitted piece of work.
type workPayload struct {
	Outcome       string   `json:"outcome"`
	Summary       string   `json:"summary"`
	Deliveries    []string `json:"deliveries"`
	Evidence      string   `json:"evidence"`
	OpenQuestions string   `json:"open_questions"`

	// HandedTo names the run a handed_over gives the turn's work to, as the
	// model spelled it ([Runner.taker]).
	HandedTo string `json:"handed_to"`
}

// readWork is what a submission says: an outcome this build knows, a summary, and
// what that outcome needs said with it.
//
// BOTH ENDS READ A SUBMISSION BY IT: the live tool before it holds the run to
// what it owes ([decodeWork]), and the collection by it ALONE ([replaySubmission]).
// What a run owes can grow after it submitted, by a message a later step read,
// so a collection held to that would drop a report the live tool took; what is
// still owed once the run is over is [turn.Check]'s and [turn.OverrideDone]'s.
func readWork(args map[string]any) (workPayload, error) {
	var w workPayload
	if err := structured.Remarshal(args, &w); err != nil {
		return w, err
	}
	switch turn.Outcome(w.Outcome) {
	case turn.OutcomeDelivered, turn.OutcomeNoAction, turn.OutcomeBlocked, turn.OutcomeHandedOver:
	case "":
		// Absent is `delivered`: the claim is checked against the
		// record either way, so a forgotten field costs a correction
		// at worst, where refusing it throws away a round of work.
		w.Outcome = string(turn.OutcomeDelivered)
	default:
		return w, fmt.Errorf(
			"outcome must be one of delivered, no_action, blocked or handed_over, got %q", w.Outcome)
	}
	if strings.TrimSpace(w.Summary) == "" {
		return w, fmt.Errorf("summary is required: say what you did")
	}
	if w.HandedTo = strings.TrimSpace(w.HandedTo); w.HandedTo != "" &&
		turn.Outcome(w.Outcome) != turn.OutcomeHandedOver {
		// A RUN THAT NAMES A TAKER BELIEVES IT GAVE ITS WORK AWAY, and any
		// other outcome keeps it.
		return w, fmt.Errorf("handed_to names a run that takes this work over, and %s keeps it "+
			"with this one: submit handed_over to give it away, or leave handed_to out", w.Outcome)
	}
	switch {
	case turn.Outcome(w.Outcome) == turn.OutcomeBlocked && strings.TrimSpace(w.Evidence) == "":
		return w, fmt.Errorf("blocked needs evidence: what did you try, and what " +
			"stopped you")
	case turn.Outcome(w.Outcome) == turn.OutcomeHandedOver && w.HandedTo == "":
		return w, fmt.Errorf("handed_over needs handed_to: the turn id of the run of your " +
			"seat that takes this work over")
	}
	return w, nil
}

// wordsOf is what a submission [readWork] refuses says in the fields this build
// knows, for its round's reviewer: never a taker, which the engine would act on, and
// its round's outcome is the engine's own ([Runner.finishWork]).
func wordsOf(args map[string]any) workPayload {
	var said workPayload
	if blob, err := json.Marshal(args); err == nil {
		// WHAT DOES NOT FIT ITS FIELD IS LEFT OUT, the rest read all the same.
		_ = json.Unmarshal(blob, &said)
	}
	said.HandedTo = ""
	return said
}

// decodeWork is [readWork] for a submission a run is MAKING, held to what reply
// owes by the engine's own record of the turn: a closure, because whether a
// cited tool was really called and whether anybody is waiting are facts the
// model does not control. Checked HERE, a wrong claim costs one bounced call
// the model can fix, not a review round or an accepted no-op.
//
// `called` is the TURN's record, closed rounds included ([turn.Record]), never
// the phase's: a delivery an earlier round made is citable, since the
// prior-work ledger forbids making it again.
func decodeWork(reply turn.Reply, called func() []ledger.Call, surface func() turn.Surface,
) func(map[string]any) (workPayload, error) {
	return func(args map[string]any) (workPayload, error) {
		w, err := readWork(args)
		if err != nil {
			return w, err
		}
		switch turn.Outcome(w.Outcome) {
		case turn.OutcomeNoAction:
			if reply.Awaited() {
				// SILENCE IS NOT A DECLINE: the requester cannot tell it
				// from a lost message, so it is refused while the model
				// can still act. WITH THE TOOLS THAT ANSWER THERE: an email
				// that needs no answer is ended by one too.
				return w, fmt.Errorf("somebody is waiting for this turn's answer, so no_action is not "+
					"available: reply where they asked — even to decline — and report that as delivered. %s",
					turn.Remedy(surface(), reply))
			}
		case turn.OutcomeDelivered:
			if err := citations(w.Deliveries, reply, called(), surface()); err != nil {
				return w, err
			}
		}
		return w, nil
	}
}

// typedPickup is decode held to a work pickup's typed answer (ADR-0122): a
// submission reporting the work delivered or blocked while the turn's record
// shows nothing typed on the handed item, and the item still the seat's, is
// refused, naming the five answers, while the run can still make one.
// [turn.Check] and [turn.OverrideDone] say the same after the phase, so what
// is refused here is refused there too.
//
// FIRST, before decode's checks, so a run that wrote nothing is told what
// answers the pickup rather than that any delivery would do. answer reads the
// record at the submission, under the call's context.
func typedPickup(reply turn.Reply, answer func(context.Context, turn.Reply) types.PickupAnswer,
	decode func(map[string]any) (workPayload, error),
) func(context.Context, map[string]any) (workPayload, error) {
	return func(ctx context.Context, args map[string]any) (workPayload, error) {
		if reply.Item == "" {
			return decode(args)
		}
		outcome, _ := args["outcome"].(string)
		switch turn.Outcome(outcome) {
		case "", turn.OutcomeDelivered, turn.OutcomeBlocked:
			if !answer(ctx, reply).Accepted() {
				return workPayload{}, errors.New(turn.PickupUntyped)
			}
		}
		return decode(args)
	}
}

// keptWhole is decode for a submission a run is MAKING, held to what the run's
// log keeps whole. The collection replays a submission from that log
// ([replaySubmission]), which keeps the newest one whole only up to
// sandbox.MaxSubmissionArgsBytes, so a longer one would collect as no
// submission: it is refused here, while the run can shorten it, past
// sandbox.MaxSubmissionBytes as the log would hold it. That is half what the
// log keeps, since the run's own spelling of the canonical form can only add
// to it, and never past the other half. The size is stated rounded up
// (kept.SizeUp), so a byte past never reads as the bound itself.
func keptWhole(decode func(map[string]any) (workPayload, error)) func(map[string]any) (workPayload, error) {
	return func(args map[string]any) (workPayload, error) {
		text, err := tools.RecordArgs(args)
		if err == nil {
			if n := kept.Quoted(text); n > sandbox.MaxSubmissionBytes {
				return workPayload{}, fmt.Errorf("this submission is %s as the run's record holds it, and "+
					"the record keeps a submission whole up to %s: shorten the summary, the evidence or "+
					"the open questions (the long form belongs where you delivered the work) and submit "+
					"again", kept.SizeUp(n), kept.Size(sandbox.MaxSubmissionBytes))
			}
		}
		return decode(args)
	}
}

// makingWork is [decodeWork], then a no_action refused once the turn's record
// shows it acted outside the engine ([turn.Acted]), saying what it did
// ([turn.ActedAccount]). One bounced call here saves [turn.Check]'s correction,
// by the same rule, a relaunched run and a review; a no_action made before the
// run acted is left to it. On an awaited turn decodeWork's refusal of any
// no_action speaks first.
func makingWork(reply turn.Reply, called func() []ledger.Call, surface func() turn.Surface,
) func(map[string]any) (workPayload, error) {
	decode := decodeWork(reply, called, surface)
	return func(args map[string]any) (workPayload, error) {
		w, err := decode(args)
		if err != nil || turn.Outcome(w.Outcome) != turn.OutcomeNoAction {
			return w, err
		}
		if account := turn.ActedAccount(called(), surface()); account != "" {
			return w, fmt.Errorf("no_action is not available: %s. Report what this turn did, as "+
				"delivered, or as blocked with what stopped you", account)
		}
		return w, nil
	}
}

// NotDeliveredOn is the clause each of [citations]' surface-named refusals
// opens with: a turn that claims delivery while nothing reached a surface it
// owes an answer on.
//
// EXPORTED, because a test that scripts a model must recognise the refusal,
// and a copied sentence drifts silently.
func NotDeliveredOn(surface string) string {
	return fmt.Sprintf("nothing has been delivered on `%s` yet, where an answer is still owed", surface)
}

// citations checks that a delivery claim names calls that actually happened,
// only where a TOOL was the way to deliver: a meet is answered in the meet,
// and an unaddressed turn owes nobody a post, so a citation there
// would loop a turn that did right.
//
// The refusal lists what IS citable: the usual failure is a model naming the
// tool it meant to call, and a bare "no" sends it round the same loop.
//
// ELIGIBILITY IS SURFACE-SCOPED by [turn.DeliveredTo]'s rule, so what is
// refused at submission is refused after the review too: EVERY ANSWER OWED
// ([turn.Reply.Owed]) is cited, so a turn that answered one writer is told of
// the other waiting elsewhere.
func citations(cited []string, reply turn.Reply, calls []ledger.Call, s turn.Surface) error {
	for _, one := range reply.Owed() {
		if err := citedFor(cited, one, calls, s); err != nil {
			return err
		}
	}
	return nil
}

// citedFor is [citations] for one answer owed.
func citedFor(cited []string, reply turn.Reply, calls []ledger.Call, s turn.Surface) error {
	eligible, named := citable(cited, reply, calls, s)
	switch {
	case named:
		return nil
	case len(eligible) == 0:
		return undelivered(reply, calls, s)
	}
	on := ""
	if reply.Surface != "" && s.Reaches(reply.Surface) {
		on = " on `" + reply.Surface + "`"
	}
	return fmt.Errorf("deliveries names no call that delivered%s: cite one of %s, "+
		"or report the outcome honestly if none of them is the delivery", on,
		words.Or(eligible))
}

// citable is each tool whose successful call in calls gave the answer reply
// owes, once, in name order, and whether cited names one of them.
func citable(cited []string, reply turn.Reply, calls []ledger.Call, s turn.Surface) (eligible []string, named bool) {
	countable := turn.DeliverersFor(s, reply)
	for _, c := range calls {
		if !c.Failed && slices.Contains(countable, c.Name) && !slices.Contains(eligible, c.Name) {
			eligible = append(eligible, c.Name)
		}
	}
	slices.Sort(eligible)
	return eligible, slices.ContainsFunc(cited, func(name string) bool { return slices.Contains(eligible, name) })
}

// undelivered is why a claim of delivery is refused where no call in calls gave
// the answer reply owes.
func undelivered(reply turn.Reply, calls []ledger.Call, s turn.Surface) error {
	// THE REMEDY NAMES THE TOOLS ([turn.Remedy]), not discovery, which
	// can lead to a server where nothing could count the post.
	remedy := turn.Remedy(s, reply)
	on := reply.Surface
	named := on != "" && s.Reaches(on)
	acted := turn.ActedWith(calls, s)
	switch {
	case named && turn.KnownDelivered(calls, s):
		// A write elsewhere is NAMED, or "no tool was called" reads as
		// false and the model argues rather than acts. Known, not
		// presumed ([turn.KnownDelivered]): an unhinted call falls to
		// the next case.
		return fmt.Errorf("%s — a call that reached somewhere else does not "+
			"answer the person waiting. %s Do that before reporting the work "+
			"delivered", NotDeliveredOn(on), remedy)
	case named && acted != "":
		// ACTED, AND REACHED NOBODY WAITING (an ask, a reaction, a
		// publish): told what it called ([turn.ActedWith]), since "no
		// call reached anybody" would be false.
		return fmt.Errorf("%s: this turn called %s, but none of that reached the person "+
			"waiting there. %s Do that before reporting the work delivered",
			NotDeliveredOn(on), acted, remedy)
	case named:
		// Only when TRUE, or the model looks for a write it never made.
		return fmt.Errorf("%s: no call in this turn has reached anybody. %s Do "+
			"that before reporting the work delivered", NotDeliveredOn(on), remedy)
	case acted != "":
		return fmt.Errorf("nothing has been delivered yet: this turn called %s, but none of "+
			"that delivers anything to the person waiting. %s Do that before reporting the "+
			"work delivered", acted, remedy)
	}
	return fmt.Errorf("nothing has been delivered yet: no tool that acts outside the "+
		"engine has been called successfully in this turn. %s Do that before "+
		"reporting the work delivered", remedy)
}

// reviewPayload is the wire shape of a submitted review.
type reviewPayload struct {
	Decision      phase.Decision `json:"decision"`
	Notes         string         `json:"notes"`
	CompletedWork string         `json:"completed_work"`
	FinalArtifact string         `json:"final_artifact"`

	// Marks is as it was sent, WHATEVER IT IS: read once the decision is taken
	// ([readMarks]), so that it is no reason to refuse one.
	Marks any `json:"marks"`
}

func decodeReview(args map[string]any) (reviewPayload, error) {
	var r reviewPayload
	// WITHOUT THE MARKS, whose own words no decision's decode may meet: a number
	// past what one holds would refuse them both.
	decided := maps.Clone(args)
	delete(decided, marksArg)
	if err := structured.Remarshal(decided, &r); err != nil {
		return r, err
	}
	r.Marks = args[marksArg]
	// AGAINST [phase.ReviewDecisions], never a spelling of it, so a rename or
	// an addition reaches this and the schema's enum ([reviewDecisionEnum])
	// together. phase.Skipped and phase.HandedOver are absent on purpose: each
	// is the ENGINE's reading of a round no reviewer is asked about
	// ([turn.Check]).
	switch {
	case r.Decision == "":
		// Absent is `done`: self_iterate would spend a round on a forgotten
		// field, and the engine still overturns a `done` that delivered
		// nothing.
		r.Decision = phase.Done
	case !slices.Contains(phase.ReviewDecisions(), r.Decision):
		return r, fmt.Errorf("decision must be one of %s, %s or %s, got %q",
			phase.Done, phase.SelfIterate, phase.Failed, r.Decision)
	}
	if r.Decision == phase.SelfIterate && strings.TrimSpace(r.Notes) == "" {
		// A loop-back with no correction repeats the last round; the stall
		// guard would catch it only after spending the rounds.
		return r, fmt.Errorf("self_iterate needs notes saying what the next round should do differently")
	}
	if err := reviewWithinBounds(r); err != nil {
		return r, err
	}
	return r, nil
}

// The most a review's words may weigh, in bytes. See [reviewWithinBounds].
const (
	// finalArtifactBytes is a run's own report's bound
	// (sandbox.MaxRunTextBytes): the artifact stands in for that output.
	finalArtifactBytes = sandbox.MaxRunTextBytes

	// reviewProseBytes bounds the notes and completed_work each, as an
	// executor's whole submission is (sandbox.MaxSubmissionBytes): a
	// correction is a few paragraphs, and a document belongs where the work
	// was delivered.
	reviewProseBytes = sandbox.MaxSubmissionBytes
)

// reviewWithinBounds refuses a review whose words are past their bounds,
// naming the field, its size and its bound, while the reviewer can still
// shorten them.
//
// REFUSED WHERE THEY ARE MADE, never cut where they are read: the final
// artifact and the notes each reach several readers (the record's response
// and `plan_summary`, a colleague's reply, memory; the next round's brief and
// prior-work ledger), and cut at each, every reader would hold a different
// opening of one answer.
func reviewWithinBounds(r reviewPayload) error {
	for _, field := range []struct {
		name  string
		text  string
		bound int
		fix   string
	}{
		{"final_artifact", r.FinalArtifact, finalArtifactBytes,
			"put the long form where you delivered the work and hand back what it says"},
		{"notes", r.Notes, reviewProseBytes, "say what the next round should do differently in fewer words"},
		{"completed_work", r.CompletedWork, reviewProseBytes, "say in a sentence what already landed"},
	} {
		if n := len(field.text); n > field.bound {
			return fmt.Errorf("%s is %s, and a review's %s is kept up to %s: %s, and submit again", field.name,
				kept.SizeUp(n), field.name, kept.Size(field.bound), field.fix)
		}
	}
	return nil
}
