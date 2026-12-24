package jetstreamtest

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// THE SERVERS THAT ASK FOR THREE MEMBERS LEAVE THE OTHER TWO OF FIVE A MINORITY. nats-server
// lowers the metadata group of a member that starts cold to the servers it knows to run
// JetStream, once it knows of as many as the group has: two that counted the asking ones made
// themselves a group of two, elected a leader, and what the other three had written meanwhile
// was gone.
//
// An election is the signal: the servers look for this once a second from their start, and hold
// the first one no sooner than four seconds after it.
//
// Mutation: give the asking server no domain, and the two members count two.
func TestTheServersThatAskLowerNoQuorum(t *testing.T) {
	c := StartCluster(t, 5, js.Config{SyncAlways: true})
	asks := func(i int) (system *nats.Conn, leave func()) {
		system, leave, err := js.JoinToAsk(t.Context(), c.Configs[i])
		if err != nil {
			t.Fatalf("ask for member %d: %v", i, err)
		}
		leave = sync.OnceFunc(leave)
		t.Cleanup(leave)
		return system, leave
	}
	// A member stopped as its fleet forms may have been told of four.
	system, leave := asks(0)
	eventually(t, time.Minute, "every member to count five", func() bool {
		five := 0
		for _, g := range metaGroupsBy(t, system, 5) {
			if g.Size == 5 && g.Leader != "" {
				five++
			}
		}
		return five == 5
	})
	leave()
	c.StopMember(0)
	c.StopMember(1)
	_, api := memberAPI(t, c, 2)
	eventually(t, time.Minute, "the other three to make a stream", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		_, err := api.CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: "LATE", Subjects: []string{"late"}, Replicas: 3})
		if err == nil {
			_, err = api.Publish(ctx, "late", []byte("written by three of five"))
		}
		return err == nil
	})
	for i := 2; i < 5; i++ {
		c.StopMember(i)
	}
	c.restartServer(t, 0)
	c.restartServer(t, 1)

	var leaving []func()
	for i := 2; i < 5; i++ {
		system, leave = asks(i)
		leaving = append(leaving, leave)
	}
	began := metaGroupsBy(t, system, 2)
	eventually(t, time.Minute, "both to have held an election since", func() bool {
		now := metaGroupsBy(t, system, 2)
		for _, i := range []int{0, 1} {
			name := c.Configs[i].ServerName
			first, seen := began[name]
			group, answered := now[name]
			if !seen && answered {
				began[name] = group
			}
			if !seen || !answered || group.Term == first.Term {
				return false
			}
			if group.Size != 5 || group.Leader != "" {
				t.Fatalf("%s counts a metadata group of %d led by %q, want one of 5 that two can't lead", name, group.Size, group.Leader)
			}
		}
		return true
	})

	for i, leave := range leaving {
		leave()
		c.restartServer(t, i+2)
	}
	if err := c.awaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range c.Servers {
		_, api := memberAPI(t, c, i)
		s, err := api.Stream(t.Context(), "LATE")
		if err != nil {
			t.Fatalf("what three of five wrote, asked for on member %d: %v", i, err)
		}
		if got := s.CachedInfo().State.Msgs; got == 0 {
			t.Errorf("the stream that three of five made holds %d messages by member %d", got, i)
		}
	}
}

// metaGroupsBy is the metadata group as each of want servers counts it, less those that give
// no answer within a second.
func metaGroupsBy(t *testing.T, system *nats.Conn, want int) map[string]server.RaftzGroup {
	t.Helper()
	const account, group = server.DEFAULT_SYSTEM_ACCOUNT, "_meta_"
	body, err := json.Marshal(server.RaftzOptions{AccountFilter: account, GroupFilter: group})
	if err != nil {
		t.Fatal(err)
	}
	in := system.NewInbox()
	sub, err := system.SubscribeSync(in)
	if err == nil {
		err = system.PublishRequest("$SYS.REQ.SERVER.PING.RAFTZ", in, body)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	out := map[string]server.RaftzGroup{}
	for len(out) < want {
		m, err := sub.NextMsg(time.Second)
		if err != nil {
			break
		}
		var said struct {
			Server struct{ Name string }                   `json:"server"`
			Data   map[string]map[string]server.RaftzGroup `json:"data"`
		}
		if err := json.Unmarshal(m.Data, &said); err != nil {
			t.Fatalf("read %s: %v", m.Data, err)
		}
		if g, ok := said.Data[account][group]; ok {
			out[said.Server.Name] = g
		}
	}
	return out
}
