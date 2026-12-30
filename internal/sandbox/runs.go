package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A seat's runs see each other (ADR-0176). A run lists the other runs its seat
// holds ([StageOf], [SameRequester]), and parks until another leaves [Holding]
// ([RunWait]), as a question parks it, which the engine answers with how that
// run went. Runs talk in a meet (docs/concepts/meets.md). ADR-0176 holds the
// decisions.

// RunStage is where one of a seat's runs stands, as `list_runs` and a launch's
// brief show it ([StageOf]).
type RunStage string

const (
	// StageLaunching is a run whose box is being made ready.
	StageLaunching RunStage = "launching"
	// StageRunning is a run whose harness is working, or whose turn resumed it.
	StageRunning RunStage = "running"
	// StageParkedQuestion is a run parked on a question it put to a person.
	StageParkedQuestion RunStage = "parked_on_question"
	// StageParkedHeldCall is a run parked on a call held for a person's approval.
	StageParkedHeldCall RunStage = "parked_on_held_call"
	// StageWaiting is a run parked until another run leaves its seat's slots,
	// or until a run speaks to it in a meet ([PendingRun.MeetWait]).
	StageWaiting RunStage = "waiting_for_run"
	// StageAnswered is a run whose question is answered and whose resume waits.
	StageAnswered RunStage = "answered"
	// StageFinishing is a run whose harness runs its own passes after its turn
	// ([RunPasses]), or, as another run is shown it, whose ending is decided: it
	// takes no message, and its turn's answer is collected or on its way.
	StageFinishing RunStage = "finishing"
)

// RunStages is the closed set.
var RunStages = []RunStage{StageLaunching, StageRunning, StageParkedQuestion, StageParkedHeldCall,
	StageWaiting, StageAnswered, StageFinishing}

// Valid reports whether s is one of [RunStages].
func (s RunStage) Valid() bool { return slices.Contains(RunStages, s) }

// StageOf is where run stands; "" for a status no stage names, a run ended.
func StageOf(run PendingRun) RunStage {
	switch run.Status {
	case StatusLaunching:
		return StageLaunching
	case StatusRunning:
		if run.JobPasses() != nil {
			return StageFinishing
		}
		return StageRunning
	case StatusResumed:
		if run.relaunching() {
			return StageLaunching
		}
		// THE TURN IS WORKING, whatever its box still runs.
		return StageRunning
	case StatusFinishing:
		return StageFinishing
	case StatusAnswered:
		if run.WaitsOnOwnCalls() {
			return StageRunning
		}
		return StageAnswered
	case StatusAwaiting, StatusReseed:
		switch {
		case run.WaitsOnOwnCalls():
			// PARKED ON ITS OWN CALLS ALONE, which the engine answers at once
			// (callwait.go): working, to every other run, never waiting.
			return StageRunning
		case run.HeldCall != nil:
			return StageParkedHeldCall
		case run.WaitsFor != nil, run.MeetWait != nil:
			// WAITING ON OTHER RUNS: one to leave its seat, or a message in
			// a meet.
			return StageWaiting
		}
		return StageParkedQuestion
	}
	return ""
}

// Stopped is since when nothing in run acts, zero while something may: from the
// instant its job asked, while a person or another run is waited for or the answer
// waits for its resume, which can be days; and from its ending's, since what its
// harness still does then is the harness's own. A run parked on a call of its own
// acts as long as the call does, and one whose approved call was made has acted since.
func Stopped(run PendingRun) time.Time {
	switch {
	case run.Ending != nil:
		return run.Ending.At
	case run.WaitsOnCall(), run.HeldCall != nil && run.HeldCall.Calling():
	case slices.Contains(Awaiting, run.Status), run.Status == StatusAnswered:
		return run.AskedAt
	}
	return time.Time{}
}

// SameRequester reports whether a and b work for one requester, each read as
// the ceiling composes it ([runPrincipal]): a seat by its handle, a credential
// by its login, an outsider by the email thread they wrote in, a run's own work as
// its own seat's, and under one pin
// ([types.SamePin]). A stranger is nobody's requester, so two strangers' runs
// are never one requester's: a run carries its requester's data, and words
// passed between two runs whose requesters differ, or cannot be told apart,
// could hand one's data to the other; and one held to fewer of the requester's
// apps than the other could steer it, or read what it read (ADR-0109).
func SameRequester(a, b PendingRun) bool {
	pa, pb := requesterOf(a), requesterOf(b)
	return pa.kind != principalStranger && pa == pb && types.SamePin(a.WorkingFor.Pin(), b.WorkingFor.Pin())
}

