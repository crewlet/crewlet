package shortcopy

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// ownCopy is the server of member a, as one that counts this copy of stream S, or none.
type ownCopy struct{ *streamCopy }

func (ownCopy) Name() string { return "a" }

func (c ownCopy) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	info := &server.JSInfo{Now: time.Now()}
	if c.streamCopy == nil {
		return info, nil
	}
	s := server.StreamDetail{Name: "S", RaftGroup: c.group, Cluster: &server.ClusterInfo{Leader: c.leader},
		Config: &server.StreamConfig{Name: "S", Replicas: c.copies},
		State:  server.StreamState{Msgs: c.msgs, FirstSeq: c.first, LastSeq: c.last, FirstTime: c.firstAt}}
	for _, member := range c.members {
		if member != "a" && member != c.leader {
			s.Cluster.Replicas = append(s.Cluster.Replicas, &server.PeerInfo{Name: member})
		}
	}
	info.AccountDetails = []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{s}}}
	return info, nil
}

// Only another member's answer is taken, never this one's own. A member whose server switched
// its streams off is still one, by a group held here, by one that another reports, or by what
// it said before. A server that runs no JetStream answers the same and is none: it may be gone
// a moment later, and every look would wait for it.
func TestOnlyAnotherMembersAnswerCounts(t *testing.T) {
	t.Parallel()
	off := &server.JSInfo{Disabled: true}
	for name, c := range map[string]struct {
		from        *server.ServerInfo
		data        *server.JSInfo
		counts, off bool
	}{
		"another member":                     {&server.ServerInfo{Name: "b"}, &server.JSInfo{}, true, false},
		"this one":                           {&server.ServerInfo{Name: "a"}, &server.JSInfo{}, false, false},
		"one that says no counts":            {&server.ServerInfo{Name: "b"}, nil, false, false},
		"one that names no server":           {nil, &server.JSInfo{}, false, false},
		"one of a group here, switched off":  {&server.ServerInfo{Name: "c"}, off, true, true},
		"one of another group, switched off": {&server.ServerInfo{Name: "d"}, off, true, true},
		"one heard before, switched off":     {&server.ServerInfo{Name: "e"}, off, true, true},
		"one without JetStream":              {&server.ServerInfo{Name: "x"}, off, false, false},
	} {
		own := held("a", 266, 1, 266)
		w := &Watch{ns: ownCopy{&own}, record: newRecord("a")}
		w.record.said["b"] = report{copies: copies(with(held("b", 9, 1, 9), func(c *streamCopy) { c.members = []string{"b", "d"} }), false)}
		w.record.said["e"] = report{}
		body, err := json.Marshal(server.ServerAPIJszResponse{Server: c.from, Data: c.data})
		if err != nil {
			t.Fatal(err)
		}
		w.answered(&nats.Msg{Data: body})
		counts, off := false, false
		for member, said := range w.record.said {
			if !said.at.IsZero() {
				counts, off = c.from != nil && member == c.from.Name, said.off
			}
		}
		if counts != c.counts || off != c.off {
			t.Errorf("%s: counts %t, with its streams off %t; want %t, %t", name, counts, off, c.counts, c.off)
		}
	}
}

// A server that says it is there is asked at once when this member holds a stream whose copy
// there it hasn't compared since it last asked; the same words from any other server, every
// ten seconds from each, ask nobody.
func TestAServerThatJoinsIsAskedAtOnce(t *testing.T) {
	t.Parallel()
	w := &Watch{wake: make(chan struct{}, 1), record: newRecord("a")}
	w.record.look(copies(held("a", 266, 1, 266), true), copies(held("b", 266, 1, 266), false), noon)
	for name, c := range map[string]struct {
		says string
		want bool
	}{
		"a member not heard": {`{"server":{"name":"c","id":"C"},"statsz":{}}`, true},
		"a member heard":     {`{"server":{"name":"b","id":"B"},"statsz":{}}`, false},
		"this member":        {`{"server":{"name":"a","id":"A"},"statsz":{}}`, false},
		"no member":          {`{"server":{"name":"leaf","id":"L"},"statsz":{}}`, false},
		"no name":            {`{"server":{"id":"X"}}`, false},
		"not a report":       {`x`, false},
	} {
		w.announced(&nats.Msg{Data: []byte(c.says)})
		asked := false
		select {
		case <-w.wake:
			asked = true
		default:
		}
		if asked != c.want {
			t.Errorf("%s: asked at once %t, want %t", name, asked, c.want)
		}
	}
}

// Everyone is asked again once a minute, and at each tick while a copy this leader waits for
// hasn't been compared.
func TestALeaderAsksOnWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	w := &Watch{record: newRecord("a")}
	now := time.Now()
	if w.due(now) || !w.due(now.Add(-lookEvery)) {
		t.Errorf("due right after an ask %t, a minute after %t; want false and true", w.due(now), w.due(now.Add(-lookEvery)))
	}
	w.record.look(copies(held("a", 266, 1, 266), true), copies(held("b", 266, 1, 266), false), now)
	if !w.due(now) {
		t.Error("c's copy was not compared, and nobody is asked at the next tick")
	}
}
