package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
	// store is the holder's, for a case that silences it.
	store *mutedStore
	// at is where the holder finds the host, atErr why it can't say.
	at    BoxHost
	atErr error
}

// hostBoot is the host's process, as its presence and its keeps name it.
const hostBoot = "node-a:1"

//fixedwait:bubble
func newMovedSeat(t *testing.T) *movedSeat {
	t.Helper()
	return movedSeatAfter(t, func(*coordRig) {})
}

// movedSeatAfter is [newMovedSeat] with meanwhile done once the run suspended, before it settles.
//
//fixedwait:bubble
func movedSeatAfter(t *testing.T, meanwhile func(*coordRig)) *movedSeat {
	t.Helper()
	return movedSeatOf(t, func(p *keepingProvider) Provider { return p }, meanwhile)
}

// movedSeatOf is [movedSeatAfter] whose cell is cell over its keeping provider.
//
//fixedwait:bubble
func movedSeatOf(t *testing.T, cell func(*keepingProvider) Provider, meanwhile func(*coordRig)) *movedSeat {
	t.Helper()
	rig, logbook, provider, records, _, m := keepingNodeOf(t, 32<<30, cell)
	launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
	rig.suspend("t2")
	meanwhile(rig)
	s := &movedSeat{coordRig: rig, host: rig.coordinator, logbook: logbook, provider: provider, records: records,
		run: settle(t, rig, "t2", CaptureLanded), at: BoxHost{Boot: hostBoot}}
	owesEnd(t, rig, "t2")
	s.host.incarnation, s.host.lease = hostBoot, notLeased

	opts, lease := rig.opts, Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
	s.store = &mutedStore{PendingStore: opts.Pending}
	opts.Pending = s.store
	opts.Lease = leased(lease)
	opts.BoxHost = func(context.Context, string) (BoxHost, error) { return s.at, s.atErr }
	holder, err := NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(holder.Stop)
	holder.SetManager(m)
	holder.node, holder.keep, holder.sessions, holder.restore = "node-b", s.host.keep, s.host.sessions, s.host.restore
	// A SLOT TO SPARE, so that a held seat is one that owes something.
	s.host.seatCap = func(string) int { return 2 }
	holder.seatCap = s.host.seatCap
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

// looks is every look the holder makes in d, the last at its end.
func (s *movedSeat) looks(d time.Duration) {
	for ; d > boxHostLook; d -= boxHostLook {
		s.look(boxHostLook)
	}
	s.look(d)
}

// mutedStore is the holder's runs store, which while muted answers the first answers calls of a look
// alone: of the read of the row, the decision made again, the row's read after it and the clock's.
type mutedStore struct {
	PendingStore
	muted   bool
	answers int
	asked   int
}

func (s *mutedStore) silent() bool {
	if !s.muted {
		return false
	}
	if s.asked++; s.asked <= s.answers {
		return false
	}
	s.asked = 0
	return true
}

func (s *mutedStore) Get(ctx context.Context, turnID string) (PendingRun, bool, error) {
	if s.silent() {
		return PendingRun{}, false, errStoreUnanswered
	}
	return s.PendingStore.Get(ctx, turnID)
}

func (s *mutedStore) DecideEnding(ctx context.Context, turnID string, d Decision) (PendingRun, bool, error) {
	if s.silent() {
		return PendingRun{}, false, errStoreUnanswered
	}
	return s.PendingStore.DecideEnding(ctx, turnID, d)
}

func (s *mutedStore) RunsNow(ctx context.Context) (coord.StoreNow[coord.InRuns], error) {
	if s.silent() {
		return coord.StoreNow[coord.InRuns]{}, errStoreUnanswered
	}
	return s.PendingStore.RunsNow(ctx)
}

// pass is one pass of the host's waiter over the runs, its keeps run to their end.
func (s *movedSeat) pass(t *testing.T) {
	t.Helper()
	runs, err := s.pending.ListActive(t.Context())
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	s.host.KeepHosted(t.Context(), runs, true)
	synctest.Wait()
}

// waits reports whether the holder still waits for the box: its row stands, not done with.
func (s *movedSeat) waits() bool { return !s.gone("t2") && !s.get("t2").BoxDone }

func (s *movedSeat) killed() bool { return slices.Contains(s.provider.KilledIDs(), s.run.SandboxID) }

func (s *movedSeat) recorded() bool {
	_, kept := s.records.record(s.run.SandboxID)
	return kept
}

// THE BOX STEP IS THE HOST'S, WHOEVER HOLDS THE SEAT: a seat that moves before its box is kept
// costs the conversation no work, and the turn's end, which the new holder writes, names the node
// that kept it. Only the run's slot and conversation wait meanwhile.
//
// Mutations: let the holder finish without it, or the host pass by a box of a seat it doesn't hold,
// and the box goes; leave the row's node off the end, and the next turn isn't told where it is; wait
// with the run's session open, or without telling the host.
func TestABoxIsKeptByItsHostWhenItsSeatHasMoved(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		s := newMovedSeat(t)
		var ended, nudged []string
		s.holder.ended = func(turn string) { ended = append(ended, turn) }
		s.holder.nudge = func(_ context.Context, n Nudge) { nudged = append(nudged, n.TurnID) }
		s.look(0)
		if !s.waits() {
			t.Fatal("the new holder didn't wait for the box's host")
		}
		if want := []string{"t2"}; !slices.Equal(ended, want) || !slices.Equal(nudged, want) {
			t.Errorf("waiting, the holder ended the sessions of %v and told the host of %v; want t2's, both", ended, nudged)
		}
		s.holder.mu.Lock()
		held := s.holder.wantsHoldLocked("swe")
		s.holder.mu.Unlock()
		if held {
			t.Error("the whole seat waits for the box, want its conversation alone")
		}
		s.pass(t)
		if row := s.get("t2"); !row.BoxDone || row.BoxKeptOn != "node-a" || !s.recorded() {
			t.Fatalf("after its pass the row says done %v, kept on %q, and the box is recorded %v; want it kept on node-a",
				row.BoxDone, row.BoxKeptOn, s.recorded())
		}
		s.look(boxHostLook)
		if !s.gone("t2") || s.killed() {
			t.Fatalf("the ending finished %v, the box was deleted %v; want it finished and the box there",
				s.gone("t2"), s.killed())
		}
		if on := s.logbook.endingOf("t2").KeptOn; on != "node-a" {
			t.Errorf("the turn's end names %q as its box's node, want node-a", on)
		}
	})
}

