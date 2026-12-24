package shortcopy

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// Only another member's answer is taken: neither this one's own, nor one of a server that
// holds no stream, which asks for a member about to start and is gone right after.
func TestOnlyAnotherMembersAnswerCounts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		from *server.ServerInfo
		data *server.JSInfo
		want bool
	}{
		"another member":           {&server.ServerInfo{Name: "b"}, &server.JSInfo{}, true},
		"this one":                 {&server.ServerInfo{Name: "a"}, &server.JSInfo{}, false},
		"one without JetStream":    {&server.ServerInfo{Name: "b~asks"}, &server.JSInfo{Disabled: true}, false},
		"one that says no counts":  {&server.ServerInfo{Name: "b"}, nil, false},
		"one that names no server": {nil, &server.JSInfo{}, false},
	} {
		if got := fromAnother(server.ServerAPIJszResponse{Server: c.from, Data: c.data}, "a"); got != c.want {
			t.Errorf("%s: %t, want %t", name, got, c.want)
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
