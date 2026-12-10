package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/words"
)

// THE TWO INSTRUCTION CHANNELS. A replay hands a peer a person's frames and a
// Stop ends a person's turn, each on the asking node's word that the person
// asked, so both are signed (internal/signedask) in request and reply domains
// of their own, bound by an id and a deadline. The SERVING node checks the
// owner the request names against the turn it holds; somebody else's turn is
// answered [AnswerNotYours], never served.
//
// Scattered to every node, answered only by the node the request names, so a
// restarted runner is told from a slow one: a replay names it by id, a PROBE
// ([ReplayRequest.Probe]) names none and every node answers it, and a STOP
// names its process ([StopRequest.To]; the package doc, "Across a fleet").

// Answer is what a serving node answered a replay or a Stop.
type Answer string

const (
	// AnswerDone is the request carried out: the frames are in the reply,
	// or the turn was stopped.
	AnswerDone Answer = "done"
	// AnswerNotRunning is a node that holds no such turn: its runner
	// restarted, or it never ran here.
	AnswerNotRunning Answer = "not_running"
	// AnswerNotYours is a turn that is not the person's the request names.
	AnswerNotYours Answer = "not_yours"
	// AnswerUnverified is a request signed under a key this node does not
	// hold, for a turn the request says runs here: nothing was carried out,
	// and Unverified names the keys it holds.
	AnswerUnverified Answer = "unverified"
	// AnswerRestarted is a stop naming this node under a boot it no longer
	// runs: nothing was stopped or kept, and Boot names the boot it runs
	// now.
	AnswerRestarted Answer = "restarted"
)

// Answers are every [Answer].
var Answers = []Answer{AnswerDone, AnswerNotRunning, AnswerNotYours, AnswerUnverified, AnswerRestarted}

// Valid reports whether a is an answer this build knows.
func (a Answer) Valid() bool { return slices.Contains(Answers, a) }

// ReplayRequest asks the node running a turn for every frame after After.
// Ids only: what the person said never crosses the broker in a request.
type ReplayRequest struct {
	V        int       `json:"v"`
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	Node     string    `json:"node"`
	Owner    uuid.UUID `json:"owner"`
	Turn     uuid.UUID `json:"turn"`
	After    uint64    `json:"after"`
	// Probe asks for no frames: only the newest seq the answering node
	// numbered for the turn ([ReplayReply.Last]). Node is empty, and every
	// node answers.
	Probe bool `json:"probe,omitempty"`
	// BudgetMS is how long the asker waits (signedask.WaitMS), which the
	// answering node counts from the request's arrival on its own clock
	// (signedask.Due) to bound its read. REQUIRED: a request carrying none
	// is answered by nobody, as an older unreleased build gets no
	// compatibility; an older node ignores the field.
	BudgetMS int64 `json:"budget_ms,omitzero"`
}

