package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/holderask"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/jsonwhole"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
)

// A person's input to a seat's browser (the package doc's "A hand-back is
// asked of the seat's holder" and "A person's input on the seat's holder"):
// the node serving them asks the node holding the seat on a signed channel of
// its own, and only the job's control there carries it out.

// InputChannel is the instruction channel the node serving a person asks a
// seat's holder to carry out their input to its browser on: a hand-back,
// which ends their control and hands the box their result and note, and a
// batch of their input, which the job's box applies under their hold.
const InputChannel = "browser.input"

// InputClockAllowance is how far apart the input channel lets two nodes'
// clocks stand (the allowance internal/signedask's New takes): the view
// channel's two hours, for its reason (internal/browser/screen's
// ClockAllowance). A holder keeps the id of each input it admits until the
// request's deadline plus this (signedask's guard): a person's batches, at
// most browser.BatchRate a second a browser and the node's input bucket's 200
// a node, are the most it keeps, which ADR-0031 bounds.
const InputClockAllowance = 2 * objstore.AssumedClockSkew

// InputWireVersion is the shape of the input channel's request and reply.
const InputWireVersion = 1

// Wires are a node's halves of the input channel, built once from the fleet
// keyring ([NewWires]) and shared by the node's input server and its asker.
// Immutable and safe for concurrent use.
type Wires struct {
	inputs *signedask.Channel[inputRequest, inputReply]
}

// NewWires builds a node's halves of the input channel from the fleet keyring,
// refusing one signedask refuses: no active key, or none at all.
func NewWires(ring recordseal.Keyring) (*Wires, error) {
	inputs, err := signedask.New[inputRequest, inputReply](InputChannel, ring, InputClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("control: the signature of a person's input to a seat's browser: %w", err)
	}
	return &Wires{inputs: inputs}, nil
}

// InputDomains is the two key domains an input and its reply are signed
// under, for the gate that holds every channel's domains apart from every
// other's.
func (w *Wires) InputDomains() (request, reply string) { return w.inputs.Domains() }

// inputSubject is the subject node answers the inputs to its seats' browsers
// on: one node a subject, so only the holder verifies one and remembers its
// id, never every node of the fleet. The node id is escaped as a token, as the
// view subject's is: an id may carry a dot.
func inputSubject(node string) string { return topics.BrowserInputPrefix + coord.DocumentKey(node) }

// HandBack is what a person hands a seat's browser back with: whether they
// say they did what they took it for, and their note to its agent, "" for
// none, at most browser.MaxNoteChars characters with LF its only control
// (browser.NoteOf).
type HandBack struct {
	Result browser.HandBackResult `json:"result"`
	Note   string                 `json:"note,omitempty" untrusted:"fence"`
}

// check is the bound h breaks, empty for one within every bound.
func (h HandBack) check() string {
	if !h.Result.Valid() {
		return "hand_back's result is neither done nor couldnt"
	}
	if note, ok := browser.NoteOf(h.Note); !ok || note != h.Note {
		return fmt.Sprintf("hand_back's note runs past %d characters, or carries a control character but "+
			"the line feed", browser.MaxNoteChars)
	}
	return ""
}

// inputKind is what an input asks of the seat's holder.
type inputKind string

// The kinds of input.
const (
	// kindHandBack ends the person's control and hands the box what they
	// handed it back with.
	kindHandBack inputKind = "hand_back"
	// kindBatch is a batch of the person's input, which the job queues for
	// its box under their hold.
	kindBatch inputKind = "batch"
)

// Valid reports whether this build carries the kind out.
func (k inputKind) Valid() bool { return k == kindHandBack || k == kindBatch }

// actor is the person an input is by, as the lease names its owner: who,
// through which credential, and the take their tenure began with. The holder's
// seat is the lease's, never the request's.
type actor struct {
	Person     uuid.UUID `json:"person"`
	Credential string    `json:"credential"`
	Take       uuid.UUID `json:"take"`
}

