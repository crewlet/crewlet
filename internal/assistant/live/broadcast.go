package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE FLEET HALF OF A TURN'S STREAM: the frames a node appends, told to every
// node following the turn, and the two instructions a node sends the one
// running it (the frames its client missed, and a Stop).

// # Encrypted, then sealed
//
// A frame carries what the person asked and their reads returned, which
// internal/assistantdomain encrypts at rest (ADR-0053). The broker
// authenticates nothing (ADR-0031), so a clear frame would let reaching it
// read every conversation. So every frame and replayed page is ENCRYPTED with
// the fleet keyring's AEAD (internal/secrets' cipher) under associated data
// naming the turn ([FrameAAD], [ReplayAAD]), so a frame replayed on another
// turn's channel does not open. The ciphertext travels inside internal/
// signedask's signed one-way frame, in its own key domain ([FrameChannel]);
// its expiry and [FrameClockAllowance] bound how long a copy is believed, and
// one the fleet did not seal, or that does not open under its turn, is dropped.

// # Lossy broadcast, exact stream
//
// A broadcast is at most once, and a transcript rebuilt from deltas cannot
// survive a hole, so a follower never trusts it for completeness. It numbers
// what it hears against the last seq it wrote; any gap is filled by asking the
// running node for every frame after it ([ReplayChannel]), answered from its
// frame log as for its own client: a transcript snapshot where the log no
// longer holds the frames, then what it holds. A quiet stream asks again on
// every keepalive, so a lost final frame costs one interval, never a hang.

// The key domains, each the stem signedask derives its keys from: their own,
// so no state-log record, no presence frame and no other channel's envelope
// verifies as one of these, and none of these as any of theirs.
const (
	// FrameChannel is the one-way channel a turn's live frames cross on.
	FrameChannel = "assistant.frame"
	// ReplayChannel is the instruction channel a node asks the running node
	// for the frames its client missed on.
	ReplayChannel = "assistant.replay"
	// StopChannel is the instruction channel a Stop pressed on another node
	// reaches the running node on.
	StopChannel = "assistant.stop"
)