// Binding is the request's id and deadline (internal/signedask).
func (r ReplayRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// Writes is false: a replay hands frames back and changes nothing
// (internal/signedask).
func (r ReplayRequest) Writes() bool { return false }

// ReplayReply is the running node's answer: the page of frames, encrypted
// under [ReplayAAD] in Page, where Answer is [AnswerDone].
type ReplayReply struct {
	V       int       `json:"v"`
	Request string    `json:"request"`
	Node    string    `json:"node"`
	Turn    uuid.UUID `json:"turn"`
	Answer  Answer    `json:"answer"`
	Page    string    `json:"page,omitempty"`
	// Last is a probe's answer: the newest seq the node numbered for the
	// turn. A number, never content.
	Last       uint64 `json:"last,omitempty"`
	Unverified string `json:"unverified,omitempty"`
}

// Answers is the id of the request the reply answers (internal/signedask).
func (r ReplayReply) Answers() string { return r.Request }

// StopRequest asks the node running a turn to stop it.
type StopRequest struct {
	V        int       `json:"v"`
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	// To is the process running the turn as the turn's row names it
	// (assistantdomain.Turn.Incarnation): its node and boot, its presence
	// lease's owner when the turn started (incarnation.New). Only
	// that process takes the stop. REQUIRED: a stop naming no node, or no
	// node's boot, stops nothing anywhere, as an older unreleased build
	// gets no compatibility.
	To    string    `json:"to"`
	Owner uuid.UUID `json:"owner"`
	Turn  uuid.UUID `json:"turn"`
}

// Binding is the request's id and deadline (internal/signedask).
func (r StopRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// Writes is false: a stop is taken only by the boot it names ([StopRequest.To]),
// so a copy replayed after a restart, even of a turn retried under the same id,
// is answered `restarted` and stops nothing, and the in-memory guard refuses a
// copy inside one process (internal/signedask).
func (r StopRequest) Writes() bool { return false }

// StopReply is the running node's answer: the state the turn ended in, where
// Answer is [AnswerDone]. A state and nothing a person wrote.
type StopReply struct {
	V          int            `json:"v"`
	Request    string         `json:"request"`
	Node       string         `json:"node"`
	Turn       uuid.UUID      `json:"turn"`
	Answer     Answer         `json:"answer"`
	State      wire.TurnState `json:"state,omitempty"`
	Unverified string         `json:"unverified,omitempty"`
	// Boot is, on an [AnswerRestarted] reply and only there, the boot the
	// node runs now.
	Boot string `json:"boot,omitempty"`
}

// Answers is the id of the request the reply answers (internal/signedask).
func (r StopReply) Answers() string { return r.Request }

// replayPage is one replay answer's frames, the plaintext [ReplayReply.Page]
// encrypts. More is a page cut at [ReplayPageBytes], and Ended a segment
// whose last frame is in this page.
type replayPage struct {
	Frames []wire.Frame `json:"frames"`
	More   bool         `json:"more,omitempty"`
	Ended  bool         `json:"ended,omitempty"`
}

// addressed is what both channels' requests share: the binding and where
// they are addressed.
type addressed interface {
	signedask.Request
	target() (node string, turn uuid.UUID)
	// addressedTo is whether the request is for node, running as
	// incarnation: judged before the take, so no other node keeps it.
	addressedTo(node, incarnation string) bool
}

// binder is a request [ask] binds to a fresh id, its deadline and the wait
// its asker gives it.
type binder[Q addressed] interface {
	*Q
	bind(id string, deadline time.Time, wait time.Duration)
}

func (r *ReplayRequest) bind(id string, deadline time.Time, wait time.Duration) {
	r.ID, r.Deadline, r.BudgetMS = id, deadline, signedask.WaitMS(wait)
}

// bind carries no wait: a stop cancels a run at once ([Server.StopHere]).
func (r *StopRequest) bind(id string, deadline time.Time, _ time.Duration) {
	r.ID, r.Deadline = id, deadline
}

func (r ReplayRequest) target() (string, uuid.UUID) { return r.Node, r.Turn }

// target is the node To names, empty where it names no node's boot.
func (r StopRequest) target() (string, uuid.UUID) {
	node, _, _ := incarnation.Split(r.To)
	return node, r.Turn
}

// addressedTo is node for a replay naming it, and every node for a probe,
// which alone may name none.
func (r ReplayRequest) addressedTo(node, _ string) bool {
	return r.Node == node || (r.Probe && r.Node == "")
}

// addressedTo is the one process To names.
func (r StopRequest) addressedTo(_, incarnation string) bool { return r.To == incarnation }

// reply is what both channels' replies share.
type reply interface {
	signedask.Reply
	from() (node string, turn uuid.UUID)
}

func (r ReplayReply) from() (string, uuid.UUID) { return r.Node, r.Turn }
func (r StopReply) from() (string, uuid.UUID)   { return r.Node, r.Turn }

// ask scatters one request and answers the first reply from the node and
// about the turn it named ([askEach]). answered is false when none did
// inside the budget.
func ask[Q addressed, R reply, PQ binder[Q]](ctx context.Context, f *Fleet,
	ch *signedask.Channel[Q, R], subject string, req PQ) (R, bool, error) {

	var got R
	answered := false
	node, _ := (*req).target()
	err := askEach(ctx, f, ch, subject, req, func(rep R) bool {
		if from, _ := rep.from(); from != node {
			return true
		}
		got, answered = rep, true
		return false
	})
	return got, answered, err
}

// askEach scatters one request bound to a fresh id and the ask's deadline,
// and hands each reply the fleet signed for that id, about the turn it named,
// to each until it answers false or the budget ends. An error is an ask that
// could not be made, which sent nothing.
func askEach[Q addressed, R reply, PQ binder[Q]](ctx context.Context, f *Fleet,
	ch *signedask.Channel[Q, R], subject string, req PQ, each func(R) bool) error {

	askCtx, cancel := context.WithTimeout(ctx, f.askBudget)
	defer cancel()
	deadline, _ := askCtx.Deadline()
	wait := time.Until(deadline)
	if wait <= 0 {
		// A WAIT ALREADY SPENT is no request to send (signedask.WaitMS):
		// nobody answers it.
		return nil
	}
	req.bind(signedask.NewID(), deadline, wait)
	id, _ := (*req).Binding()
	_, turn := (*req).target()
	sealed, err := ch.SealRequest(*req)
	if err != nil {
		return fmt.Errorf("live: sign the request: %w", err)
	}
	err = f.broker.AskEach(askCtx, subject, sealed, func(raw []byte) bool {
		rep, why, openErr := ch.OpenReply(raw, id)
		switch {
		case openErr != nil:
			f.log.WarnContext(ctx, "assistant_fleet_reply_unread", "subject", subject,
				"turn", turn, "error", openErr)
			return true
		case why != "":
			f.log.WarnContext(ctx, "assistant_fleet_reply_refused", "subject", subject,
				"turn", turn, "detail", why)
			return true
		}
		if _, about := rep.from(); about != turn {
			return true
		}
		return each(rep)
	})
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("live: ask %s: %w", subject, err)
	}
	return nil
}

// LastSeq is the newest seq any node of the fleet numbered for owner's turn,
// and the node that holds it, zero and empty where none did: the floor a
// node opening the turn's next segment numbers after ([Hub.Open]), and where
// a stream of a turn no record names the newest segment of is answered. Every
// node is asked at once, and the probe ends as soon as each node a runner lease
// names ([runners]) has answered; a store that cannot be read leaves it to wait
// out its budget for whoever answers.
func (f *Fleet) LastSeq(ctx context.Context, owner, turn uuid.UUID) (string, uint64, error) {
	nodes, err := runners(ctx, f.leases)
	if err != nil {
		f.log.WarnContext(ctx, "assistant_probe_roster_unread", "turn", turn, "error", err,
			"detail", "the probe waits out its budget for every node that answers")
		nodes = nil
	}
	req := ReplayRequest{V: FleetWireVersion, Owner: owner, Turn: turn, Probe: true}
	heard := map[string]bool{}
	var (
		holder string
		last   uint64
	)
	notYours := false
	err = askEach(ctx, f, f.replays, topics.AssistantReplay, &req, func(rep ReplayReply) bool {
		heard[rep.Node] = true
		switch rep.Answer {
		case AnswerDone:
			if rep.Last > last {
				holder, last = rep.Node, rep.Last
			}
		case AnswerNotYours:
			notYours = true
		}
		return len(nodes) == 0 || len(heard) < len(nodes)
	})
	switch {
	case err != nil:
		return "", 0, err
	case notYours:
		return "", 0, ErrNotYours
	}
	return holder, last, nil
}

// askReplay asks node for owner's frames after seq after, and opens the page.
func (f *Fleet) askReplay(ctx context.Context, owner, turn uuid.UUID, node string,
	after uint64) (replayPage, Reach, error) {

	req := ReplayRequest{V: FleetWireVersion, Node: node, Owner: owner, Turn: turn, After: after}
	rep, answered, err := ask(ctx, f, f.replays, topics.AssistantReplay, &req)
	if err != nil {
		return replayPage{}, "", err
	}
	if !answered {
		return replayPage{}, f.absent(ctx, node, func() (bool, error) {
			running, unread := runners(ctx, f.leases)
			return running[node], unread
		}), nil
	}
	switch rep.Answer {
	case AnswerDone:
	case AnswerNotRunning:
		return replayPage{}, ReachGone, nil
	case AnswerNotYours:
		return replayPage{}, "", ErrNotYours
	case AnswerUnverified:
		return replayPage{}, "", fmt.Errorf("live: node %s could not verify the replay: %s",
			node, rep.Unverified)
	default:
		return replayPage{}, "", fmt.Errorf("live: node %s answered the replay %q, which this "+
			"build does not know", node, rep.Answer)
	}
	plain, err := f.cipher.Decrypt(rep.Page, ReplayAAD(turn, req.ID))
	if err != nil {
		return replayPage{}, "", fmt.Errorf("live: node %s's replay of turn %s does not open "+
			"under this request: %w", node, turn, err)
	}
	var page replayPage
	if err := json.Unmarshal([]byte(plain), &page); err != nil {
		return replayPage{}, "", fmt.Errorf("live: decode node %s's replay: %w", node, err)
	}
	for _, fr := range page.Frames {
		if fr.TurnID != turn {
			return replayPage{}, "", fmt.Errorf("live: node %s's replay of turn %s carries "+
				"a frame of turn %s", node, turn, fr.TurnID)
		}
		if err := fr.Validate(); err != nil {
			return replayPage{}, "", fmt.Errorf("live: node %s's replay: %w", node, err)
		}
	}
	return page, ReachServed, nil
}

// admitted opens one request this node was sent, and reports the request to
// carry out, or a reply to send without carrying anything out, or neither
// (the request is not this node's to answer, or not the fleet's). elsewhere
// answers a request addressed to another node or boot, nil for none.
func admitted[Q addressed, R signedask.Reply](ctx context.Context, f *Fleet, ch *signedask.Channel[Q, R],
	seen *signedask.Guard, raw []byte, unverified func(Q, string) R, elsewhere func(Q) *R) (Q, *R, error) {

	var zero Q
	// ADDRESSED BEFORE THE TAKE ([addressed.addressedTo]), so only the
	// process running the turn keeps a stop.
	a := ch.AdmitTo(ctx, raw, seen, f.now(), func(q Q) bool {
		return q.addressedTo(f.node, f.incarnation)
	})
	switch a.Disposition {
	case signedask.Admitted:
		return a.Request, nil, nil
	case signedask.NotAddressed:
		if rep := elsewhere(a.Request); rep != nil {
			return zero, rep, nil
		}
		return zero, nil, errNotThisNode
	case signedask.KeyUnknown:
		// UNTRUSTED, read for the one thing the answer needs: whether
		// the request names this node, so only that node says why it
		// took nothing and every other stays silent.
		if node, _ := a.Request.target(); node != f.node || a.ID == "" {
			return zero, nil, errNotThisNode
		}
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "disposition",
			string(a.Disposition), "detail", a.Why+"; nothing was carried out")
		rep := unverified(a.Request, fmt.Sprintf("the node running the turn does not hold "+
			"the key the request is signed under (it holds %s); add the key to its "+
			"secrets.keys", words.And(ch.HeldKeys())))
		return zero, &rep, nil
	case signedask.Tampered:
		f.log.ErrorContext(ctx, "assistant_fleet_request_refused", "disposition",
			string(a.Disposition), "detail", a.Why+"; nothing was carried out")
		return zero, nil, fmt.Errorf("live: a request the fleet did not sign")
	}
	f.log.WarnContext(ctx, "assistant_fleet_request_refused", "disposition",
		string(a.Disposition), "detail", a.Why)
	return zero, nil, fmt.Errorf("live: a request not to be taken: %s", a.Why)
}