// SameRequesterAs reports whether run works for whom an end says that a turn of seat's worked
// for, as [SameRequester] compares two runs. Never for a run held to a pin: an end does not
// say which pin its turn was under.
func SameRequesterAs(run PendingRun, seat string, worked *executorkeep.WorkedFor) bool {
	if worked == nil || run.WorkingFor.Pin() != nil {
		return false
	}
	p := requesterOf(run)
	switch worked.Kind {
	case executorkeep.WorkedForOwn:
		return p == principal{kind: principalSeat, id: seat}
	case executorkeep.WorkedForSeat:
		return p == principal{kind: principalSeat, id: worked.Name}
	case executorkeep.WorkedForCredential:
		return p == principal{kind: principalCredential, id: worked.Name}
	}
	return false
}

// PinApart reports whether a and b work for one requester under two pins: not
// [SameRequester], for a reason a refusal names on its own.
func PinApart(a, b PendingRun) bool {
	pa, pb := requesterOf(a), requesterOf(b)
	return pa.kind != principalStranger && pa == pb && !types.SamePin(a.WorkingFor.Pin(), b.WorkingFor.Pin())
}

// RequesterName is whom run works for as a line names them: the seat's
// handle, the credential's login, or "" for a stranger and an outsider.
func RequesterName(run PendingRun) string { return requesterOf(run).name() }

// requesterOf is [runPrincipal] with a run's own work read as its seat's, so
// runs of two seats are compared by whom each works for.
func requesterOf(run PendingRun) principal {
	p := runPrincipal(run)
	if p.kind == principalOwn {
		return principal{kind: principalSeat, id: run.AgentHandle}
	}
	return p
}

// WorkedOn is what run's end says of its work: the reference of the item it is
// charged to, "" for none, and whom it worked for, as [runPrincipal] reads it, with
// whose words from outside the company came with that ([wordsOver]).
// One past the log's bounds is left out, never refused with the end.
func WorkedOn(run PendingRun) (string, *executorkeep.WorkedFor) {
	var item string
	if run.WorkItem != nil {
		if item = run.WorkItem.Ref(); !executorkeep.WorkItemWithin(item) {
			item = ""
		}
	}
	p := runPrincipal(run)
	worked := &executorkeep.WorkedFor{Kind: workedForKind(p.kind), Name: p.name(), WordsOf: wordsOver(run)}
	if !worked.Within() {
		return item, nil
	}
	return item, worked
}

// workedForKind is a kind of [principal] as an end records it, "" for none.
func workedForKind(kind string) executorkeep.WorkedForKind {
	switch kind {
	case principalOwn:
		return executorkeep.WorkedForOwn
	case principalSeat:
		return executorkeep.WorkedForSeat
	case principalCredential:
		return executorkeep.WorkedForCredential
	case principalOutsider:
		return executorkeep.WorkedForOutsider
	case principalStranger:
		return executorkeep.WorkedForStranger
	}
	return ""
}

// The bounds of a wait on another run, each refused naming the bound, never
// cut.
const (
	// MaxRunWaitReasonBytes bounds why a run waits on another ([RunWait]):
	// what the question's own bound leaves beside the engine's words before
	// it ([RunWaitQuestion]), since the reason is drawn where a parked
	// question's title is.
	MaxRunWaitReasonBytes = decision.MaxQuestion - len(runWaitPrefix)

	// MaxRunWaitHops bounds the walk that refuses a cycle of waits
	// ([WaitCycle]): EIGHT, the deepest a chain of runs each parked on the
	// next goes before a run waiting on it is refused as though it closed a
	// cycle, the safe direction. A seat's runs are held to its cap, and a
	// chain eight deep across seats is work nobody can follow.
	MaxRunWaitHops = 8
)

// runWaitPrefix opens a wait's question, the engine's words before the run's
// reason ([RunWaitQuestion]).
const runWaitPrefix = "Waiting for another run: "

// RunWaitQuestion is the question a run parked by `wait_for_run` is drawn
// under, as a parked question's title is: the engine's words, then reason.
func RunWaitQuestion(reason string) string { return runWaitPrefix + reason }