// The fleet half's bounds.
const (
	// FleetWireVersion is the shape this build writes on all three
	// channels. Additive only: two builds share them during a rolling
	// upgrade, an unknown field is ignored and an unknown answer is one the
	// asker refuses to act on.
	FleetWireVersion = 1

	// FrameValidity is how long after it was sealed a frame expires, by the
	// running node's clock: thirty seconds, twice the keepalive, so a frame
	// delayed in a busy broker still lands. A follower believes it until
	// this and [FrameClockAllowance] have passed by its own clock.
	FrameValidity = 30 * time.Second

	// FrameClockAllowance is how far the frame channel lets the running
	// node's clock and a follower's stand apart (the allowance the engine
	// builds [FrameChannel] with): the most two machines stand apart before
	// `clock_skew` is raised, twice objstore.AssumedClockSkew. A copy
	// replayed inside it shows nothing twice or out of order: a follower
	// writes a frame only as the seq after the last it wrote, which is the
	// frame the running node numbered there, and a copy further on makes it
	// ask for what it missed, as a lost frame does (ADR-0031).
	FrameClockAllowance = 2 * objstore.AssumedClockSkew

	// ReplayClockAllowance is how far the replay channel lets an asking
	// node's clock and the running node's stand apart, as
	// [FrameClockAllowance] does. A node admits a replay or a probe until its
	// deadline plus this by its own clock, and reads on the request's wait
	// ([ReplayRequest.BudgetMS]). A copy inside the window reads frames again
	// into a page encrypted to the fleet under [ReplayAAD], bound to the
	// copy's id, and a probe answers a sequence number; neither changes
	// anything.
	ReplayClockAllowance = 2 * objstore.AssumedClockSkew

	// StopClockAllowance is how far the stop channel lets an asking node's
	// clock and the running node's stand apart, as [FrameClockAllowance]
	// does. The running node admits a stop until its deadline plus this by
	// its own clock, and only one naming it as it runs now ([StopRequest.To]).
	// A copy inside the window is refused by the guard while the process that
	// took the stop runs; after a restart the copy names an earlier boot, is
	// not addressed and stops nothing.
	StopClockAllowance = 2 * objstore.AssumedClockSkew

	// DefaultAskBudget is how long a node waits for the running node to
	// answer a replay or a Stop: the fleet's read budget, the bound every
	// scatter a person waits on is held to (internal/eventfan).
	DefaultAskBudget = 2 * time.Second

	// replyMargin is how long before its asker's wait ends, counted from the
	// request's arrival, a node's replay read ends, so its page is sealed,
	// encrypted and crosses the broker while the asker still listens: at most
	// [ReplayPageBytes], milliseconds on a fleet's network, with room for a
	// loaded node. It leaves three quarters of [DefaultAskBudget] for the
	// read.
	replyMargin = 500 * time.Millisecond

	// ReplayPageBytes is the most encoded frames one replay answer carries:
	// the frame log's own bound, so a whole log is one page at most, and
	// with the AEAD's base64 and the seal still under the queue's largest
	// message ([queue.MaxPayloadBytes]). No frame is larger: the log admits
	// none, and a gap's snapshot is cut to [wire.FrameMaxBytes].
	ReplayPageBytes = FrameLogBytes

	// replayWeight is what a replay holds of the node's answer budget
	// ([queue.AnswerBudget]) from its read until its reply is written:
	// [ReplayPageBytes] eight times, from the code, at its worst: the frames
	// (1), their page's encoding (1, beside pageOf's frame-at-a-time
	// encodes), its copy as a string and the AEAD's base64 (2.4), the
	// reply's encoding and its seal's base64 (3.2).
	replayWeight = 8 * ReplayPageBytes

	// PublishBacklog is how many frames this node holds for the broker
	// before it drops one: a thousand and twenty-four, a few seconds of
	// every turn a busy node runs at the 200 ms delta interval. A dropped
	// broadcast is a gap its followers fill by replay, so the backlog
	// bounds memory and never correctness.
	PublishBacklog = 2 * SubscriberFrames
)

// ErrNotRunning reports a turn the asked node is not running and holds no
// frames for: its runner restarted, or it was never there.
var ErrNotRunning = errors.New("live: the turn is not running on this node")

// ErrNotYours reports a turn that is not the asking person's. The HTTP surface
// answers it as not found, never as forbidden, so it tells nobody the turn
// exists.
var ErrNotYours = errors.New("live: the turn is not the asking person's")

// FrameAAD is the associated data a turn's broadcast frames are encrypted
// under: the channel and the turn, so a frame opens on its own turn only.
func FrameAAD(turn uuid.UUID) string { return FrameChannel + "/" + turn.String() }

// ReplayAAD is the associated data one replay answer is encrypted under: the
// channel, the turn and the request it answers, so a page opens only as the
// answer to the request that asked for it.
func ReplayAAD(turn uuid.UUID, request string) string {
	return ReplayChannel + "/" + turn.String() + "/" + request
}

// Sealed is one broadcast frame as it crosses the broker: whose it is in the
// clear (the node, the turn), the frame itself encrypted, and the instant it
// expires ([FrameValidity]), all under the seal.
//
// EXPORTED ONLY SO THE ENGINE CAN BUILD THE ONE-WAY CHANNEL it travels in
// (`signedask.NewOneWay[live.Sealed]`, in [FrameChannel] with
// [FrameClockAllowance]); nothing but this package builds or reads one.
type Sealed struct {
	V     int       `json:"v"`
	Node  string    `json:"node"`
	Turn  uuid.UUID `json:"turn"`
	Frame string    `json:"frame"`
	Until time.Time `json:"until"`
}

// Expires is the instant [signedask.OneWay] judges the frame by.
func (s Sealed) Expires() time.Time { return s.Until }