// A HOLDER WAITS FOR AS LONG AS SOMEBODY MAY KEEP THE BOX, AND NO LONGER. Each case is a series of
// its looks.
//
// ONLY TIME IN WHICH IT WAS ANSWERED COUNTS FOR THE HOST'S SILENCE, whichever of its reads failed: a
// store silent for the holder took no word from the host either. That silence ends the wait on a count
// of its own, as it ends a keep's.
//
// Mutations: count from the holder's first look, or go on counting over another process, a silent
// store or a holder that stood still, and a host that lives loses the box; let the box go at a
// keeper's old word alone, and the same; take a node that starts again, or one that can't be read,
// for gone, and the same; take a keeper's word for ever, and a stuck one holds the conversation until
// the box's age, as one that can't be read does where its silence has no count.
func TestAHolderWaitsForABoxsHostAsLongAsItMayKeepIt(t *testing.T) {
	t.Parallel()
	const moment = time.Second
	runs := func(boot string) func(*movedSeat) {
		return func(s *movedSeat) { s.at, s.atErr = BoxHost{Boot: boot}, nil }
	}
	starting := func(s *movedSeat) { s.at, s.atErr = BoxHost{Awaited: "is starting again"}, nil }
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
	mute := func(answers int) func(*movedSeat) {
		return func(s *movedSeat) { s.store.muted, s.store.answers, s.store.asked = true, answers, 0 }
	}
	answered := func(s *movedSeat) { s.store.muted = false }
	type step struct {
		after time.Duration
		do    func(*movedSeat)
		// once is one look at the end of after, by a holder that made none before.
		once  bool
		waits bool
	}
	// counted is a count from here to its end.
	counted := []step{{after: boxKeeperWait - moment, waits: true}, {after: moment}}
	for name, steps := range map[string][]step{
		"a host that never begins": {
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, waits: true}, {after: moment}},
		"a host that is gone":        {{do: gone}},
		"a host that goes meanwhile": {{do: runs(hostBoot), waits: true}, {after: moment, do: gone}},
		"a host that takes long to start": {
			{do: starting, waits: true}, {after: 10 * boxKeeperWait, waits: true},
			{after: moment, do: runs("node-a:2"), waits: true}, {after: boxKeeperWait - moment, waits: true},
			{after: moment}},
		"another process of the host": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait - moment, waits: true},
			{after: moment, do: runs("node-a:2"), waits: true}}, counted...),
		"a host that can't be read": {
			{do: unread, waits: true}, {after: keepUnlookedFor - moment, waits: true}, {after: moment}},
		"a clock that can't be read": {
			{do: mute(3), waits: true}, {after: keepUnlookedFor - moment, waits: true}, {after: moment}},
		"a host read in between": {
			{do: unread, waits: true}, {after: keepUnlookedFor - moment, waits: true}, {do: starting, waits: true},
			{do: unread, waits: true}, {after: keepUnlookedFor - moment, waits: true}, {after: moment}},
		"a host that can't be read, its keeper at work": {
			{do: says(hostBoot), waits: true}, {do: unread, waits: true}, {after: boxKeeperSilent - moment, waits: true},
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent - moment, waits: true}, {after: moment}},
		"a silence in between": append([]step{
			{do: runs(hostBoot), waits: true}, {after: 2 * time.Minute, waits: true},
			{after: 65 * time.Second, do: unread, waits: true}, {after: moment, do: runs(hostBoot), waits: true}}, counted...),
		"a silence too short to matter": {
			{do: runs(hostBoot), waits: true}, {after: 2 * time.Minute, waits: true},
			{after: 50 * time.Second, do: unread, waits: true}, {after: 10 * time.Second, do: runs(hostBoot)}},
		"a store silent for all that time": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait, do: mute(0), waits: true},
			{after: moment, do: answered, waits: true}}, counted...),
		"a store silent from a look's decision on": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait, do: mute(1), waits: true},
			{after: moment, do: answered, waits: true}}, counted...),
		"a store silent from a look's second read on": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait, do: mute(2), waits: true},
			{after: moment, do: answered, waits: true}}, counted...),
		"a store silent at its clock": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait, do: mute(3), waits: true},
			{after: moment, do: answered, waits: true}}, counted...),
		"a holder that stood still": append([]step{
			{do: runs(hostBoot), waits: true}, {after: boxKeeperWait, once: true, waits: true}}, counted...),
		"a keeper at work": append([]step{
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent - moment, waits: true},
			{after: moment, waits: true}}, counted...),
		"a keeper that says so again": append([]step{
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent - moment, waits: true}, {do: says(hostBoot), waits: true},
			{after: boxKeeperSilent - moment, waits: true}, {after: moment, waits: true}}, counted...),
		"a keeper that could say nothing to a silent store": append([]step{
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent, do: mute(0), waits: true},
			{after: moment, do: answered, waits: true}, {after: boxKeeperWait - moment, waits: true},
			{do: says(hostBoot), waits: true}, {after: boxKeeperSilent, waits: true}}, counted...),
		"a keeper whose process ended": {
			{do: says("node-a:0"), waits: true}, {after: boxKeeperWait - moment, waits: true}, {after: moment}},
		"a box past its age": {{do: starting, waits: true}, {after: KeptBoxMaxAge, once: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				for i, step := range steps {
					if step.do != nil {
						step.do(s)
					}
					if step.once {
						s.look(step.after)
					} else {
						s.looks(step.after)
					}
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

// A WAIT FOR A BOX'S HOST IS SAID ONCE, with the node: an operator finds what a conversation waits for,
// whatever the wait goes through. For the alarm it is one wait from its first look on, with what the
// last one found, and none once the box is let go.
//
// Mutations: say none, or one a look; have a count that starts over say it again, or begin the wait
// anew; keep the first look's cause; count a wait that is over.
func TestAWaitForABoxsHostIsSaidOnce(t *testing.T) {
	logs := captureLogs(t)
	inBubble(t, func(t *testing.T) {
		s := newMovedSeat(t)
		var began time.Time
		for _, at := range []BoxHost{{Boot: hostBoot}, {Awaited: "is starting again"}, {Awaited: "is starting again"}, {Boot: "node-a:2"}} {
			s.at = at
			if s.look(boxHostLook); !s.waits() {
				t.Fatalf("the holder let the box go with its host %+v", at)
			}
			waits := s.holder.HostWaits()
			if began.IsZero() {
				began = waits.Since
			}
			if waits.Boxes != 1 || waits.Seat != "swe" || !waits.Since.Equal(began) || !strings.Contains(waits.Why, "node-a") ||
				strings.Contains(waits.Why, "evicting") != (at.Awaited != "") {
				t.Errorf("with its host %+v the alarm is told %+v, want one wait since %v", at, waits, began)
			}
		}
		s.at = BoxHost{}
		if s.look(boxHostLook); s.holder.HostWaits() != (HostWaits{}) {
			t.Errorf("with the box let go the alarm is told %+v, want nothing", s.holder.HostWaits())
		}
	})
	said := slices.DeleteFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return !strings.Contains(line, "sandbox_box_host_awaited")
	})
	if len(said) != 1 || !strings.Contains(said[0], "node=node-a") || !strings.Contains(said[0], "turn_id=t2") {
		t.Errorf("the wait was said as %q, want one line naming the run and its node", said)
	}
}

// lostMark is a store whose first mark of a box done with lands and answers err, or with none that
// the row is marked already, as a write sent twice does.
type lostMark struct {
	PendingStore
	err  error
	lost bool
}

func (s *lostMark) MarkBoxDone(ctx context.Context, turn, ending, keptOn string) (bool, error) {
	marked, err := s.PendingStore.MarkBoxDone(ctx, turn, ending, keptOn)
	if err == nil && marked && !s.lost {
		s.lost = true
		return false, s.err
	}
	return marked, err
}

// A REFUSED MARK ISN'T YET A BOX SOMEBODY LET GO: the host's own first try may have landed with its
// answer lost, and the holder finished on it. The row says who decided, and where it is gone the
// turn's end does; what isn't read, or isn't there yet, decides nothing.
//
// Mutations: drop the box on a refused mark, and the one the turn's end names is deleted; or on an
// end not read, or on a log without the turn while the row names this node; never ask, or not after a
// mark that failed, and a box nobody is told of lies on the node until its age.
func TestAHostAsksWhoseABoxIsBeforeItDropsIt(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{"answered with an error": errRefusedCall, "answered as marked": nil} {
		t.Run("its own mark, landed and "+name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				s.host.pending = &lostMark{PendingStore: s.pending, err: answer}
				s.pass(t)
				s.pass(t)
				if row := s.get("t2"); row.BoxKeptOn != "node-a" || !s.recorded() || s.killed() {
					t.Errorf("the row names %q, the box is recorded %v and deleted %v; want it kept", row.BoxKeptOn,
						s.recorded(), s.killed())
				}
			})
		})
	}
	t.Run("its own mark, landed and lost, and the holder's end naming it", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.host.pending = &lostMark{PendingStore: s.pending, err: errRefusedCall}
			s.pass(t)
			s.look(boxHostLook)
			if row, _ := s.logbook.row("t2"); !s.gone("t2") || row.KeptOn != "node-a" {
				t.Fatalf("the premise: the holder's end names %q, want node-a", row.KeptOn)
			}
			s.pass(t)
			if !s.recorded() || s.killed() || len(s.host.unsaid) != 0 {
				t.Errorf("the box is recorded %v and deleted %v, and %d are still asked for; want it kept and none",
					s.recorded(), s.killed(), len(s.host.unsaid))
			}
		})
	})
	t.Run("its own mark, landed and lost, and the log without the turn yet", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.host.pending = &lostMark{PendingStore: s.pending, err: errRefusedCall}
			s.pass(t)
			if on := s.get("t2").BoxKeptOn; on != "node-a" || len(s.host.unsaid) != 1 {
				t.Fatalf("the premise: the row names %q and %d are asked for, want node-a and one", on, len(s.host.unsaid))
			}
			s.logbook.mu.Lock()
			begun := s.logbook.rows["t2"]
			delete(s.logbook.rows, "t2")
			s.logbook.mu.Unlock()
			s.pass(t)
			if !s.recorded() || s.killed() {
				t.Fatalf("the box is recorded %v and deleted %v; want the one its row names kept", s.recorded(), s.killed())
			}
			s.logbook.mu.Lock()
			s.logbook.rows["t2"] = begun
			s.logbook.mu.Unlock()
			s.look(boxHostLook)
			s.pass(t)
			if !s.gone("t2") || !s.recorded() || s.killed() || len(s.host.unsaid) != 0 {
				t.Errorf("the row gone %v, the box recorded %v and deleted %v, %d still asked for; want it kept and none",
					s.gone("t2"), s.recorded(), s.killed(), len(s.host.unsaid))
			}
		})
	})
	t.Run("its mark failed, let go by the holder since", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxDone"}}
			s.pass(t)
			if !s.recorded() || !s.waits() {
				t.Fatalf("the premise: the box is recorded %v and waited for %v, want it kept and not said",
					s.recorded(), s.waits())
			}
			s.at = BoxHost{}
			s.look(boxHostLook)
			if !s.gone("t2") {
				t.Fatal("the premise: the holder didn't finish without the box")
			}
			s.host.pending = s.pending
			s.pass(t)
			if s.recorded() || !s.killed() {
				t.Errorf("the box is recorded %v and deleted %v; want it gone, its turn's end naming nobody",
					s.recorded(), s.killed())
			}
		})
	})
	t.Run("let go by the holder meanwhile", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.provider.onKeep = func(ctx context.Context) error {
				_, err := s.pending.MarkBoxDone(ctx, "t2", s.run.Ending.ID, "")
				return err
			}
			s.pass(t)
			if s.recorded() || !s.killed() {
				t.Errorf("the box is recorded %v and deleted %v; want it gone, its row naming nobody", s.recorded(),
					s.killed())
			}
		})
	})
	for name, tc := range map[string]struct {
		keptOn string
		stays  bool
	}{
		"its row gone, its end naming this node": {keptOn: "node-a", stays: true},
		"its row gone, its end naming nobody":    {},
		"its row gone, its end naming another":   {keptOn: "node-c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				owed := s.get("t2").OwedEnd
				s.provider.onKeep = func(ctx context.Context) error {
					if _, err := s.pending.ClearEnd(ctx, "t2", owed); err != nil {
						return err
					}
					_, _, err := s.pending.Finish(ctx, "t2", s.run.Ending.ID)
					return err
				}
				s.pass(t)
				if !s.gone("t2") || !s.recorded() || s.killed() {
					t.Fatal("with the turn's end not there yet, the box went; want it to stay")
				}
				s.logbook.mu.Lock()
				row := s.logbook.rows["t2"]
				row.EndedAt, row.KeptOn = s.now, tc.keptOn
				s.logbook.rows["t2"], s.logbook.unread = row, true
				s.logbook.mu.Unlock()
				s.pass(t)
				if !s.recorded() || s.killed() {
					t.Fatal("with the turn's end unread, the box went; want it to stay")
				}
				s.logbook.mu.Lock()
				s.logbook.unread = false
				s.logbook.mu.Unlock()
				s.pass(t)
				if s.recorded() != tc.stays || s.killed() == tc.stays {
					t.Errorf("the box is recorded %v and deleted %v; want it to stay %v", s.recorded(), s.killed(), tc.stays)
				}
			})
		})
	}
}