// inputRequest is a person's input to a seat's browser as the node serving
// them asks the seat's holder, signed under [InputChannel]: whose browser (the
// seat, its run and its job's launch), whose control it is given under (the
// actor owning the tenure at the epoch), and what it is. Read whole or not at
// all: it makes the holder act ([inputRequest.UnmarshalJSON]).
//
// IT LEAVES OUT EVERY MEMBER ITS KIND DOES NOT USE (omitzero), so a holder of
// an older build reads a newer build's request of a kind it knows whole: a
// member a kind does not use crosses as nothing, never as a null that holder
// would refuse as undeclared, internal/estate's rule for a routed request.
type inputRequest struct {
	V int `json:"v"`
	// ID and Deadline bind the request against a replay
	// (internal/signedask); Deadline binds nothing else.
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	// BudgetMS is how long the asker waits for the reply, as its own clock
	// measured it (signedask.WaitMS), which the holder counts from the
	// request's arrival on its own clock (signedask.Due), giving the store
	// its share of it (sandbox.ShareLeft).
	BudgetMS int64 `json:"budget_ms"`
	// Holder is the incarnation the seat's lease names, the only process
	// that answers, so a copy replayed after its restart carries nothing out
	// (internal/signedask's "A restart forgets"); Node the asker's node,
	// which the holder's lines name.
	Holder   string        `json:"holder"`
	Node     string        `json:"node"`
	Seat     uuid.UUID     `json:"seat"`
	TurnID   string        `json:"turn_id"`
	LaunchID uuid.UUID     `json:"launch_id"`
	Actor    actor         `json:"actor"`
	Epoch    int64         `json:"epoch"`
	Kind     inputKind     `json:"kind"`
	HandBack HandBack      `json:"hand_back,omitzero"`
	Batch    browser.Batch `json:"batch,omitzero"`
	// Latency is how fast the person's earlier batches of the epoch showed,
	// as their panel measured them, which the asker hands on beside a batch
	// for the hold's trace.
	Latency []browser.LatencySample `json:"latency,omitzero"`

	// undeclared is the first member the request carried that this build
	// does not declare, as a JSON pointer, empty for one read whole.
	undeclared string
}

