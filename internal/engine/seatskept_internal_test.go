package engine

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/tools"
)

// A NODE KEEPS THE SEATS OF THE AGENTS THAT WORK IN ITS BOXES where nobody else would take them, for
// as long as each does: once its work is over, or another node would start it, the seat goes back,
// and it is taken up no more. What can't be told changes nothing.
//
// Mutation: keep one whose job is over, or is ending, or that another node would start; give one
// back that a node may only run later, or whose work couldn't be told; keep one that isn't held.
func TestANodeKeepsTheSeatsOfTheAgentsInItsBoxes(t *testing.T) {
	t.Parallel()
	const roles = `
name: Acme
roles:
  - {name: CEO, handle: ceo, placement: {node: node-a}}
  - {name: CTO, handle: cto, placement: {node: node-a}}
  - {name: Eng, handle: eng, placement: {node: node-c}}
  - {name: Free, handle: free}
`
	held := []string{"ceo", "cto", "eng", "free"}
	for name, tc := range map[string]struct {
		jobs   []sandbox.HostedJob
		others []placement.NodeProfile
		keeps  map[string]int
	}{
		"nobody works in one":     {},
		"nobody else would do it": {jobs: []sandbox.HostedJob{atWork("ceo"), jobOf("ceo", "l2", true), atWork("free")}, keeps: map[string]int{"ceo": 2, "free": 1}},
		"another node would": {jobs: []sandbox.HostedJob{atWork("ceo"), atWork("free")},
			others: []placement.NodeProfile{{ID: "node-b"}}, keeps: map[string]int{"ceo": 1}},
		"another may, and takes no agents now": {jobs: []sandbox.HostedJob{atWork("eng"), atWork("free")},
			others: []placement.NodeProfile{{ID: "node-c", Closed: true}}, keeps: map[string]int{"eng": 1, "free": 1}},
		"its job is over or is ending": {jobs: []sandbox.HostedJob{finished("ceo"), toldToEnd(atWork("cto"))}},
		"it holds the seat no more":    {jobs: []sandbox.HostedJob{atWork("former")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := besideNodeA(t, nil, tc.others)
			e.epoch.current.Store(companyFor(t, roles))
			holds := map[string]int{}
			for _, agent := range held {
				holds[agent] = 0
			}
			if got, err := e.keepsOf(t.Context(), &boxesHere{jobs: tc.jobs}, holds); err != nil || !maps.Equal(got, tc.keeps) {
				t.Errorf("the node keeps %v (%v), want %v", got, err, tc.keeps)
			}
		})
	}
	for name, change := range map[string]func(*Engine, *boxesHere){
		"what is in the boxes": func(_ *Engine, here *boxesHere) { here.unread = errStoreDown },
		"where else they may run": func(e *Engine, _ *boxesHere) {
			e.backends.Coord = unlistedLeases{e.backends.Coord}
		},
	} {
		e, here := besideNodeA(t, nil, nil), &boxesHere{jobs: []sandbox.HostedJob{atWork("ceo")}}
		change(e, here)
		if got, err := e.keepsOf(t.Context(), here, map[string]int{"ceo": 0}); !errors.Is(err, errStoreDown) {
			t.Errorf("%s can't be told, and the node keeps %v (%v)", name, got, err)
		}
	}
}