// Cipher is the fleet keyring's AEAD as this package uses it: internal/secrets'
// Cipher as written.
type Cipher interface {
	Encrypt(plaintext, aad string) (string, error)
	Decrypt(token, aad string) (string, error)
}

// Broker is the queue's ephemeral verbs, as the fleet half uses them.
type Broker interface {
	Broadcast(ctx context.Context, subject string, payload []byte) error
	Listen(ctx context.Context, pattern string, h queue.ListenFunc) (queue.Unsubscribe, error)
	AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error
	Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error)
}

// Server is the running node's half: the service that holds its turns. The
// assistant's service implements it.
type Server interface {
	// ReplayHere is every frame of owner's turn after seq after that this
	// node can answer, with a snapshot of the transcript first where its
	// log no longer holds them, and whether the segment has ended.
	// [ErrNotRunning] for a turn this node holds no log for, and
	// [ErrNotYours] for somebody else's.
	ReplayHere(ctx context.Context, owner, turn uuid.UUID, after uint64) ([]wire.Frame, bool, error)
	// StopHere stops owner's turn running on this node and answers the
	// state it ended in. [ErrNotRunning] and [ErrNotYours] as above.
	StopHere(ctx context.Context, owner, turn uuid.UUID) (wire.TurnState, error)
	// LastHere is the newest seq this node numbered for owner's turn
	// ([Hub.Known]). [ErrNotRunning] for a turn it knows nothing of, and
	// [ErrNotYours] as above.
	LastHere(ctx context.Context, owner, turn uuid.UUID) (uint64, error)
}

// Writer is a live stream as a follower writes to it: the assistant's
// FrameWriter.
type Writer interface {
	Frame(f wire.Frame) error
	Keepalive() error
}

// Reach is what following or stopping a turn on another node found.
type Reach string

const (
	// ReachServed is the running node answering.
	ReachServed Reach = "served"
	// ReachUnreachable is no answer from a node the fleet still counts, or
	// cannot say it does not: the stream answers what the transcript holds
	// and the client asks again.
	ReachUnreachable Reach = "unreachable"
	// ReachGone is a runner that is gone: its node said it is not running
	// the turn, or holds no runner lease ([coord.ClassAssistantRunner];
	// [Fleet.absent]). The turn died with it and is closed interrupted.
	ReachGone Reach = "gone"
)

// Reaches are every [Reach].
var Reaches = []Reach{ReachServed, ReachUnreachable, ReachGone}

// Valid reports whether r is a reach this build knows.
func (r Reach) Valid() bool { return slices.Contains(Reaches, r) }

// FleetOptions is what a [Fleet] is built from. Every field but AskBudget,
// Metrics and Now is REQUIRED.
type FleetOptions struct {
	// Node is this node's id: what a request names to reach it, and what
	// its frames say they came from.
	Node string
	// Incarnation is this process: Node and its boot, as its presence lease
	// names it (incarnation.New), the one a stop must name.
	Incarnation string
	Broker      Broker
	// Leases is the coordination store this process holds its runner lease
	// in and reads every other process's from ([runnerLease]).
	Leases Leases
	// LeaseTTL is the runner lease's TTL: the deployment's seat lease TTL.
	LeaseTTL time.Duration
	// Cipher encrypts every frame and replayed page (internal/secrets).
	Cipher Cipher
	// Frames, Replays and Stops are the three channels, built by the
	// engine over the fleet keyring in [FrameChannel], [ReplayChannel] and
	// [StopChannel], with [FrameClockAllowance], [ReplayClockAllowance] and
	// [StopClockAllowance].
	Frames  *signedask.OneWay[Sealed]
	Replays *signedask.Channel[ReplayRequest, ReplayReply]
	Stops   *signedask.Channel[StopRequest, StopReply]
	// AskBudget bounds one ask; zero is [DefaultAskBudget]. It must exceed
	// the margin a replay's answer is given to cross the broker (replyMargin),
	// or every replay would read nothing.
	AskBudget time.Duration
	// Answers is the node's answer budget a replay holds its weight of
	// ([replayWeight]).
	Answers *queue.AnswerBudget
	// Held counts the ids the replay and stop guards hold
	// ([signedask.Meter]); required.
	Held signedask.Meter
	// Metrics counts what the stop's asker sees of the fleet
	// ([metrics.AssistantDuplicateBoots]). Nil counts nothing.
	Metrics *metrics.Recorder
	Now     func() time.Time
}