// Binding is the id and the deadline the request was minted under.
func (r inputRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// About is the seat whose holder the request is for, and its run.
func (r inputRequest) About() (uuid.UUID, string) { return r.Seat, r.TurnID }

// Bound is the request bound to one ask of a seat's holder
// (internal/browser/holderask).
func (r inputRequest) Bound(b holderask.Binding) inputRequest {
	r.V, r.ID, r.Deadline, r.BudgetMS, r.Holder = b.V, b.ID, b.Deadline, b.BudgetMS, b.Holder
	return r
}

// UnmarshalJSON decodes the request as json.Unmarshal would, and records the
// first member it carries that no field declares, at any depth
// ([inputRequest.undeclared], [jsonwhole.FirstUndeclared]): recorded rather
// than refused here, so the request still decodes with the incarnation and run
// it names for the holder to answer and log, as a view request does.
func (r *inputRequest) UnmarshalJSON(data []byte) error {
	type declared inputRequest // the fields alone, without this method
	if err := json.Unmarshal(data, (*declared)(r)); err != nil {
		return err
	}
	r.undeclared = jsonwhole.FirstUndeclared[declared](data)
	return nil
}

// check is the bound the request breaks, empty for one within every bound: a
// kind this build carries out, a seat, a launch, a run, an asking node and a
// wait, an epoch from 1, an actor that can own a tenure, and the hand-back's
// or the batch's own bounds (browser.CheckBatch), the other kind's member
// left out.
func (r inputRequest) check() string {
	switch {
	case !r.Kind.Valid():
		return fmt.Sprintf("kind is %q, and this build carries out hand_back and batch", r.Kind)
	case r.Seat == uuid.Nil || r.LaunchID == uuid.Nil || r.TurnID == "" || r.Node == "":
		return "the request names no seat, launch, run or asking node"
	case r.BudgetMS <= 0 || r.BudgetMS > int64(math.MaxInt64/time.Millisecond):
		return "budget_ms is no wait"
	case r.Epoch < 1:
		return "epoch names no tenure: a tenure's epoch starts at 1"
	}
	if coord.BrowserControlOwner(r.Actor).Validate() != nil {
		return "actor owns no tenure: a tenure's owner is a person, a browser session and a take"
	}
	batched := r.Batch.Seq != 0 || r.Batch.Boot != "" || r.Batch.Events != nil || r.Latency != nil
	switch {
	case r.Kind == kindHandBack && batched:
		return "a hand_back carries no batch or latency"
	case r.Kind == kindHandBack:
		return r.HandBack.check()
	case r.HandBack != HandBack{}:
		return "a batch carries no hand_back"
	}
	if refused := browser.CheckBatch(r.Batch, r.Latency); refused != nil {
		return refused.Error()
	}
	return ""
}

// InputResult is the holder's word on an input, a closed list: the asking
// node makes a person's answer of it.
type InputResult string

// The holder's results.
const (
	// InputDelivered is a hand-back the job's own compare-and-set ended the
	// tenure with, its note queued for the box with the end's words.
	InputDelivered InputResult = "delivered"
	// InputNone is the same for a hand-back with no note.
	InputNone InputResult = "none"
	// InputControlNotHeld is an input under a tenure that is not its actor's
	// live one, as the job last read the lease or as its compare-and-set
	// found it.
	InputControlNotHeld InputResult = "control_not_held"
	// InputUnavailable is an input the holder could not carry out now, so
	// wrote nothing: its lease not read yet or its word spent, a hand-back of
	// the job being written, an epoch newer than its reads, or its asker's
	// wait spent; or a batch whose fresh read of the lease the store did not
	// answer, or for a box whose helper has not checked in.
	InputUnavailable InputResult = "unavailable"
	// InputUnsettled is a hand-back whose write the store did not answer: it
	// may have ended the tenure or not, and the job kept nothing the person
	// said, so the asking node settles the tenure as where nobody answered.
	InputUnsettled InputResult = "unsettled"
	// InputNotRunning is a seat held here with no opening of the job, or a
	// job whose opening serves no control or closed.
	InputNotRunning InputResult = "not_running"
	// InputMoved is a seat this node does not hold, not yet or no longer, or
	// a request naming another process of this node.
	InputMoved InputResult = holderask.Moved
	// InputUndeclared is a request of another build: a version, or a member,
	// this build does not read.
	InputUndeclared InputResult = holderask.Undeclared
	// InputInvalid is a request past one of its bounds.
	InputInvalid InputResult = holderask.Invalid
	// InputApplied, InputRefused and InputOutOfOrder are a batch the box
	// answered, its outcome beside: applied whole, refused at one event,
	// those before it applied, or out of order, none of it applied.
	InputApplied    InputResult = "applied"
	InputRefused    InputResult = "refused"
	InputOutOfOrder InputResult = "out_of_order"
	// InputArming is a batch under a tenure the box has not said it holds.
	InputArming InputResult = "control_arming"
	// InputControlUnavailable is a batch for a box whose helper checked in
	// naming no batch among what it plays: its helper is the launch's, so no
	// wait changes it.
	InputControlUnavailable InputResult = "control_unavailable"
	// InputTooFast is a batch past its job's or the node's input bucket, its
	// wait beside.
	InputTooFast InputResult = "too_fast"
	// InputBusy is a batch of an epoch that has as many batches waiting for
	// the box as it keeps answers of (browser.MaxOutcomeRecords).
	InputBusy InputResult = "busy"
	// InputPending is a batch queued that the box did not answer within the
	// wait, or that the job let go unanswered: it may yet be applied.
	InputPending InputResult = "pending"
)

// inputResults is every result this build gives.
var inputResults = []InputResult{InputDelivered, InputNone, InputControlNotHeld, InputUnavailable,
	InputUnsettled, InputNotRunning, InputMoved, InputUndeclared, InputInvalid, InputApplied, InputRefused,
	InputOutOfOrder, InputArming, InputControlUnavailable, InputTooFast, InputBusy, InputPending}

// Valid reports whether this build gives the result.
func (r InputResult) Valid() bool { return slices.Contains(inputResults, r) }

// inputReply is the holder's answer to an input, signed under
// [InputChannel]: the request it answers, the incarnation answering, and its
// result and why; for a batch the box answered, what it played, and for one
// too fast, the wait in milliseconds before it is sent again. Why never
// carries a person's words: its lines log it. A report: a member this build
// does not declare is ignored.
type inputReply struct {
	V       int         `json:"v"`
	Request string      `json:"request"`
	Holder  string      `json:"holder"`
	Result  InputResult `json:"result"`
	Why     string      `json:"why,omitempty"`
	Played
	RetryAfterMS int64 `json:"retry_after_ms,omitempty"`
}

// Played is what a seat's box answered of a person's batch, as the holder
// hands it back beside its result: browser.Outcome's members past the batch's
// identity, which the request named, each present only where its result sets
// it: how many events were applied, where and why the box refused, the field
// it would not type into, how many characters of a text it typed before it
// refused it, the text a copy read and whether it was cut, and the seq the
// box expected instead.
type Played struct {
	Applied   int                   `json:"applied,omitempty"`
	Index     *int                  `json:"index,omitempty"`
	Reason    browser.RefusalReason `json:"reason,omitempty"`
	Field     string                `json:"field,omitempty"`
	Typed     int                   `json:"typed,omitempty"`
	Copied    string                `json:"copied,omitempty" untrusted:"fence"`
	CopiedCut bool                  `json:"copied_cut,omitempty"`
	Expected  int64                 `json:"expected,omitempty"`
}

// playedOf is what the box answered in o, nothing where it has not answered.
func playedOf(o *browser.Outcome) Played {
	if o == nil {
		return Played{}
	}
	return Played{Applied: o.Applied, Index: o.Index, Reason: o.Reason, Field: o.Field, Typed: o.Typed,
		Copied: o.Copied, CopiedCut: o.CopiedCut, Expected: o.Expected}
}

// Answers is the id of the request the reply answers.
func (r inputReply) Answers() string { return r.Request }

// Said is the reply in internal/browser/holderask's words.
func (r inputReply) Said() holderask.Said {
	return holderask.Said{V: r.V, Holder: r.Holder, Answer: string(r.Result), Why: r.Why}
}

// Foreign is the reply as another build's answer, saying why: undeclared, with
// nothing of this build's shape, which its members may not mean.
func (r inputReply) Foreign(why string) inputReply {
	return inputReply{V: r.V, Request: r.Request, Holder: r.Holder, Result: InputUndeclared, Why: why}
}

// Openings is where the input server finds a job's control: the bridge's own
// verdict on the job's opening, the rule every box call is routed by, never a
// registry of controls beside it, which would race the bridge replacing an
// opening (internal/browser/screen's Openings, for the hub). internal/engine
// adapts the bridge to it.
type Openings interface {
	// Opening is the control of the job turn's launch names on seat, nil
	// where its opening serves none, and what this node can do for the job:
	// serve it, say it is held elsewhere (not yet, or no longer), or refuse
	// it as over.
	Opening(seat uuid.UUID, turn, launch string) (*Job, httprelay.Verdict)
}

// Server is the broker's serve verb, the one a node answers its inputs on.
type Server interface {
	Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error)
}