// RunWait is what a run parked by `wait_for_run` waits on
// ([PendingRun.WaitsFor]): the run named by Turn, of the seat Seat, until it
// leaves [Holding]. Reason is the waiting run's own words; Item the work item
// the run waited for was charged to, as the person told of the wait reads it.
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go).
type RunWait struct {
	Turn   string `json:"turn"`
	Seat   string `json:"seat"`
	Reason string `json:"reason"`
	Item   string `json:"item,omitempty"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// validate is every fault of w, named as `wait_for_run`'s arguments carry it.
func (w RunWait) validate() []error {
	var found []error
	if !validWakeID(w.Turn) || w.Seat == "" {
		found = append(found, fieldRefusal("turn_id", "names no run of a seat; give a turn id `"+
			toolname.ListRuns+"` showed"))
	}
	if strings.TrimSpace(w.Reason) == "" || len(w.Reason) > MaxRunWaitReasonBytes || !utf8.ValidString(w.Reason) {
		found = append(found, fieldRefusal("reason", fmt.Sprintf("is empty or past %d bytes: say in one "+
			"sentence why this run waits for the other", MaxRunWaitReasonBytes)))
	}
	return found
}

// MarshalJSON writes the wait with the keys a later build added to it.
func (w RunWait) MarshalJSON() ([]byte, error) {
	type plain RunWait
	return marshalCarrying(plain(w), wireKeys(reflect.TypeFor[RunWait]()), w.Extra)
}

// UnmarshalJSON reads the wait and keeps the keys this build does not know.
func (w *RunWait) UnmarshalJSON(raw []byte) error {
	type plain RunWait
	var p plain
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[RunWait]()))
	if err != nil {
		return err
	}
	p.Extra = extra
	*w = RunWait(p)
	return nil
}

// WaitCycle reports whether run waiting on target closes a cycle of waits:
// target, or a run it waits on, waits on run, following [PendingRun.WaitsFor]
// through the runs lookup finds by turn id (another seat's among them, read
// as the walk reaches it) for at most [MaxRunWaitHops] hops. A chain past the
// bound is a cycle, the safe direction: the wait is refused, never left to
// hang every run of a ring until its pause expires.
func WaitCycle(run, target string, lookup func(turn string) (PendingRun, bool)) bool {
	at := target
	for range MaxRunWaitHops {
		if at == run {
			return true
		}
		next, ok := lookup(at)
		if !ok || next.WaitsFor == nil {
			return false
		}
		at = next.WaitsFor.Turn
	}
	return true
}

// waitedOf is what the engine's carrying run on says of the run it waited for
// ([CoordinatorOptions.WaitedFor]): nil for none, and refused where the run
// waits on no run, or on another than the one named, so no run is told a wait
// ended that it never waited on. Its report and refs are redacted, as an
// answer's words are.
func waitedOf(run PendingRun, waited *types.RunWaited) (*types.RunWaited, error) {
	switch {
	case waited == nil:
		return nil, nil
	case run.WaitsFor == nil || run.WaitsFor.Turn != waited.Turn:
		return nil, fmt.Errorf("sandbox: an answer says how run %s left its seat, and run %s does not wait on it",
			waited.Turn, run.TurnID)
	case !waited.Left.Valid() || !waited.Pushed.Valid():
		return nil, fmt.Errorf("sandbox: an answer says run %s left its seat as %q, pushing %q, which this "+
			"build does not know", waited.Turn, waited.Left, waited.Pushed)
	}
	out := *waited
	out.Report = redact.Secrets(out.Report)
	out.Refs = make([]string, 0, len(waited.Refs))
	for _, ref := range waited.Refs {
		if redact.Secrets(ref) == ref {
			out.Refs = append(out.Refs, ref)
		}
	}
	return &out, nil
}

// ReadsNotes reports whether a run of harness takes a note between its steps
// here: whether the runner this node's manager holds for it reads them, which
// a meet's message needs. False with no manager or no such runner.
func (c *Coordinator) ReadsNotes(harness string) bool {
	manager := c.mgr()
	if manager == nil {
		return false
	}
	runner, err := manager.RunnerFor(harness)
	if err != nil {
		return false
	}
	reader, ok := runner.(noteReader)
	return ok && reader.ReadsNotes()
}

// MaxRunsAround bounds the runs of other seats a run is shown on its work
// ([PendingStore.ListActiveOn]): EIGHT, oldest first. A launch's brief lists
// each whole on every launch, and eight other seats' runs on one item or
// conversation is more than a team works one piece of work with; past it the
// newest are the ones a run is not shown, said as the bound.
const MaxRunsAround = 8

