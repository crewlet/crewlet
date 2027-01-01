package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
)

// countedWithin bounds how long a start waits until the metadata group counts its member: nats-server's
// longest election timeout, nine seconds, and one heartbeat, at which the leader tries again to take a
// member in (raft.go, maxElectionTimeout, hbInterval). A leader lost meanwhile is mostly replaced within it,
// over slow routes not always. A member somebody took out less than five minutes before needs all of it:
// the group takes it back only after those.
const countedWithin = 9*time.Second + jsprovision.ReAsk

// errCountUnread is a wait in which no leader said whether the group counts this member: NO ANSWER IS NO
// "NO", since the group may count it all along.
var errCountUnread = errors.New("jetstream: no leader of the metadata group said whether it counts this member")

// awaitCounted waits until the metadata group counts this member, for [countedWithin] at most, once for
// each start of its server, and says so where the start goes on without.
//
// A NEW FLEET'S GROUP DOESN'T BEGIN WITH EVERY MEMBER IN IT. Its first leader takes the others in one after
// another, and until then a majority is made of those already in: stop too many of them, and the rest elect
// no leader, though they are most of the fleet (crewlet/crewlet#4147). A member that is ready says whoever
// waits for it may stop the next one, so it is ready once it is one of those who count.
//
// stopped is why the start ends whatever the group counts.
func (e *embeddedServer) awaitCounted(ctx context.Context, stopped func() error) error {
	if e.leaf || !e.metaGroup || !e.auth.system.declared() || !e.asksCounted.CompareAndSwap(false, true) {
		return stopped()
	}
	var system *nats.Conn
	defer func() {
		if system != nil {
			system.Close()
		}
	}()
	counts := func(ctx context.Context) (counted bool, err error) {
		if system == nil {
			// A connection that fails is one more question without an answer, asked again as the others are.
			if system, err = e.auth.system.connect(e.ns); err != nil {
				return false, fmt.Errorf("jetstream: connect to ask the metadata group's leader for its members: %w", err)
			}
		}
		return leaderCounts(ctx, system, e.ns.Node())
	}
	r, log := e.readiness(), logging.Get("queue.jetstream")
	counted, err := pollCounted(ctx, r, counts, stopped)
	const careful = "Stop no other node while `crewlet fleet broker list` shows this one as not counted: that may leave the " +
		"group without a leader"
	switch {
	case errors.Is(err, errCountUnread):
		log.WarnContext(ctx, "jetstream_member_count_unread", "server", e.ns.Name(), "waited", r.counted, "error", err.Error(),
			"detail", "no leader of the metadata group answered whether it counts this node, and its start goes on. "+careful)
		return nil
	case err == nil && !counted:
		log.WarnContext(ctx, "jetstream_member_uncounted", "server", e.ns.Name(), "waited", r.counted,
			"detail", "the metadata group doesn't count this node yet, and its start goes on. "+careful)
	}
	return err
}

// pollCounted asks counts until it says yes, or r.counted is over, or the start ends. False is a leader's "no",
// the last word that any gave, and [errCountUnread] is none that gave one.
func pollCounted(starting context.Context, r readiness, counts func(context.Context) (bool, error), stopped func() error) (bool, error) {
	ctx, cancel := context.WithTimeout(starting, r.counted)
	defer cancel()
	unread := errCountUnread
	for {
		// EACH ASK FOR ONE HEARTBEAT: a leader answers at once, and who isn't one says nothing.
		asking, asked := context.WithTimeout(ctx, jsprovision.ReAsk)
		counted, err := counts(asking)
		asked()
		switch {
		case err == nil:
			unread = nil
		case unread != nil:
			unread = fmt.Errorf("%w: %w", errCountUnread, err)
		}
		if err := stopped(); err != nil || counted {
			return counted, err
		}
		select {
		case <-ctx.Done():
			if err := starting.Err(); err != nil {
				return false, fmt.Errorf("waiting for the metadata group to count this member: %w", err)
			}
			return false, unread
		case <-time.After(r.poll):
		}
	}
}

// metaLeaderAsked is where a server's own account of its JetStream is asked of every member.
const metaLeaderAsked = "$SYS.REQ.SERVER.PING.JSZ"

// leaderCounts asks the metadata group's leader, over a connection to the system account, whether the
// group counts the voter with this peer id. THE LEADER'S LIST AND NOT THIS MEMBER'S OWN, which can have
// itself in it a tenth of a second sooner: a leader that stops in that time leaves a group without it.
func leaderCounts(ctx context.Context, system *nats.Conn, peer string) (bool, error) {
	meta, err := leaderSays(ctx, system)
	if err != nil {
		return false, err
	}
	return meta.Peer == peer || slices.ContainsFunc(meta.Replicas, func(p *server.PeerInfo) bool { return p != nil && p.Peer == peer }), nil
}

// leaderSays asks the metadata group's leader, over a connection to the system account, what it knows of the group.
func leaderSays(ctx context.Context, system *nats.Conn) (*server.MetaClusterInfo, error) {
	body, err := json.Marshal(server.JszEventOptions{JSzOptions: server.JSzOptions{LeaderOnly: true}})
	if err != nil {
		return nil, err
	}
	answer, err := system.RequestWithContext(ctx, metaLeaderAsked, body)
	if err != nil {
		return nil, fmt.Errorf("jetstream: ask the metadata group's leader for its members: %w", err)
	}
	var said struct {
		Data  *server.JSInfo   `json:"data"`
		Error *server.ApiError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &said); err != nil {
		return nil, fmt.Errorf("jetstream: read the metadata group's members: %w", err)
	}
	if said.Error != nil {
		return nil, fmt.Errorf("jetstream: the metadata group's leader refused to say who its members are: %w", said.Error)
	}
	if said.Data == nil || said.Data.Meta == nil {
		return nil, errors.New("jetstream: the metadata group's leader didn't say who its members are")
	}
	return said.Data.Meta, nil
}