// InputServerOptions are what a node answers the inputs to its seats' browsers
// with. Every field but Now is required.
type InputServerOptions struct {
	// Node is this node's id, whose input subject the server answers.
	Node string
	// Owner is this process's incarnation, the one a seat's lease names
	// (incarnation.New): a request naming another is answered moved.
	Owner    string
	Broker   Server
	Wires    *Wires
	Openings Openings
	// Held counts the ids the input guard holds ([signedask.Meter]);
	// required.
	Held signedask.Meter
	// Now is the clock a request's deadline is judged on; nil is the wall
	// clock.
	Now func() time.Time
}

// errInputServerOptions is an input server asked for without what it answers
// with.
var errInputServerOptions = errors.New("control: an input server answers on its node's subject for its " +
	"incarnation, from its seats' openings, signed with its node's wires: InputServerOptions.Node, Owner, " +
	"Broker, Wires and Openings are all required")

// ServeInputs makes this node the answerer of its input subject until the
// returned unsubscribe runs (the package doc's "A hand-back is asked of the
// seat's holder"), on a registration of its own of queue.ConcurrentAnswers
// slots, so no other verb's answers wait behind it: a hand-back waits on the
// store, a batch at most the holder's share of its asker's wait on its box,
// so one person at the full batch rate holds at most 30 slots, the input
// bucket keeping a job from more. MARKED: the 64 slots, as the node's input
// bucket, are production's to confirm. Each request is admitted by the input
// channel and this node's own guard, then answered only by the incarnation it
// names, through the control of the job its opening holds.
func ServeInputs(ctx context.Context, o InputServerOptions) (queue.Unsubscribe, error) {
	s, err := buildInputServer(o)
	if err != nil {
		return nil, err
	}
	return o.Broker.Serve(ctx, inputSubject(o.Node), queue.ConcurrentAnswers, s.answer)
}

// buildInputServer is o's input server, refusing options that lack what it
// answers with.
func buildInputServer(o InputServerOptions) (*inputServer, error) {
	if o.Node == "" || o.Owner == "" || o.Broker == nil || o.Wires == nil || o.Openings == nil {
		return nil, errInputServerOptions
	}
	now := o.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &inputServer{owner: o.Owner, wires: o.Wires, openings: o.Openings,
		taken: o.Wires.inputs.Guard(o.Held), now: now}, nil
}

// inputServer is one node's input server.
type inputServer struct {
	owner    string
	wires    *Wires
	openings Openings
	taken    *signedask.Guard
	now      func() time.Time
}

