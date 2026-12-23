package seat

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// --- a seat given up with a turn at work -----------------------------------

// turnsAtWork is the seats with a turn at work, as a host asks after them
// ([Config.AtWork]). One goroutine: these cases run every pass themselves.
type turnsAtWork map[string]bool

func (w turnsAtWork) has(handle string) bool { return w[handle] }

// entriesOf is handle's own entries of a [hookLog]'s record.
func entriesOf(handle string, entries []string) []string {
	return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		return !strings.HasPrefix(entry, handle+":")
	})
}

// A VOLUNTARY RELEASE NEVER CUTS A TURN, whatever it is for. Given up under one, the
// seat's mailbox detaches, which ends the context the turn runs under: the next holder
// starts it over, or drops it where it had already written outside the engine.
//
// From the pass that decides it the seat starts no turn here and its mailbox is closed,
// once. Its lease is renewed for as long as the turn takes, and the first pass that finds
// the turn over gives it up, for the reason it was going.
//
// Mutations: release without asking what is at work, and the seat is gone under its turn;
// let MayStart answer for a seat that is going, or a renew readmit it, and it takes turns
// it would be kept for; carry an unprepared seat on in no pass, and it is never given up.
func TestAVoluntaryReleaseWaitsForTheSeatsTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reason ReleaseReason
		// leaves has the host give ceo up.
		leaves func(w *movingCompany)
	}{
		"the role is gone": {ReasonRoleGone, func(w *movingCompany) { w.seats = seatsNamed("eng")() }},
		"its placement moved": {ReasonPlacement, func(w *movingCompany) {
			w.seats[0].Placement = placement.SeatPlacement{Node: "node-b"}
		}},
		"the node cannot serve its seats": {ReasonUnserviceable, func(w *movingCompany) { w.unfit = true }},
		"the node is over its share": {ReasonDrain, func(w *movingCompany) {
			w.f.present("node-b", time.Hour, placement.NodeProfile{})
		}},
		"it could not be prepared": {ReasonUnprepared, func(w *movingCompany) {
			if w.h.Release(w.f.ctx, "ceo", ReasonUnprepared) {
				w.f.t.Error("a seat was given up under its turn")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newMovingCompany(t, "ceo", "eng")
			fence := w.h.Fence("ceo")

			tc.leaves(w)
			w.h.Sweep(w.f.ctx)
			// PAST A WHOLE TTL: the lease holds only while something renews it.
			for range HeartbeatRatio + 1 {
				w.f.clock.Advance(HeartbeatInterval)
				wantStrings(t, w.h.Heartbeat(w.f.ctx), nil, "seats lost while the turn finishes")
				result := w.h.Sweep(w.f.ctx)
				wantStrings(t, result.Lost, nil, "seats a pass gave up while the turn finishes")
			}
			wantHeld(t, w.h, "ceo", "eng")
			wantStrings(t, w.hooks.released(), nil, "releases while the turn is at work")
			wantAdmits(t, w.h, "ceo", false)
			wantStrings(t, entriesOf("ceo", w.hooks.admissioned()), []string{"ceo:false"},
				"ceo's admission edges")
			if err := fence(); err != nil {
				t.Errorf("the finishing turn's fence closed: %v", err)
			}
			if lease := w.f.leaseOf(seatResource("ceo")); lease == nil || lease.Owner != w.h.Owner() {
				t.Errorf("ceo's lease = %+v while its turn is at work, want this node's", lease)
			}

			w.working["ceo"] = false
			result := w.h.Sweep(w.f.ctx)
			wantStrings(t, w.hooks.released(), []string{"ceo:" + tc.reason.String()},
				"releases once the turn is over")
			wantStrings(t, result.Lost, []string{"ceo"}, "seats the pass gave up")
		})
	}
}

// movingCompany is one node alone with a company whose placement a case changes, every
// seat of it taken and with a turn at work.
type movingCompany struct {
	f       *fleet
	h       *Host
	hooks   *hookLog
	seats   []placement.Seat
	unfit   bool
	working turnsAtWork
}

func newMovingCompany(t *testing.T, handles ...string) *movingCompany {
	t.Helper()
	w := &movingCompany{f: newFleet(t), hooks: &hookLog{},
		seats: seatsNamed(handles...)(), working: turnsAtWork{}}
	w.h = w.f.newHost("node-a", Config{
		Hooks: w.hooks, Seats: func() []placement.Seat { return w.seats }, AtWork: w.working.has,
		Serviceable: func(context.Context) (bool, string) { return !w.unfit, "tracker" },
	})
	w.h.renewNodePresence(w.f.ctx)
	w.h.Sweep(w.f.ctx)
	wantHeld(t, w.h, handles...)
	for _, handle := range handles {
		w.working[handle] = true
	}
	return w
}

