package jetstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/textcut"

	"github.com/crewlet/crewlet/internal/statelog"
)

// DomainConsumer is one node's own reader of one domain's log.
//
// Durable and named after the node, never shared by the fleet: every data
// node applies every record, and a shared consumer would deliver each record
// to one node only, the opposite of replication.
//
// Its acknowledgement floor is not the checkpoint. The applier's checkpoint
// commits with the rows in SQL; the floor moves after that commit and can lag
// a crash, so the loop resumes from the SQL checkpoint and a lost ack costs a
// redelivery, never a hole. What the consumer already gave away cannot be
// asked back, so an open compares the two and rebuilds a consumer that
// disagrees with the rows: see [Queue.DomainConsumer].
type DomainConsumer struct {
	q      *Queue
	stream string
	name   string

	// cons is the broker-side consumer, under mu because [Reset] replaces it
	// while the applier holding this handle is between runs.
	//
	// NIL IS A REAL STATE: a reset that deleted and then failed to create
	// leaves the broker with no consumer, and a handle still naming the
	// deleted one would fail every fetch for the life of the process. A fetch
	// is refused then, until [DomainConsumer.ResumeAt] places the reader.
	mu   sync.Mutex
	cons jetstream.Consumer

	// place is the sequence cons hands over next to a pull not made yet, where
	// an open, a rebuild, a move or a look left it. Zero is unknown: one kept
	// though it stands elsewhere ([DomainConsumer.afterFailedRebuild]).
	place uint64

	// moved is a move no record handed over since has borne out, and vain one
	// whose next delivery was not its first: the next step is a rebuild
	// ([DomainConsumer.move]). A fetch that failed otherwise, as when a leader
	// changes, says nothing against the move.
	moved, vain bool

	// acked is the newest record this reader may have acknowledged: through
	// this handle, or, by whoever read before it, up to where it was opened or
	// made anew. No further: an open keeps a consumer that handed over records
	// past its place, in this process or an earlier one, only where the log no
	// longer holds them, and an acknowledgement of one of those counts for
	// nothing; a delete ends what is still on its way. NEVER THE BROKER'S
	// FLOOR, which steps over what the log no longer holds, as a log of one
	// record a subject has right above most places.
	acked atomic.Uint64

	// pull is the consumer's standing pull (pullrequest.go): the one inbox
	// every fetch's request is answered on, and what it delivered that no
	// fetch took. Made by the first fetch, dropped by a reset (its deliveries
	// came from the deleted consumer), released by [Close] (the consumer
	// stays). Guarded by mu.
	pull *puller
	// closed is [DomainConsumer.Close] having run. Guarded by mu.
	closed bool

	// unopened is a reader that nobody has judged yet, whose start left it to the loop
	// ([DomainConsumer.openAt]). Guarded by mu.
	unopened bool
	// opening watches an open for a group without a leader, and is nil outside one.
	opening *noLeaderWatch
}

// domainConsumerMaxAckPending is how many records the broker may hand this
// node's applier before one is acknowledged.
//
// [statelog.FetchMessages], the applier's transaction budget. One pull
// already carries that count ([DomainConsumer.Fetch]); this bounds it across
// pulls, so records whose transaction has not committed hold back the next
// pull rather than piling up behind it. It is also how many barriers the
// applier can reach while their checkpoint's commit is stalled (they are
// acknowledged only after it); [statelog.FetchMessages] says what that covers.
const domainConsumerMaxAckPending = statelog.FetchMessages

// domainConsumerAckWait is how long the broker waits for an acknowledgement
// before redelivering.
//
// Thirty seconds, far above the row and time budgets bounding the applier's
// own transaction. A redelivery costs one idempotent re-apply, so the bound
// exists to release the broker's redelivery state, not to protect the applier.
const domainConsumerAckWait = 30 * time.Second

// resumeBound is how long one [DomainConsumer.ResumeAt] waits on the broker before its
// loop is told, and asks again: until then the node's rows stand still.
//
// THREE SECONDS, a tenth of the ack window it exists to undercut. The old pull's requests have
// up to a fifth of it to end ([requestsEnd]), the consumer's own leader up to half to move the
// reader, which takes milliseconds, and a rebuild, a third of a second on a loaded fleet of
// three, has the rest. What it cuts short is a write sent while its group had no leader,
// dropped and not delayed, which the provisioning's own term ([jsprovision.AskTerm]) would
// wait out for fifteen seconds with a leader long elected. On a broker slower than this the
// next call goes on from what the last one's requests did.
const resumeBound = 3 * time.Second

// requestsEnd is how long a move waits for the old pull's requests to end: the applier's
// stand [statelog.FetchWait]. One that stands longer has the reader rebuilt.
const requestsEnd = statelog.FetchWait + lateEnd

// DomainConsumer opens (or creates) this node's durable reader of a domain's
// log, resuming at `after + 1`, past the SQL checkpoint (the beginning when
// `after` is zero): never the head, which skips what was published before the
// consumer existed, nor the beginning on a node with a checkpoint, which
// redelivers everything for the applier to drop.
//
// An existing consumer is kept only when it hands over what a fresh one would;
// any other is rebuilt ([DomainConsumer.Reset]), and a failed rebuild decided by
// [DomainConsumer.afterFailedRebuild] (package doc, "A domain consumer is held to
// its node's rows"). WITHOUT A LEADER NO OPEN FAILS: the handle names no consumer
// yet ([DomainConsumer.Placed]), as [Queue.UnplacedDomainConsumer]'s doesn't.
func (q *Queue) DomainConsumer(ctx context.Context, stream, nodeID string,
	after uint64) (*DomainConsumer, error) {

	// The handle exists before the broker-side consumer, so the rebuild of an
	// open is [DomainConsumer.Reset] itself, whose half-done state is repairable.
	handle, err := q.UnplacedDomainConsumer(stream, nodeID)
	if err != nil {
		return nil, err
	}
	handle.noteAcked(after)
	watched, watch := watchNoLeader(ctx)
	defer watch.close()
	handle.opening = watch
	err = handle.open(watched, after)
	handle.opening = nil
	unled := leaderless(err) || watch.over() && unsaid(watched, err)
	if err != nil && (!unled || ctx.Err() != nil) {
		return nil, fmt.Errorf("jetstream: open the domain consumer %s on %s: %w",
			handle.name, stream, handle.refusal(err))
	}
	return handle, nil
}