// errInputUnsigned is an input the fleet did not sign: nothing answers it.
var errInputUnsigned = errors.New("control: an input to a seat's browser the fleet did not sign")

// answer is the serve handler: one input, admitted, then answered by the
// control of the job it names, in the order the package doc gives.
func (s *inputServer) answer(ctx context.Context, raw []byte) ([]byte, error) {
	// THE REQUEST'S ARRIVAL, as the broker stamped it before any wait for a
	// slot (queue.Arrived), by this node's clock: the store's wait is a share
	// of the asker's own, counted from there.
	arrived := queue.Arrived(ctx)
	admitted := s.wires.inputs.Admit(raw, s.taken, s.now())
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.Tampered:
		log.ErrorContext(ctx, "executor_browser_input_refused", "disposition", string(admitted.Disposition),
			"detail", admitted.Why+"; nothing was carried out or answered")
		return nil, errInputUnsigned
	default:
		// A KEY THIS NODE DOES NOT HOLD, a build it cannot read, a request
		// past its deadline and its channel's allowance, or one taken
		// already: nothing is carried out or answered, and only the
		// incarnation it names says so, since every process of this node
		// hears it.
		if admitted.Request.Holder == s.owner {
			log.WarnContext(ctx, "executor_browser_input_refused", "disposition", string(admitted.Disposition),
				"turn_id", admitted.Request.TurnID, "detail", admitted.Why+"; nothing was carried out or answered")
		}
		return nil, fmt.Errorf("control: an input not to be taken: %s", admitted.Why)
	}
	req := admitted.Request
	reply := inputReply{V: InputWireVersion, Request: req.ID, Holder: s.owner}
	answer := func(result InputResult, why string) ([]byte, error) {
		reply.Result, reply.Why = result, why
		s.logAnswered(ctx, req, result, why)
		return s.wires.inputs.SealReply(reply)
	}
	switch {
	case req.Holder != s.owner:
		return answer(InputMoved, "this process is not the incarnation the request names")
	case req.undeclared != "":
		return answer(InputUndeclared, req.undeclared)
	case req.V != InputWireVersion:
		return answer(InputUndeclared, fmt.Sprintf("v is %d, and this build reads %d", req.V, InputWireVersion))
	}
	if why := req.check(); why != "" {
		return answer(InputInvalid, why)
	}
	// A WAIT SPENT BEFORE THE REQUEST COULD BE TAKEN, counted from its
	// arrival: nobody waits for the answer, so nothing is carried out.
	if _, nobody := signedask.Due(arrived, req.BudgetMS, time.Now()); nobody != "" {
		return answer(InputUnavailable, nobody)
	}
	job, verdict := s.openings.Opening(req.Seat, req.TurnID, req.LaunchID.String())
	switch {
	case verdict == httprelay.Elsewhere:
		return answer(InputMoved, "this node does not hold the seat: not yet, or no longer")
	case verdict == httprelay.Refuse:
		return answer(InputNotRunning, "this node holds the seat and no opening of the job")
	case job == nil:
		return answer(InputNotRunning, "the job's opening serves no control of its browser")
	}
	wait, _ := sandbox.ShareLeft(req.BudgetMS, time.Since(arrived))
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if req.Kind == kindBatch {
		a := job.Batch(waitCtx, coord.BrowserControlOwner(req.Actor), req.Epoch, req.Batch, req.Latency)
		reply.Played, reply.RetryAfterMS = playedOf(a.outcome), a.wait.Milliseconds()
		if a.wait > 0 && reply.RetryAfterMS == 0 {
			reply.RetryAfterMS = 1
		}
		return answer(a.result, a.why)
	}
	return answer(job.HandBack(waitCtx, coord.BrowserControlOwner(req.Actor), req.Epoch, req.HandBack))
}

// logAnswered says what became of an input, never the person's note or
// anything a batch carried, its seq aside: at info for a hand-back carried
// out, at warn for another build's request or a bound broken, at debug for a
// batch the box answered, twenty a second while a person drags, and for every
// other answer an ordinary fleet gives.
func (s *inputServer) logAnswered(ctx context.Context, req inputRequest, result InputResult, why string) {
	attrs := []any{"result", string(result), "turn_id", req.TurnID, "launch_id", req.LaunchID.String(),
		"epoch", req.Epoch, "node", req.Node, "kind", string(req.Kind)}
	if req.Kind == kindBatch {
		attrs = append(attrs, "seq", req.Batch.Seq)
	}
	switch result {
	case InputDelivered, InputNone:
		log.InfoContext(ctx, "executor_browser_input_handed_back", attrs...)
	case InputUndeclared, InputInvalid:
		log.WarnContext(ctx, "executor_browser_input_refused", append(attrs, "detail", why)...)
	case InputApplied, InputRefused, InputOutOfOrder:
		log.DebugContext(ctx, "executor_browser_input_played", attrs...)
	default:
		log.DebugContext(ctx, "executor_browser_input_refused", append(attrs, "detail", why)...)
	}
}