// RunsOn is the work other seats' runs are found on (ADR-0176's amendment): the
// caller's work item by reference ([types.WorkItem.Ref]) and the items linked
// to it, its conversation by its identity, the keys of what its calls created
// or wrote, as its row holds them ([PendingRun.WroteKeys]), and the seat whose
// runs are not wanted, the caller's own, which [PendingStore.ListActiveForSeat]
// lists.
type RunsOn struct {
	Item         string
	Linked       []string
	Conversation string
	Wrote        []string
	Except       string
}

// Finds reports whether run, of a seat other than the one excepted, is on the
// work on names: at work on it ([RunsOn.Works]), or having written its item or
// conversation.
func (on RunsOn) Finds(run PendingRun) bool {
	return run.AgentHandle != on.Except && slices.Contains(Active, run.Status) && (on.Works(run) || on.WrittenBy(run))
}

// Works reports whether what run itself is on is the work on names: its item or one
// linked to it, its conversation, or what its caller wrote. Never one that only wrote
// there, as a run that told somebody something once.
func (on RunsOn) Works(run PendingRun) bool {
	if on.Conversation != "" && run.ConversationKey == on.Conversation {
		return true
	}
	if run.WorkItem != nil && (run.WorkItem.Ref() == on.Item || slices.Contains(on.Linked, run.WorkItem.Ref())) {
		return true
	}
	return on.OnWritten(run)
}

// OnWritten reports whether run is charged to an item, or in a conversation,
// that on's caller created or wrote: a ticket its calls filed, a thread they
// posted in.
func (on RunsOn) OnWritten(run PendingRun) bool {
	if run.WorkItem != nil && wroteOne(on.Wrote, types.ItemWritten(*run.WorkItem)) {
		return true
	}
	return wroteOne(on.Wrote, types.ConversationWritten(run.ConversationKey))
}

// WrittenBy reports whether run's calls created or wrote on's item or
// conversation: the run that filed the ticket on's caller works on.
func (on RunsOn) WrittenBy(run PendingRun) bool {
	item := types.WrittenRecord{Kind: types.WrittenItem, ID: on.Item}
	return wroteOne(run.WroteKeys, item) || wroteOne(run.WroteKeys, types.ConversationWritten(on.Conversation))
}

// Nearness is how a run is on one piece of work, the nearer the greater: what a meet
// goes by to find the session of a called seat's that is on the work it is about
// (ADR-0169's amendment), where [RunsOn.Finds] says which runs are worth telling a run of.
type Nearness int

// The ways a run is on the work, after the zero for one on other work.
const (
	NotOnIt Nearness = iota
	// ByWriting is a run that what was written ties to it ([RunsOn.Near]).
	ByWriting
	// OnItsItem is one charged to the work's item, in another conversation.
	OnItsItem
	// InItsConversation is one in the work's own conversation.
	InItsConversation
)

// Near is how run is on the work on names: in its conversation, on its item, or by what
// one of the two wrote in the other's conversation or, where they are on no two items of
// one tracker, on the other's item. A pull request at a code host, a page or a thread is
// no task, so only what was written says whose work it is; TWO TASKS OF ONE TRACKER ARE
// TWO PIECES OF WORK, each with sessions of its own, however they are linked and whoever
// of the two commented on the other.
func (on RunsOn) Near(run PendingRun) Nearness {
	conversation, item := types.ConversationWritten(run.ConversationKey), types.WrittenRecord{}
	if run.WorkItem != nil {
		item = types.ItemWritten(*run.WorkItem)
	}
	mine := types.WrittenRecord{Kind: types.WrittenItem, ID: on.Item}
	switch {
	case on.Conversation != "" && run.ConversationKey == on.Conversation:
		return InItsConversation
	case item.ID != "" && item == mine:
		return OnItsItem
	case wroteOne(on.Wrote, conversation) || wroteOne(run.WroteKeys, types.ConversationWritten(on.Conversation)):
		return ByWriting
	case !oneTracker(item.ID, mine.ID) && (wroteOne(on.Wrote, item) || wroteOne(run.WroteKeys, mine)):
		return ByWriting
	}
	return NotOnIt
}

// wroteOne reports whether keys, as a run's row keeps them ([PendingRun.WroteKeys]),
// hold r.
func wroteOne(keys []string, r types.WrittenRecord) bool {
	key := writtenKey(r)
	return key != "" && slices.Contains(keys, key)
}

// oneTracker reports whether a and b, two items' references ([types.WorkItem.Ref]), are
// of one tracker: false where either names no item.
func oneTracker(a, b string) bool {
	of, _, one := strings.Cut(a, ":")
	other, _, two := strings.Cut(b, ":")
	return one && two && of == other
}