// open is [Queue.DomainConsumer]'s requests.
func (c *DomainConsumer) open(ctx context.Context, after uint64) error {
	q, stream, name, watch := c.q, c.stream, c.name, c.opening
	config := domainConsumerConfig(name, after)

	// Only an absent consumer is created here, and whatever the broker ends up
	// holding is judged by [DomainConsumer.resumeAt] — not through
	// [Queue.ensureDurableConsumer], whose create-or-read-back keeps an
	// existing consumer unjudged. So the breadcrumb and the create's
	// provisioning budget are this site's own: the caller's ctx may carry no
	// deadline, and the client's five-second default would decide a clustered
	// boot. The breadcrumb spans the lookup and the create, stops where the
	// create ends (it must name the step this member is on), and watches ctx
	// because the two halves carry separate deadlines.
	stop := jsprovision.WhenSlow(ctx, func(after time.Duration) {
		q.log.WarnContext(ctx, "jetstream_consumer_slow", "stream", stream,
			"consumer", name, "waited", after,
			"detail", "this state-log consumer is still being provisioned — "+
				"looked up, and created if it was absent; on a fleet that is "+
				"a metadata group that has not settled")
	})

	// The lookup is a read, sized and re-asked as one ([askRead]) on its own
	// ceiling; the create's budget starts once it returns, so a probe the
	// group never answered cannot spend the create's budget.
	cons, err := c.lookup(ctx)
	if watch.over() && err != nil {
		stop()
		return err
	}
	if jsprovision.Unanswered(ctx, err) {
		// Told nothing, which is not "absent" ([jsprovision.Unanswered]).
		// Reported as not-found: the create below settles it either way, as
		// it does a held create's timeout.
		q.log.WarnContext(ctx, "jetstream_consumer_lookup_unanswered",
			"stream", stream, "consumer", name, "error", err.Error(),
			"detail", "the broker did not say whether this state-log consumer "+
				"exists, so the create below decides it: absent and it is "+
				"made, present and it is read back and held to this node's "+
				"checkpoint")
		err = jetstream.ErrConsumerNotFound
	}
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		// The create's budget is derived once the lookup has returned, as at
		// every create site ([Queue.createOrObserveStream]): derived before,
		// an unanswered lookup spends it, and on a solo broker (equal
		// ceilings) hands the create an expired context.
		//
		// Not shadowing ctx, for [jsprovision.Settle]'s reason: the
		// read-back below must not inherit a deadline this create may
		// have spent.
		createCtx, cancel := context.WithTimeout(ctx, q.provisioning().Budget)
		defer cancel()
		// Waited out, for [Queue.ensureDurableConsumer]'s reason: placed by
		// the same metadata group as its stream, so "no suitable peers" is
		// transient here too.
		err = q.provisioning().Place(createCtx, func(ctx context.Context) error {
			q.noteConsumerProposal()
			var e error
			cons, e = q.js.CreateConsumer(ctx, stream, config)
			return watch.heard(ctx, e)
		}, func() {
			q.log.Info("jetstream_consumer_awaiting_peers", "stream", stream,
				"consumer", name,
				"detail", "the cluster has not yet seen enough members to "+
					"place this state-log consumer; retrying until the "+
					"provisioning deadline")
		})
		stop()
		switch {
		case err == nil:
			// A create can answer with a consumer already there: nats.go
			// returns the existing one when its config matches, and a node
			// whose rows are gone asks for its first boot's config
			// (DeliverAll). So it is judged like any other, on the state the
			// create returned; a really fresh one agrees by construction.
			err = c.resumeAt(ctx, cons, after)
		case !jsprovision.Refused(err):
			// The lookup fell inside the propagation window, so the create
			// met a consumer THIS node made on an earlier boot (the name
			// carries the node id). Every error but a refusal: nats.go
			// returns ErrConsumerExists only when the configs differ, and a
			// create the server held while the group settled comes back a
			// timeout with the consumer there, the shape a clustered boot
			// produces. A refusal ([jsprovision.Refused]) placed nothing.
			//
			// Read back and held to the checkpoint, like the lookup's found
			// branch below.
			createErr := err
			cons, err = jsprovision.SettleWith(ctx, q.provisioning(),
				func(ctx context.Context) (jetstream.Consumer, error) {
					return q.js.Consumer(ctx, stream, name)
				})
			switch {
			case err == nil:
				err = c.resumeAt(ctx, cons, after)
			default:
				// The create's error is reported; the read-back's only
				// confirms the consumer is absent.
				err = fmt.Errorf("%w (and it is not there: %w)", createErr, err)
			}
		}
	case err == nil:
		// Stopped before the judgement: the breadcrumb names the lookup and
		// the create, and a rebuild carries its own in [DomainConsumer.Reset].
		stop()
		err = c.resumeAt(ctx, cons, after)
	default:
		stop()
	}
	return err
}

// domainConsumerConfig is the one configuration a domain consumer has,
// positioned to resume after `after`. One function for the open and the
// reset, so a rebuilt consumer cannot carry a ceiling or ack wait the boot's
// never had.
func domainConsumerConfig(name string, after uint64) jetstream.ConsumerConfig {
	config := jetstream.ConsumerConfig{
		Durable:       name,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       domainConsumerAckWait,
		MaxAckPending: domainConsumerMaxAckPending,
		// No MaxDeliver: a record this node cannot apply is a transient
		// failure the loop retries or one this build defers, never
		// poison, and a spent budget would leave the node silently past it.
		MaxDeliver: -1,
	}
	if after > 0 {
		config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		config.OptStartSeq = after + 1
	} else {
		config.DeliverPolicy = jetstream.DeliverAllPolicy
	}
	return config
}

// Reset moves this node's reader to resume from `after`, by deleting the
// broker-side consumer and creating it again there: the broker treats a start
// sequence as immutable. An adoption calls it when its checkpoint jumps to a
// snapshot's position (left alone, the consumer would deliver everything
// between for the applier to drop), and an open when its consumer disagrees
// with the rows ([Queue.DomainConsumer]). An adoption only logs a failed reset,
// an open decides in [DomainConsumer.afterFailedRebuild].
//
// A delete that lands and a create that fails leave no consumer on the broker,
// so the handle is CLEARED once the delete has landed, and fetches nothing until
// the applier's start has placed the reader ([DomainConsumer.ResumeAt]).
func (c *DomainConsumer) Reset(ctx context.Context, after uint64) error {
	config, watch := domainConsumerConfig(c.name, after), c.opening
	c.mu.Lock()
	defer c.mu.Unlock()
	// One breadcrumb for both halves: a member stalled on either waits on the
	// same metadata group, and an open reaches this on the boot path, where a
	// silent stall is what [jsprovision.WhenSlow] exists to name.
	stop := jsprovision.WhenSlow(ctx, func(waited time.Duration) {
		c.q.log.WarnContext(ctx, "jetstream_consumer_slow", "stream", c.stream,
			"consumer", c.name, "waited", waited, "resume_at", after+1,
			"detail", "this state-log consumer is still being rebuilt at its "+
				"checkpoint — deleted and created again; on a fleet that is a "+
				"metadata group that has not settled")
	})
	defer stop()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("jetstream: reset the domain consumer %s on %s: %w",
			c.name, c.stream, err)
	}
	// The delete is budgeted and re-asked like the create: an adoption's ctx
	// has no deadline, leaving the request term (jsapi.RequestTerm, five
	// seconds) to fail a request the group dropped. Asking twice is safe: a
	// delete that landed is not-found the second time, the answer wanted. Each
	// outlives its caller, the ones after a create included ([outliving]).
	remove := func(ctx context.Context) error {
		ctx, cancel := outliving(ctx)
		defer cancel()
		// As [Queue.deleteConsumer] asks, with each answer heard rather than the last alone.
		err := c.q.provisioning().Write(ctx, func(ctx context.Context) error {
			return watch.heard(ctx, c.q.js.DeleteConsumer(ctx, c.stream, c.name))
		}, nil)
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			return nil
		}
		return err
	}
	if err := remove(ctx); err != nil {
		return fmt.Errorf("jetstream: reset the domain consumer %s on %s: %w",
			c.name, c.stream, err)
	}
	// The delete has landed: the handle must not name a consumer the broker
	// no longer has, and the standing pull's records came from it, so they go
	// with its inbox; the new consumer hands them over again.
	c.dropLocked()
	c.unopened = false // nor is there one left to judge
	c.acked.Store(after)
	// Through [jsprovision.Timing.Remake], with a budget of its own: placed by
	// the same metadata group as the durable consumers beside it, it meets the
	// same placement refusals and unanswered requests, and what the deleted one
	// left on the broker's disk besides ([DomainConsumer.asMade]).
	createCtx, cancelCreate := context.WithTimeout(ctx, c.q.provisioning().Budget)
	defer cancelCreate()
	var cons jetstream.Consumer
	var unread, refused error
	err := c.q.provisioning().Remake(createCtx, remove,
		func(ctx context.Context) error {
			c.q.noteConsumerProposal()
			var e error
			cons, e = c.q.js.CreateConsumer(ctx, c.stream, config)
			if e = watch.heard(ctx, e); e != nil {
				if _, answered := errors.AsType[*jetstream.APIError](e); answered {
					refused = e
				}
				return e
			}
			// Within the create's budget, not the one request's term it was asked in.
			if e = c.asMade(createCtx, cons.CachedInfo(), after); errors.Is(e, errPlaceUnread) {
				unread, e = e, nil
			}
			return e
		}, func() {
			c.q.log.Info("jetstream_domain_consumer_awaiting_peers",
				"stream", c.stream, "consumer", c.name,
				"detail", "the cluster has not yet seen enough members to place "+
					"this consumer; retrying until the provisioning deadline")
		})
	if refused != nil && errors.Is(err, context.DeadlineExceeded) {
		// WHAT THE BROKER LAST ANSWERED IS THE REASON, where the time ran out with one more request on its way: somebody
		// has to change what a refusal names, and a timeout names nothing.
		err = fmt.Errorf("%w (the request after that wasn't answered in time: %w)", refused, err)
	}
	if err != nil {
		return fmt.Errorf("jetstream: recreate the domain consumer %s on %s at "+
			"%d: %w", c.name, c.stream, after, err)
	}
	if unread != nil {
		// Kept, its place left unsaid, so the loop's next start looks again.
		c.cons, c.place = cons, 0
		return fmt.Errorf("jetstream: made the domain consumer %s on %s again at %d, and %w",
			c.name, c.stream, after, unread)
	}
	c.cons, c.place = cons, after+1
	return nil
}

