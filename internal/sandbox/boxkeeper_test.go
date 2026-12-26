package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"
)

// movedSeat is a settled run whose box is on node-a and whose seat node-b holds by now: host is the
// rig's own coordinator, holder the other node's, on the same store and log.
type movedSeat struct {
	*coordRig
	host, holder *Coordinator
	logbook      *conversationLog
	provider     *keepingProvider
	records      *keptStore
	run          PendingRun
	// at is where the holder finds the host, atErr why it can't say.
	at    BoxHost
	atErr error
}

// hostBoot is the host's process, as its presence and its keeps name it.
const hostBoot = "node-a:1"

//fixedwait:bubble
func newMovedSeat(t *testing.T) *movedSeat {
	t.Helper()
	rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
	launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
	s := &movedSeat{coordRig: rig, host: rig.coordinator, logbook: logbook, provider: provider, records: records,
		run: decideSettled(t, rig, "t2", CaptureLanded), at: BoxHost{Boot: hostBoot}}
	owesEnd(t, rig, "t2")
	s.host.incarnation, s.host.lease = hostBoot, notLeased

	opts, lease := rig.opts, Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
	opts.Lease = leased(lease)
	opts.BoxHost = func(context.Context, string) (BoxHost, error) { return s.at, s.atErr }
	holder, err := NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(holder.Stop)
	holder.SetManager(m)
	holder.node, holder.keep, holder.sessions, holder.restore = "node-b", s.host.keep, s.host.sessions, s.host.restore
	holder.seatCap = func(string) int { return 2 }
	holder.kept.heads, holder.kept.meter = s.host.kept.heads, s.host.kept.meter
	s.holder = holder
	if err := holder.RecoverSeat(t.Context(), "swe", lease.Owner, lease.Epoch, rigInbox, nil); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	return s
}

// look is the holder's next look after d.
func (s *movedSeat) look(d time.Duration) {
	s.now = s.now.Add(d)
	s.fireRetries()
}

// waits reports whether the holder still waits for the box: its row stands, not done with.
func (s *movedSeat) waits() bool { return !s.gone("t2") && !s.get("t2").BoxDone }

// A HOLDER WAITS FOR AS LONG AS SOMEBODY MAY KEEP THE BOX, AND NO LONGER. Each case is a series of
// its looks.
//
// Mutations: count from the holder's first look, or go on counting over another process or a
// silent store, and a host that just came back loses the box; take a node that starts again, or one
// that can't be read, for gone, and the same; take a keeper's word for ever, and a stuck one holds
// the conversation until the box's age.
func TestAHolderWaitsForABoxsHostAsLongAsItMayKeepIt(t *testing.T) {
	t.Parallel()
	const moment = time.Second
	runs := func(boot string) func(*movedSeat) {
		return func(s *movedSeat) { s.at, s.atErr = BoxHost{Boot: boot}, nil }
	}
	starting := func(s *movedSeat) { s.at, s.atErr = BoxHost{Returns: true}, nil }
	unread := func(s *movedSeat) { s.at, s.atErr = BoxHost{}, errors.New("no answer") }
	gone := func(s *movedSeat) { s.at, s.atErr = BoxHost{}, nil }
	says := func(boot string) func(*movedSeat) {
		return func(s *movedSeat) {
			marked, err := s.pending.MarkBoxKeeper(s.t.Context(), "t2", s.run.Ending.ID, "node-a", boot)
			if err != nil || !marked {
				s.t.Fatalf("MarkBoxKeeper = %v, %v", marked, err)
			}
		}
	}
	type step struct {
		after time.Duration
		do    func(*movedSeat)
		waits bool
	}
	for name, steps := range map[string][]step{
		"a host that never begins": {
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, waits: true}, {after: moment}},
		"a host that is gone":        {{do: gone}},
		"a host that goes meanwhile": {{do: runs(hostBoot), waits: true}, {after: moment, do: gone}},
		"a host that takes long to start": {
			{do: starting, waits: true}, {after: 10 * boxKeeperWait, waits: true},
			{after: moment, do: runs("node-a:2"), waits: true}, {after: boxKeeperWait - moment, waits: true},
			{after: moment}},
		"another process of the host": {
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, do: runs("node-a:2"), waits: true},
			{after: boxKeeperWait - moment, waits: true}, {after: moment}},
		"a host that can't be read": {
			{do: unread, waits: true}, {after: 10 * boxKeeperWait, waits: true}, {after: moment, do: gone}},
		"a silence in between": {
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, do: unread, waits: true},
			{after: moment, do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, waits: true},
			{after: moment}},
		"a keeper at work": {
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent - moment, waits: true}, {after: moment}},
		"a keeper that says so again": {
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent - moment, waits: true}, {do: says(hostBoot), waits: true},
			{after: boxKeeperSilent - moment, waits: true}, {after: moment}},
		"a keeper whose process ended": {
			{do: says("node-a:0"), waits: true}, {after: boxKeeperWait - moment, waits: true}, {after: moment}},
		"a box past its age": {{do: starting, waits: true}, {after: KeptBoxMaxAge}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				for i, step := range steps {
					if step.do != nil {
						step.do(s)
					}
					s.look(step.after)
					if got := s.waits(); got != step.waits {
						t.Fatalf("at look %d the holder waits %v, want %v", i+1, got, step.waits)
					}
				}
				if !s.gone("t2") || s.logbook.endingOf("t2").KeptOn != "" {
					t.Errorf("the ending finished %v and names %q; want it finished, naming nobody", s.gone("t2"),
						s.logbook.endingOf("t2").KeptOn)
				}
			})
		})
	}
}