// writtenKeyBytes is how much of a written record's digest its key keeps
// ([writtenKey]): SIXTEEN BYTES, 128 bits, at which two records sharing a key
// is a chance no fleet meets, in half the whole digest's width.
const writtenKeyBytes = 16

// writtenKey is r as a run's row keeps it ([PendingRun.WroteKeys]), THE ONE KEY
// the append writes, the listing matches and the tests read: the first
// [writtenKeyBytes] of SHA-256 over its kind, a colon and its id (a kind holds
// none, so no two records share an input), in hex. AN EXACT MEMBERSHIP INDEX,
// never a likeness (ADR-3065), and never the authority: the log keeps the
// records. Hex at a fixed width, so a set at [types.MaxWrittenRecords] weighs
// 4.5 KiB of the row whatever its ids hold, where the records weigh up to 200
// KB escaped. "" for a record no set holds.
func writtenKey(r types.WrittenRecord) string {
	if !r.Valid() {
		return ""
	}
	sum := sha256.Sum256([]byte(string(r.Kind) + ":" + r.ID))
	return hex.EncodeToString(sum[:writtenKeyBytes])
}

// foldWrittenKeys is have with the key of each of records it lacks appended,
// in their order, and whether any was: never one dropped, and held to
// [types.MaxWrittenRecords], which the records, a log's set, already are.
func foldWrittenKeys(have []string, records []types.WrittenRecord) ([]string, bool) {
	out := have
	for _, r := range records {
		key := writtenKey(r)
		if key == "" || slices.Contains(out, key) || len(out) >= types.MaxWrittenRecords {
			continue
		}
		out = append(slices.Clip(out), key)
	}
	return out, len(out) != len(have)
}

// ListActiveOn returns the unfinished runs of other seats on the work on
// names. See the contract on [PendingStore].
//
// ONE LISTING of the fleet's runs, the read [CoordStore.ListActive] makes,
// never one per seat, nor a log read per run: what each run wrote is
// matched off its row ([PendingRun.WroteKeys]).
func (s *CoordStore) ListActiveOn(ctx context.Context, on RunsOn) ([]PendingRun, error) {
	if on.Item == "" && len(on.Linked) == 0 && on.Conversation == "" && len(on.Wrote) == 0 {
		return nil, nil
	}
	runs, err := s.list(ctx, on.Finds)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(runs, func(a, b PendingRun) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.TurnID, b.TurnID)
	})
	return runs[:min(len(runs), MaxRunsAround)], nil
}

// CarrierOf is whom run works for as an ask carries it ([types.WorkingFor],
// ADR-0109): what handed the run on where something did, else its requester's
// seat, else its requesting credential at the apps its writes carried, else
// its own seat's work; nil for none of these.
func CarrierOf(run PendingRun) *types.WorkingFor {
	switch {
	case run.WorkingFor != nil:
		return run.WorkingFor.Clone()
	case run.Requester != "":
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: run.Requester}
	case run.RequesterLogin != "":
		return &types.WorkingFor{Kind: types.WorkingForCredential, Login: run.RequesterLogin,
			Apps: slices.Clone(run.RequesterApps)}
	case run.AgentHandle != "":
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: run.AgentHandle}
	}
	return nil
}

// AddWords puts the words of the outsider that of names with r's work ([types.WithWords]), for a turn that
// came to have them after it began. They stand on r's own carrier, so whatever goes by whom r works for
// ([CarrierOf]) has them by itself, and on the one that its box pushes for. Whom the work is for stays, and
// is named now where only r's requester or its seat said it. False where the words are there already, or the
// work is the outsider's own.
func (r *PendingRun) AddWords(of string) bool {
	works := CarrierOf(*r)
	if r.WorkingFor == nil && r.CeilingKind == authz.CeilingStranger {
		works = &types.WorkingFor{Kind: types.WorkingForStranger} // whom until now its ceiling alone told
	}
	with := types.WithWords(works, r.AgentHandle, of)
	had, _ := works.OutsidersWords()
	if has, _ := with.OutsidersWords(); has == had {
		return false
	}
	r.WorkingFor = with
	if len(r.Repos) > 0 {
		r.CodeWorkingFor = r.withItsWords(r.CodeWorkingFor)
	}
	return true
}

// withItsWords is w, whom r's box is to push for, with whose words r's work came. A checkout, and a launch that
// carries one on, can have read that before the words came.
func (r *PendingRun) withItsWords(w *types.WorkingFor) *types.WorkingFor {
	of, _ := CarrierOf(*r).OutsidersWords()
	return types.WithWords(w, r.AgentHandle, of)
}