// CLOSED FIRST, THEN COUNTED. A turn that starts is counted first and asks
// [Host.MayStart] last, so whichever comes second sees the other; counted first, one
// started between the two would be cut by the release that missed it.
//
// Mutation: ask what is at work before the seat is closed, and it still admits a turn as
// it is asked.
func TestASeatIsClosedBeforeItsTurnsAreCounted(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var h *Host
	var admitted []bool
	h = f.newHost("node-a", Config{Seats: seatsNamed("ceo"), AtWork: func(handle string) bool {
		_, may := h.MayStart(handle)
		admitted = append(admitted, may)
		return false
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "ceo", true)

	admitted = nil
	if !h.Release(f.ctx, "ceo", ReasonPlacement) {
		t.Fatal("a seat with no turn at work was not given up")
	}
	if !slices.Equal(admitted, []bool{false}) {
		t.Errorf("asked what is at work with the seat admitting %v, want asked once, closed", admitted)
	}
}

// A SEAT WHOSE REASON TO GO HAS PASSED TAKES TURNS AGAIN. The selector is widened again
// while the turn is at work: the seat stays, its mailbox is opened by the next renew, and
// the end of the turn gives nothing up.
//
// Mutations: keep the reason past the pass that no longer finds it, and the seat takes no
// turn here again; let that pass open the mailbox without the renew's edge recorded, and
// it is opened never or twice.
func TestASeatWhoseReasonToGoHasPassedTakesTurnsAgain(t *testing.T) {
	t.Parallel()
	w := newMovingCompany(t, "ceo")
	w.seats[0].Placement = placement.SeatPlacement{Node: "node-b"}
	w.h.Sweep(w.f.ctx)
	wantAdmits(t, w.h, "ceo", false)

	w.seats[0].Placement = placement.SeatPlacement{}
	w.h.Sweep(w.f.ctx)
	wantAdmits(t, w.h, "ceo", true)
	w.h.Heartbeat(w.f.ctx)
	w.h.Heartbeat(w.f.ctx)
	wantStrings(t, w.hooks.admissioned(), []string{"ceo:false", "ceo:true"}, "admission edges")

	w.working["ceo"] = false
	w.h.Sweep(w.f.ctx)
	wantHeld(t, w.h, "ceo")
	wantStrings(t, w.hooks.released(), nil, "releases")
}

// A SEAT FOUND UNPREPARED WHILE A PASS RUNS STAYS CLOSED. The engine finds it, beside the
// pass, and no pass finds it again: one that reopened it, having looked at the seat
// already, would let it take work it was never prepared for.
//
// Mutation: let the pass reopen every seat it did not itself give up, and ceo takes turns.
func TestASeatFoundUnpreparedWhileAPassRunsStaysClosed(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	var h *Host
	var found bool
	h = f.newHost("node-a", Config{Seats: seatsNamed("ceo"), AtWork: func(string) bool {
		// ASKED BY THE SHED, which is past the pass's own look at every seat.
		if found {
			found = false
			h.Release(f.ctx, "ceo", ReasonUnprepared)
		}
		return true
	}})
	h.renewNodePresence(f.ctx)
	h.Sweep(f.ctx)
	wantAdmits(t, h, "ceo", true)

	found = true
	h.Sweep(f.ctx)
	if found {
		t.Fatal("the premise: the pass asked what is at work")
	}
	wantAdmits(t, h, "ceo", false)
	wantHeld(t, h, "ceo")
}

// A STOP AND A FENCED RELEASE WAIT FOR NO TURN: the drain before a stop has waited for
// the node's turns, and a fenced one has lost the right to let any finish.
//
// Mutations: have [Host.ReleaseAll] ask what is at work, and a drain that was cut short
// keeps the seats whose turns did not end; ask it of a fenced release, and a node that
// must stop serving a seat now goes on.
func TestAStopAndAFencedReleaseWaitForNoTurn(t *testing.T) {
	t.Parallel()
	w := newMovingCompany(t, "ceo", "eng")
	if !w.h.Release(w.f.ctx, "ceo", ReasonPosture) {
		t.Error("a fenced release waited for a turn")
	}
	w.h.ReleaseAll(w.f.ctx, ReasonDrain)
	wantHeld(t, w.h)
	wantStrings(t, w.hooks.released(), []string{"ceo:posture", "eng:drain"}, "releases")
}

// OF THE SEATS ABOVE ITS SHARE A NODE GIVES BACK THOSE WITH NO TURN AT WORK FIRST: one
// with a turn would hold the shed until that turn is over, with a seat beside it that can
// go now.
//
// Mutation: order them by handle alone, and the pass closes s0 and s1 to wait for them.
func TestAShedTakesTheSeatsWithNoTurnAtWorkFirst(t *testing.T) {
	t.Parallel()
	w := newMovingCompany(t, "s0", "s1", "s2", "s3")
	w.working["s2"], w.working["s3"] = false, false

	w.f.present("node-b", time.Hour, placement.NodeProfile{})
	w.h.Sweep(w.f.ctx)
	wantStrings(t, w.hooks.released(), []string{"s2:drain", "s3:drain"}, "releases")
	wantAdmits(t, w.h, "s0", true)
	wantAdmits(t, w.h, "s1", true)
}

// THE FIRST TURN TO END MAKES THE ROOM: with every seat of the group at work the pass
// closes one to wait for it, and once another's turn is over that one goes instead and
// the closed one takes turns again.
//
// Mutation: hold on to the seat closed first, and eng, idle, waits for ceo's turn.
func TestTheFirstSeatToGoIdleMakesTheRoom(t *testing.T) {
	t.Parallel()
	w := newMovingCompany(t, "ceo", "eng")
	w.f.present("node-b", time.Hour, placement.NodeProfile{})
	w.h.Sweep(w.f.ctx)
	wantStrings(t, w.hooks.released(), nil, "releases with both at work")
	wantAdmits(t, w.h, "ceo", false)
	wantAdmits(t, w.h, "eng", true)

	w.working["eng"] = false
	w.h.Sweep(w.f.ctx)
	wantStrings(t, w.hooks.released(), []string{"eng:drain"}, "releases")
	wantAdmits(t, w.h, "ceo", true)

	// AND THE SEAT GIVEN BACK IS A PEER'S TO TAKE.
	taken, _, err := w.f.store.TryAcquire(w.f.ctx, seatResource("eng"), coord.AcquireOptions{
		Owner: "node-b:1", TTL: time.Minute, Protocol: coord.ProtocolVersion,
	})
	if err != nil || taken == nil {
		t.Errorf("node-b took eng: %+v, %v, want its lease free", taken, err)
	}
}