// inputAskBudget is how long a person's input waits for the seat's holder,
// a move followed included: browser.InputBudget, past which a person reads
// the page as not answering. The request carries it, so the holder gives the
// store its share of it (sandbox.ShareLeft).
const inputAskBudget = browser.InputBudget

// Input is a person's input to a seat's browser as their node asks the seat's
// holder to carry it out: whose browser (the run's seat, the run and its job's
// launch), the tenure it is given under (its owner and epoch), and what it is:
// the batch where Batch is set, with their panel's figures for the epoch's
// earlier batches, otherwise the hand-back.
type Input struct {
	Seat     uuid.UUID
	Turn     string
	Launch   uuid.UUID
	Owner    coord.BrowserControlOwner
	Epoch    int64
	HandBack HandBack
	Batch    *browser.Batch
	Latency  []browser.LatencySample
}

// InputHeard is what asking a seat's holder to carry out an input came to:
// whom the seat's lease named, "" where nothing held the seat or its lease
// could not be read, and its node; and where it answered, Answered false for
// silence, the holder's result and why, what the box played of a batch, and a
// batch too fast's wait.
type InputHeard struct {
	Holder, Node string
	Answered     bool
	Result       InputResult
	Why          string
	Played       Played
	RetryAfter   time.Duration
}

// Inputs asks the holders of seats to carry out people's input to their
// browsers, for one node, through internal/browser/holderask's loop. Safe for
// concurrent use.
type Inputs struct {
	node string
	ask  *holderask.Asker[inputRequest, inputReply]
}

// InputsOptions are what a node asks the holders of seats with. Every field
// is required.
type InputsOptions struct {
	// Node is this node's id, which the holder's lines name.
	Node   string
	Broker holderask.Broker
	// Leases are the coordination store's, which name each seat's holder.
	Leases coord.LeaseGetter
	Wires  *Wires
}

// errInputsOptions is an asker asked for without what it asks with.
var errInputsOptions = errors.New("control: a node asks the incarnation a seat's lease names, on its broker, " +
	"signed with its wires: InputsOptions.Node, Broker, Leases and Wires are all required")

// NewInputs is o's asker of the input channel, refusing options that lack what
// it asks with.
func NewInputs(o InputsOptions) (*Inputs, error) {
	if o.Node == "" || o.Broker == nil || o.Leases == nil || o.Wires == nil {
		return nil, errInputsOptions
	}
	ask, err := holderask.New(holderask.Options[inputRequest, inputReply]{Broker: o.Broker, Leases: o.Leases,
		Wire: o.Wires.inputs, Version: InputWireVersion, Subject: inputSubject, Budget: inputAskBudget,
		Event: "executor_browser_input", Log: log})
	if err != nil {
		return nil, fmt.Errorf("control: the asker of the input channel: %w", err)
	}
	return &Inputs{node: o.Node, ask: ask}, nil
}

// Ask asks the holder of in's seat to carry it out, within
// browser.InputBudget ([holderask.Asker.Ask]): the incarnation the seat's
// lease names, and each next one its lease names where the last says moved.
// An error is ctx ending; everything else the holder did or did not say is in
// what was heard.
func (i *Inputs) Ask(ctx context.Context, in Input) (InputHeard, error) {
	req := inputRequest{Node: i.node, Seat: in.Seat, TurnID: in.Turn, LaunchID: in.Launch,
		Actor: actor(in.Owner), Epoch: in.Epoch, Kind: kindHandBack, HandBack: in.HandBack}
	if in.Batch != nil {
		req.Kind, req.HandBack, req.Batch, req.Latency = kindBatch, HandBack{}, *in.Batch, in.Latency
	}
	h, err := i.ask.Ask(ctx, req)
	if err != nil {
		return InputHeard{}, err
	}
	return InputHeard{Holder: h.Holder, Node: h.Node, Answered: h.Answered, Result: h.Reply.Result,
		Why: h.Reply.Why, Played: h.Reply.Played,
		RetryAfter: time.Duration(h.Reply.RetryAfterMS) * time.Millisecond}, nil
}
