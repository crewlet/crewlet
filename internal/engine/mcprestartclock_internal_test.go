package engine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
)

// putRestart records r with an ask of its own and reads it back as a node's
// watch hears it, stamped by the register.
func putRestart(t *testing.T, fleet coord.Fleet, r coord.MCPRestart) coord.MCPRestart {
	t.Helper()
	if r.Ask == uuid.Nil {
		r.Ask = uuid.New()
	}
	if _, err := fleet.PutMCPRestart(t.Context(), r); err != nil {
		t.Fatalf("PutMCPRestart: %v", err)
	}
	stored, found, err := fleet.MCPRestart(t.Context(), r.Entry())
	if err != nil || !found {
		t.Fatalf("MCPRestart(%s) = found %v, %v", r.Entry(), found, err)
	}
	return stored
}

// sharedTracker is a node on fleet running the shared helper server tracker,
// serving by the time it returns.
func sharedTracker(t *testing.T, fleet coord.Fleet) *Engine {
	t.Helper()
	company, _ := helperCompany(t, true, nil)
	e := &Engine{mcpRetryBase: 50 * time.Millisecond, backends: &Backends{Fleet: fleet}}
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	t.Cleanup(func() { e.stopSharedServers(context.Background()) })
	e.epoch.current.Store(company)
	e.startSharedServers(t.Context(), company)
	if h := trackerOf(e); !h.Serving {
		t.Fatalf("precondition: the shared tracker serves: %+v", h)
	}
	return e
}

// seatTracker is a node on fleet holding handle's tracker child, and the
// child, serving by the time it returns.
func seatTracker(t *testing.T, fleet coord.Fleet, company *Company, handle, role string) (*Engine, *seatChildren) {
	t.Helper()
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), mcpRetryBase: 50 * time.Millisecond,
		backends: &Backends{Fleet: fleet}}
	e.epoch.current.Store(company)
	s := heldSeatChildren(t, e, handle, func() bool { return true })
	e.convergeSeat(t.Context(), s, false)
	if h := childOf(s, role); !h.Serving {
		t.Fatalf("precondition: %s's tracker child serves: %+v", handle, h)
	}
	return e, s
}

// trackerOf is the shared tracker's health on e now.
func trackerOf(e *Engine) mcp.Health {
	h, _ := e.mcp.Health("tracker")
	return h
}

// sameSession reports whether an instance is the session it was: serving,
// begun when it began. A restart ends the session before the apply returns,
// so a restart already reads as another session, with no wait for its new one.
func sameSession(was, now mcp.Health) bool { return now.Serving && now.Since.Equal(was.Since) }

// A RESTART ENDS WHAT BEGAN BEFORE THE ASK, ON EVERY NODE'S OWN CLOCK,
// whatever the asker's clock said and wherever the register's clock stands: a
// node dates the ask as the instant it heard the record less the record's age
// on the register's clock, so it ends a shared server's session and a seat's
// child begun before the ask, and keeps the ones begun after it, which a node
// hearing late has started since.
//
// Mutation: date the ask by the record's At (an asker an hour ahead ends what
// began after it; one behind keeps what began before), drop the age, flip its
// sign, or hand either kind of instance the At, and this fails.
func TestARestartEndsWhatBeganBeforeTheAskOnEveryNodesOwnClock(t *testing.T) {
	t.Parallel()
	for name, asker := range map[string]time.Duration{
		"an asker an hour ahead": time.Hour, "an asker an hour behind": -time.Hour,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			fleet.Clock = func() time.Time { return time.Now().Add(3 * time.Hour) }
			company := twoSeatCompany(t, nil)
			sharedBefore := sharedTracker(t, fleet)
			ceoNode, seatBefore := seatTracker(t, fleet, company, "ceo", "CEO")
			r := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: coord.MCPRestartAll,
				At: time.Now().Add(asker), By: "jane.doe", ByKind: iam.ActorHuman})
			sharedAfter := sharedTracker(t, fleet)
			ctoNode, seatAfter := seatTracker(t, fleet, company, "cto", "CTO")
			was := map[string]mcp.Health{"shared before": trackerOf(sharedBefore),
				"shared after": trackerOf(sharedAfter), "seat before": childOf(seatBefore, "CEO"),
				"seat after": childOf(seatAfter, "CTO")}

			for _, e := range []*Engine{sharedBefore, sharedAfter, ceoNode, ctoNode} {
				e.applyMCPRestart(t.Context(), r)
			}
			now := map[string]mcp.Health{"shared before": trackerOf(sharedBefore),
				"shared after": trackerOf(sharedAfter), "seat before": childOf(seatBefore, "CEO"),
				"seat after": childOf(seatAfter, "CTO")}
			for instance, want := range map[string]bool{"shared before": false, "shared after": true,
				"seat before": false, "seat after": true} {
				if got := sameSession(was[instance], now[instance]); got != want {
					t.Errorf("the %s instance kept = %v (was %+v, now %+v), want %v", instance, got,
						was[instance], now[instance], want)
				}
			}
		})
	}
}

// AN ASK IS APPLIED ONCE: the record heard again (a re-watch) restarts nothing
// more, even where this node cannot date it and would end everything begun
// before the hearing, and a new ask applies whatever its asker's clock said.
//
// Mutation: drop the applied check, or key it on anything but the ask, and
// this fails.
func TestARestartAskIsAppliedOnce(t *testing.T) {
	t.Parallel()
	fleet := unreadClock{coordmem.NewFleet()}
	e := sharedTracker(t, fleet)
	first := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: coord.MCPRestartAll, At: time.Now(),
		By: "jane.doe", ByKind: iam.ActorHuman})
	was := trackerOf(e)
	e.applyMCPRestart(t.Context(), first)
	if sameSession(was, trackerOf(e)) {
		t.Fatalf("the first ask kept %+v, want it restarted", trackerOf(e))
	}
	pollUntil(t, 30*time.Second, "the tracker back after the first ask", func() bool {
		h := trackerOf(e)
		return h.Serving && !h.Since.Equal(was.Since)
	})
	back := trackerOf(e)
	e.applyMCPRestart(t.Context(), first)
	if !sameSession(back, trackerOf(e)) {
		t.Errorf("the same ask heard again restarted the tracker: %+v, want %+v kept", trackerOf(e), back)
	}
	second := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: coord.MCPRestartAll,
		At: first.At.Add(-time.Hour), By: "omar.ali", ByKind: iam.ActorHuman})
	e.applyMCPRestart(t.Context(), second)
	if sameSession(back, trackerOf(e)) {
		t.Errorf("a new ask whose asker's clock reads earlier kept %+v, want it restarted", trackerOf(e))
	}
}

// A RESTART HEARD ON AN UNREAD CLOCK ENDS WHAT BEGAN BEFORE THE HEARING: with
// no age to date the ask by, the cutoff is the instant this node heard it,
// which also ends what began since the ask, the way the person asked, rather
// than nothing.
//
// Mutation: skip the restart when the register's clock cannot be read, and
// this fails.
func TestARestartHeardOnAnUnreadClockRestartsAtTheHearing(t *testing.T) {
	t.Parallel()
	fleet := unreadClock{coordmem.NewFleet()}
	r := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: coord.MCPRestartAll, At: time.Now(),
		By: "jane.doe", ByKind: iam.ActorHuman})
	e := sharedTracker(t, fleet)
	was := trackerOf(e)
	e.applyMCPRestart(t.Context(), r)
	if sameSession(was, trackerOf(e)) {
		t.Errorf("an ask heard on an unread clock kept the tracker begun before the hearing: %+v", trackerOf(e))
	}
}