// Fleet is one node's half of the assistant's fleet stream: it tells the fleet
// every frame this node appends, follows and stops turns running elsewhere,
// and, once [Fleet.Start] hands it this node's [Server], answers its peers.
type Fleet struct {
	node        string
	incarnation string
	metrics     *metrics.Recorder
	broker      Broker
	leases      Leases
	leaseTTL    time.Duration
	cipher      Cipher
	frames      *signedask.OneWay[Sealed]
	replays     *signedask.Channel[ReplayRequest, ReplayReply]
	stops       *signedask.Channel[StopRequest, StopReply]
	held        signedask.Meter
	askBudget   time.Duration
	answers     *queue.AnswerBudget
	now         func() time.Time
	log         *slog.Logger

	// out is the publish backlog the sender drains in order.
	out chan wire.Frame
	// replayTaken and stopTaken are the request ids this process has taken,
	// in memory: a copy replayed after a restart names an earlier boot, and
	// a stop is taken only by the boot it names ([StopRequest.To]).
	replayTaken, stopTaken *signedask.Guard
	// twins is, per node, the last pair of boots logged answering a stop as
	// it at once ([Fleet.twinBoots]).
	twins twinsLog

	mu      sync.Mutex
	server  Server
	runner  *runnerLease
	stopped []queue.Unsubscribe
	cancel  context.CancelFunc
	sending sync.WaitGroup
}