// errPlaceUnread is a consumer made again whose place could not be judged, because what
// the log still holds there was not read. Making it once more would not have it read.
var errPlaceUnread = errors.New("could not tell whether it stands there")

// outliving is ctx for a delete whose end the next create has to know: a caller that
// stops waiting leaves it [resumeBound] more to be answered. A loop halted while it
// rebuilt its reader gave its delete up unanswered, and the reanchor it was halted for
// asked for the same delete, was told "not found" with the first still at work, and
// created over it. A deadline of ctx's ends both.
func outliving(ctx context.Context) (context.Context, context.CancelFunc) {
	asked := context.WithoutCancel(ctx)
	var cancel context.CancelFunc
	if until, set := ctx.Deadline(); set {
		asked, cancel = context.WithDeadline(asked, until)
	} else {
		asked, cancel = context.WithCancel(asked)
	}
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(resumeBound, cancel) })
	return asked, func() { stop(); cancel() }
}

// asMade is [jsprovision.ErrLeftover] for a consumer just made to resume from after that
// stands elsewhere, by its create's own answer: it took the deleted one's state file for
// its own, and past the checkpoint it would skip records no later look asks after. A
// trimmed log puts a sound one past it too, and unread, neither is known ([errPlaceUnread]).
//
// A write of the old state that lands behind this look leaves the place the broker holds
// as it is, and the next delivery writes that over it. STILL OPEN: an outside single
// server restarted before that delivery reads the old state. An embedded broker restarts
// with its node, whose open judges the reader again.
func (c *DomainConsumer) asMade(ctx context.Context, info *jetstream.ConsumerInfo, after uint64) error {
	drift, _, unread := c.driftFrom(ctx, info, after)
	switch {
	case drift == driftNone:
		return nil
	case unread != nil:
		return fmt.Errorf("%w: %w", errPlaceUnread, unread)
	}
	return fmt.Errorf("%w: delivered through %d, acknowledged through %d", jsprovision.ErrLeftover,
		info.Delivered.Stream, info.AckFloor.Stream)
}

// dropLocked has the handle name no consumer and ends its pull, with what that held.
// Held under c.mu.
func (c *DomainConsumer) dropLocked() {
	c.cons, c.place, c.moved, c.vain = nil, 0, false, false
	if c.pull != nil {
		c.pull.close()
		c.pull = nil
	}
}

// ResumeAt implements [statelog.Fetcher]: the next fetch begins with the first record
// after `after`. A consumer left there and never pulled from since is there already
// ([DomainConsumer.place]). Of any other THE BROKER IS ASKED, never the pull, which ends
// alike for a consumer that stays and for one the broker lost: one that stands there is kept
// ([DomainConsumer.standsAt]); one that stands elsewhere is put back there
// ([DomainConsumer.putBack]), as what it delivered and nobody consumed comes back an ack
// window later, behind newer records; one that is gone is rebuilt ([DomainConsumer.Reset]);
// and no answer within [resumeBound] is an error, to be asked again. One that the start left
// to the loop is opened here ([DomainConsumer.openAt]), and a refusal says what an open's does.
func (c *DomainConsumer) ResumeAt(ctx context.Context, after uint64) (err error) {
	ctx, cancel := context.WithTimeout(ctx, resumeBound)
	defer cancel()
	defer func() { err = c.refusal(err) }()
	c.mu.Lock()
	closed, unopened, p := c.closed, c.unopened, c.pull
	there := c.cons != nil && p == nil && c.place == after+1
	c.mu.Unlock()
	switch {
	case closed:
		return fmt.Errorf("jetstream: %s's handle was closed; open the "+
			"consumer again to read it: %w", c.name, errHandleClosed)
	case there:
		return nil
	}
	cons, err := c.lookup(ctx)
	if unopened {
		return c.openAt(ctx, cons, err, after)
	}
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return c.putBack(ctx, nil, driftGone, 0, after)
	}
	var drift consumerDrift
	var first uint64
	if err == nil {
		drift, first, err = c.standsAt(ctx, cons.CachedInfo(), p, after)
	}
	if err != nil {
		return fmt.Errorf("jetstream: ask where the domain consumer %s on %s "+
			"stands: %w", c.name, c.stream, err)
	}
	if drift != driftNone {
		return c.putBack(ctx, cons, drift, first, after)
	}
	c.mu.Lock()
	c.cons, c.place, c.moved, c.vain = cons, after+1, false, false
	c.mu.Unlock()
	return nil
}

// putBack has the reader stand at the first record after `after`, where cons, nil for one
// the broker no longer holds, does not: moved there ([DomainConsumer.move]), else rebuilt.
// Each is a line of the log, naming the drift: a reader put back again and again is a fault
// of the broker's that nothing else shows.
func (c *DomainConsumer) putBack(ctx context.Context, cons jetstream.Consumer,
	drift consumerDrift, first, after uint64) error {

	attrs := []any{"stream", c.stream, "consumer", c.name, "drift", string(drift), "checkpoint", after}
	notMoved := errors.New("the broker holds none")
	if cons != nil {
		attrs = c.driftAttrs(drift, cons.CachedInfo(), first, after)
		if notMoved = c.move(ctx, cons, after); notMoved == nil {
			c.q.log.InfoContext(ctx, "jetstream_domain_consumer_moved",
				append(attrs, "detail", drift.detail())...)
			return nil
		}
	}
	if err := c.Reset(ctx, after); err != nil {
		return fmt.Errorf("%w (not moved there: %w)", err, notMoved)
	}
	c.q.log.Log(ctx, drift.level(), "jetstream_domain_consumer_rebuilt",
		append(attrs, "not_moved", notMoved.Error(), "detail", drift.detail())...)
	return nil
}