// letGoUnsaid is a moved seat whose host kept the box and couldn't say so, and whose row is gone.
//
//fixedwait:bubble
func letGoUnsaid(t *testing.T) *movedSeat {
	t.Helper()
	s := newMovedSeat(t)
	s.letGoUnsaid(t)
	return s
}

// letGoUnsaid has s's host keep the box and fail to say so, and the row go.
func (s *movedSeat) letGoUnsaid(t *testing.T) {
	t.Helper()
	s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxDone"}}
	s.pass(t)
	owed := s.get("t2").OwedEnd
	if _, err := s.pending.ClearEnd(t.Context(), "t2", owed); err != nil {
		t.Fatalf("ClearEnd: %v", err)
	}
	if _, _, err := s.pending.Finish(t.Context(), "t2", s.run.Ending.ID); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	s.host.pending = s.pending
	if !s.gone("t2") || !s.recorded() || len(s.host.unsaid) != 1 {
		t.Fatalf("the premise: the row is gone %v, the box recorded %v and %d asked for, want one", s.gone("t2"),
			s.recorded(), len(s.host.unsaid))
	}
}

// unnamedSeat is a moved seat whose run's end can't name its box's node: its cell records its boxes
// itself, or else a reader of the log reads no such name.
//
//fixedwait:bubble
func unnamedSeat(t *testing.T, ownCell bool) *movedSeat {
	t.Helper()
	if !ownCell {
		s := newMovedSeat(t)
		keptOnRead(s.coordRig, false)
		return s
	}
	own := newKeptStore()
	s := movedSeatOf(t, func(p *keepingProvider) Provider {
		return &selfRecordingProvider{keepingProvider: p, own: own}
	}, func(*coordRig) {})
	s.records = own
	return s
}

