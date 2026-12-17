package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// A conversation's next turn launched on another node asks the node keeping
// its last turn's box to seal it now (internal/sandbox, boxask.go): this file
// is the keeper's half, the channel's serve. The ask crosses the fleet-signed
// channel (internal/signedask) on the keeper's own subject
// ([boxArchiveSubject]), so a keeper that does not serve it, an older build or
// a node gone, has no responder at all; it names the keeper's boot, so a replay
// after a restart seals nothing; and the keeper always answers what it admits
// or refuses, so an asker never waits out its wait on a keeper that is there.

// boxArchiveWire is the archive ask's envelopes ([sandbox.BoxArchiveChannel]).
type boxArchiveWire = signedask.Channel[sandbox.BoxArchiveRequest, sandbox.BoxArchiveReply]

// boxArchiveDetailMax bounds the words a reply carries, so a reply stays a
// small answer (internal/queue's answer sweep): a sentence, and a store's
// error at length.
const boxArchiveDetailMax = 1 << 10

// archiveAsks answers the asks to seal the boxes this node keeps.
type archiveAsks struct {
	// node is this node's id, and owner this process's `{node}:{boot}`, the
	// one boot an ask it takes names.
	node, owner string
	wire        *boxArchiveWire
	// taken is the ids of the requests this process has taken.
	taken *signedask.Guard
	// host is this node's coordinator, current, nil while none runs: the
	// runtime is published after the node is built.
	host func() askedSealer
	// holder is the process holding handle's seat lease, "" for none, read
	// where the lease is agreed.
	holder func(ctx context.Context, handle string) (string, error)
	// now is the wall clock the channel admits on, held on the value so a
	// case can set it.
	now func() time.Time
}

// newArchiveAsks builds this process's half of the archive ask's channel over
// the fleet keyring, its guard counting the ids it holds where held binds it.
func newArchiveAsks(ring recordseal.Keyring, node, owner string, host func() askedSealer,
	holder func(ctx context.Context, handle string) (string, error), held signedask.Meter) (*archiveAsks, error) {

	wire, err := signedask.New[sandbox.BoxArchiveRequest, sandbox.BoxArchiveReply](sandbox.BoxArchiveChannel,
		ring, sandbox.BoxArchiveClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the archive ask's envelopes: %w", err)
	}
	return &archiveAsks{node: node, owner: owner, wire: wire, taken: wire.Guard(held), host: host,
		holder: holder, now: time.Now}, nil
}

// askedSealer is the keeper's coordinator as the serve uses it
// ([sandbox.Coordinator.SealAsked]).
type askedSealer interface {
	SealAsked(ctx context.Context, ask sandbox.ArchiveAsk) sandbox.BoxArchiveReply
}

// archiveSealer is this node's coordinator as the archive ask's serve takes
// it, nil while none runs.
func (e *Engine) archiveSealer() askedSealer {
	if c := e.sandboxCoordinator(); c != nil {
		return c
	}
	return nil
}

// boxArchiveSubject is the one subject node answers asks to seal its kept
// boxes on, its id escaped as a token.
func boxArchiveSubject(node string) string {
	return topics.SandboxBoxArchivePrefix + coord.DocumentKey(node)
}

// seatHolder is the process holding handle's seat lease, "" where none holds
// it or the company names no such seat: the archive ask's licence
// ([sandbox.ArchiveAsk.Holds]), resolved from this node's own chart, never
// from the request.
func (e *Engine) seatHolder(ctx context.Context, handle string) (string, error) {
	company := e.Company()
	if company == nil || company.Org == nil || e.backends == nil || e.backends.Coord == nil {
		return "", nil
	}
	id, ok := company.Org.AgentIDFor(company.Org.AgentSeatByHandle(handle))
	if !ok {
		return "", nil
	}
	return coord.Holder(ctx, e.backends.Coord, coord.SeatResource(id))
}

// answer is the serve handler: one ask, always answered, carried out only
// where the fleet signed it for this process.
func (a *archiveAsks) answer(ctx context.Context, raw []byte) ([]byte, error) {
	reply := a.reply(ctx, raw)
	reply.Version, reply.Node = sandbox.BoxArchiveWireVersion, a.owner
	reply.Detail = textcut.Within(reply.Detail, boxArchiveDetailMax)
	return a.wire.SealReply(reply)
}