// NewFleet builds a node's fleet half, refusing a missing field by name.
func NewFleet(o FleetOptions) (*Fleet, error) {
	var missing []string
	for name, absent := range map[string]bool{
		"Node": strings.TrimSpace(o.Node) == "", "Broker": o.Broker == nil,
		"Leases": o.Leases == nil, "LeaseTTL": o.LeaseTTL <= 0, "Cipher": o.Cipher == nil,
		"Frames": o.Frames == nil, "Replays": o.Replays == nil, "Stops": o.Stops == nil,
		"Answers": o.Answers == nil,
	} {
		if absent {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("live: FleetOptions.%s required: a frame names a person "+
			"and crosses a broker that authenticates nothing", strings.Join(missing,
			", FleetOptions."))
	}
	if node, _, ok := incarnation.Split(o.Incarnation); !ok || node != o.Node {
		return nil, fmt.Errorf("live: FleetOptions.Incarnation %q is not a boot of node %q: a stop "+
			"names the process it is for", o.Incarnation, o.Node)
	}
	if _, err := o.Cipher.Encrypt("", FrameChannel+"/probe"); err != nil {
		return nil, fmt.Errorf("live: the keyring cannot encrypt a frame: %w", err)
	}
	budget := o.AskBudget
	switch {
	case budget == 0:
		budget = DefaultAskBudget
	case budget <= replyMargin:
		return nil, fmt.Errorf("live: FleetOptions.AskBudget %s is not above the %s a replay "+
			"answer is given to cross the broker; set it above that, or zero for %s", budget,
			replyMargin, DefaultAskBudget)
	}
	now := o.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Fleet{node: o.Node, incarnation: o.Incarnation, metrics: o.Metrics, broker: o.Broker,
		leases: o.Leases, leaseTTL: o.LeaseTTL, cipher: o.Cipher, frames: o.Frames, replays: o.Replays,
		stops: o.Stops, askBudget: budget, answers: o.Answers, held: o.Held, now: now,
		log: logging.Get("assistant.live"), out: make(chan wire.Frame, PublishBacklog),
		replayTaken: o.Replays.Guard(o.Held), stopTaken: o.Stops.Guard(o.Held)}, nil
}

// Start claims this process's runner lease, makes this node an answerer of its
// peers' replays and Stops for the turns server holds, and starts the sender
// that tells the fleet this node's frames. Once. NOT SERVED where the runner
// lease is not held ([claimRunner]): the error ends the node's start.
func (f *Fleet) Start(ctx context.Context, server Server) error {
	if server == nil {
		return errors.New("live: a fleet answers for a server, and none was given")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.server != nil {
		return errors.New("live: the fleet half is already started")
	}
	runner, err := claimRunner(ctx, f.leases, f.incarnation, f.leaseTTL, f.log)
	if err != nil {
		return err
	}
	for _, s := range []struct {
		subject string
		answer  queue.AnswerFunc
	}{
		{topics.AssistantReplay, f.answerReplay},
		{topics.AssistantStop, f.answerStop},
	} {
		// WORK DONE NOW: a replay reads this node's ring and a stop
		// cancels a run, neither waiting in a queue of its own.
		stop, err := f.broker.Serve(ctx, s.subject, queue.ConcurrentAnswers, s.answer)
		if err != nil {
			// The answerers already serving are withdrawn, and a failure to
			// withdraw one is reported beside the failure to serve.
			return errors.Join(fmt.Errorf("live: serve %s: %w", s.subject, err),
				f.withdrawLocked(context.WithoutCancel(ctx)), runner.release(ctx))
		}
		f.stopped = append(f.stopped, stop)
	}
	f.server, f.runner = server, runner
	sendCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	f.cancel = cancel
	f.sending.Add(1)
	go f.send(sendCtx)
	return nil
}

// Close withdraws this node as an answerer, stops its sender and releases its
// runner lease, before the broker closes, once the service has ended every
// turn it ran (cmd/crewlet's closeAssistant). The frames still in the backlog
// are not sent: every follower of them falls back to the transcript.
func (f *Fleet) Close(ctx context.Context) error {
	f.mu.Lock()
	cancel, runner := f.cancel, f.runner
	f.runner = nil
	err := f.withdrawLocked(ctx)
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	f.sending.Wait()
	if runner != nil {
		err = errors.Join(err, runner.release(ctx))
	}
	return err
}

// withdrawLocked unsubscribes every answerer, under f.mu.
func (f *Fleet) withdrawLocked(ctx context.Context) error {
	var errs []error
	for _, stop := range f.stopped {
		if err := stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	f.stopped = nil
	return errors.Join(errs...)
}

// Publish hands one frame this node appended to the sender, in the order its
// log numbered it. It never blocks ([Tap]): past [PublishBacklog] the frame is
// dropped and logged, and its followers fill the gap by replay.
func (f *Fleet) Publish(fr wire.Frame) {
	select {
	case f.out <- fr:
	default:
		f.log.Warn("assistant_frame_not_broadcast", "turn", fr.TurnID, "seq", fr.Seq,
			"detail", "the broadcast backlog is full; followers fill the gap by replay")
	}
}

// send drains the backlog onto the broker until ctx ends.
func (f *Fleet) send(ctx context.Context) {
	defer f.sending.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case fr := <-f.out:
			sealed, err := f.sealFrame(fr)
			if err != nil {
				f.log.Error("assistant_frame_not_sealed", "turn", fr.TurnID, "seq", fr.Seq,
					"error", err)
				continue
			}
			if err := f.broker.Broadcast(ctx, topics.AssistantTurnSubject(fr.TurnID),
				sealed); err != nil {
				f.log.Warn("assistant_frame_not_broadcast", "turn", fr.TurnID, "seq", fr.Seq,
					"error", err, "detail", "followers fill the gap by replay")
			}
		}
	}
}

// sealFrame encrypts one frame under its turn and seals it.
func (f *Fleet) sealFrame(fr wire.Frame) ([]byte, error) {
	raw, err := json.Marshal(fr)
	if err != nil {
		return nil, fmt.Errorf("encode the frame: %w", err)
	}
	enc, err := f.cipher.Encrypt(string(raw), FrameAAD(fr.TurnID))
	if err != nil {
		return nil, fmt.Errorf("encrypt the frame: %w", err)
	}
	return f.frames.Seal(Sealed{V: FleetWireVersion, Node: f.node, Turn: fr.TurnID,
		Frame: enc, Until: f.now().Add(FrameValidity)})
}

// openFrame verifies, decrypts and checks one broadcast frame heard for turn,
// reporting false for one that must not be shown: not sealed by this fleet,
// past its expiry and allowance, about another turn, or not opening under this
// turn's associated data. Each refusal is logged; nothing about a refused
// frame is believed.
func (f *Fleet) openFrame(ctx context.Context, payload []byte, turn uuid.UUID) (wire.Frame, bool) {
	s, disposition, err := f.frames.Open(payload, f.now())
	if err != nil {
		level := slog.LevelWarn
		if disposition == signedask.Tampered {
			// NOT THE FLEET'S: whoever wrote it reached the broker
			// and is not the fleet.
			level = slog.LevelError
		}
		f.log.Log(ctx, level, "assistant_frame_refused", "turn", turn,
			"disposition", string(disposition), "error", err)
		return wire.Frame{}, false
	}
	if s.Turn != turn {
		f.log.ErrorContext(ctx, "assistant_frame_refused", "turn", turn,
			"disposition", "another_turn",
			"detail", "a frame sealed for another turn was heard on this turn's channel")
		return wire.Frame{}, false
	}
	plain, err := f.cipher.Decrypt(s.Frame, FrameAAD(turn))
	if err != nil {
		f.log.ErrorContext(ctx, "assistant_frame_refused", "turn", turn,
			"disposition", "unopened", "error", err)
		return wire.Frame{}, false
	}
	var fr wire.Frame
	if err := json.Unmarshal([]byte(plain), &fr); err != nil {
		f.log.WarnContext(ctx, "assistant_frame_refused", "turn", turn,
			"disposition", "undecodable", "error", err)
		return wire.Frame{}, false
	}
	if fr.TurnID != turn || fr.Validate() != nil {
		f.log.ErrorContext(ctx, "assistant_frame_refused", "turn", turn,
			"disposition", "invalid",
			"detail", "the frame inside the seal does not belong to this turn")
		return wire.Frame{}, false
	}
	return fr, true
}

// Follow streams owner's turn, running on node, from after seq after to w,
// until its segment ends, the runner stops answering or ctx ends. It answers
// [ReachServed] once the runner has answered (whatever happens after: a
// stream that ends early is resumed by its client), and otherwise what asking
// found, having written nothing. A segment that had already ended with nothing
// after seq after answers [ErrCaughtUp], having written nothing.
func (f *Fleet) Follow(ctx context.Context, owner, turn uuid.UUID, node string, after uint64,
	w Writer) (Reach, error) {

	heard := make(chan wire.Frame, SubscriberFrames)
	var lostMu sync.Mutex
	lost := false
	// LISTEN FIRST, then ask: a frame appended between the two is in the
	// replay or heard here, never in neither.
	unsub, err := f.broker.Listen(ctx, topics.AssistantTurnSubject(turn),
		func(_ string, payload []byte) {
			fr, ok := f.openFrame(ctx, payload, turn)
			if !ok {
				return
			}
			select {
			case heard <- fr:
			default:
				lostMu.Lock()
				lost = true
				lostMu.Unlock()
			}
		})
	if err != nil {
		return "", fmt.Errorf("live: listen to turn %s: %w", turn, err)
	}
	defer func() {
		if unsubErr := unsub(context.WithoutCancel(ctx)); unsubErr != nil {
			f.log.Warn("assistant_follow_not_withdrawn", "turn", turn, "error", unsubErr)
		}
	}()

	last := after
	reach, ended, err := f.catchUp(ctx, owner, turn, node, &last, w)
	switch {
	case err != nil || reach != ReachServed:
		return reach, err
	case ended && last == after:
		return ReachServed, ErrCaughtUp
	case ended:
		return ReachServed, nil
	}
	keepalive := time.NewTicker(wire.KeepaliveSeconds * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return ReachServed, nil
		case <-keepalive.C:
			if err := w.Keepalive(); err != nil {
				return ReachServed, err
			}
			// A QUIET STREAM ASKS AGAIN: a lost final frame would
			// otherwise hold the stream open until the client gave up.
			if reach, ended, err := f.catchUp(ctx, owner, turn, node, &last, w); err != nil ||
				reach != ReachServed || ended {
				return ReachServed, err
			}
		case fr := <-heard:
			lostMu.Lock()
			missed := lost
			lost = false
			lostMu.Unlock()
			if fr.Seq <= last && !missed {
				continue
			}
			if missed || fr.Seq > last+1 {
				if reach, ended, err := f.catchUp(ctx, owner, turn, node, &last, w); err != nil ||
					reach != ReachServed || ended {
					return ReachServed, err
				}
				continue
			}
			if err := w.Frame(fr); err != nil {
				return ReachServed, err
			}
			last = fr.Seq
			if fr.Kind == wire.EventDone {
				return ReachServed, nil
			}
		}
	}
}