// AN END THAT CAN'T NAME A BOX'S NODE NAMES NOBODY, AND THAT CONDEMNS NO BOX: a node of the fleet
// still reads no such name, or the box's cell records it where every node reads it. So neither the
// holder's end names one, nor does the host take that silence for a box let go.
//
// Mutations: have the holder's end name the row's node whatever the readers or the cell; have the
// host settle an unsaid box by such an end.
func TestAnEndThatCannotNameABoxsNodeCondemnsNoBox(t *testing.T) {
	t.Parallel()
	for name, ownCell := range map[string]bool{
		"a reader of the log reads no such name": false, "its cell records its boxes itself": true} {
		t.Run(name+", the holder's end", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := unnamedSeat(t, ownCell)
				s.pass(t)
				if on := s.get("t2").BoxKeptOn; on != "node-a" {
					t.Fatalf("the premise: the row names %q, want node-a", on)
				}
				s.look(boxHostLook)
				if on := s.logbook.endingOf("t2").KeptOn; !s.gone("t2") || on != "" || !s.recorded() || s.killed() {
					t.Errorf("the end names %q (the row gone %v), the box is recorded %v and deleted %v; want nobody "+
						"named and the box there", on, s.gone("t2"), s.recorded(), s.killed())
				}
			})
		})
		t.Run(name+", an unsaid box", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := unnamedSeat(t, ownCell)
				s.letGoUnsaid(t)
				s.logbook.mu.Lock()
				row := s.logbook.rows["t2"]
				row.EndedAt, row.KeptOn = s.now, ""
				s.logbook.rows["t2"] = row
				s.logbook.mu.Unlock()
				s.pass(t)
				if !s.recorded() || s.killed() {
					t.Errorf("the box is recorded %v and deleted %v; want it there", s.recorded(), s.killed())
				}
			})
		})
	}
}

// markedThen is a store whose keeper's mark lands, and then runs then.
type markedThen struct {
	PendingStore
	then func(context.Context) error
}

func (s *markedThen) MarkBoxKeeper(ctx context.Context, turn, ending, node, boot string) (bool, error) {
	marked, err := s.PendingStore.MarkBoxKeeper(ctx, turn, ending, node, boot)
	if err == nil {
		err = s.then(ctx)
	}
	return marked, err
}

