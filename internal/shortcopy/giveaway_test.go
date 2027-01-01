package shortcopy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// groupOfThree is stream S of three copies on three members, as far as a member that
// gives its copy away asks for one.
type groupOfThree struct {
	// asked is called for each request that member a be removed, the nth, with whether the
	// count is lowered by then, and answers it, or doesn't.
	asked func(n int, lowered bool, m *nats.Msg)
	// lowering is called before the count is lowered, and raising before it goes back up.
	lowering, raising func()
	// meanwhile is what others set once the first change was carried out, whose answer nobody hears then.
	meanwhile func(cfg *server.StreamConfig)

	mu  sync.Mutex
	cfg server.StreamConfig
}

// copies is the stream's count as it is now, and whether it is marked as lowered.
func (g *groupOfThree) copies() (count int, marked bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, marked = g.cfg.Metadata[jsprovision.RefillCopies]
	return g.cfg.Replicas, marked
}

// watch is member a's, whose requests g answers.
func (g *groupOfThree) watch(t *testing.T) *Watch {
	t.Helper()
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, ServerName: "a"})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("no server")
	}
	dial := func() *nats.Conn {
		c, err := nats.Connect(ns.ClientURL())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	g.cfg = server.StreamConfig{Name: "S", Subjects: []string{"s"}, Storage: server.FileStorage, Replicas: 3}
	n := 0
	for subject, handle := range map[string]nats.MsgHandler{
		"$JS.API.STREAM.INFO.S": func(m *nats.Msg) {
			g.mu.Lock()
			defer g.mu.Unlock()
			answer(t, m, server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{Config: g.cfg}})
		},
		"$JS.API.STREAM.UPDATE.S": func(m *nats.Msg) {
			var cfg server.StreamConfig
			if err := json.Unmarshal(m.Data, &cfg); err != nil {
				t.Error(err)
			}
			if cfg.Replicas < 3 && g.lowering != nil {
				g.lowering()
			}
			if cfg.Replicas == 3 && g.raising != nil {
				g.raising()
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			g.cfg = cfg
			if set := g.meanwhile; set != nil {
				g.meanwhile = nil
				set(&g.cfg)
				if err := m.RespondMsg(&nats.Msg{Header: nats.Header{"Status": {"503"}}}); err != nil {
					t.Error(err)
				}
				return
			}
			answer(t, m, server.JSApiStreamUpdateResponse{StreamInfo: &server.StreamInfo{Config: cfg}})
		},
		"$JS.API.STREAM.PEER.REMOVE.S": func(m *nats.Msg) {
			n++
			count, _ := g.copies()
			g.asked(n, count < 3, m)
		},
	} {
		// A connection each: one of them waits for another.
		c := dial()
		jsapitest.Handle(t, c, subject, handle)
		if err := c.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	engine := dial()
	js, err := jetstream.New(engine)
	if err != nil {
		t.Fatal(err)
	}
	return &Watch{ns: ns, stopped: writesAll, engine: engine, streams: js, record: recordOf("a")}
}

func answer(t *testing.T, m *nats.Msg, v any) {
	t.Helper()
	body, err := json.Marshal(v)
	if err == nil {
		err = m.Respond(body)
	}
	if err != nil {
		t.Error(err)
	}
}

// remove answers a request for the removal as a cluster of three does: not while the
// stream asks for three copies.
func remove(t *testing.T, lowered bool, m *nats.Msg) {
	t.Helper()
	resp := server.JSApiStreamRemovePeerResponse{Success: lowered}
	if !lowered {
		resp.Error = server.NewJSPeerRemapError()
	}
	answer(t, m, resp)
}

// THE REMOVAL IS ASKED FOR FROM BEFORE THE COUNT IS LOWERED: 50 ms after it is, the
// stream's leader picks who goes, and may pick a whole copy.
func TestTheRemovalIsAskedForBeforeTheCountIsLowered(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	g := &groupOfThree{
		asked: func(n int, lowered bool, m *nats.Msg) {
			if n == 1 {
				close(asked)
			}
			remove(t, lowered, m)
		},
		lowering: func() {
			select {
			case <-asked:
			case <-time.After(10 * time.Second): //fixedwait:liveness
				t.Error("the count is being lowered, and nobody has asked for the removal")
			}
		},
	}
	if err := g.watch(t).leaveLowered(t.Context(), "S"); err != nil {
		t.Error(err)
	}
}

// A request that nobody answers, as while the metadata group elects a leader, or that is
// answered with there being none, doesn't end the asking: the count may be lowered right
// after it, and then the leader would pick.
func TestTheRemovalIsAskedForAgainWhereNobodyAnswered(t *testing.T) {
	t.Parallel()
	third, after := make(chan struct{}), 0
	g := &groupOfThree{
		asked: func(n int, lowered bool, m *nats.Msg) {
			switch {
			case n == 1:
				return
			case n == 2:
				answer(t, m, server.JSApiStreamRemovePeerResponse{ApiResponse: server.ApiResponse{Error: server.NewJSClusterNotAvailError()}})
				return
			case n == 3:
				close(third)
			}
			if lowered {
				after++
			}
			remove(t, lowered, m)
		},
		lowering: func() {
			select {
			case <-third:
			case <-time.After(10 * time.Second): //fixedwait:liveness
				t.Error("the removal isn't asked for again")
			}
		},
	}
	if err := g.watch(t).leaveLowered(t.Context(), "S"); err != nil || after == 0 {
		t.Errorf("asked %d times once the count was lowered (%v), want at least once and no error", after, err)
	}
}

// A CHANGE OF THE COUNT WHOSE ANSWER NOBODY HEARD TAKES NOTHING BACK that others set since, and
// is known to be this member's.
//
// Mutations: read what the stream is set to once, before all requests; take a count that is
// lowered by the second one for another member's.
func TestAChangeOfTheCountNobodyHeardOfTakesNothingBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Watch, context.Context, string) error
		marked bool // as it begins
		count  int  // as it ends
	}{
		"lowered":  {change: (*Watch).lower, count: 2},
		"put back": {change: (*Watch).raise, marked: true, count: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := &groupOfThree{meanwhile: func(cfg *server.StreamConfig) { cfg.MaxAge = time.Hour }}
			w := g.watch(t)
			if tc.marked {
				g.mu.Lock()
				g.cfg.Replicas, g.cfg.Metadata = 2, map[string]string{jsprovision.RefillCopies: "3"}
				g.mu.Unlock()
			}
			if err := tc.change(w, t.Context(), "S"); err != nil {
				t.Fatal(err)
			}
			count, marked := g.copies()
			g.mu.Lock()
			defer g.mu.Unlock()
			if count != tc.count || marked == tc.marked || g.cfg.MaxAge != time.Hour {
				t.Errorf("the stream is kept in %d copies, marked %t, for %v; want %d, %t and the hour that others set",
					count, marked, g.cfg.MaxAge, tc.count, !tc.marked)
			}
		})
	}
}

