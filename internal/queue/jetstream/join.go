package jetstream

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
)

// ErrTakenOut is the start of a member that heard from the others, as it joined them, that they had taken it out of their group: nats-server
// switches its streams off then. Its store is as good as before, so it is no [ErrStoreUnwritable].
var ErrTakenOut = errors.New("the fleet's other brokers say that this one was taken out of their group. Where somebody had it back since, " +
	"they may still say so for a minute: start it again then")

// How long a member is started over while it hears that, and how long it waits in between. THE OTHERS' LOG OF THEIR GROUP HOLDS A REMOVAL FOR
// UP TO A MINUTE, until their leader compacts it (jetstream_cluster.go monitorCluster, v2.15.4). The leader puts that off while it brings a
// member up to date, which each of these starts has it do, so they come less and less often.
const (
	joinOverFor   = 3 * time.Minute
	joinOverFirst = time.Second
	joinOverMost  = 15 * time.Second

	// forgetsWithin is how long a server that was taken out gets to drop what it kept of the group: two seconds to hand its lead on, ten to
	// close its streams (jetstream.go disableJetStream, v2.15.4), and the rest for its disk.
	forgetsWithin = 30 * time.Second
	forgetsPoll   = 50 * time.Millisecond
)

// Join starts an embedded broker and its first client: [StartServer], then [Server.Client], the server handed to begun in between.
//
// A MEMBER THAT HEARS OF ITS OWN REMOVAL ON THE WAY IS STARTED OVER ([ErrTakenOut]), each server handed to begun: it reads the others' log of
// their group from where that begins, and nats-server goes by a removal in it whatever came after (processRemovePeer, v2.15.4). Whether it
// may join is asked anew each time ([Config.MayJoin]).
func Join(ctx context.Context, cfg Config, begun func(*Server), opts ...queue.Option) (server *Server, client *Queue, err error) {
	err = startsOver(ctx, cfg.ServerName, func() (over bool, err error) {
		if server, err = StartServer(ctx, cfg); err != nil {
			return false, err
		}
		begun(server)
		if client, err = server.Client(ctx, opts...); err != nil {
			over = errors.Is(err, ErrTakenOut) && server.embedded.forgets(ctx)
			server.Shutdown()
		}
		return over, err
	})
	if err != nil {
		return nil, nil, err
	}
	return server, client, nil
}

// startsOver is start, the one of the server called name, made again for as long as that says so.
func startsOver(ctx context.Context, name string, start func() (over bool, err error)) error {
	until := time.Now().Add(joinOverFor)
	for tries := 1; ; tries++ {
		over, err := start()
		wait := backoff.Doubling(tries, joinOverFirst, joinOverMost)
		if !over || time.Now().Add(wait).After(until) {
			return err
		}
		logging.Get("queue.jetstream").WarnContext(ctx, "jetstream_member_starts_over", "server", name, "in_seconds", int(wait.Seconds()),
			"detail", "the fleet's other brokers still say that this one was taken out of their group, which they do for up to a minute after "+
				"somebody had it back, so it is started again")
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(wait):
		}
	}
}

// takenOut is whether this member heard from the others that they took it out of their group.
func (e *embeddedServer) takenOut() bool { return e != nil && e.removed != nil && e.removed.Load() }

// forgets waits until a member that was taken out has dropped what it kept of the group, and reports whether it has: a server that starts on
// its store before that has its own dropped from under it.
func (e *embeddedServer) forgets(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, forgetsWithin)
	defer cancel()
	for e.ns.JetStreamConfig() != nil { // Which goes once the disk is done with.
		select {
		case <-ctx.Done():
			return false
		case <-time.After(forgetsPoll):
		}
	}
	return true
}
