package jsapi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// FOLLOWING A STREAM BY A CONSUMER THAT NOBODY MAKES AGAIN. A broker that came back from an older copy
// of its store goes on below what a reader has heard, and a consumer begun where the last one ended
// hears nothing there until the stream has come that far once more. A lost one is made again without a
// word by the client, its ordered one (nats.go v1.56.0, js.go resetOrderedConsumer), and by a cluster,
// whatever stood on a member that comes back.
//
// THE LEADER'S OWN ([Leader.pass]) IS NEITHER: it is in the memory of the server that made it, goes with
// that, and reads its copy. While that one leads, the stream has not gone back. Once another does, the
// copy may stand still or hold what the stream no longer does, and the consumer beats on, so it is given
// up ([Following.ousted]). Either way the loss is told ([ErrConsumerLost]), and whoever follows decides
// what the stream is worth after it.

// ErrConsumerLost is a consumer that is gone, or a delivery of it.
var ErrConsumerLost = errors.New("jsapi: the consumer that followed the stream is gone, or a delivery of it")

// followBeat is how often a follower's consumer says that it is there while it has nothing to
// deliver: as often as the client's own do (nats.go js.go, orderedHeartbeatsInterval). A node has some
// thirty, and each beat takes some 150 bytes of a slow link.
const followBeat = 5 * time.Second

// followLook is how often a follower asks who leads, and how long it waits for that: so rarely that the answers,
// of some 1,400 bytes in a fleet of three, take half as much again of a slow link as the beats do. ASKED ONCE EACH
// TIME: behind a message that takes a minute to cross every answer is late, and those to questions asked meanwhile
// would all cross after it.
const followLook = 6 * followBeat

// Follow is what is read of a stream as it grows ([Leader.Follow]).
type Follow struct {
	// Filters are the subjects read, and all where there is none.
	Filters []string
	// From is the first message read, and zero where Policy says which.
	From   uint64
	Policy server.DeliverPolicy
	// HeadersOnly leaves out the messages' data.
	HeadersOnly bool
}

// Following is a consumer that follows a stream.
type Following struct {
	// Pending is how many messages it had to deliver when it was made.
	Pending uint64

	next   func(context.Context) (*nats.Msg, error)
	resume func(subject string) error
	says   func(context.Context) error
	stop   func()
	// Under is the lead that the stream was under as the consumer was asked for, and leads the one it is under now.
	Under Reign
	leads func(context.Context) (Reign, error)
}

// Reign is one member's lead of a stream: who has it, and since when by its own clock. A stream of one copy is
// always under the same one.
type Reign struct {
	Leader string
	Since  int64
}

// ReignOf is the lead that a leader gave info under.
func ReignOf(info *jetstream.StreamInfo) (r Reign) {
	if info.Cluster == nil {
		return r
	}
	if r.Leader = info.Cluster.Leader; info.Cluster.LeaderSince != nil {
		r.Since = info.Cluster.LeaderSince.UnixNano()
	}
	return r
}