// A HOST BEGINS NO KEEP IT CAN'T FINISH, NOR ONE NOBODY WAITS FOR: a keep stops the box and cleans
// its home, so a node that stops, one whose word that it is at it was refused, and one whose holder
// let the box go since leave it as it is.
//
// Mutations: begin on a coordinator that stopped, which waits for no such keep; begin on a refused
// mark, and the holder lets a box go that is being kept; go by the run as it was listed.
func TestAHostBeginsNoKeepNobodyWaitsFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(*movedSeat)
		// said is whether the row names the host as at the keep.
		said bool
	}{
		"its node stops": {before: func(s *movedSeat) { s.host.Stop() }},
		"its word was refused": {before: func(s *movedSeat) {
			s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxKeeper"}}
		}},
		"the holder let the box go since": {said: true, before: func(s *movedSeat) {
			s.host.pending = &markedThen{PendingStore: s.pending, then: func(ctx context.Context) error {
				_, err := s.pending.MarkBoxDone(ctx, "t2", s.run.Ending.ID, "")
				return err
			}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				keeps := 0
				s.provider.onKeep = func(context.Context) error { keeps++; return nil }
				tc.before(s)
				s.pass(t)
				if said := s.get("t2").BoxKeeper != nil; keeps != 0 || said != tc.said || s.recorded() {
					t.Errorf("%d keeps were begun, the row names a keeper %v and the box is recorded %v; want none, %v "+
						"and not", keeps, said, s.recorded(), tc.said)
				}
			})
		})
	}
}

// AN UNSAID BOX IS ASKED FOR ONLY WHILE AN ANSWER MAY COME, and the log itself, which each ask writes
// a record, only before the box goes: a turn it holds no row of is named by nobody.
//
// Mutations: take a turn the log doesn't hold for one not read, and it is asked for ever; ask the log
// before its copy, and every pass writes it a record; keep an entry whose record is gone.
func TestAnUnsaidBoxIsAskedForNoLongerThanAnAnswerMayCome(t *testing.T) {
	t.Parallel()
	const passes = 20
	for name, tc := range map[string]struct {
		since   func(*movedSeat)
		asks    int
		waits   bool
		dropped bool
	}{
		"the turn's end not there yet": {since: func(*movedSeat) {}, waits: true},
		"no row of the turn on the log": {since: func(s *movedSeat) {
			s.logbook.mu.Lock()
			defer s.logbook.mu.Unlock()
			delete(s.logbook.rows, "t2")
		}, asks: 1, dropped: true},
		"its record gone": {since: func(s *movedSeat) { s.records.wipe() }},
		"taken by its conversation's next turn": {since: func(s *movedSeat) {
			r, _ := s.records.record(s.run.SandboxID)
			_, _ = s.records.Take(context.Background(), r, "t3", "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := letGoUnsaid(t)
				tc.since(s)
				before := s.logbook.asks
				for range passes {
					s.pass(t)
				}
				if got := s.logbook.asks - before; got != tc.asks || (len(s.host.unsaid) == 1) != tc.waits {
					t.Errorf("%d passes asked the log %d times and %d boxes are still asked for; want %d, still asked %v",
						passes, got, len(s.host.unsaid), tc.asks, tc.waits)
				}
				if s.killed() != tc.dropped {
					t.Errorf("the box is deleted %v, want %v", s.killed(), tc.dropped)
				}
			})
		})
	}
	t.Run("its row still to say so", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxDone"}}
			s.logbook.mu.Lock()
			delete(s.logbook.rows, "t2")
			s.logbook.mu.Unlock()
			s.pass(t)
			s.pass(t)
			if !s.recorded() || s.killed() {
				t.Errorf("the box is recorded %v and deleted %v; want it kept, its row not marked yet", s.recorded(), s.killed())
			}
		})
	})
}

// slowLog is the host's executor log, which says as it is first asked whether the row named a keeper.
type slowLog struct {
	SessionRestore
	asked func()
}

func (l slowLog) CopiedSession(ctx context.Context, handle, turn string) (executorkeep.TurnRow, error) {
	l.asked()
	return l.SessionRestore.CopiedSession(ctx, handle, turn)
}

// A HOST SAYS IT IS AT A KEEP BEFORE IT ASKS THE LOG OF ANOTHER BOX: a slow log would hold up the word
// a holder goes by.
//
// Mutation: settle the unsaid boxes first.
func TestAHostSaysItIsAtTheKeepBeforeItAsksTheLog(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		s := newMovedSeat(t)
		if err := s.records.Keep(t.Context(), KeptBox{Box: "box-other", Turn: "t-other", Handle: "swe",
			Placement: Placement(s.run.Placement)}); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		s.host.unsaid["t-other"] = unsaidKeep{handle: "swe", turn: "t-other", box: "box-other",
			placement: Placement(s.run.Placement)}
		asked := false
		s.host.restore = slowLog{SessionRestore: s.host.restore, asked: func() {
			if asked = true; s.get("t2").BoxKeeper == nil {
				t.Error("the log was asked before the host said that it is at the keep")
			}
		}}
		s.pass(t)
		if !asked {
			t.Fatal("the premise: the log was never asked")
		}
	})
}