// ONLY A NODE THAT WAS TOLD TO DRAIN OR TO STOP KEEPS SEATS, and only until it is told otherwise: one
// that restarts holds them again in seconds, and one that its machine stops, or that isn't to wait,
// has no time left. A node none of whose work can be told keeps every seat it holds.
//
// Mutation: keep them for a restart, or for whatever drains the node; go on once the order was
// replaced, or its machine stops it; give them all back where the work can't be told.
func TestWhoKeepsTheSeatsOfItsAgents(t *testing.T) {
	t.Parallel()
	replacedBy := func(reason coord.AwayReason) func(*Engine, context.CancelFunc) {
		return func(e *Engine, _ context.CancelFunc) { e.orders.carriesOut(goesFor{reason: reason}, false) }
	}
	for name, tc := range map[string]struct {
		// told is what the node does by an order, empty where none was given.
		told   coord.AwayReason
		unread error
		// ends is what ends the keeping, nil where the node keeps nothing from the start.
		ends func(e *Engine, hurry context.CancelFunc)
	}{
		"nobody told it anything":        {},
		"told to restart":                {told: coord.AwayRestart},
		"told to drain, then to restart": {told: coord.AwayDrain, ends: replacedBy(coord.AwayRestart)},
		"told to stop, then to restart":  {told: coord.AwayStop, ends: replacedBy(coord.AwayRestart)},
		"told to stop, then not to wait": {told: coord.AwayStop, ends: func(_ *Engine, hurry context.CancelFunc) { hurry() }},
		"told to stop, then stopped by what runs it": {told: coord.AwayStop,
			ends: func(e *Engine, _ context.CancelFunc) { e.StopInstead() }},
		"told to drain, and its work can't be told": {told: coord.AwayDrain, unread: errStoreDown,
			ends: func(e *Engine, _ context.CancelFunc) { e.StopInstead() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e, _ := f.working(t, "node-a") // It holds "ceo".
				e.epoch.current.Store(companyFor(t, "name: Acme\nroles:\n  - {name: CEO, handle: ceo}\n"))
				if tc.told != "" {
					e.orders.carriesOut(goesFor{reason: tc.told}, false)
				}
				ctx, hurry := context.WithCancel(t.Context())
				defer hurry()
				here := &boxesHere{jobs: []sandbox.HostedJob{atWork("ceo")}, unread: tc.unread}
				var kept []map[string]int
				over := make(chan struct{})
				go func() {
					defer close(over)
					for keeps := range e.keepSeats(ctx, here) {
						kept = append(kept, keeps)
					}
				}()
				time.Sleep(time.Hour)
				synctest.Wait()
				if keeps := !closedNow(over); keeps != (tc.ends != nil) || keeps != (len(kept) > 0) {
					t.Fatalf("after an hour the node keeps its seat: %v, having said %d times that it does, want %v", keeps,
						len(kept), tc.ends != nil)
				}
				if tc.ends == nil {
					return
				}
				if _, keeps := kept[len(kept)-1]["ceo"]; !keeps {
					t.Errorf("it keeps %v, want the seat whose agent works in a box here", kept[len(kept)-1])
				}
				tc.ends(e, hurry)
				synctest.Wait()
				if !closedNow(over) {
					t.Error("it goes on keeping its seat")
				}
			})
		})
	}
}

// AN AGENT'S RUN KEEPS ITS TOOLS UNTIL IT IS OVER where its node was told to drain or to stop and no
// other would take the agent: the job in its box works on, and whoever holds the seat serves them.
// The record says for how much work the node still drains, and what the run finished is kept for
// the node's next start.
//
// Mutation: give the seat back as the node's turns are over; say of the node that it drained; go
// before the job is over, or end it.
func TestARunKeepsItsToolsWhileItsNodeGoesDown(t *testing.T) {
	t.Parallel()
	for name, order := range map[string]NodeOrder{
		"told to drain": drain,
		"told to stop":  {Op: NodeStop, Force: true, By: ada}, // The company's only node.
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(server.Close)
			bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: server.URL})
			mux := http.NewServeMux()
			mux.Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
			server.Config.Handler = mux
			r := newDrainRig(t)
			r.bridge = bridge
			e := r.start(t)
			e.hasParent = true
			t.Cleanup(e.StopInstead) // A case that failed leaves a run that nobody ends.
			r.seedRun(t, e, "t1")
			box := boxOf(t, e, bridge, "t1")

			if _, err := e.orderSelf(t.Context(), order, e.id); err != nil {
				t.Fatal(err)
			}
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				e.Drain(context.Background())
				e.AwaitSpared(context.Background())
			}()
			eventually(t, "the node to say that it drains for one piece of work", func() bool {
				says, _ := e.away.current()
				return e.node.InFlightTurns() == 0 && says.State == coord.AwayDraining && says.InFlight == 1
			})
			called := <-heldBoxCall(t.Context(), box, "lookup")
			if said := toolAnswerText(called); called.IsError || said != "lookup done" {
				t.Errorf("a call of the run is answered %q (an error: %v) while its node drains", said, called.IsError)
			}
			if held := e.node.Host().Held(); !slices.Equal(held, []string{"swe"}) || closedNow(gone) {
				t.Fatalf("the node holds %v and is through: %v, though its agent still works in a box here", held, closedNow(gone))
			}

			r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
			select {
			case <-gone:
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Fatal("the job is over, and the node still waits for it")
			}
			says, _ := e.away.current()
			if held := e.node.Host().Held(); len(held) != 0 || says.State != coord.AwayDrained || says.InFlight != 0 {
				t.Errorf("the node holds %v and says %+v, want it drained", held, says)
			}
			if run := r.run(t, e, "t1"); run.Status != sandbox.StatusRunning || run.Collected || run.Lost != nil ||
				r.collected.Load() != 0 || r.runner.Asks() != 0 {
				t.Errorf("the run is %q (read: %v, lost: %+v, its job told to end %d times), want it left for the node's "+
					"next start", run.Status, run.Collected, run.Lost, r.runner.Asks())
			}
		})
	}
}