// reply is [archiveAsks.answer]'s answer before it is stamped and sealed.
func (a *archiveAsks) reply(ctx context.Context, raw []byte) sandbox.BoxArchiveReply {
	arrived := queue.Arrived(ctx)
	admitted := a.wire.AdmitTo(raw, a.taken, a.now(), func(req sandbox.BoxArchiveRequest) bool {
		return req.Node == a.owner
	})
	req := admitted.Request
	refused := func(detail string) sandbox.BoxArchiveReply {
		log.WarnContext(ctx, "sandbox_box_archive_refused", "disposition", string(admitted.Disposition),
			"turn_id", req.BaseTurn, "asking_turn", req.Turn, "from", req.From, "detail", detail)
		return sandbox.BoxArchiveReply{Request: admitted.ID, Code: sandbox.BoxArchiveRefused, Detail: detail}
	}
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.NotAddressed:
		if to, _, ok := incarnation.Split(req.Node); ok && to == a.node {
			// RESTARTED since the asker read its presence: the box record
			// is beside the box on its host, so the boot answering now may be
			// asked once.
			return sandbox.BoxArchiveReply{Request: admitted.ID, Code: sandbox.BoxArchiveRestarted,
				Boot: a.owner, Detail: a.node + " restarted since the asker read its presence"}
		}
		return refused(fmt.Sprintf("the ask names %q, not this node's boot", req.Node))
	case signedask.Tampered:
		// NOT THE FLEET'S: nothing in it is believed, not even its id.
		log.ErrorContext(ctx, "sandbox_box_archive_refused", "disposition", string(admitted.Disposition),
			"detail", admitted.Why+"; nothing was sealed")
		return sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveRefused,
			Detail: "an ask that is not signed by this fleet"}
	case signedask.KeyUnknown:
		return refused(fmt.Sprintf("this node does not hold the key the ask is signed under (it holds %s)",
			words.And(a.wire.HeldKeys())))
	default:
		return refused(admitted.Why)
	}
	if why := req.Check(); why != "" {
		return refused(why + "; finish the upgrade")
	}
	by, _ := req.AnswerBy(arrived)
	host := a.host()
	if host == nil {
		return refused("this node runs no sandbox runtime")
	}
	return host.SealAsked(ctx, sandbox.ArchiveAsk{Request: req, AnswerBy: by, Holds: a.heldBy(req)})
}

// heldBy is the archive ask's licence for req ([sandbox.ArchiveAsk.Holds]):
// nil while its asker holds the seat's lease, read anew at each call.
func (a *archiveAsks) heldBy(req sandbox.BoxArchiveRequest) func(context.Context) error {
	return func(ctx context.Context) error {
		holder, err := a.holder(ctx, req.Handle)
		switch {
		case err != nil:
			return fmt.Errorf("the seat's lease could not be read: %w", err)
		case holder != req.From:
			return errNotSeatHolder
		}
		return nil
	}
}

// errNotSeatHolder is an asker that does not hold the seat it asks for.
var errNotSeatHolder = errors.New("another process holds the seat's lease, or none does")

// armArchiveAsks makes this process the answerer of asks to seal the boxes its
// node keeps, on its node's own subject.
func (e *Engine) armArchiveAsks(ctx context.Context) error {
	if e.archiveAsks == nil {
		return nil
	}
	stop, err := e.backends.Queue.Serve(ctx, boxArchiveSubject(e.id), queue.ConcurrentAnswers,
		e.archiveAsks.answer)
	if err != nil {
		return fmt.Errorf("engine: serve the asks to seal kept boxes: %w", err)
	}
	e.stopArchiveAskServe = stop
	return nil
}

// stopArchiveAsks withdraws this process as the answerer. The withdrawal ends
// its answers' context before it waits for them ([queue.AnswerFunc]), so an
// ask waiting on a seal is answered withdrawn ([sandbox.BoxArchiveWithdrawn])
// at once rather than holding the teardown to the end of its wait.
func (e *Engine) stopArchiveAsks(ctx context.Context) {
	if e.stopArchiveAskServe == nil {
		return
	}
	if err := e.stopArchiveAskServe(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "sandbox_box_archive_not_withdrawn", "error", err.Error())
	}
	e.stopArchiveAskServe = nil
}