// move has cons's OWN GROUP'S leader put it at the first record after `after`: a delete and a
// create both wait on the metadata group, and drop while that has no leader. An error is why
// it does not stand there, and the reader is rebuilt: an acknowledgement past the place may be
// on its way, and would count for the record handed over again; or the last move was in vain.
//
// ONLY ONCE NO REQUEST OF THE OLD PULL STANDS. The broker serves those first, so the records
// put back would go to an inbox nobody reads.
//
// NO ANSWER is followed by a rebuild in the same call, and is not a move not carried out. One
// that lands behind that, or behind the next move, sets the reader back: its next delivery is
// out of the pull's count, so it is put back once more, with records handed over twice and none
// skipped.
func (c *DomainConsumer) move(ctx context.Context, cons jetstream.Consumer, after uint64) error {
	c.mu.Lock()
	p, vain := c.pull, c.vain
	c.mu.Unlock()
	acked := c.acked.Load()
	switch {
	case vain:
		return errors.New("the last move handed over nothing in order")
	case acked > after:
		return fmt.Errorf("this node may have acknowledged past there, through %d", acked)
	case p != nil && !p.ended(ctx, requestsEnd):
		return errors.New("a request of the pull before still stands")
	}
	c.mu.Lock()
	c.dropLocked()
	c.mu.Unlock()
	askCtx, cancel := context.WithTimeout(ctx, resumeBound/2)
	defer cancel()
	//metaterm:bound the consumer's own group answers it, never the metadata group; a rebuild follows (resumeBound)
	if _, err := c.q.js.ResetConsumerToSequence(askCtx, c.stream, c.name, after+1); err != nil {
		return fmt.Errorf("its own leader did not move it: %w", err)
	}
	c.mu.Lock()
	c.cons, c.place, c.moved = movedConsumer{Consumer: cons, after: after}, after+1, true
	c.mu.Unlock()
	return nil
}

// movedConsumer is a consumer as a move leaves it, which the next pull counts from
// ([puller.countFrom]): nothing delivered. NOT AS THE MOVE'S ANSWER SAYS, so the first
// delivery of one that did not move is out of the pull's count, and fails the fetch.
type movedConsumer struct {
	jetstream.Consumer
	after uint64
}

// CachedInfo implements [jetstream.Consumer].
func (m movedConsumer) CachedInfo() *jetstream.ConsumerInfo {
	at := jetstream.SequenceInfo{Stream: m.after}
	return &jetstream.ConsumerInfo{Delivered: at, AckFloor: at}
}

// standsAt is how the consumer info describes disagrees with handing over the first record
// after `after` next, to the reader p (nil for one that has not pulled yet): with that
// position ([DomainConsumer.driftFrom]), or with the count of what reached p. A higher count
// is a delivery p never had, and a lower one an answer from a member behind the leader that
// served p, which would call a consumer in place that is past it.
//
// AN OLD ANSWER KEEPS NO READER STUCK: a leader just replaced may answer for a consumer whose
// new one delivered a record p never had. The next delivery is then out of p's count
// ([puller.outOfStep]) or the fetch is refused, and it is asked anew. Where nothing newer is
// written that delivery is the lost record's own, once its ack window ends: 30 s at most.
func (c *DomainConsumer) standsAt(ctx context.Context, info *jetstream.ConsumerInfo,
	p *puller, after uint64) (drift consumerDrift, first uint64, err error) {

	if p != nil && !p.countsWith(info) {
		return driftMiscounted, 0, nil
	}
	judged := *info
	if c.acked.Load() <= after {
		judged.AckFloor.Stream = min(judged.AckFloor.Stream, after)
	}
	return c.driftFrom(ctx, &judged, after)
}

// placed is the consumer this handle reads, refused while it reads none: after a reset or a
// move that failed, which the loop's next [DomainConsumer.ResumeAt] makes good before it
// fetches again.
func (c *DomainConsumer) placed() (jetstream.Consumer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cons == nil {
		return nil, fmt.Errorf("jetstream: %s's reader stands nowhere, as the last "+
			"attempt to place it failed; ResumeAt places it", c.name)
	}
	return c.cons, nil
}

// resumeAt leaves the handle holding a consumer that resumes at `after + 1`:
// cons when it agrees with the checkpoint, a rebuilt one when it does not, and
// whatever the broker holds when the rebuild fails for a drift that only costs
// time ([DomainConsumer.afterFailedRebuild]).
//
// It judges the state the lookup or create returned, not a second request:
// nothing reads this consumer while it is opened. Acknowledgements a departed
// reader sent may still be queued on the server (an ack is fire-and-forget,
// and a lookup is answered by another worker), showing as in flight; that
// costs at most an unneeded rebuild, and never keeps a consumer that needed
// one, since only a consumer with nothing in flight is kept.
func (c *DomainConsumer) resumeAt(ctx context.Context, cons jetstream.Consumer,
	after uint64) error {

	info := cons.CachedInfo()
	if info == nil {
		// A read, sized and re-asked as one ([askRead]), through a handle
		// per request: a handle's Info caches its reply unlocked, and a read
		// may have two requests out at once.
		var err error
		info, err = askRead(ctx, c.q, func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
			fresh, lookupErr := c.q.js.Consumer(ctx, c.stream, c.name)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if held := fresh.CachedInfo(); held != nil {
				return held, nil
			}
			return fresh.Info(ctx)
		})
		if err != nil {
			return fmt.Errorf("read the consumer's state: %w", err)
		}
	}
	drift, first, firstErr := c.driftFrom(ctx, info, after)
	if drift == driftNone {
		// Kept as it is: every consumer of this name came from
		// [domainConsumerConfig]. The rebuild below takes the boot's ctx, as
		// [DomainConsumer.Reset] sets its own terms.
		c.mu.Lock()
		c.cons, c.place, c.unopened = cons, after+1, false
		c.mu.Unlock()
		return nil
	}

	attrs := c.driftAttrs(drift, info, first, after)
	if firstErr != nil {
		attrs = append(attrs, "first_held_error", firstErr.Error())
	}
	resetErr := c.Reset(ctx, after)
	rebuilt := resetErr == nil || errors.Is(resetErr, errPlaceUnread)
	if !rebuilt {
		var err error
		if rebuilt, err = c.afterFailedRebuild(ctx, drift, info, after, resetErr); err != nil {
			return err
		}
	}
	if !rebuilt {
		c.q.log.WarnContext(ctx, "jetstream_domain_consumer_rebuild_failed",
			append(attrs, "error", resetErr.Error(),
				"detail", "this node's reader disagrees with its checkpoint and "+
					"could not be rebuilt there, so it is kept as the broker "+
					"holds it, which costs time and no records — "+
					drift.leftCosts()+"; the applier's start puts it there")...)
		return nil
	}
	detail := drift.detail()
	if firstErr != nil {
		// Still a warning for an acknowledged-past: demoted, the case it
		// exists for would go unread.
		detail += "; what the log still holds there could not be read, so this " +
			"was judged on the positions alone — which is also what a reader " +
			"looks like that the broker moved past records the log no longer " +
			"holds, trimmed or replaced by newer ones"
	}
	if errors.Is(resetErr, errPlaceUnread) {
		attrs = append(attrs, "error", resetErr.Error())
		detail += "; where the new reader stands could not be judged either, " +
			"so the applier's start looks again"
	}
	c.q.log.Log(ctx, drift.level(), "jetstream_domain_consumer_rebuilt",
		append(attrs, "detail", detail)...)
	return nil
}

// driftAttrs is what a line about a consumer that disagrees with its checkpoint names: the
// two, and what they were judged on.
func (c *DomainConsumer) driftAttrs(drift consumerDrift, info *jetstream.ConsumerInfo,
	first, after uint64) []any {

	return []any{"stream", c.stream, "consumer", c.name, "drift", string(drift),
		"checkpoint", after, "delivered", info.Delivered.Stream,
		"ack_floor", info.AckFloor.Stream, "in_flight", info.NumAckPending,
		"first_held", first}
}