// WHERE ANOTHER NODE TAKES THE AGENT, ITS SEAT GOES BACK AT ONCE AND THE NODE GOES ONCE THE RUN'S
// RESULT IS KEPT, read from there over this node's host: neither while its job works, nor as soon as
// that is over. One that isn't to wait ends the job itself, and says on the run that it did. The
// record says what the node waits for.
//
// Mutation: keep the seat; go once the job is over, or before; end a job that is to be waited for, or
// leave one at work where nobody is to wait.
func TestANodeThatStopsServesABoxUntilItsRunsResultIsKept(t *testing.T) {
	t.Parallel()
	for name, now := range map[string]bool{"told to stop": false, "told not to wait": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newDrainRig(t)
			keepsStandIns(&r.b)
			e := r.start(t)
			e.hasParent = true
			t.Cleanup(e.StopInstead) // A case that failed leaves a run that nobody ends.
			r.seedRun(t, e, "t1")
			if held, _, err := e.backends.Coord.TryAcquire(ctx, coord.NodeResource("node-b"), coord.AcquireOptions{
				Owner: "node-b:1", TTL: standInLease, Meta: placement.NodeProfile{ID: "node-b"}.Meta()}); err != nil || held == nil {
				t.Fatal(held, err)
			}
			if _, err := e.orderSelf(ctx, NodeOrder{Op: NodeStop, Now: now, By: ada}, e.id); err != nil {
				t.Fatal(err)
			}
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				e.Drain(context.Background())
				e.AwaitSpared(context.Background())
			}()
			waits := func(what string) {
				t.Helper()
				eventually(t, "the node to wait: "+what, func() bool {
					says, _ := e.away.current()
					return says.State == coord.AwayWaiting && says.Waits == what
				})
				if held := e.node.Host().Held(); len(held) != 0 || closedNow(gone) {
					t.Fatalf("it holds %v and is through: %v, want its seat given back and it waiting", held, closedNow(gone))
				}
			}
			if !now {
				waits(`"swe" still works in a box on ` + e.id)
				if run := r.run(t, e, "t1"); run.Lost != nil || r.runner.Asks() != 0 {
					t.Fatalf("a job that is waited for was told to end %d times (lost: %+v)", r.runner.Asks(), run.Lost)
				}
				r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
			}
			waits(`what "swe" finished on ` + e.id + ` is still to be collected`)
			run := r.run(t, e, "t1")
			if cut := run.Lost != nil && run.Lost.Cause == sandbox.LossNodeStopped && r.runner.Asks() > 0; cut != now {
				t.Errorf("the job was told to end %d times and the run says %+v, want it cut: %v", r.runner.Asks(), run.Lost, now)
			}
			// AS THE SEAT'S NEXT HOLDER COLLECTS IT, on node-b.
			store := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
			if _, won, err := store.ClaimForResume(ctx, "t1", sandbox.CompletionTail(run.LaunchID), sandbox.Fence{}); err != nil || !won {
				t.Fatal(won, err)
			}
			if kept, err := store.KeepOutcome(ctx, run, sandbox.KeptOutcome{Launch: run.LaunchID}); err != nil || !kept {
				t.Fatal(kept, err)
			}
			select {
			case <-gone:
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Fatal("the run's result is kept, and the node still waits")
			}
		})
	}
}

// boxOf is the client a harness has in the box of e's run turnID, with one tool that answers at
// once, "lookup".
func boxOf(t *testing.T, e *Engine, bridge *mcpbridge.Bridge, turnID string) *mcp.ClientSession {
	t.Helper()
	company := e.Company()
	swe := company.Org.Role("swe")
	if swe == nil {
		t.Fatal("the company has no swe seat")
	}
	lookup := newHeldTool("lookup")
	close(lookup.release)
	reg := tools.NewRegistry()
	if err := reg.Register(lookup, tools.OriginBuiltin); err != nil {
		t.Fatal(err)
	}
	url := bridge.Open(t.Context(), &mcpbridge.Session{
		RunID: turnID, Launch: "job-" + turnID, Handle: "swe", Role: swe.Name,
		Surface: tools.NewSurface("execute", reg.Snapshot(), []string{"lookup"}).
			ForTurn(&turnctx.Turn{RunID: turnID, Seat: swe, Org: company.Org}),
		Ledger: &recordedCalls{},
	})
	if url == "" {
		t.Fatal("the bridge opened no session for the seat's run")
	}
	box, err := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpxtest.Pool(t)}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = box.Close() })
	return box
}