// errNotThisNode is a request addressed to another node: answered by nobody
// here, which its asker reads as this node not being the one.
var errNotThisNode = errors.New("live: the request names another node")

// serving is the started fleet's server, or nil before [Fleet.Start].
func (f *Fleet) serving() Server {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.server
}

// answerReplay is the replay channel's answerer.
func (f *Fleet) answerReplay(ctx context.Context, raw []byte) ([]byte, error) {
	// THE REQUEST'S ARRIVAL at this process, stamped by the queue before any
	// wait for a slot (queue.Arrived): its read is bounded by the asker's
	// wait counted from it on this node's runtime clock (signedask.Due).
	arrived := queue.Arrived(ctx)
	req, early, err := admitted(ctx, f, f.replays, f.replayTaken, raw,
		func(q ReplayRequest, why string) ReplayReply {
			return ReplayReply{V: FleetWireVersion, Request: q.ID, Node: f.node, Turn: q.Turn,
				Answer: AnswerUnverified, Unverified: why}
		}, func(ReplayRequest) *ReplayReply { return nil })
	switch {
	case err != nil:
		return nil, err
	case early != nil:
		return f.replays.SealReply(*early)
	}
	due, nobody := signedask.Due(arrived, req.BudgetMS, time.Now())
	if nobody != "" {
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "turn", req.Turn,
			"disposition", string(signedask.Stale), "detail", nobody)
		return nil, fmt.Errorf("live: a replay not to be taken: %s", nobody)
	}
	out := ReplayReply{V: FleetWireVersion, Request: req.ID, Node: f.node, Turn: req.Turn}
	server := f.serving()
	if server == nil {
		return nil, errors.New("live: the fleet half is not started")
	}
	if req.Probe {
		// EVERY NODE ANSWERS A PROBE, one that knows nothing of the turn
		// included, so the asker can stop as soon as every runner has.
		last, probeErr := server.LastHere(ctx, req.Owner, req.Turn)
		switch {
		case errors.Is(probeErr, ErrNotRunning):
			out.Answer = AnswerNotRunning
		case errors.Is(probeErr, ErrNotYours):
			out.Answer = AnswerNotYours
		case probeErr != nil:
			return nil, fmt.Errorf("live: probe turn %s: %w", req.Turn, probeErr)
		default:
			out.Answer, out.Last = AnswerDone, last
		}
		return f.replays.SealReply(out)
	}
	// THE READ ENDS A REPLY'S TRIP BEFORE ITS ASKER STOPS LISTENING, its
	// answer budget held from before it until the reply is written. On a gap
	// the read crosses the estate router to a data node, whose answerers ask
	// nobody (internal/queue's package doc, "The node's answer budget").
	readCtx, cancel := context.WithDeadline(ctx, due.Add(-replyMargin))
	defer cancel()
	release, err := f.answers.Acquire(readCtx, queue.AnswerReplay, replayWeight)
	if err != nil {
		return nil, fmt.Errorf("live: replay turn %s: %w", req.Turn, err)
	}
	defer release()
	frames, ended, err := server.ReplayHere(readCtx, req.Owner, req.Turn, req.After)
	switch {
	case errors.Is(err, ErrNotRunning):
		out.Answer = AnswerNotRunning
	case errors.Is(err, ErrNotYours):
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "turn", req.Turn,
			"disposition", "not_yours", "detail", "a replay named a person the turn is not "+
				"for; nothing was sent")
		out.Answer = AnswerNotYours
	case err != nil:
		// A FAULT this node cannot answer through, answered by nobody: the
		// asker hears a runner that did not answer, which the runner
		// leases tell from one that is gone.
		return nil, fmt.Errorf("live: replay turn %s: %w", req.Turn, err)
	default:
		page := pageOf(frames, ended)
		plain, err := json.Marshal(page)
		if err != nil {
			return nil, fmt.Errorf("live: encode the replay of turn %s: %w", req.Turn, err)
		}
		enc, err := f.cipher.Encrypt(string(plain), ReplayAAD(req.Turn, req.ID))
		if err != nil {
			return nil, fmt.Errorf("live: encrypt the replay of turn %s: %w", req.Turn, err)
		}
		out.Answer, out.Page = AnswerDone, enc
	}
	return f.replays.SealReply(out)
}