// A BOX IS DROPPED ONLY AS IT WAS READ: between a look that found it waiting and the drop, a launch may
// have it for its own turn. One a launch or a poll writes in is left for the next pass.
//
// Mutations: drop it off the look alone, or beside what holds it.
func TestABoxIsDroppedOnlyAsItWasRead(t *testing.T) {
	t.Parallel()
	for name, drop := range map[string]struct {
		kept func(*testing.T, *movedSeat)
		pass func(*testing.T, *movedSeat)
	}{
		"no turn's end names it": {
			kept: func(t *testing.T, s *movedSeat) {
				s.letGoUnsaid(t)
				s.logbook.mu.Lock()
				defer s.logbook.mu.Unlock()
				delete(s.logbook.rows, "t2")
			},
			pass: func(t *testing.T, s *movedSeat) { s.pass(t) }},
		"past its age": {
			kept: func(t *testing.T, s *movedSeat) {
				s.pass(t)
				s.now = s.now.Add(KeptBoxMaxAge)
			},
			pass: func(t *testing.T, s *movedSeat) { s.host.WatchKept(t.Context()) }},
		"for room": {
			kept: func(t *testing.T, s *movedSeat) { s.pass(t) },
			pass: func(t *testing.T, s *movedSeat) {
				m := s.host.mgr()
				_, _ = s.host.roomFor(t.Context(), m, diskKeeperIn(m, Placement(s.run.Placement)), 32<<30)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				drop.kept(t, s)
				s.records.listed = func() {
					r, _ := s.records.record(s.run.SandboxID)
					if lost, err := s.records.Take(t.Context(), r, "t3", ""); err != nil || lost != "" {
						t.Errorf("Take: %q, %v", lost, err)
					}
				}
				drop.pass(t, s)
				if r, found := s.records.record(s.run.SandboxID); !found || r.TakenBy != "t3" || r.Gone != "" || s.killed() {
					t.Errorf("a box taken since the look has the record %+v and is deleted %v; want it the taker's", r, s.killed())
				}
			})
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				drop.kept(t, s)
				release, _ := s.host.boxClaims.try(s.run.SandboxID, "a launch")
				drop.pass(t, s)
				if r, found := s.records.record(s.run.SandboxID); !found || r.Gone != "" || s.killed() {
					t.Fatalf("a box written in was dropped: its record %+v, deleted %v", r, s.killed())
				}
				release()
				drop.pass(t, s)
				if !s.killed() {
					t.Error("the box stayed once nothing wrote in it, want the next pass to drop it")
				}
			})
		})
	}
}

// failingEnds is the executor log, which takes no turn's end.
type failingEnds struct{ SessionWrites }

func (failingEnds) End(context.Context, EndRecord) (LogAnswer, error) {
	return "", errRefusedCall
}

// A WAIT IS OVER ONCE ITS HOST HAS SPOKEN, or its run is gone: what is held of it goes, however long
// the ending's other steps take.
//
// Mutations: leave it until the seat goes, or until the end is recorded.
func TestAWaitForABoxsHostIsForgottenOnceItIsOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ over func(*testing.T, *movedSeat) }{
		"the box kept": {over: func(t *testing.T, s *movedSeat) { s.pass(t) }},
		"the box kept, the turn's end not recorded yet": {over: func(t *testing.T, s *movedSeat) {
			s.holder.sessions = failingEnds{s.holder.sessions}
			s.pass(t)
		}},
		"the run ended by somebody else": {over: func(t *testing.T, s *movedSeat) {
			owed := s.get("t2").OwedEnd
			if _, err := s.pending.ClearEnd(t.Context(), "t2", owed); err != nil {
				t.Fatalf("ClearEnd: %v", err)
			}
			if _, _, err := s.pending.Finish(t.Context(), "t2", s.run.Ending.ID); err != nil {
				t.Fatalf("Finish: %v", err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				s.look(boxHostLook)
				if len(s.holder.hostWaits) != 1 {
					t.Fatalf("the premise: %d waits, want one", len(s.holder.hostWaits))
				}
				tc.over(t, s)
				s.look(boxHostLook)
				if len(s.holder.hostWaits) != 0 {
					t.Errorf("%d waits are still held, want none", len(s.holder.hostWaits))
				}
			})
		})
	}
}

// A REMOVED SEAT'S RUN ENDS THOUGH ITS BOX IS ANOTHER NODE'S TO KEEP: no turn comes to continue in the
// box, so the retirement lets it go. Answered as ended while it waited, the run was never ended: the
// retirement gives the seat up, and with it the retry that would have.
//
// Mutations: wait for the host, as for a seat that goes on; take an unanswered mark, or another attempt
// at the ending, for one ended; leave a box's record behind, and the end names a box that is gone.
func TestARetirementLetsItsRunsBoxGo(t *testing.T) {
	t.Parallel()
	retire := func(t *testing.T, c *Coordinator) error {
		t.Helper()
		_, err := c.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", rigLease.Epoch+2)
		return err
	}
	ended := func(t *testing.T, s *movedSeat) {
		t.Helper()
		row, _ := s.logbook.row("t2")
		if !s.gone("t2") || row.EndedAt.IsZero() || row.KeptOn != "" {
			t.Errorf("the row is gone %v, the turn ended at %v and its end names %q; want it ended, naming nobody",
				s.gone("t2"), row.EndedAt, row.KeptOn)
		}
	}
	for name, at := range map[string]BoxHost{
		"its host starting again": {Awaited: "is starting again"},
		"its host yet to begin":   {Boot: hostBoot},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				s.at = at
				if err := retire(t, s.holder); err != nil {
					t.Errorf("RetireSeat: %v", err)
				}
				ended(t, s)
				s.pass(t)
				if s.recorded() {
					t.Error("the host kept the box after its run ended")
				}
			})
		})
	}
	t.Run("its host at the keep", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.provider.onKeep = func(context.Context) error {
				if err := retire(t, s.holder); err != nil {
					t.Errorf("RetireSeat: %v", err)
				}
				return nil
			}
			s.pass(t)
			ended(t, s)
			s.pass(t)
			if s.recorded() || !s.killed() {
				t.Errorf("the box is recorded %v and deleted %v; want it gone", s.recorded(), s.killed())
			}
		})
	})
	t.Run("the mark not answered", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.holder.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxDone"}}
			if err := retire(t, s.holder); err == nil || s.gone("t2") {
				t.Fatalf("RetireSeat: %v, the row gone %v; want an error and the row", err, s.gone("t2"))
			}
			s.holder.pending = s.pending
			if err := retire(t, s.holder); err != nil {
				t.Errorf("the next tick's RetireSeat: %v", err)
			}
			ended(t, s)
		})
	})
	t.Run("another attempt at the ending", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			if !s.holder.beginHosted("t2") {
				t.Fatal("the premise: the ending is not to be had")
			}
			if err := retire(t, s.holder); err == nil || s.gone("t2") {
				t.Errorf("RetireSeat: %v, the row gone %v; want an error and the row", err, s.gone("t2"))
			}
			s.holder.endFinishing("t2")
			s.holder.inflight.Done()
			if err := retire(t, s.holder); err != nil {
				t.Errorf("the next tick's RetireSeat: %v", err)
			}
			ended(t, s)
		})
	})
	t.Run("kept on this node, which could not say so", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			s := newMovedSeat(t)
			s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"MarkBoxDone"}}
			s.pass(t)
			if !s.recorded() {
				t.Fatal("the premise: the host kept no box")
			}
			s.host.pending = s.pending
			if err := retire(t, s.host); err != nil {
				t.Errorf("RetireSeat: %v", err)
			}
			ended(t, s)
			if s.recorded() || !s.killed() {
				t.Errorf("the box is recorded %v and deleted %v; want it gone", s.recorded(), s.killed())
			}
		})
	})
}