// catchUp asks the runner for every frame after *last, page by page, writes
// those it has not written, and reports whether the segment has ended.
func (f *Fleet) catchUp(ctx context.Context, owner, turn uuid.UUID, node string, last *uint64,
	w Writer) (Reach, bool, error) {

	for {
		page, reach, err := f.askReplay(ctx, owner, turn, node, *last)
		if err != nil || reach != ReachServed {
			return reach, false, err
		}
		for _, fr := range page.Frames {
			if fr.Seq <= *last {
				continue
			}
			if err := w.Frame(fr); err != nil {
				return ReachServed, false, err
			}
			*last = fr.Seq
		}
		if !page.More {
			return ReachServed, page.Ended, nil
		}
	}
}

// Stop asks the process to stop owner's turn, its incarnation as the turn's
// row names it ([StopRequest.To]), answering the state it ended in. It is
// asked first, and the runner leases are read only when nobody answers
// ([Fleet.absent]). A node that restarted since answers
// [AnswerRestarted] with the boot it runs now, asked ONCE more at once, so the
// answer is the running boot's own word that it does not run the turn; a
// `restarted` answering that follow is two processes as one node
// ([Fleet.twinBoots]), believed in nothing. A row naming no boot, an older build's, is an error, never gone.
func (f *Fleet) Stop(ctx context.Context, owner, turn uuid.UUID, process string) (wire.TurnState,
	Reach, error) {

	node, _, ok := incarnation.Split(process)
	if !ok {
		return "", "", fmt.Errorf("live: turn %s's record names the process %q, which is no "+
			"node's boot (an older build's row: finish the upgrade); no stop was sent", turn,
			process)
	}
	boot, followed := process, false
	for {
		req := StopRequest{V: FleetWireVersion, To: boot, Owner: owner, Turn: turn}
		reply, answered, err := ask(ctx, f, f.stops, topics.AssistantStop, &req)
		switch {
		case err != nil && followed:
			return "", "", fmt.Errorf("live: node %s said it restarted as %s, which could not then "+
				"be asked, so whether the turn stopped is unknown: %w", node, boot, err)
		case err != nil:
			return "", "", err
		case !answered && followed:
			return "", ReachUnreachable, nil
		case !answered:
			return "", f.absent(ctx, node, func() (bool, error) {
				return runnerHeld(ctx, f.leases, process)
			}), nil
		case reply.Answer != AnswerRestarted:
			return stopped(node, turn, reply)
		case followed:
			return "", "", errors.New("live: " + f.twinBoots(ctx, node, reply.Boot, boot))
		}
		if of, _, ok := incarnation.Split(reply.Boot); !ok || of != node || reply.Boot == boot {
			return "", "", fmt.Errorf("live: node %s said it restarted, naming the boot %q, which is "+
				"not another boot of it", node, reply.Boot)
		}
		boot, followed = reply.Boot, true
	}
}