// driftFrom is how the consumer info describes disagrees with a checkpoint at
// `after`, on this consumer's stream ([driftWhere]).
func (c *DomainConsumer) driftFrom(ctx context.Context, info *jetstream.ConsumerInfo,
	after uint64) (drift consumerDrift, first uint64, firstErr error) {

	return driftWhere(info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, after,
		func(past uint64) (uint64, error) { return c.q.firstHeld(ctx, c.stream, past) })
}

// driftWhere is [driftOf] on a stream whose first record past a position `held`
// reads, with that record where it was read.
//
// Raw positions are judged first, and the stream read only when that can change
// the answer ([consumerDrift.firstMatters]), so the in-flight consumer a busy
// restart leaves costs no request. When the read fails the skip is not credited
// and the drift stands: the rebuild it asks for is always correct.
//
// READ PAST THE LOWER of the reader and the checkpoint: past a checkpoint ahead of
// the reader, the records between the two would go unseen, and the reader be kept.
func driftWhere(delivered, ackFloor uint64, inFlight int, after uint64,
	held func(past uint64) (uint64, error)) (drift consumerDrift, first uint64, err error) {

	drift = driftOf(delivered, ackFloor, inFlight, 0, after)
	if drift.firstMatters() {
		if first, err = held(min(delivered, after)); err == nil {
			drift = driftOf(delivered, ackFloor, inFlight, first, after)
		}
	}
	return drift, first, err
}

// afterFailedRebuild is what an open does when the rebuild of a consumer that
// disagrees with its checkpoint fails. A drift that only costs time
// ([consumerDrift.onlyCostsTime]) keeps whatever consumer the broker holds,
// with a warning: failing a boot over an optimisation's metadata write would
// leave it worse off than not rebuilding. Any other drift fails the open, as
// does a broker holding no consumer or unable to say which, since a handle
// kept on a guess fails every fetch while the boot reports success. It reports
// rebuilt when the held consumer is not the judged one: the create placed it
// before reporting failure.
func (c *DomainConsumer) afterFailedRebuild(ctx context.Context, drift consumerDrift,
	judged *jetstream.ConsumerInfo, after uint64, resetErr error) (rebuilt bool, err error) {

	if !drift.onlyCostsTime() {
		return false, fmt.Errorf("this node's checkpoint is %d and its consumer "+
			"disagrees with it (%s) and could not be rebuilt there — left "+
			"reading it, %s: %w", after, drift, drift.leftCosts(), resetErr)
	}
	// What the broker holds is asked, never inferred from the error: a
	// refused delete left the consumer, a landed one left none, and an
	// unanswered one may have done either.
	held, err := c.lookup(ctx)
	switch {
	case err == nil:
		// The name carries the node id, so this is the old consumer (delete
		// refused) or the rebuilt one (placed before the create failed):
		// neither gives a record away, and both came from [domainConsumerConfig].
		//
		// WHERE THE OLD ONE STANDS IS LEFT UNSAID, so the loop's start puts
		// it back once the broker can ([DomainConsumer.ResumeAt]). So is where one
		// stands that was made over what the old one left.
		info := held.CachedInfo()
		rebuilt = info != nil && !info.Created.Equal(judged.Created) &&
			!errors.Is(resetErr, jsprovision.ErrLeftover)
		c.mu.Lock()
		c.cons, c.place, c.unopened = held, 0, false
		if rebuilt {
			c.place = after + 1
		}
		c.mu.Unlock()
		return rebuilt, nil
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return false, fmt.Errorf("this node's checkpoint is %d and its consumer "+
			"disagreed with it (%s); the rebuild deleted it and could not "+
			"create it again, so the broker holds no reader for this node: %w",
			after, drift, resetErr)
	default:
		return false, fmt.Errorf("this node's checkpoint is %d and its consumer "+
			"disagrees with it (%s) and could not be rebuilt there (%w) — and "+
			"whether the broker still holds it could not be read, so no handle "+
			"can say what this node would be reading: %w",
			after, drift, resetErr, err)
	}
}

// consumerDrift is how an existing consumer disagrees with the checkpoint it
// is opened for. Every drift is rebuilt the same way; what the drift decides
// is how the rebuild is REPORTED, and what an open does when the rebuild
// fails ([consumerDrift.onlyCostsTime]).
type consumerDrift string

const (
	// driftNone is a consumer whose next delivery is the record after the
	// checkpoint, with nothing held for anybody.
	driftNone consumerDrift = ""

	// driftAcknowledged is a consumer the broker has been told has handled
	// records past the checkpoint. It will never deliver them again. The
	// rows going backwards under the same node id leave it: the replicated
	// database deleted, or restored from a backup (which copies the store
	// before the broker estate).
	driftAcknowledged consumerDrift = "acknowledged_past_checkpoint"

	// driftDelivered is a consumer that has delivered records past the
	// checkpoint to a reader that is gone (a stop mid-drain, a pull answered
	// after its caller left), and redelivers them only when their ack window
	// expires; a strict log waits behind the first of them until then.
	driftDelivered consumerDrift = "delivered_past_checkpoint"

	// driftInFlight is a consumer holding deliveries at or below the
	// checkpoint for a reader that is gone, each one a slot of the
	// in-flight ceiling until its ack window expires: a full ceiling, from a
	// process that committed its pull and died before acknowledging, hands
	// over nothing new until then.
	driftInFlight consumerDrift = "in_flight_for_a_gone_reader"

	// driftBehind is a consumer below the checkpoint, which would deliver
	// the records between for the applier to drop: after a crash, or a
	// snapshot adoption at boot that moved the checkpoint.
	driftBehind consumerDrift = "behind_checkpoint"

	// driftMiscounted is a running node's consumer whose own count of its
	// deliveries is not what reached this reader ([puller.countsWith]).
	driftMiscounted consumerDrift = "delivery_count_differs"

	// driftGone is a consumer a running node's broker no longer holds.
	driftGone consumerDrift = "consumer_gone"
)

