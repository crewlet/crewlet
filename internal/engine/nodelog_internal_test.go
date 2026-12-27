package engine

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/nodelog"
)

// loggedAt is when the node of [keepsLog] logged what it did.
var loggedAt = time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

// keepsLog is the log of a node that logged one line for each name, a minute apart.
func keepsLog(t *testing.T, names ...string) *nodelog.Log {
	t.Helper()
	l := nodelog.Open(filepath.Join(t.TempDir(), "crewlet.db"), io.Discard)
	t.Cleanup(func() { _ = l.Close() })
	for i, name := range names {
		if _, err := fmt.Fprintf(l, `{"time":%q,"level":"ERROR","msg":%q,"component":"cli","error":"the disk is full"}`+"\n",
			loggedAt.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), name); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// WHOEVER IS ASKED ANSWERS WITH WHAT THE NODE ITSELF LOGGED, its engine or, where that is down, what stands in for it, which
// is where the lines that it ended with are asked for; and nothing is done by asking.
//
// Mutations: answer with the asked node's own log; leave a node that is down without an answer; drop the question on its
// way; take it for an order.
func TestWhatANodeLoggedIsReadFromAnyOther(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]bool{"its engine": false, "what stands in for it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := map[string]*nodelog.Log{"node-a": keepsLog(t, "engine_starting", "run_failed", "run_failed"),
				"node-b": keepsLog(t, "all_well")}
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				f.logs = logs
				b := f.started(t, "node-b", nil)
				q := nodelog.Query{Since: loggedAt, Until: loggedAt.Add(time.Hour), Words: "run_failed", Limit: 1}
				var own nodelog.Answer
				var err error
				if down {
					n := into(f).stopped(t, "stand-in")
					n.nodeLog = logs["node-a"]
					n.Start(t.Context())
					synctest.Wait()
					own, err = n.Log(t.Context(), q)
				} else {
					own, err = f.started(t, "node-a", nil).FleetNodes().Log(t.Context(), "node-a", q)
				}
				if err != nil || own.Total != 2 || len(own.Lines) != 1 || own.Next.IsZero() {
					t.Fatalf("node-a says of its own log %+v (%v)", own, err)
				}
				before, _ := f.says(t, "node-a")
				got, err := b.FleetNodes().Log(t.Context(), "node-a", q)
				if err != nil || !reflect.DeepEqual(asJSON(t, got), asJSON(t, own)) {
					t.Errorf("node-b is told %+v (%v), and node-a says %+v", got, err, own)
				}
				if after, _ := f.says(t, "node-a"); !reflect.DeepEqual(after, before) {
					t.Errorf("asking has the record say %+v, and it said %+v", after, before)
				}
			})
		})
	}
}

// A NODE THAT KEEPS NO LOG SAYS SO, whoever asks through which, and one that nothing answers for is said to be that. A
// question that no log answers isn't sent.
//
// Mutations: answer with no lines; lose which refusal it is on the way.
func TestNoLogIsMadeUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		for _, e := range []*Engine{a, b} {
			for node, want := range map[string]error{"node-a": nodelog.ErrNotKept, "node-z": ErrNodeNotRunning, "no node.>": ErrNodeNotRunning} {
				if says, err := e.FleetNodes().Log(t.Context(), node, nodelog.Query{}); !errors.Is(err, want) {
					t.Errorf("asked through %s, %q says %+v (%v), want %v", e.id, node, says, err, want)
				}
			}
			if _, err := e.FleetNodes().Log(t.Context(), "node-a", nodelog.Query{Limit: -1}); !errors.Is(err, nodelog.ErrInvalid) {
				t.Errorf("asked through %s for less than no line: %v", e.id, err)
			}
		}
	})
}