// stopped is what the running node's reply to a stop says.
func stopped(node string, turn uuid.UUID, reply StopReply) (wire.TurnState, Reach, error) {
	switch reply.Answer {
	case AnswerDone:
		if !reply.State.Ended() {
			return "", "", fmt.Errorf("live: node %s stopped turn %s and answered state %q, "+
				"which is not an end", node, turn, reply.State)
		}
		return reply.State, ReachServed, nil
	case AnswerNotRunning:
		return "", ReachGone, nil
	case AnswerNotYours:
		return "", "", ErrNotYours
	case AnswerUnverified:
		return "", "", fmt.Errorf("live: node %s could not verify the stop, so it stopped "+
			"nothing: %s", node, reply.Unverified)
	}
	return "", "", fmt.Errorf("live: node %s answered the stop %q, which this build does "+
		"not know", node, reply.Answer)
}

// twinBoots is why a stop's reply is not believed when the follow, asked of
// node's boot followed, is answered `restarted` naming named: only a process
// other than followed answers so, while followed, or the boot first asked, may
// have stopped the turn. It warns once per pair of boots and counts every time
// ([twinsLog]); a named boot not of node's shape is logged as malformed.
func (f *Fleet) twinBoots(ctx context.Context, node, named, followed string) string {
	f.metrics.Add(metrics.AssistantDuplicateBoots, 1, metrics.Attrs{"node": node})
	if of, _, ok := incarnation.Split(named); !ok || of != node {
		named = malformedBoot
	}
	pair := strings.Join(slices.Sorted(slices.Values([]string{named, followed})), " ")
	if f.twins.fresh(node, pair) {
		f.log.WarnContext(ctx, "assistant_duplicate_boots", "node", node, "boots", pair,
			"hint", "two live processes answer as this node id; stop one of them")
	}
	return fmt.Sprintf("two processes answer as %s (%s and %s), so whether the turn stopped is "+
		"unknown", node, named, followed)
}