// A HOST SAYS IT IS AT THE KEEP BEFORE ANYTHING ELSE, AND AGAIN WHILE IT IS, once: a holder lets the
// box of a silent host go. A seat that comes back meets the keep at work and makes no second one.
//
// Mutations: say so after the keep, or never again, and a large home's box is let go under it; start
// one each pass, and two read one home.
func TestAHostSaysThatItIsAtTheKeep(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		s := newMovedSeat(t)
		let, keeps := make(chan struct{}), 0
		s.provider.onKeep = func(ctx context.Context) error {
			keeps++
			row, _, err := s.pending.Get(ctx, "t2")
			if k := row.BoxKeeper; err != nil || k == nil || k.Node != "node-a" || k.Boot != hostBoot {
				t.Errorf("as the home is read the row names the keeper %+v (%v), want this process", k, err)
			}
			<-let
			return nil
		}
		s.pass(t)
		if s.get("t2").BoxKeeper == nil {
			t.Fatal("the host named no keeper")
		}
		first := s.get("t2").BoxKeeper.At
		s.now = s.now.Add(boxKeeperSays - time.Second)
		s.pass(t)
		if at := s.get("t2").BoxKeeper.At; !at.Shown().Equal(first.Shown()) {
			t.Errorf("it said so again after %s, want every %s", boxKeeperSays-time.Second, boxKeeperSays)
		}
		s.now = s.now.Add(time.Second)
		s.pass(t)
		if at := s.get("t2").BoxKeeper.At; at.Shown().Equal(first.Shown()) {
			t.Errorf("it didn't say so again after %s", boxKeeperSays)
		}
		s.host.lease = leased(Fence{Owner: hostBoot, Epoch: rigLease.Epoch + 2})
		if err := s.host.RecoverSeat(t.Context(), "swe", hostBoot, rigLease.Epoch+2, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		s.fireRetries()
		close(let)
		synctest.Wait()
		if keeps != 1 || !s.recorded() {
			t.Errorf("the home was read %d times and the box recorded %v; want one keep", keeps, s.recorded())
		}
	})
}

// A HOST THAT KEEPS NO SUCH BOX SAYS SO AT ONCE, and deletes it: the conversation waits for nothing
// more. One that gets no answer tries for as long as for a seat of its own, and then decides as there.
//
// Mutations: leave the refusal to the holder's count, and the next message waits minutes; count no
// silence of a hosted keep, and its conversation waits for the box's age; let the box go for a head
// unread.
func TestAHostThatKeepsNoBoxSaysSoAtOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse func(*movedSeat)
		after  time.Duration
		kept   bool
	}{
		"a later turn ended": {refuse: func(s *movedSeat) { s.host.kept.heads = headsSpy{later: true} }},
		"the log silent on what came later": {after: keepUnlookedFor, kept: true,
			refuse: func(s *movedSeat) { s.host.kept.heads = headsSpy{err: errors.New("no answer")} }},
		"the store silent on its box's values": {after: keepUnlookedFor, refuse: func(s *movedSeat) {
			s.host.pending = &refusingStore{inner: s.pending, refuse: []string{"JoinHanded"}}
		}},
		"its records silent": {after: keepUnlookedFor,
			refuse: func(s *movedSeat) { s.records.listErr = errors.New("no answer") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				tc.refuse(s)
				s.pass(t)
				if tc.after > 0 {
					if !s.waits() || s.killed() {
						t.Fatal("the box went on the first silence, want it tried again")
					}
					s.now = s.now.Add(tc.after)
					s.pass(t)
				}
				if row := s.get("t2"); !row.BoxDone || (row.BoxKeptOn == "node-a") != tc.kept || s.killed() == tc.kept {
					t.Errorf("the row says done %v, kept on %q, and the box is deleted %v; want it kept: %v",
						row.BoxDone, row.BoxKeptOn, s.killed(), tc.kept)
				}
			})
		})
	}
}

// THE HOST'S WAITER MAKES THE KEEPS IT OWES, at each pass and as the holder nudges it, whichever
// comes first: nothing else on that node looks at a run whose seat it doesn't hold.
//
// Mutations: leave either out, and the holder gives the box up, or waits for the next pass.
func TestAHostsWaiterStartsTheKeepsItOwes(t *testing.T) {
	t.Parallel()
	for name, look := range map[string]func(*movedSeat, *Waiter){
		"at its pass": func(s *movedSeat, w *Waiter) {
			if _, err := w.Tick(s.t.Context()); err != nil {
				s.t.Fatalf("Tick: %v", err)
			}
		},
		"at the holder's nudge": func(s *movedSeat, w *Waiter) {
			w.life = s.t.Context()
			w.Nudge(Nudge{TurnID: "t2", LaunchID: s.run.LaunchID, Why: NudgeReleased})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				s := newMovedSeat(t)
				s.current.Store(s.host.mgr())
				s.waiter.node, s.waiter.kept = "node-a", s.host
				look(s, s.waiter)
				synctest.Wait()
				if row := s.get("t2"); row.BoxKeptOn != "node-a" || !s.recorded() || s.killed() {
					t.Errorf("the row names %q, the box is recorded %v and deleted %v; want it kept", row.BoxKeptOn,
						s.recorded(), s.killed())
				}
			})
		})
	}
}