// Follow has the leader make a consumer that follows the stream as f says, asked for within t as one
// its maker alone reads ([jsprovision.MakeOwn]). Whoever gets it stops it.
//
// WHO LEADS IS ASKED FIRST, so one that another made by then is given up too, and never one kept that a member
// made which leads no more. A caller with no deadline waits t.AskTerm for both.
//
// A SERVER THAT MAKES AN ORDINARY ONE ([ErrOtherCopy]) is followed all the same, as a listing falls back to
// reading every key there: its count shows one that was made again, all but one that had yet to deliver.
func (l *Leader) Follow(ctx context.Context, t jsprovision.Timing, f Follow) (*Following, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var enough context.CancelFunc
		ctx, enough = t.Ceiling(ctx, t.AskTerm)
		defer enough()
	}
	info, err := l.lookup(ctx, t)
	if err != nil {
		return nil, err
	}
	under, look := ReignOf(info), t
	look.ReadTerm, look.Lookup = followLook, followLook
	leads := func(ctx context.Context) (Reign, error) {
		info, err := l.lookup(ctx, look)
		if err != nil {
			return Reign{}, err
		}
		return ReignOf(info), nil
	}
	return jsprovision.MakeOwn(ctx, t, func(ctx context.Context, id string) (*Following, error) {
		inbox, next, stop, err := openInbox(l.nc())
		if err != nil {
			return nil, fmt.Errorf("jsapi: follow %s: listen for it: %w", l.stream, err)
		}
		// The server's own five seconds of [passStays] stand: a client that connects again reads on.
		config := server.ConsumerConfig{Name: l.api.OwnConsumer("follow", id), Direct: true, DeliverSubject: inbox,
			DeliverPolicy: f.Policy, OptStartSeq: f.From, AckPolicy: server.AckNone, MaxDeliver: 1,
			HeadersOnly: f.HeadersOnly, FlowControl: true, Heartbeat: followBeat, MemoryStorage: true, Replicas: 1}
		if f.From > 0 {
			config.DeliverPolicy = server.DeliverByStartSequence
		}
		made, err := l.api.makeConsumer(ctx, l.nc(), l.stream, config, f.Filters)
		if err == nil && made == nil {
			err = errNothingStated
		}
		if err != nil {
			stop()
			return nil, fmt.Errorf("jsapi: follow %s: %w", l.stream, ClientError(err))
		}
		if made.Config == nil || !made.Config.Direct {
			listening := stop
			stop = func() { listening(); l.api.DiscardNamed(l.nc(), l.stream, config.Name) }
		}
		return &Following{Pending: made.NumPending, next: next, stop: stop, Under: under, leads: leads,
			resume: func(subject string) error { return l.nc().Publish(subject, nil) },
			says:   func(ctx context.Context) error { return l.spoken(ctx, t.OwnTerm) }}, nil
	}, func(_ string, on *Following) {
		if on != nil {
			on.Stop()
		}
	})
}

// Stop ends it, and waits for nothing: the leader drops a consumer that nobody listens to.
func (f *Following) Stop() { f.stop() }

// Each hands visit every message the consumer delivers, in the stream's order and none left out, until
// ctx ends, the connection closes or the consumer is lost ([ErrConsumerLost]).
//
// SILENCE ALONE IS NO LOSS: across a slow link a message of megabytes holds up all that comes behind
// it, beats too, and a consumer given up for that has the same message sent over and over (ADR-0175).
// So once a beat has not come the leader is asked for a word ([Leader.spoken]), which comes behind all
// that it sent before: only when that is here and nothing else is, the consumer is gone. One whose
// server leads no more may be taken for gone while a message crosses, which costs another consumer.
func (f *Following) Each(ctx context.Context, visit func(Delivery)) error {
	ctx, over := context.WithCancelCause(ctx)
	var looking sync.WaitGroup
	defer looking.Wait()
	defer over(nil)
	looking.Go(func() { over(f.ousted(ctx)) })
	err := f.each(ctx, visit)
	if why := context.Cause(ctx); errors.Is(why, ErrConsumerLost) {
		return why
	}
	return err
}

// ousted returns with [ErrConsumerLost] once another leads the stream than the one whose copy is read, or with
// why ctx ended. ASKED BESIDE THE DELIVERIES, which wait for no answer. None says nothing of who leads.
func (f *Following) ousted(ctx context.Context) error {
	look := time.NewTicker(followLook) // So one that got no answer, as where nobody led, is followed by another at once.
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-look.C:
		}
		if now, err := f.leads(ctx); err == nil && now != f.Under {
			return fmt.Errorf("%w: it reads the copy of %s, and %s leads the stream now", ErrConsumerLost, f.Under.Leader, now.Leader)
		}
	}
}

// each is [Following.Each] for as long as the consumer's maker leads.
func (f *Following) each(ctx context.Context, visit func(Delivery)) error {
	for read := uint64(0); ; {
		msg, err := waited(ctx, followBeat+jsprovision.ReadTerm, f.next)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			msg, err = unlessSpoken(ctx, f.next, f.says)
		}
		switch {
		case errors.Is(err, errSilent):
			return fmt.Errorf("%w: %w", ErrConsumerLost, err)
		case err != nil:
			return err
		}
		if msg.Header.Get(statusHeader) != "" && len(msg.Data) == 0 {
			if _, _, err = beat(msg, read, f.resume); err != nil {
				return fmt.Errorf("%w: %w", ErrConsumerLost, err)
			}
			continue
		}
		d, number, err := delivered(msg)
		if err == nil && number != read+1 {
			err = miscounted(number <= read, "delivery %d arrived where %d was next", number, read+1)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrConsumerLost, err)
		}
		read++
		visit(d)
	}
}