// malformedBoot stands in a log line and a pair for a named boot that is no
// boot of the node, as the estate's does.
const malformedBoot = "(malformed boot)"

// twinsLog is, per node, the last pair of boots logged answering as it at
// once. One entry per node asked, so the fleet's own size; the last pair is
// enough, since two processes answer as the same pair until one of them stops,
// and a later pair is a new fact to log.
type twinsLog struct {
	mu   sync.Mutex
	last map[string]string
}

// fresh records pair as node's last and reports whether it differs from the
// one before.
func (t *twinsLog) fresh(node, pair string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]string{}
	}
	before := t.last[node]
	t.last[node] = pair
	return before != pair
}

// absent is what a request nobody answered found: gone where no process
// holds the runner lease it is judged by, unreachable where one does or the
// store cannot say. A stop judges the one process its turn's row names
// ([runnerHeld]): a turn runs in that process alone, since a retried opening
// starts nothing and a resume rewrites the row. A replay, which names only a
// node, judges every process of it ([runners]). A store that cannot answer is
// logged rather than returned: the turn is left open, never ended on a guess.
func (f *Fleet) absent(ctx context.Context, node string, running func() (bool, error)) Reach {
	held, err := running()
	if err != nil {
		f.log.WarnContext(ctx, "assistant_runner_unknown", "node", node, "error", err,
			"detail", "the runner did not answer and the coordination store could not say "+
				"whether it still runs turns; the turn is left open")
		return ReachUnreachable
	}
	if held {
		return ReachUnreachable
	}
	return ReachGone
}