// level is the line's a reader is put back under: a warning only for acknowledged-past,
// which says the rows went backwards under this node id (a deletion or a restore). The
// others are what an unclean stop, an adoption or a dropped connection leaves, and a warning
// on every busy restart gets filtered out.
func (d consumerDrift) level() slog.Level {
	if d == driftAcknowledged {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// detail is the operator's sentence for a reader put back at the checkpoint.
func (d consumerDrift) detail() string {
	switch d {
	case driftAcknowledged:
		return "the broker was told records past this node's checkpoint were " +
			"applied, so it would never deliver them again — this node's " +
			"replicated database is older than its reader on the log, which is " +
			"what a deleted or restored database leaves; the reader is rebuilt " +
			"at the checkpoint and the node replays what its rows are missing"
	case driftDelivered:
		return "records past this node's checkpoint were delivered to a process " +
			"or a pull that is gone and would come back only after the ack " +
			"window; the reader goes back to the checkpoint so they are " +
			"delivered now"
	case driftInFlight:
		return "deliveries held for a process or a pull that is gone occupy the " +
			"reader's in-flight ceiling until the ack window expires; the " +
			"reader goes back to the checkpoint without them"
	case driftBehind:
		return "the reader is below this node's checkpoint — an adoption or a " +
			"restore moved the rows without it — and would deliver every record " +
			"between for the applier to drop; it goes to the checkpoint"
	case driftMiscounted:
		return "the broker counts other deliveries than reached this node: one " +
			"was lost on its way, as when a connection drops or the reader's " +
			"leader moves, or the reader was made anew behind this node; it " +
			"goes back to the checkpoint and what is missing is delivered now"
	case driftGone:
		return "the broker no longer holds this node's reader, so it is made " +
			"anew at the checkpoint"
	}
	return ""
}

// leftCosts is what a node LEFT reading a consumer with this drift pays, for
// the error an open fails with and the warning it keeps one under.
func (d consumerDrift) leftCosts() string {
	switch d {
	case driftAcknowledged:
		return "the broker will never deliver the records past this node's " +
			"checkpoint again, so the node waits for them for ever"
	case driftDelivered:
		return "the records past this node's checkpoint come back only when " +
			"their ack window expires, and any acknowledged one by one above " +
			"the ack floor never do, so a strict log can wait for ever"
	case driftInFlight:
		return "its deliveries for a process that is gone hold slots of the " +
			"in-flight ceiling until their ack window expires"
	case driftBehind:
		return "every record between it and this node's checkpoint is " +
			"delivered for the applier to drop"
	}
	return ""
}

// onlyCostsTime reports whether a node may be LEFT reading a consumer with
// this drift when its rebuild fails: behind and in flight, which delivered
// nothing past the checkpoint. Not delivered-past, though its records come
// back: the ack floor is only a lower bound ([driftOf]), so it can hide
// records acknowledged one by one, which never do.
func (d consumerDrift) onlyCostsTime() bool {
	return d == driftBehind || d == driftInFlight
}

// firstMatters reports whether what the stream still holds can change what
// [driftOf] answers for a consumer whose RAW positions judge as d.
//
// The skip ([nextDelivery]) raises every position to at least the same record,
// so it only brings positions together: agreement, and in-flight (no position
// past the checkpoint; the count is not a position), hold on any stream. Only a
// position strictly past the checkpoint or short of it can be one that records
// no longer held explain.
// [TestTheFirstRecordHeldIsReadOnlyWhenItCanChangeTheAnswer] holds this in both
// directions.
func (d consumerDrift) firstMatters() bool {
	switch d {
	case driftAcknowledged, driftDelivered, driftBehind:
		return true
	}
	return false
}

// driftOf is how a consumer that has delivered through `delivered`,
// acknowledged every record through `ackFloor` and holds `inFlight`
// unacknowledged deliveries stands against a checkpoint at `after`, on a stream
// whose first record past the lower of `delivered` and `after` is `first`, zero
// when unknown. Pure over values, so it is tested without a broker.
//
// The order is the order of harm: acknowledged-past no waiting repairs,
// delivered-past stalls a strict log for the ack window, in-flight holds
// ceiling slots for it, behind costs redeliveries. Delivered-past is rebuilt
// rather than waited out because the ack floor is only a lower bound: records
// acknowledged one by one above it are never redelivered, and from outside
// look merely delivered.
func driftOf(delivered, ackFloor uint64, inFlight int, first, after uint64) consumerDrift {
	want := nextDelivery(after, first)
	switch {
	case nextDelivery(ackFloor, first) > want:
		return driftAcknowledged
	case nextDelivery(delivered, first) > want:
		return driftDelivered
	case inFlight > 0:
		return driftInFlight
	case nextDelivery(delivered, first) < want:
		return driftBehind
	}
	return driftNone
}

// nextDelivery is the first sequence a consumer positioned after `through`
// hands over, where the first record held past the lowest position compared is
// `first`.
//
// The broker skips what the stream no longer holds, and counts it as handled: a
// consumer below a trimmed stream's first survivor is placed there, and one whose
// record in flight is replaced by a newer one on its subject moves past it. So
// positions with no record between them are the SAME position; treated as
// different, the consumer would be rebuilt into the place it already was.
func nextDelivery(through, first uint64) uint64 {
	return max(through+1, first)
}

// firstHeld is the first record the stream holds past `past`, or the place right after `past`
// where it holds none there.
//
// THE STREAM'S INFO ANSWERS IT, except between two ends with records gone, as a purge by subject
// leaves them. Only there is its leader asked for the record itself, or for its headers alone where
// that reply could not cross a leaf's link ([Queue.leaderCarries]). ONE CEILING OVER BOTH, a lookup's.
//
// ANY MEMBER'S INFO while the stream has no leader ([jsapi.Leader.AnyInfo]): a copy that is behind
// starts no later than the leader's, so it credits no skip that the leader wouldn't.
func (q *Queue) firstHeld(ctx context.Context, stream string, past uint64) (uint64, error) {
	timing := q.provisioning()
	ctx, cancel := timing.Ceiling(ctx, timing.Lookup)
	defer cancel()
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return 0, fmt.Errorf("read what %s still holds: %w", stream, err)
	}
	info, _, err := leader.AnyInfo(ctx, timing)
	if err != nil {
		return 0, fmt.Errorf("read what %s still holds: %w", stream, err)
	}
	state := info.State
	switch {
	case state.FirstSeq > past:
		return state.FirstSeq, nil
	case state.LastSeq <= past, state.Msgs == state.LastSeq-state.FirstSeq+1:
		return past + 1, nil
	}
	var next uint64
	if largest := q.largestMessage(info.Config); q.leaderCarries(largest) {
		var record jsapi.Message
		record, err = leader.Carrying(largest, q.link.pace).Next(ctx, ">", past+1)
		next = record.Sequence
	} else {
		var record copyAt
		record, err = q.copiesOf(stream, leader).next(ctx, past+1)
		next = record.place.Seq
	}
	switch {
	case errors.Is(err, jsapi.ErrNoMessage), err == nil && next == 0:
		// NOT TAKEN UP TO THE LOG'S END, which outlives its record: the leader may be one
		// elected since the info, its copy behind it, and a reader kept on its answer never
		// hands over what the log holds there. The place right after credits nothing, so
		// the reader is put back. A record the leader holds and could not read is an error
		// ([jsapi.Leader.Confirm]).
		return past + 1, nil
	case err != nil:
		return 0, fmt.Errorf("read what %s holds past %d: %w", stream, past, err)
	}
	return next, nil
}

// lookup asks the broker for this node's consumer, as a read — see
// [askRead].
func (c *DomainConsumer) lookup(ctx context.Context) (jetstream.Consumer, error) {
	watch := c.opening // before the asking: a request given up on can end after the open has
	return askRead(ctx, c.q, func(ctx context.Context) (jetstream.Consumer, error) {
		cons, err := c.q.js.Consumer(ctx, c.stream, c.name)
		return cons, watch.heard(ctx, err)
	})
}

// askRead runs one metadata READ of a domain consumer's open: at
// [Queue.provisioning]'s cadences, re-issued by
// [jsprovision.ReadWith] while nobody answers, every request kept outstanding,
// never past the lookup ceiling. Not sized like the writes beside it, for
// [jsprovision.LookupBudget]'s reason: a slow read's request was dropped, not
// delayed, and asking again is what gets an answer.
//
// It runs on the caller's ctx, so no earlier read or write decides how long
// this one may take. A function only because a method cannot take a type
// parameter; it returns what it read because [jsprovision.ReadWith] may have
// several requests out at once.
func askRead[T any](ctx context.Context, q *Queue, read func(context.Context) (T, error)) (T, error) {
	return jsprovision.ReadWith(ctx, q.provisioning(), read, nil)
}

// domainConsumerName is what this node's reader is called on the broker.
//
// A node id can hold characters a consumer name may not, and two node ids can
// differ only in one of them — so the readable half is escaped and a digest
// over the exact pair is appended, exactly as the mailbox consumer's name is
// built. Truncation cannot reintroduce an alias, because the digest is taken
// over the full pair and appended after it.
func domainConsumerName(stream, nodeID string) string {
	safe := func(s string) string {
		return strings.NewReplacer(".", "_", "*", "_", ">", "_", " ", "_").Replace(s)
	}
	sum := sha256.Sum256([]byte(nodeID + "\x00" + stream))
	id := hex.EncodeToString(sum[:6])

	readable := "statelog__" + safe(stream) + "__" + safe(nodeID)
	if max := consumerNameMax - len(id) - 2; len(readable) > max {
		// On a character boundary: a byte slice through a multi-byte
		// node id or group name is a consumer name that is not valid
		// UTF-8, which the broker stores mangled.
		readable = textcut.Bytes(readable, max)
	}
	return readable + "__" + id
}

// Fetch implements [statelog.Fetcher]: the next burst of records, up to
// maxMessages of them and, when maxBytes is positive, maxBytes of them,
// waiting up to wait for the first.
//
// Through the consumer's standing pull, whose one request carries both bounds
// and whose one inbox answers every request (package doc, "A pull allocates
// for what it receives, never for what it may"). It returns once a burst is
// complete (the newest delivery reports nothing pending) or a bound is met,
// not when the request ends, which one record does not do. What a call does
// not return stays buffered for the next. What the pull handed over is returned
// also once ctx has ended: dropped, it stays in flight until the ack window.
func (c *DomainConsumer) Fetch(ctx context.Context, maxMessages, maxBytes int,
	wait time.Duration) ([]statelog.Message, error) {

	if maxMessages <= 0 {
		return nil, nil
	}
	// The standing pull first: it refuses a closed handle, and sends nothing.
	p, err := c.standing()
	if err != nil {
		return nil, err
	}
	// Before a request is sent, which would name a consumer the broker does
	// not hold.
	cons, err := c.placed()
	if err != nil {
		return nil, err
	}
	p.countFrom(cons.CachedInfo())
	msgs, err := p.fetch(ctx, maxMessages, max(maxBytes, 0), wait)
	switch {
	case err != nil && ctx.Err() != nil, err == nil && len(msgs) == 0:
		return nil, ctx.Err()
	case err != nil:
		if errors.Is(err, jsapi.ErrDeliveryLost) {
			c.mu.Lock()
			c.vain = c.moved
			c.mu.Unlock()
		}
		return nil, fmt.Errorf("jetstream: fetch from %s: %w", c.name, err)
	}
	// In order from where the consumer was put, or the fetch had failed.
	c.mu.Lock()
	c.moved = false
	c.mu.Unlock()
	out := make([]statelog.Message, 0, len(msgs))
	for _, msg := range msgs {
		meta, unreadable := msg.Metadata()
		if unreadable != nil {
			// Dropped, and not acknowledged: its sequence is the
			// applier's checkpoint and contiguity check, so passing a
			// zero would move the cursor backwards, and an ack would move
			// the broker's floor past a record nothing applied.
			continue
		}
		out = append(out, statelog.Message{
			Seq:      meta.Sequence.Stream,
			StoredAt: meta.Timestamp,
			Payload:  msg.Data,
			Ack: func() error {
				c.noteAcked(meta.Sequence.Stream)
				return msg.Ack()
			},
		})
	}
	return out, nil
}

// noteAcked records an acknowledgement about to be sent ([DomainConsumer.acked]).
func (c *DomainConsumer) noteAcked(seq uint64) {
	for {
		newest := c.acked.Load()
		if seq <= newest || c.acked.CompareAndSwap(newest, seq) {
			return
		}
	}
}

// standing is the handle's standing pull, made on first use.
func (c *DomainConsumer) standing() (*puller, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, fmt.Errorf("jetstream: %s's handle was closed; open the "+
			"consumer again to read it: %w", c.name, errHandleClosed)
	}
	if c.pull != nil {
		return c.pull, nil
	}
	p, err := c.q.newPuller(c.stream, c.name)
	if err != nil {
		return nil, err
	}
	c.pull = p
	return p, nil
}

