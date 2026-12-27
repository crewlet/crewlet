package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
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

// ITS PROGRAMS ARE THE ASKED NODE'S OWN, whoever is asked: its engine or, where that is down, what stands in for it, which is
// where what fills a machine that no engine starts on is asked for. A node that nothing answers for has none to say.
//
// Mutations: answer with the asked node's own; leave the question to the orders, which know of no such one; let what stands
// in for an engine not know it.
func TestWhatRunsOnANodeIsReadFromAnyOther(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]bool{"its engine": false, "what stands in for it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				b := f.started(t, "node-b", nil)
				var a *Engine
				if down {
					into(f).stopped(t, "stand-in").Start(t.Context())
					synctest.Wait()
				} else {
					a = f.started(t, "node-a", nil)
				}
				before, _ := f.says(t, "node-a")
				got, err := b.FleetNodes().Programs(t.Context(), "node-a")
				if err != nil {
					t.Fatal(err)
				}
				// Both are this process, which is on its machine once.
				if !slices.ContainsFunc(got.Programs, func(p machine.Program) bool { return p.Of == machine.OfEngine && p.Count > 0 }) {
					t.Errorf("node-b is told %+v, without the process that answers", got.Programs)
				}
				if knows := !slices.Contains(got.Unseen, machine.UnseenBoxes); knows != !down {
					t.Errorf("that its boxes are known is said to be %v of a node whose engine is down %v", knows, down)
				}
				if a != nil {
					if own, err := a.FleetNodes().Programs(t.Context(), "node-a"); err != nil || len(own.Programs) == 0 {
						t.Errorf("node-a says of itself %+v (%v)", own, err)
					}
				}
				if after, _ := f.says(t, "node-a"); !reflect.DeepEqual(after, before) {
					t.Errorf("asking has the record say %+v, and it said %+v", after, before)
				}
				if says, err := b.FleetNodes().Programs(t.Context(), "node-z"); !errors.Is(err, ErrNodeNotRunning) {
					t.Errorf("a node that nothing answers for says %+v (%v)", says, err)
				}
			})
		})
	}
}

// WHAT AN ENGINE IS BUSY WITH IT SAYS ITSELF, whoever is asked, and once for everybody who asks meanwhile. What stands in
// for one that is down says that there is none: a look at itself would be taken for the engine's.
//
// Mutations: answer with the asked node's own; take another one while one is being taken; answer for an engine that is down.
func TestWhatAnEngineIsBusyWithIsReadFromAnyOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		b, a := f.started(t, "node-b", nil), f.started(t, "node-a", nil)
		// The one that each is taking, which isn't of this process: Go takes a real one in its own time, and one at a time.
		// Once they are over whoever asks this process has it take a real one, so a wrong answer ends the test.
		for e, cores := range map[*Engine]float64{a: 1.5, b: 0.5} {
			go func() {
				_, _ = e.profiling.get(t.Context(), func(context.Context) (selfprofile.Profile, error) {
					time.Sleep(time.Second)
					return selfprofile.Profile{Cores: cores}, nil
				})
			}()
		}
		synctest.Wait()
		before, _ := f.says(t, "node-a")
		if got, err := b.FleetNodes().Profile(t.Context(), "node-a"); err != nil || got.Cores != 1.5 {
			t.Fatalf("node-b is told %+v (%v) of node-a", got, err)
		}
		if after, _ := f.says(t, "node-a"); !reflect.DeepEqual(after, before) {
			t.Errorf("asking has the record say %+v, and it said %+v", after, before)
		}
		if got, err := b.FleetNodes().Profile(t.Context(), "node-z"); !errors.Is(err, ErrNodeNotRunning) {
			t.Errorf("a node that nothing answers for is busy with %+v (%v)", got, err)
		}
	})
}

// Mutation: have what stands in for an engine watch itself.
func TestAnEngineThatIsDownIsBusyWithNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		b := f.started(t, "node-b", nil)
		into(f).stopped(t, "stand-in").Start(t.Context())
		synctest.Wait()
		if got, err := b.FleetNodes().Profile(t.Context(), "node-a"); !errors.Is(err, ErrNoEngine) {
			t.Errorf("a node whose engine is down is busy with %+v (%v)", got, err)
		}
	})
}

// WHAT TAKES A WHILE TO SAY IS MADE ONCE for everybody who asks meanwhile, goes on where whoever asked first has gone, and is
// made anew for whoever asks after it. It ends in a node's time to answer, and says why it failed.
//
// Mutations: make it for each; make it with the first one's context; keep it.
func TestWhatTakesAWhileIsMadeOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var s shared[int]
		made := 0
		make := func(ctx context.Context) (int, error) {
			made++
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(2 * time.Second):
				return made, nil
			}
		}
		first, leave := context.WithCancel(t.Context())
		gone, second := false, 0
		go func() {
			_, err := s.get(first, make)
			gone = errors.Is(err, context.Canceled)
		}()
		synctest.Wait()
		go func() {
			var err error
			if second, err = s.get(t.Context(), make); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(time.Second)
		leave()
		synctest.Wait()
		if !gone {
			t.Error("whoever asked first still waits after it has gone")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if second != 1 || made != 1 {
			t.Errorf("the second is told %d, made %d times", second, made)
		}
		if again, err := s.get(t.Context(), make); again != 2 || err != nil {
			t.Errorf("asked again it is %d (%v), want it made anew", again, err)
		}
		asked := time.Now()
		if _, err := s.get(t.Context(), func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() }); !errors.Is(err, context.DeadlineExceeded) || time.Since(asked) != nodeJudgeWait {
			t.Errorf("what never ends is given up after %v (%v), want %v", time.Since(asked), err, nodeJudgeWait)
		}
	})
}