// stopElsewhere answers a stop the fleet signed for some process other than
// this one as it runs now, which took no id and stopped nothing. One naming
// this node under another boot says it restarted, naming the boot it runs now,
// so its asker asks once more; one naming no node, or no node's boot
// ([incarnation.Split]), is logged and answered by nobody, as one naming
// another node is.
func (f *Fleet) stopElsewhere(ctx context.Context, q StopRequest) *StopReply {
	node, _, ok := incarnation.Split(q.To)
	switch {
	case q.To == "":
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "turn", q.Turn,
			"disposition", string(signedask.NotAddressed), "detail", "a stop names no node to "+
				"carry it (an older build's asker: finish the upgrade); nothing was stopped")
	case !ok:
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "turn", q.Turn,
			"disposition", string(signedask.NotAddressed), "detail", fmt.Sprintf("a stop names %q, "+
				"which is no node's boot; nothing was stopped", q.To))
	case node == f.node:
		f.log.InfoContext(ctx, "assistant_fleet_request_refused", "turn", q.Turn,
			"disposition", string(AnswerRestarted), "detail", "a stop names a boot this node "+
				"no longer runs; nothing was stopped, and its asker is told the boot it runs now")
		return &StopReply{V: FleetWireVersion, Request: q.ID, Node: f.node, Turn: q.Turn,
			Answer: AnswerRestarted, Boot: f.incarnation}
	}
	return nil
}