// A BOX IS KEPT BESIDE NO READ OF ITS JOB. One asked for over a link that was cut works on at the
// host while its claim settles the run by the result kept before: the keep starts nothing beside it
// and is made after it, whoever holds the seat by then.
//
// Mutations: keep without asking, and the box stops and its home is scanned under the read; take the
// read for a box that can't be kept, and the turn's work goes; owe the ending as one that failed, and
// the whole seat waits.
func TestABoxIsKeptOnceTheReadOfItsJobHasEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		moved bool
		keep  func(*testing.T, *movedSeat)
	}{
		"its seat moved": {moved: true, keep: func(t *testing.T, s *movedSeat) { s.pass(t) }},
		"its seat is here": {keep: func(_ *testing.T, s *movedSeat) {
			s.look(answerRetryCeiling)
			synctest.Wait()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var reads *slowReads
				readOver, keeps := false, 0
				s := movedSeatAfter(t, func(rig *coordRig) {
					reads = readSlowly(rig)
					run := rig.get("t2")
					if _, won, err := rig.pending.ClaimForResume(t.Context(), "t2", CompletionTail(run.LaunchID),
						rigLease); err != nil || !won {
						t.Fatalf("ClaimForResume = %v, %v", won, err)
					}
					host := rig.coordinator
					go func() {
						// WHAT IT ANSWERS NOBODY HEARS: its asker's link is cut.
						_, _, _ = host.ReadHostedBox(t.Context(), "t2", run.LaunchID, run.SandboxID, BoxReadCollect, false)
						readOver = true
					}()
					synctest.Wait()
					if made, _ := reads.counts(); made != 1 {
						t.Fatalf("the premise: %d reads of the box under way, want one", made)
					}
				})
				s.provider.onKeep = func(context.Context) error {
					if keeps++; !readOver {
						t.Error("the box was kept beside the read of its job")
					}
					return nil
				}
				if !tc.moved {
					lease := Fence{Owner: hostBoot, Epoch: rigLease.Epoch + 2}
					s.host.lease = leased(lease)
					if err := s.host.RecoverSeat(t.Context(), "swe", lease.Owner, lease.Epoch, rigInbox, nil); err != nil {
						t.Fatalf("RecoverSeat: %v", err)
					}
				}
				tc.keep(t, s)
				if keeps != 0 || !s.waits() || s.killed() {
					t.Fatalf("beside the read the box was kept %d times, waits %v, was deleted %v; want it left alone",
						keeps, s.waits(), s.killed())
				}
				s.host.mu.Lock()
				held := s.host.wantsHoldLocked("swe")
				s.host.mu.Unlock()
				if held {
					t.Error("the whole seat waits for the read, want its conversation alone")
				}
				close(reads.next)
				synctest.Wait()
				if !readOver {
					t.Fatal("the read of the job didn't end")
				}
				tc.keep(t, s)
				if keeps != 1 || !s.recorded() || s.killed() {
					t.Errorf("after the read the box was kept %d times, is recorded %v and deleted %v; want it kept once",
						keeps, s.recorded(), s.killed())
				}
			})
		})
	}
}

// A READ THAT COMES WHILE THE BOX IS KEPT WAITS, and never counts as one that failed: out of its
// asker's time it is said to have found the host busy, and once the keep has ended the row, which
// has the run's ending, licenses no read. So no read ever touches a box that was kept.
//
// Mutations: let the read begin beside the keep, or have it fail.
func TestAReadWaitsForTheKeepOfItsBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		s := newMovedSeat(t)
		let, collected := make(chan struct{}), 0
		ends := sync.OnceFunc(func() { close(let) })
		defer ends()
		s.provider.onKeep = func(context.Context) error { <-let; return nil }
		s.runner.CollectFunc = func(context.Context) error { collected++; return nil }
		s.pass(t)
		ask := func(ctx context.Context) BoxReadReply {
			return AnswerBoxRead(ctx, s.host, BoxReadRequest{ID: "r1", TurnID: "t2", LaunchID: s.run.LaunchID,
				SandboxID: s.run.SandboxID, Read: BoxReadCollect})
		}
		short, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if reply := ask(short); !reply.Busy {
			t.Errorf("out of time behind the keep the host answered %+v, want it busy", reply)
		}
		var late *BoxReadReply
		go func() { r := ask(t.Context()); late = &r }()
		synctest.Wait()
		if late != nil {
			t.Fatalf("beside the keep the host answered %+v, want the read to wait", *late)
		}
		ends()
		synctest.Wait()
		if late == nil || late.Refused == "" {
			t.Errorf("after the keep the host answered %+v, want the read refused by the row", late)
		}
		if collected != 0 || !s.recorded() {
			t.Errorf("the box was read %d times and is recorded %v; want it kept, and not read", collected, s.recorded())
		}
	})
}

// A BOX THAT GOES WITH ITS TURN'S SESSION IS SAID TO, whoever holds the seat: somebody who looks for
// the work in it finds why it isn't there.
//
// Mutation: say it for debugging alone.
func TestABoxGoneWithItsSessionIsSaidToBe(t *testing.T) {
	for name, at := range map[string]func(*coordRig){
		"its host has the seat": func(*coordRig) {},
		"its seat moved":        func(rig *coordRig) { rig.coordinator.node = "node-b" },
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureRefused)
				at(rig)
				if keeps(t, rig.coordinator, run) {
					t.Fatal("the box was kept without its turn's session")
				}
			})
			if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
				return strings.Contains(line, "sandbox_box_not_kept") && strings.Contains(line, whySessionUnkept)
			}) {
				t.Errorf("no line says why the box is gone: %s", logs.String())
			}
		})
	}
}