// Close gives up this handle for good, leaving the consumer on the broker for
// whoever opens it next (a stopped engine's successor in the same process, on
// the same connection). Call it once nothing will fetch through the handle; a
// later fetch is refused. Idempotent.
//
// What the handle holds is handed back: its buffer, and whatever a request it
// left standing still delivers (pullrequest.go's head). Left, the successor's
// request, served behind the abandoned one, would wait out the ack window.
func (c *DomainConsumer) Close() {
	c.mu.Lock()
	p := c.pull
	c.pull, c.closed = nil, true
	c.mu.Unlock()
	if p != nil {
		p.release()
	}
}

// errHandleClosed is a fetch through a [DomainConsumer] that was closed.
var errHandleClosed = errors.New("jetstream: state-log consumer handle closed")

// Pending implements [statelog.Fetcher]: how many records this consumer has
// not handed to a fetch, which tells a partial batch whether waiting buys
// anything.
//
// Counted from what the pull delivered ([puller.undelivered]: the newest
// delivery's own pending count plus what no fetch has taken), never asked of
// the broker: the applier asks on every committed run, so a consumer info
// request would sit on the commit path, answered only by the consumer's
// leader and dropped silently by a member that lost it. A hint, which can
// trail an append (the server acknowledges one before telling its consumers).
// Before any delivery it returns [errNotCounted]: the applier then commits on
// an unknown count, where a zero would claim it level with the log.
func (c *DomainConsumer) Pending(context.Context) (uint64, error) {
	c.mu.Lock()
	p := c.pull
	c.mu.Unlock()
	if p != nil {
		if n, counted := p.undelivered(); counted {
			return n, nil
		}
	}
	return 0, fmt.Errorf("jetstream: %s's pull has delivered no record whose metadata "+
		"counts what follows it: %w", c.name, errNotCounted)
}

// errNotCounted is a pending count no delivery has made yet.
var errNotCounted = errors.New("jetstream: nothing counted yet")

// Name is what this consumer is called on the broker, for an operator tracing
// a stalled applier back to the thing that is not delivering.
func (c *DomainConsumer) Name() string { return c.name }

// DomainGroup is a FLEET-WIDE pull consumer over one domain's log: one
// consumer shared by the fleet, each record handled by whichever node gets
// there first, as a change feed needs (the opposite of [DomainConsumer]'s
// replication).
//
// A group rather than a duty: a duty's lease flap would stall the whole
// company's notifications for stateless work, and a group has no holder to
// lose.
type DomainGroup struct {
	cons     jetstream.Consumer
	messages jetstream.MessagesContext
	stream   string
	name     string
	answers  *answers

	// closed ends the context watcher, and once makes a caller's Stop and a
	// cancelled context's the same Stop. The iterator has no context:
	// [jetstream.MessagesContext.Next] blocks until a message or a stop, for
	// ever on a quiet log, so a caller that only cancelled a context would
	// hang on the goroutine it joins (the tracker's wake feed sits in it).
	closed chan struct{}
	once   sync.Once
}

// DomainDelivery is one record delivered to a group.
type DomainDelivery struct {
	// Subject is the wire subject, which is what a translator reads the
	// object's kind and id out of.
	Subject string

	// Seq is the broker's sequence and StoredAt its own timestamp — the
	// instant every node reads identically.
	Seq      uint64
	StoredAt time.Time

	// Delivered is how many times the broker has delivered this record to
	// the group, this delivery included: what a record handed back for a
	// peer backs off by (changefeed.DeferDelay).
	Delivered uint64

	Payload []byte

	// Ack marks the record handled, and Nak returns it for redelivery
	// after a delay. A handler that could not reach something it needs
	// naks; one that decided the record means nothing to it ACKS, because
	// a decision is handling.
	Ack func() error
	Nak func(time.Duration) error
}