// A COUNT THAT ANOTHER MEMBER LOWERED IS NOT THIS ONE'S: two that take their copies anew at once would leave the stream
// one whole copy.
//
// Mutation: take whatever mark the stream has for this member's own.
func TestACountThatAnotherMemberLoweredIsLeftToIt(t *testing.T) {
	t.Parallel()
	g := &groupOfThree{lowering: func() { t.Error("the count is set, which another member lowered") }}
	w := g.watch(t)
	g.mu.Lock()
	g.cfg.Replicas, g.cfg.Metadata = 2, map[string]string{jsprovision.RefillCopies: "3"}
	g.mu.Unlock()
	if err := w.lower(t.Context(), "S"); err == nil {
		t.Error("a member lowers the count that another one had lowered, and takes that for done")
	}
	if count, marked := g.copies(); count != 2 || !marked {
		t.Errorf("the stream is then kept in %d copies, marked %t; want 2, and the other member's mark", count, marked)
	}
}

// A STOP OF THIS MEMBER WAITS UNTIL ITS SERVER HAS DROPPED THE COPY, once the count is
// lowered: a server stopped in between leaves the copy's raft log behind, and the new copy
// is made on that. It drops the copy a moment after the answer, and only then does the
// count go back up, or the server would keep it.
func TestAStopWaitsUntilTheCopyIsDropped(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon)
	if err != nil {
		t.Fatal(err)
	}
	running, stop := context.WithCancel(t.Context())
	drop, raised := make(chan struct{}), make(chan struct{})
	raise := sync.OnceFunc(func() { close(raised) })
	g := &groupOfThree{
		asked: func(_ int, lowered bool, m *nats.Msg) {
			if lowered {
				stop()
				defer close(drop)
			}
			remove(t, lowered, m)
		},
		raising: func() {
			if !a.left(storeDir) {
				t.Error("the count goes back up while the server still has the copy")
			}
			raise()
		},
	}
	w := g.watch(t)
	w.storeDir = storeDir
	go func() {
		<-drop
		select {
		case <-raised:
		case <-time.After(250 * time.Millisecond): //fixedwait:simulated the moment a server takes to drop a copy, some five times what was measured
		}
		if err := os.RemoveAll(filepath.Dir(msgs)); err != nil {
			t.Error(err)
		}
	}()
	if err := w.giveAway(running, a); err != nil || !a.left(storeDir) {
		t.Errorf("stopped after the removal: %v, the copy gone %t; want it seen through", err, a.left(storeDir))
	}
	if count, marked := g.copies(); count != 3 || marked {
		t.Errorf("the stream keeps %d copies, marked as lowered %t; want 3, false", count, marked)
	}
}