// pageOf cuts frames to one page of at most [ReplayPageBytes] of encoded
// frames, the first frame always included, and says whether more follow.
func pageOf(frames []wire.Frame, ended bool) replayPage {
	size := 0
	for i, fr := range frames {
		encoded, err := json.Marshal(fr)
		if err == nil {
			size += len(encoded)
		}
		if i > 0 && size > ReplayPageBytes {
			return replayPage{Frames: frames[:i], More: true}
		}
	}
	return replayPage{Frames: frames, Ended: ended}
}

// answerStop is the stop channel's answerer.
func (f *Fleet) answerStop(ctx context.Context, raw []byte) ([]byte, error) {
	req, early, err := admitted(ctx, f, f.stops, f.stopTaken, raw,
		func(q StopRequest, why string) StopReply {
			return StopReply{V: FleetWireVersion, Request: q.ID, Node: f.node, Turn: q.Turn,
				Answer: AnswerUnverified, Unverified: why}
		}, func(q StopRequest) *StopReply { return f.stopElsewhere(ctx, q) })
	switch {
	case err != nil:
		return nil, err
	case early != nil:
		return f.stops.SealReply(*early)
	}
	out := StopReply{V: FleetWireVersion, Request: req.ID, Node: f.node, Turn: req.Turn}
	server := f.serving()
	if server == nil {
		return nil, errors.New("live: the fleet half is not started")
	}
	state, err := server.StopHere(ctx, req.Owner, req.Turn)
	switch {
	case errors.Is(err, ErrNotRunning):
		out.Answer = AnswerNotRunning
	case errors.Is(err, ErrNotYours):
		f.log.WarnContext(ctx, "assistant_fleet_request_refused", "turn", req.Turn,
			"disposition", "not_yours", "detail", "a stop named a person the turn is not "+
				"for; nothing was stopped")
		out.Answer = AnswerNotYours
	case err != nil:
		return nil, fmt.Errorf("live: stop turn %s: %w", req.Turn, err)
	default:
		out.Answer, out.State = AnswerDone, state
	}
	return f.stops.SealReply(out)
}