// Group opens (or creates) a fleet-wide consumer over this log, and reports
// whether this call created it.
//
// An existing group is opened where it stands, whatever from says: the
// durable consumer is the fleet's position. One created here starts at from,
// the record after the last the caller knows the group acknowledged, or at the
// first retained record when from is zero. Never at the head, which drops
// every wake owed while nothing watched, nor at the first record when the
// caller knows better, which replays the log's whole retention as wakes.
func (l *DomainLog) Group(ctx context.Context, name string, from uint64) (*DomainGroup, bool, error) {
	if name == "" {
		return nil, false, fmt.Errorf("jetstream: a domain group has no name, and it is " +
			"the durable consumer's identity: an unnamed one would be a " +
			"fresh consumer per process that replays the whole log on restart")
	}
	safe := domainGroupName(l.name, name)
	cfg := jetstream.ConsumerConfig{
		Durable:       safe,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       domainConsumerAckWait,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		// No MaxDeliver, for [domainConsumerConfig]'s reason: a spent
		// budget would drop a wake silently.
		MaxDeliver: -1,
	}
	if from > 0 {
		// The broker clamps a start below the first record to it, so a mark
		// from before a trim starts where it means to. One past the end it
		// waits for: what is written below it is never delivered.
		cfg.DeliverPolicy, cfg.OptStartSeq = jetstream.DeliverByStartSequencePolicy, from
	}
	// Through [Queue.ensureDurableConsumer], so a group every node ensures
	// at boot survives a peer winning the race, and an existing one is
	// opened as it stands.
	cons, created, err := l.q.ensureDurableConsumer(ctx, l.name, cfg)
	if err != nil {
		return nil, false, fmt.Errorf("jetstream: open the group %s on %s: %w",
			safe, l.name, err)
	}
	if err = l.q.hearAnswers(); err != nil {
		return nil, false, err
	}
	// A HEARTBEAT, so a consumer the broker stops serving without a word (its
	// member restarted or lost it, or it was deleted while no pull stood)
	// ends the read within two of them and its reader opens the group again.
	// The library's default left a group deaf thirty seconds (#1667).
	messages, err := cons.Messages(jetstream.PullHeartbeat(l.watching().heartbeat))
	if err != nil {
		return nil, false, fmt.Errorf("jetstream: consume %s on %s: %w", safe, l.name, err)
	}
	group := &DomainGroup{
		cons: cons, messages: messages, stream: l.name, name: safe,
		answers: &l.q.answers, closed: make(chan struct{}),
	}
	// ctx becomes a Stop through a goroutine ([DomainGroup.closed] says
	// why), one per group rather than per read: it exits with the group.
	go func() {
		select {
		case <-ctx.Done():
			group.stop()
		case <-group.closed:
		}
	}()
	return group, created, nil
}

// domainGroupName escapes a group's name the way every derived consumer name
// here is escaped, and appends a digest over the exact pair.
func domainGroupName(stream, group string) string {
	safe := func(s string) string {
		return strings.NewReplacer(".", "_", "*", "_", ">", "_", " ", "_").Replace(s)
	}
	sum := sha256.Sum256([]byte(group + "\x00" + stream))
	id := hex.EncodeToString(sum[:6])
	readable := safe(group) + "__" + safe(stream)
	if max := consumerNameMax - len(id) - 2; len(readable) > max {
		readable = textcut.Bytes(readable, max) // on a character boundary; see domainConsumerName
	}
	return readable + "__" + id
}

// Next blocks for the next delivery.
//
// A NIL DELIVERY WITH A NIL ERROR MEANS THE CONSUMER CLOSED, which is how a
// caller tells a shutdown from a failure — the two have opposite responses,
// and a shutdown reported as a failure is a log line on every clean stop.
func (g *DomainGroup) Next(ctx context.Context) (*DomainDelivery, error) {
	msg, err := g.messages.Next()
	switch {
	case errors.Is(err, jetstream.ErrMsgIteratorClosed):
		return nil, nil
	case err != nil:
		// A cancelled caller gets the closed-iterator answer: the group's
		// goroutine turns ctx.Done into a Drain, so whichever lands first
		// decides whether Next sees ErrMsgIteratorClosed or a read failing
		// mid-drain, and a clean shutdown must not log the second.
		if ctx.Err() != nil {
			//nolint:nilerr // Swallowing it IS the contract: a nil delivery
			// with a nil error means the consumer closed, which is how the
			// feed above tells a shutdown from a failure.
			return nil, nil
		}
		return nil, fmt.Errorf("jetstream: read %s: %w", g.name, err)
	}
	meta, err := msg.Metadata()
	if err != nil {
		// Not acknowledged: without its place in the log no stable wake id
		// can be derived, and an ack would drop the wake outright.
		return nil, fmt.Errorf("jetstream: read %s's metadata: %w", g.name, err)
	}
	key, once := pullKey{g.stream, g.name}, deliveredFor(domainConsumerAckWait)
	return &DomainDelivery{
		Subject: msg.Subject(), Seq: meta.Sequence.Stream,
		StoredAt: meta.Timestamp, Delivered: meta.NumDelivered, Payload: msg.Data(),
		Ack: func() error {
			return once.first(func(until time.Time) error { return g.answers.settle(key, until, msg.Reply(), server.AckAck) })
		},
		Nak: func(delay time.Duration) error {
			return once.first(func(until time.Time) error { return g.answers.handBack(key, until, msg.Reply(), nakAfter(delay)) })
		},
	}, nil
}

// Stop ends this process's consumption. THE DURABLE POSITION SURVIVES, which
// is what makes a restart resume rather than replay: it is the fleet's
// position, not this process's.
func (g *DomainGroup) Stop() error {
	g.stop()
	return nil
}

// stop ends the iterator once, however it was reached.
//
// Drain rather than Stop, as [internal/coord/kv]'s feed does: a drain naks
// what it pulled ahead and has not handed over, so a peer gets those records
// at once rather than after the ack window.
func (g *DomainGroup) stop() {
	g.once.Do(func() {
		close(g.closed)
		g.messages.Drain()
	})
}

// Name is what this group is called on the broker.
func (g *DomainGroup) Name() string { return g.name }

// GroupAckFloor is how far a fleet-wide group has acknowledged, WITHOUT
// attaching to it: the trim duty's node need not run the feed, so the answer
// comes from the consumer's name, which [DomainLog.Group] derives from the
// stream and the group.
//
// It reports (0, false, nil) when no such consumer exists: a fleet that never
// opened the group has a feed that has seen nothing, which must not look like
// a term nobody could read. A group name this log never had returns the same,
// for ever, so the caller passes the group its domain declares, having asked
// first whether the domain has a feed at all.
func (l *DomainLog) GroupAckFloor(ctx context.Context, group string) (uint64, bool, error) {
	// The errors name the durable: an operator looks the consumer up on the
	// broker, where the group's own spelling finds nothing.
	durable := domainGroupName(l.name, group)
	// Asked as a read ([jsprovision.ReadBoundedWith]), once: the lookup is the
	// info request itself. Only the consumer's leader answers, and a member
	// that lost one drops it silently, so the trim tick (no deadline of its
	// own) keeps the client's default term and asks again inside it rather
	// than leaving the log's trim blocked for the tick. A handle per request,
	// since requests can be out together.
	info, err := jsprovision.ReadBoundedWith(ctx, l.q.provisioning(), l.js.Options().DefaultTimeout,
		func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
			cons, err := l.js.Consumer(ctx, l.name, durable)
			if err != nil {
				return nil, err
			}
			return cons.CachedInfo(), nil
		}, nil)
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("jetstream: read the group %q (consumer %s) on %s: %w",
			group, durable, l.name, err)
	}
	// The ack floor, not the delivered sequence: the trim must keep a record
	// whose wake the feed fetched and has not finished acting on.
	return info.AckFloor.Stream, true, nil
}
