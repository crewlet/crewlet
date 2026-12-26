package sandbox

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// keptStore is a host's kept-box records in memory ([NodeKeptBoxes]).
type keptStore struct {
	mu    sync.Mutex
	boxes map[string]KeptBox
	// ever is whether a box was recorded, and began when the first was, both
	// cleared once wiped.
	ever  bool
	began time.Time
	// failKeep, where set, answers the next keep or return it is asked of: whether the
	// record landed, and the keep's error.
	failKeep func() (landed bool, err error)
	listErr  error
	// unread, where set, is a box whose record is there and does not read, the others doing.
	unread string
	// takeErr, where set, fails each take, which writes nothing.
	takeErr error
	// forgetErr, where set, fails each forget, which removes nothing.
	forgetErr error
	// listed, where set, runs once, after the next list is read and before its asker has it.
	listed func()
	// onHand, where set, answers each write of what a taken box is handed before it lands.
	onHand func(sealed string) error
}

// wipe forgets every record and that there ever was one.
func (s *keptStore) wipe() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.boxes, s.ever, s.began = map[string]KeptBox{}, false, time.Time{}
}

func (s *keptStore) Began(context.Context) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.began, s.ever, nil
}

func newKeptStore() *keptStore { return &keptStore{boxes: map[string]KeptBox{}} }

func (s *keptStore) Keep(ctx context.Context, box KeptBox) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failKeep != nil {
		if landed, err := s.failKeep(); err != nil {
			if landed {
				s.boxes[box.Box] = box
			}
			return err
		}
	}
	s.boxes[box.Box] = box
	if !s.ever {
		s.ever, s.began = true, time.Now().UTC()
	}
	return nil
}

func (s *keptStore) Take(_ context.Context, kept KeptBox, by, handed string) (executorkeep.BoxLoss, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r, ok := s.boxes[kept.Box]; {
	case s.takeErr != nil:
		return "", s.takeErr
	case !ok:
		return executorkeep.BoxUnkept, nil
	case r.Turn != kept.Turn || !r.WaitsFor(by) || r.newer() || r.Handed != kept.Handed || r.Cut != kept.Cut:
		return cmp.Or(r.Gone, executorkeep.BoxTaken), nil
	default:
		r.TakenBy, r.Handed, r.Cut = by, handed, r.Cut+1
		s.boxes[kept.Box] = r
		return "", nil
	}
}

func (s *keptStore) Change(_ context.Context, read KeptBox, change func(*KeptBox)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	was, ok := s.boxes[read.Box]
	if !ok {
		return errNotTaken
	}
	r, landed, err := was.changedFrom(read, change)
	if err != nil || landed {
		return err
	}
	if s.onHand != nil && r.Handed != was.Handed {
		if err := s.onHand(r.Handed); err != nil {
			return err
		}
	}
	s.boxes[read.Box] = r
	return nil
}

// Return refuses a write whose time is spent, as the host's own record does while another
// writer holds its lock ([KeptFiles.hold]).
func (s *keptStore) Return(ctx context.Context, read, back KeptBox) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.boxes[read.Box]; !ok || !r.asRead(read) {
		return errNotTaken
	}
	if s.failKeep != nil {
		if landed, err := s.failKeep(); err != nil {
			if landed {
				s.boxes[read.Box] = back
			}
			return err
		}
	}
	s.boxes[read.Box] = back
	return nil
}

func (s *keptStore) List(context.Context) ([]KeptBox, error) {
	s.mu.Lock()
	defer func() {
		then := s.listed
		s.listed = nil
		s.mu.Unlock()
		if then != nil {
			then()
		}
	}()
	if s.listErr != nil {
		return nil, s.listErr
	}
	var out []KeptBox
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range s.boxes {
			if !yield(id) {
				return
			}
		}
	}) {
		if id == s.unread {
			continue
		}
		out = append(out, s.boxes[id])
	}
	if s.unread != "" {
		return out, &unreadRecords{boxes: []string{s.unread}, err: errors.New("input/output error")}
	}
	return out, nil
}

func (s *keptStore) Forget(_ context.Context, box KeptBox) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forgetErr != nil {
		return s.forgetErr
	}
	delete(s.boxes, box.Box)
	return nil
}

func (s *keptStore) Tidy(context.Context) error { return nil }

// record is box's record and whether there is one.
func (s *keptStore) record(box string) (KeptBox, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.boxes[box]
	return r, ok
}

// headsSpy answers whether a later-reading turn ended with a session, or fails.
type headsSpy struct {
	later bool
	err   error
}

func (h headsSpy) ReadAfter(context.Context, string, string, int64) (bool, error) {
	return h.later, h.err
}

// keptMeterSpy records each next turn's box, and each box sealed.
type keptMeterSpy struct {
	mu     sync.Mutex
	next   []string
	sealed []string
}

func (m *keptMeterSpy) NextTurnBox(outcome executorkeep.BoxOutcome, reason executorkeep.BoxLoss) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next = append(m.next, string(outcome)+"/"+string(reason))
}

func (m *keptMeterSpy) KeptBytes(int64) {}

func (m *keptMeterSpy) BoxSealed(base executorkeep.BoxBase, _ int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sealed = append(m.sealed, string(base))
}

func (m *keptMeterSpy) BoxRestored(executorkeep.BoxBase, time.Duration) {}

// sealedBases is the base of every box sealed so far.
func (m *keptMeterSpy) sealedBases() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sealed)
}

func (m *keptMeterSpy) said() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.next)
}

// keepingProvider is a [FakeProvider] that keeps boxes as the local cells do
// ([boxKeeper]): a kept box stays among its boxes, its setup key fixed, and a
// take finds it as found says ([Local.TakeBox]), or gone where its home is.
type keepingProvider struct {
	*FakeProvider
	key     string
	bytes   int64
	free    int64
	removed []string
	// live is what [keepingProvider.BoxBytes] measures a box at.
	live int64

	mu sync.Mutex
	// measured is every box [keepingProvider.BoxBytes] measured, in order.
	measured []string
	secrets  map[string][]string
	found    executorkeep.BoxOutcome
	gone     map[string]bool

	// scrubbed is what each taken box was scrubbed of, in order, onScrub runs as one
	// is, scrubs are the paths each removes, and scrubErr fails it.
	scrubbed []string
	scrubs   []string
	onScrub  func()
	scrubErr error
	// onKeep runs in each keep, which ends with its error; nil for nothing.
	onKeep func(context.Context) error
	// takeErr fails a take, keyErr the reading of the setup key.
	takeErr, keyErr error
}

func newKeepingProvider(p *FakeProvider) *keepingProvider {
	return &keepingProvider{FakeProvider: p, key: "setup-1", bytes: 1 << 30, free: 100 << 30,
		removed: []string{"repo/.env"}, secrets: map[string][]string{}, found: executorkeep.BoxInPlace,
		gone: map[string]bool{}}
}

// homeGone takes box's home off the node's disk, as a wiped volume does.
func (p *keepingProvider) homeGone(box string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone[box] = true
}

func (p *keepingProvider) KeepBox(ctx context.Context, id string, secrets []string, _ Handing) (KeptFacts, error) {
	if p.Box(id) == nil {
		return KeptFacts{}, errors.New("no such box")
	}
	p.mu.Lock()
	onKeep := p.onKeep
	p.mu.Unlock()
	if onKeep != nil {
		if err := onKeep(ctx); err != nil {
			return KeptFacts{}, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets[id] = secrets
	return KeptFacts{SetupKey: p.key, Bytes: p.bytes, Removed: p.removed}, nil
}

func (p *keepingProvider) TakeBox(_ context.Context, kept KeptBox, spec Spec) (Sandbox, executorkeep.BoxOutcome,
	error) {

	box := p.Box(kept.Box)
	if box == nil || !p.HoldsBox(kept.Box) {
		return nil, "", boxGone{errors.New("no such box")}
	}
	p.hosts(kept.Box, spec.TurnID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.takeErr != nil {
		return nil, "", p.takeErr
	}
	return box, p.found, nil
}

func (p *keepingProvider) ScrubTaken(_ context.Context, _ KeptBox, secrets []string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.onScrub != nil {
		p.onScrub()
	}
	p.scrubbed = append(p.scrubbed, secrets...)
	return p.scrubs, p.scrubErr
}

func (p *keepingProvider) SetupKey(context.Context, Spec, []SetupStep) (string, int, error) {
	return p.key, 0, p.keyErr
}

func (p *keepingProvider) HoldsBox(id string) bool {
	p.mu.Lock()
	gone := p.gone[id]
	p.mu.Unlock()
	return p.Box(id) != nil && !gone
}

func (p *keepingProvider) FreeBytes() (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.free, nil
}

func (p *keepingProvider) BoxBytes(_ context.Context, id string) (int64, error) {
	if p.Box(id) == nil {
		return 0, errors.New("no such box")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.measured = append(p.measured, id)
	return p.live, nil
}

// measures is every box measured so far.
func (p *keepingProvider) measures() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.measured)
}

// hosts records box as turn's on the node's host, as the local cells list
// their boxes ([runBoxLister]).
func (p *keepingProvider) hosts(box, turn string) {
	p.FakeProvider.mu.Lock()
	defer p.FakeProvider.mu.Unlock()
	if p.FakeProvider.runs == nil {
		p.FakeProvider.runs = map[string]HostBox{}
	}
	p.FakeProvider.runs[box] = HostBox{SandboxID: box, TurnID: turn, Placement: Direct}
}

// keptOf is what a box's keep was handed to scrub it of.
func (p *keepingProvider) keptOf(id string) ([]string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.secrets[id]
	return s, ok
}

// keepingNode is a [conversingRig] that keeps boxes: its cell a
// [keepingProvider] under a budget of budget bytes.
//
//fixedwait:bubble
func keepingNode(t *testing.T, budget int64) (*coordRig, *conversationLog, *keepingProvider, *keptStore,
	*keptMeterSpy, *Manager) {

	t.Helper()
	return keepingNodeOf(t, budget, func(p *keepingProvider) Provider { return p })
}

// keepingNodeOf is [keepingNode] whose cell is cell over its keeping provider.
//
//fixedwait:bubble
func keepingNodeOf(t *testing.T, budget int64, cell func(*keepingProvider) Provider) (*coordRig, *conversationLog,
	*keepingProvider, *keptStore, *keptMeterSpy, *Manager) {

	t.Helper()
	rig, logbook, _ := conversingRig(t)
	provider := newKeepingProvider(rig.provider)
	store, meter := newKeptStore(), &keptMeterSpy{}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: cell(provider)},
		Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxesMaxBytes: budget, KeptBoxes: store})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.coordinator.SetManager(m)
	rig.coordinator.node = "node-a"
	rig.coordinator.kept.heads = headsSpy{}
	rig.coordinator.kept.meter = meter
	keptOnRead(rig, true)
	return rig, logbook, provider, store, meter, m
}

// keptOnRead says whether every node applying the executor log reads an end
// naming the node that kept its box ([SessionPolicy.KeptOnRead]).
func keptOnRead(rig *coordRig, read bool) {
	keep := rig.coordinator.keep.(*sessionKeep)
	keep.mu.Lock()
	defer keep.mu.Unlock()
	keep.policy.KeptOnRead = read
}

// finish ends turnID's row as its settled ending does once its box is decided:
// deleted, so its seat's next turn of the conversation may launch.
func finish(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	decided, _, err := rig.pending.DecideEnding(t.Context(), turnID, Decision{
		License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true})
	if err != nil {
		t.Fatalf("DecideEnding: %v", err)
	}
	if _, deleted, err := rig.pending.Finish(t.Context(), turnID, decided.Ending.ID); err != nil || !deleted {
		t.Fatalf("Finish = %v, %v; want the row deleted", deleted, err)
	}
}

// settled is turnID's row as its settled ending reads it: a landed capture,
// an ending that reclaims.
func settled(rig *coordRig, turnID string) PendingRun {
	run := rig.get(turnID)
	run.Capture = &SessionCapture{State: CaptureLanded}
	run.Ending = &RecordedEnding{ID: "end-" + turnID, Reclaim: true}
	return run
}

// launchBase launches turnID continuing its conversation's head, the ended
// turn base, with the leads its runner writes for the box this node keeps of
// it ([runnerWrote]), and answers the box it ran in.
func launchBase(t *testing.T, rig *coordRig, m *Manager, logbook *conversationLog, turnID string,
	base executorkeep.TurnRow, decided *[]LaunchDecision) LaunchResult {

	t.Helper()
	req := continuingBase(turnID, frozenReadOf(logbook, base))
	req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
	if decided != nil {
		req.Decided = func(d LaunchDecision) { *decided = append(*decided, d) }
	}
	res, err := rig.coordinator.Launch(t.Context(), m, req)
	if err != nil {
		t.Fatalf("launching %s: %v", turnID, err)
	}
	return res
}

// A CONVERSATION'S NEXT TURN CONTINUES IN THE BOX ITS LAST TURN LEFT: the
// turn's settled ending keeps its box rather than reclaim it, scrubbed of what
// its launch handed it, and names this node on its end; the next turn's launch
// takes it, restores the kept session INTO it over the box's own copy, hands
// the in-place lead and counts `in_place`, its login judged once its setup steps ran
// again, as the new box's was; a later turn continuing the same
// session gets a new box, told another turn took the box.
//
// Mutation: reclaim at the keep, hand Replaced in the kept box, restore without
// Replace, take a box another turn took, or judge a new box's login alone, and this
// goes red.
func TestAConversationsNextTurnContinuesInTheBoxItsLastTurnLeft(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		rig.handOver(t, "t2", HandedSecrets{Values: []string{handedToken}})
		// ITS SESSION KEPT, as the turn's capture lands before it settles.
		run0 := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
			SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
				State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		run := rig.get("t2")
		box := run.SandboxID
		if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone("t2") {
			t.Fatal("the turn's settled ending did not finish")
		}
		if provider.Box(box) == nil || slices.Contains(provider.KilledIDs(), box) {
			t.Fatalf("the settled turn's box %s was reclaimed, not kept", box)
		}
		if secrets, ok := provider.keptOf(box); !ok || !slices.Contains(secrets, handedToken) {
			t.Fatalf("the box was kept without its launch's values scrubbed: handed %v (%v)", secrets, ok)
		}
		if r, ok := store.record(box); !ok || r.Turn != "t2" || r.SetupKey != "setup-1" || !r.waiting() {
			t.Fatalf("the node's record of the kept box = %+v (%v)", r, ok)
		}
		if on := rig.coordinator.keptOn(t.Context(), run); on != "node-a" {
			t.Errorf("the kept turn's end names node %q as keeping its box, want node-a", on)
		}

		var decided []LaunchDecision
		res := launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), &decided)
		started := rig.runner.Started()
		if got := rig.get("t3").SandboxID; got != box || res.Reused {
			t.Fatalf("the next turn ran in %s (reused %v), want the kept box %s", got, res.Reused, box)
		}
		if last := started[len(started)-1]; last.Brief != "in the box your last turn left, then the fresh brief" {
			t.Errorf("the next turn was handed %q, want the in-place lead", last.Brief)
		}
		if judged := provider.Box(box).Login().Stepped; judged != 2 {
			t.Errorf("the box's login was judged after its setup steps in %d of its two turns", judged)
		}
		carried := rig.runner.Carried()
		if c := carried[len(carried)-1]; !c.Replace || string(c.Body) != "t2's" {
			t.Errorf("the kept session was carried %+v, want t2's replacing the box's own copy", c)
		}
		if len(decided) != 1 || !decided[0].InPlace || !decided[0].Base || decided[0].Moved != "" {
			t.Errorf("the launch's caller was told %+v, want the base continued in place", decided)
		}
		if r, _ := store.record(box); r.TakenBy != "t3" {
			t.Errorf("the record names taker %q, want t3", r.TakenBy)
		}

		// t3 ends, its box still its own (a turn the waiter has yet to see
		// end); a later turn continuing t2's session finds the box taken, even
		// with the seat's setup changed since: a taken box is its taker's, never
		// judged, nor deleted, by another turn.
		finish(t, rig, "t3")
		rig.coordinator.syncSeat(t.Context(), "swe")
		provider.key = "setup-2"
		other := continuingBase("t4", frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's")))
		other.Session = runnerWrote(t, rig, other.Base, other.Turn.TurnID, nil)
		if _, err := rig.coordinator.Launch(t.Context(), m, other); err != nil {
			t.Fatalf("launching t4: %v", err)
		}
		if got := rig.get("t4").SandboxID; got == box {
			t.Fatal("a second next turn took the box another turn had taken")
		}
		started = rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != other.Session.Taken {
			t.Errorf("the second next turn was handed %q, want the lead that says its box went on", last.Brief)
		}
		if got, want := meter.said(), []string{"fresh/not_kept", "in_place/", "fresh/taken"}; !slices.Equal(got, want) {
			t.Errorf("the next turns' boxes were counted %v, want %v", got, want)
		}
	})
}

// A BOX IS KEPT ONLY FOR A NEXT TURN THAT CAN CONTINUE IN IT: not a lost or
// stopped run's, not one whose capture was refused, not a sibling's (a turn
// that read the conversation later already ended with a session), not past
// its age, not on a node with no budget. Each is reclaimed as before.
//
// Mutation: drop any clause of keepable, or the head read, and its row keeps.
func TestABoxIsKeptOnlyForANextTurnThatCanContinueInIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		budget int64
		later  bool
		change func(*PendingRun)
	}{
		"a lost run":            {budget: 32 << 30, change: func(r *PendingRun) { r.Ending.Reason = "executor_lost" }},
		"a stopped run":         {budget: 32 << 30, change: func(r *PendingRun) { r.Stop = &RunStop{By: "U0FOUNDER"} }},
		"a refused capture":     {budget: 32 << 30, change: func(r *PendingRun) { r.Capture.State = CaptureRefused }},
		"no conversation":       {budget: 32 << 30, change: func(r *PendingRun) { r.ConversationKey = "" }},
		"a sibling":             {budget: 32 << 30, later: true},
		"a box past its age":    {budget: 32 << 30, change: func(r *PendingRun) { r.BoxSince = olderBy(r.BoxSince, KeptBoxMaxAge) }},
		"a node keeping none":   {budget: 0},
		"another node's box":    {budget: 32 << 30, change: func(r *PendingRun) { r.LaunchNode = "node-b" }},
		"a box past the budget": {budget: 1 << 29},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, tc.budget)
				rig.coordinator.node = "node-a"
				rig.coordinator.kept.heads = headsSpy{later: tc.later}
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := settled(rig, "t2")
				run.LaunchNode = "node-a"
				if tc.change != nil {
					tc.change(&run)
				}
				if keeps(t, rig.coordinator, run) {
					t.Fatal("the box was kept")
				}
				if _, ok := store.record(run.SandboxID); ok {
					t.Error("a box not kept is recorded as kept")
				}
				_ = provider
			})
		})
	}
}

// A BOX TAKEN BY A NEXT TURN KEEPS ITS FIRST LAUNCH'S DATE: its checkouts are
// as old as that launch's, so the next turn's attach carries the date the kept
// record holds rather than date it at its own launch, and a box handed from
// turn to turn still reaches [KeptBoxMaxAge].
//
// Mutation: drop the date from the kept take, and the taker dates the box at
// its own launch, an hour later.
func TestABoxTakenByANextTurnKeepsItsFirstLaunchsDate(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run0 := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
			SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
				State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		run := rig.get("t2")
		first := run.BoxSince
		if first.IsZero() || !rig.coordinator.settleNoted(t.Context(), run, nil) {
			t.Fatalf("the first turn's box, dated %v, was not settled", first)
		}
		if r, ok := store.record(run.SandboxID); !ok || !r.BoxSince.Equal(first) {
			t.Fatalf("the kept record = %+v (%v), want it dated at the first launch %v", r, ok, first)
		}
		rig.now = rig.now.Add(time.Hour)
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
		got := rig.get("t3")
		if got.SandboxID != run.SandboxID {
			t.Fatalf("the next turn ran in %s, want the kept box %s", got.SandboxID, run.SandboxID)
		}
		if !got.BoxSince.Equal(first) || got.BoxSince.Equal(got.LaunchOpened) {
			t.Errorf("the taken box is dated %v, want its first launch's %v, not the taker's %v",
				got.BoxSince, first, got.LaunchOpened)
		}
	})
}

// AN UNREAD RUNS CLOCK NEVER READS A BOX AS YOUNG: a box's age is judged only
// on the runs bucket's clock, so where it cannot be read the box is not kept,
// not continued in and not taken by the next turn, whose launch ends with the box waiting.
//
// Mutation: drop the unread check from keepable, from ContinuesIn or from the
// kept take, and a missing stamp, which has stood for nothing, reads as young.
func TestAnUnreadRunsClockNeverReadsABoxAsYoung(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run0 := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
			SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
				State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		run := rig.get("t2")
		unread := coord.StoreNow[coord.InRuns]{}
		read, err := rig.pending.RunsNow(t.Context())
		if err != nil {
			t.Fatalf("reading the runs bucket's clock: %v", err)
		}
		if why := rig.coordinator.keepable(settled(rig, "t2"), read); why != "" {
			t.Fatalf("the settled box is not keepable on a read clock: %s", why)
		}
		if why := rig.coordinator.keepable(settled(rig, "t2"), unread); why == "" {
			t.Error("a box was found keepable on an unread runs clock")
		}
		prior := PriorBox{SandboxID: run.SandboxID, Placement: run.Placement, Harness: run.Harness,
			Status: StatusResumed, LaunchNode: run.LaunchNode, Since: run.BoxSince}
		spec := Spec{Placement: Placement(run.Placement), Harness: run.Harness}
		if prior.ContinuesIn(spec, unread) {
			t.Error("a box was continued in on an unread runs clock")
		}
		if !rig.coordinator.settleNoted(t.Context(), run, nil) {
			t.Fatal("the first turn did not settle")
		}
		if _, ok := store.record(run.SandboxID); !ok {
			t.Fatal("the first turn's box was not kept")
		}
		rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		if _, err := rig.coordinator.Launch(t.Context(), m,
			nextTurn(t, rig, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"))); err == nil {
			t.Error("the next turn's launch went on with an unread runs clock")
		}
		if r, _ := store.record(run.SandboxID); !r.waiting() {
			t.Errorf("the next turn took the kept box on an unread runs clock: %+v", r)
		}
	})
}

// NO SWEEP RECLAIMS A KEPT BOX: the host's sweep, which reclaims a box no row
// names, leaves one kept for its conversation's next turn and reclaims it once
// its record is gone. Mutation: drop the sweep's KeepsBox check, and the kept
// box is reclaimed.
func TestNoSweepReclaimsAKeptBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the box was not kept")
		}
		provider.hosts(run.SandboxID, "t2")
		finish(t, rig, "t2")
		waiter, err := NewWaiter(WaiterOptions{Fleet: fleetOf(nil), Queue: rig.queue, Pending: rig.pending,
			Manager: func() *Manager { return m }, Kept: rig.coordinator,
			Readings: nodeReadings(t, func() *Manager { return m })})
		if err != nil {
			t.Fatalf("NewWaiter: %v", err)
		}
		if boxes, err := m.HostBoxes(t.Context()); err != nil || !slices.ContainsFunc(boxes, func(b HostBox) bool {
			return b.SandboxID == run.SandboxID
		}) {
			t.Fatalf("the host lists %+v (%v), want the kept box among them for the sweep to pass over", boxes, err)
		}
		waiter.sweep(t.Context(), m, nil, "")
		if slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Fatal("the sweep reclaimed a kept box")
		}
		if err := store.Forget(t.Context(), KeptBox{Box: run.SandboxID}); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		waiter.sweep(t.Context(), m, nil, "")
		if !slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Fatal("the sweep left a box no row and no record names")
		}
	})
}

// THE WATCH RELEASES A KEPT BOX WHOSE SESSION THE LOG RELEASED, one past its
// age, one its seat's setup no longer matches and one whose home is gone, and
// keeps one whose row still names its session. Mutation: skip the row read, the
// age, the setup key or the home, and the released, aged, mismatched or gone
// box stays; forget a gone one, and its next turn is told nothing.
func TestTheWatchReleasesAKeptBoxNoNextTurnCanTake(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		release, drop, age, setup bool
		home, gone                bool
	}{
		"its home gone":            {home: true, gone: true},
		"its session named":        {},
		"its session released":     {release: true, gone: true},
		"its row gone":             {release: true, drop: true, gone: true},
		"past its age":             {age: true, gone: true},
		"its seat's setup changed": {setup: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := settled(rig, "t2")
				if !keeps(t, rig.coordinator, run) {
					t.Fatal("the box was not kept")
				}
				logbook.endedTurn(t, "t2", "s-t2", "t2's")
				if tc.release {
					// The log releases a session by clearing its row's object, and
					// a row past its record window is gone.
					logbook.mu.Lock()
					if row := logbook.rows["t2"]; tc.drop {
						delete(logbook.rows, "t2")
					} else {
						row.Object = objstore.Object{}
						logbook.rows["t2"] = row
					}
					logbook.mu.Unlock()
				}
				if tc.age {
					r, _ := store.record(run.SandboxID)
					r.BoxSince = olderBy(r.BoxSince, KeptBoxMaxAge)
					_ = store.Keep(t.Context(), r)
				}
				if tc.home {
					provider.homeGone(run.SandboxID)
				}
				if tc.setup {
					// A launch of the seat read a setup key the box was not made with.
					rig.coordinator.kept.mu.Lock()
					rig.coordinator.kept.keys["swe"] = launchKey{key: "setup-2"}
					rig.coordinator.kept.mu.Unlock()
				}
				rig.coordinator.WatchKept(t.Context())
				killed := slices.Contains(provider.KilledIDs(), run.SandboxID)
				if killed != tc.gone {
					t.Fatalf("the watch reclaimed the box: %v, want %v", killed, tc.gone)
				}
				r, ok := store.record(run.SandboxID)
				switch {
				case tc.release && ok:
					t.Errorf("a box whose session was released is still recorded: %+v", r)
				case tc.age && (!ok || r.Gone != executorkeep.BoxAged):
					t.Errorf("an aged box's record = %+v (%v), want its tombstone saying aged", r, ok)
				case tc.setup && (!ok || r.Gone != executorkeep.BoxMismatch):
					t.Errorf("a changed setup's box record = %+v (%v), want its tombstone saying mismatch", r, ok)
				case tc.home && (!ok || r.Gone != executorkeep.BoxGone):
					t.Errorf("a gone home's box record = %+v (%v), want its tombstone saying gone", r, ok)
				case !tc.gone && (!ok || !r.waiting()):
					t.Errorf("a box whose session is named is not waiting: %+v (%v)", r, ok)
				}
			})
		})
	}
}

// THE WATCH ASKS THE LOG OF A KEPT BOX ONLY BEFORE IT GOES. Each ask writes the log a
// record, so a watch asking of every box it keeps, pass after pass, fills it. A copy
// of the log answers for a session still named. One that names none may only be
// behind, as of a box just kept, so the log is asked then, and a box goes on its word
// alone: one it does not answer for stays.
//
// Mutation: ask the log of every box, let a box go on the copy's word, or on a read
// that failed, and this goes red.
func TestTheWatchAsksTheLogOfAKeptBoxOnlyBeforeItGoes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		behind, unread, released bool
		asks                     int
	}{
		"its session named":          {},
		"its session not copied yet": {behind: true, asks: 2},
		"the log not answering":      {behind: true, unread: true, asks: 2},
		"its session released":       {released: true, asks: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := settled(rig, "t2")
				if !keeps(t, rig.coordinator, run) {
					t.Fatal("the box was not kept")
				}
				logbook.endedTurn(t, "t2", "s-t2", "t2's")
				logbook.mu.Lock()
				if logbook.behind, logbook.unread = tc.behind, tc.unread; tc.released {
					delete(logbook.rows, "t2")
				}
				logbook.asks = 0
				logbook.mu.Unlock()
				for range 2 {
					rig.coordinator.WatchKept(t.Context())
				}
				logbook.mu.Lock()
				asks := logbook.asks
				logbook.mu.Unlock()
				if asks != tc.asks {
					t.Errorf("two passes asked the log %d times; want %d", asks, tc.asks)
				}
				r, kept := store.record(run.SandboxID)
				if stays := kept && r.waiting(); stays == tc.released {
					t.Errorf("after two passes the box waits for its next turn: %v (%+v); want %v", stays, r, !tc.released)
				}
				if gone := slices.Contains(provider.KilledIDs(), run.SandboxID); gone != tc.released {
					t.Errorf("the watch reclaimed the box: %v; want %v", gone, tc.released)
				}
			})
		})
	}
}

// KEPT BOXES STAY WITHIN THE NODE'S BUDGET, the longest idle evicted first, and
// a disk short of a new box's room evicts too. Mutation: evict the newest
// first, or ignore the free space, and this goes red.
func TestKeptBoxesStayWithinTheNodesBudgetLongestIdleFirst(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, provider, store, _, m := keepingNode(t, 3<<30)
		keeper := rig.coordinator.diskKeeperOf(Direct)
		at := time.Date(2026, 8, 23, 9, 0, 0, 0, time.UTC)
		for i, id := range []string{"old", "mid"} {
			if _, err := provider.Create(t.Context(), Spec{}); err != nil {
				t.Fatalf("Create: %v", err)
			}
			made := provider.Box([]string{"box-1", "box-2"}[i])
			_ = store.Keep(t.Context(), KeptBox{Box: made.ID(), Turn: id, Bytes: 1 << 30,
				KeptAt: at.Add(time.Duration(i) * time.Hour), BoxSince: coord.StoredOn[coord.InRuns](at),
				Placement: Direct})
		}
		if !fits(t, rig.coordinator, rig.coordinator.mgr(), keeper, 2<<30) {
			t.Fatal("no room was made for a box the budget holds")
		}
		if r, _ := store.record("box-1"); r.Gone != executorkeep.BoxEvicted {
			t.Errorf("the longest idle box's record = %+v, want it evicted", r)
		}
		if r, _ := store.record("box-2"); !r.waiting() {
			t.Errorf("the newer box was evicted too: %+v", r)
		}
		provider.free = 1 << 30
		rig.coordinator.roomFor(t.Context(), rig.coordinator.mgr(), keeper, 0)
		if r, _ := store.record("box-2"); r.Gone != executorkeep.BoxEvicted {
			t.Errorf("a disk short of a new box's room left %+v kept", r)
		}
		_ = m
	})
}

// A KILL REFUSED TAKES NO OTHER KEPT BOX WITH IT: the box it was for has left the budget, and
// its bytes count as leaving the disk, so the next longest idle one waits on.
//
// Mutations: count its room only once it is deleted, in the budget or on the disk.
func TestARefusedEvictionEvictsNoOtherBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ free, need int64 }{
		"past the budget":      {free: 100 << 30, need: 2 << 30},
		"a disk short of room": {free: keptFreeFloor - 1<<30},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, provider, store, _, m := keepingNode(t, 3<<30)
				at := time.Date(2026, 8, 23, 9, 0, 0, 0, time.UTC)
				for i, id := range []string{"box-1", "box-2"} {
					if _, err := provider.Create(t.Context(), Spec{}); err != nil {
						t.Fatalf("Create: %v", err)
					}
					_ = store.Keep(t.Context(), KeptBox{Box: id, Turn: "left-" + id, Bytes: 1 << 30,
						KeptAt: at.Add(time.Duration(i) * time.Hour), BoxSince: coord.StoredOn[coord.InRuns](at), Placement: Direct})
				}
				provider.free, provider.KillErr = tc.free, errRefusedCall
				if !fits(t, rig.coordinator, m, rig.coordinator.diskKeeperOf(Direct), tc.need) {
					t.Error("no room was made in the budget")
				}
				for box, want := range map[string]executorkeep.BoxLoss{"box-1": executorkeep.BoxEvicted, "box-2": ""} {
					if r, _ := store.record(box); r.Gone != want {
						t.Errorf("%s is recorded as %+v, want gone %q", box, r, want)
					}
				}
			})
		})
	}
}

// A RUNTIME AWAY FOR PASS AFTER PASS COSTS ONE BOX, NOT ONE A PASS: what the sweep has yet to
// delete counts as leaving the disk, and once the runtime answers it goes alone. A box that
// only left files makes no room, so it counts for none.
//
// Mutations: count only what this pass was refused; count every box marked gone.
func TestABoxOwedToTheSweepCountsAsLeavingTheDisk(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"its kill refused": true, "only its files left": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, provider, store, _, m := keepingNode(t, 3<<30)
				at := time.Date(2026, 8, 23, 9, 0, 0, 0, time.UTC)
				for i, id := range []string{"box-1", "box-2"} {
					if _, err := provider.Create(t.Context(), Spec{}); err != nil {
						t.Fatalf("Create: %v", err)
					}
					_ = store.Keep(t.Context(), KeptBox{Box: id, Turn: "left-" + id, Bytes: 1 << 30,
						KeptAt: at.Add(time.Duration(i) * time.Hour), BoxSince: coord.StoredOn[coord.InRuns](at), Placement: Direct})
				}
				if listed {
					provider.hosts("box-1", "left-box-1")
				}
				provider.hosts("box-2", "left-box-2")
				provider.free, provider.KillErr = keptFreeFloor-1<<30, errRefusedCall
				room := func() { rig.coordinator.roomFor(t.Context(), m, rig.coordinator.diskKeeperOf(Direct), 0) }
				for range 3 {
					room()
				}
				if first, _ := store.record("box-1"); first.Gone != executorkeep.BoxEvicted {
					t.Fatalf("the premise: the longest idle box is recorded as %+v, want it evicted", first)
				}
				if second, _ := store.record("box-2"); second.waiting() != listed {
					t.Fatalf("after three passes the other box is recorded as %+v, want it waiting: %v", second, listed)
				}
				if !listed {
					return
				}
				provider.KillErr = nil
				sweepAfterRestart(t, rig, m)
				provider.free += 1 << 30
				room()
				if killed := provider.KilledIDs(); killed[len(killed)-1] != "box-1" {
					t.Errorf("the boxes killed are %v, want the owed one last", killed)
				}
				if second, _ := store.record("box-2"); !second.waiting() {
					t.Errorf("with room enough the other box is recorded as %+v, want it waiting", second)
				}
			})
		})
	}
}

// A BOX THAT CANNOT BE DELETED DOES NOT KEEP A FULL DISK FULL: it counts as leaving for
// [refusedOwedFor], then the next longest idle one goes, whose own refused kill counts as
// long. One deleted meanwhile counts no more, so a disk still short then takes the next.
//
// Mutations: count it for good; stamp no time on its record.
func TestABoxThatCannotBeDeletedIsOwedForABoundedTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		steps []time.Duration // the host's clock moved on before each pass past the first
		swept bool
		gone  []int // the boxes gone after each pass
	}{
		"its kill refused on": {steps: []time.Duration{refusedOwedFor - time.Second, time.Second,
			refusedOwedFor - time.Second, time.Second}, gone: []int{1, 1, 2, 2, 3}},
		"the clock set back":    {steps: []time.Duration{-time.Minute}, gone: []int{1, 2}},
		"it is deleted in time": {steps: []time.Duration{time.Minute}, swept: true, gone: []int{1, 2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, provider, store, _, m := keepingNode(t, 8<<30)
				boxes := []string{"box-1", "box-2", "box-3"}
				for i, id := range boxes {
					if _, err := provider.Create(t.Context(), Spec{}); err != nil {
						t.Fatalf("Create: %v", err)
					}
					_ = store.Keep(t.Context(), KeptBox{Box: id, Turn: "left-" + id, Bytes: 1 << 30,
						KeptAt: rig.now.Add(time.Duration(i-5) * time.Minute), BoxSince: coord.StoredOn[coord.InRuns](rig.now),
						Placement: Direct})
					provider.hosts(id, "left-"+id)
				}
				provider.free, provider.KillErr = keptFreeFloor-1<<30, errRefusedCall
				pass := func(n int) {
					t.Helper()
					rig.coordinator.roomFor(t.Context(), m, rig.coordinator.diskKeeperOf(Direct), 0)
					var gone []string
					for _, id := range boxes {
						if r, _ := store.record(id); r.Gone != "" {
							gone = append(gone, id)
						}
					}
					if !slices.Equal(gone, boxes[:tc.gone[n]]) {
						t.Fatalf("after pass %d the boxes %v are gone, want the %d longest idle", n+1, gone, tc.gone[n])
					}
				}
				pass(0)
				if tc.swept {
					provider.KillErr = nil
					sweepAfterRestart(t, rig, m)
					provider.KillErr = errRefusedCall
				}
				for i, step := range tc.steps {
					rig.now = rig.now.Add(step)
					pass(i + 1)
				}
			})
		})
	}
}

// A LAUNCH WITH NO LEAD FOR THE BOX KEPT HERE TAKES IT NOT: its caller read no
// box kept on this node (the read failed), so it wrote no in-place lead; the
// launch starts in a new box, handed the lead for any box, and leaves the
// kept box waiting for a launch that can say where it is.
// Mutation: take the kept box without its lead, and this goes red.
func TestALaunchWithNoLeadForTheBoxKeptHereTakesItNot(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		read := frozenReadOf(logbook, ended)
		read.Session.KeptOn = rig.coordinator.node
		req := continuingBase("t3", read)
		req.Session = runnerWroteFor(t, read, false, false, nil)
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got := rig.get("t3").SandboxID; got == kept.Box {
			t.Fatalf("the launch ran in the kept box %s with no lead for it", got)
		}
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != req.Session.Replaced {
			t.Errorf("the run was handed %q, want the lead for any box", last.Brief)
		}
		if r, ok := store.record(kept.Box); !ok || !r.waiting() {
			t.Errorf("the kept box's record is %+v (%v), want it still waiting", r, ok)
		}
	})
}

// A NEXT TURN WHOSE KEEPER DID NOT MOVE ITS BOX IS TOLD WHY: the launch asked
// the node keeping it to seal it to move, and that node did not, so the run
// starts in a new box with the lead saying where its box is and why it stayed,
// and the launch counts the ask's reason rather than `elsewhere`.
// Mutation: count `elsewhere`, or hand the lead for any new box, and this goes
// red.
func TestANextTurnWhoseKeeperDidNotMoveItsBoxIsToldWhy(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, meter, m := keepingNode(t, 32<<30)
		rig.coordinator.node = "node-a"
		read := frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's"))
		read.Session.KeptOn = "node-b"
		req := continuingBase("t2", read)
		req.Session = runnerWrote(t, rig, read, req.Turn.TurnID, nil)
		req.Session.Unmoved = executorkeep.BoxKeeperRefused
		var decided []LaunchDecision
		req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != req.Session.Elsewhere {
			t.Errorf("the run was handed %q, want the lead saying why its box stayed", last.Brief)
		}
		if len(decided) != 1 || decided[0].Moved != executorkeep.BoxKeeperRefused || decided[0].InPlace {
			t.Errorf("the launch's caller was told %+v, want a new box, its last box not moved in time", decided)
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/keeper_refused"}) {
			t.Errorf("the next turn's box was counted %v, want fresh/keeper_refused", got)
		}
	})
}

// A NEXT TURN LAUNCHED ON ANOTHER NODE THAN ITS BOX is told where its box is: its
// base's end names the node that kept the box, which is not this one, so the
// launch starts in a new box, hands the lead saying so and counts `elsewhere`.
// Mutation: drop the KeptOn check, and the launch says nothing of the box.
func TestANextTurnOnAnotherNodeIsToldItsBoxIsThere(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, meter, m := keepingNode(t, 32<<30)
		rig.coordinator.node = "node-a"
		base := logbook.endedTurn(t, "b1", "s-base", "b1's")
		read := frozenReadOf(logbook, base)
		read.Session.KeptOn = "node-b"
		req := continuingBase("t2", read)
		req.Session = runnerWrote(t, rig, read, req.Turn.TurnID, nil)
		var decided []LaunchDecision
		req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != req.Session.Elsewhere {
			t.Errorf("the run was handed %q, want the lead saying its box is on another node", last.Brief)
		}
		if len(decided) != 1 || decided[0].Moved != executorkeep.BoxElsewhere || decided[0].InPlace {
			t.Errorf("the launch's caller was told %+v, want a new box, its last box elsewhere", decided)
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/elsewhere"}) {
			t.Errorf("the next turn's box was counted %v, want fresh/elsewhere", got)
		}
	})
}

// A NEXT TURN WHOSE SETUP NO LONGER MATCHES ITS LAST TURN'S BOX starts in a new
// box, and the kept one is deleted: its image or setup steps changed since, so
// continuing in it would run a setup the seat no longer declares. Mutation:
// take a box without comparing its setup key, and the turn runs in it.
func TestANextTurnWhoseSetupChangedStartsInANewBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		provider.key = "setup-2"
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
		if got := rig.get("t3").SandboxID; got == run.SandboxID {
			t.Fatal("the next turn ran in a box made with another setup")
		}
		if !slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Error("the box made with another setup was kept on")
		}
		if r, ok := store.record(run.SandboxID); !ok || r.Gone != executorkeep.BoxMismatch {
			t.Errorf("its record = %+v (%v), want its tombstone saying mismatch", r, ok)
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/not_kept", "fresh/mismatch"}) {
			t.Errorf("the next turns' boxes were counted %v", got)
		}
	})
}

// A BOX THAT DOESN'T FIT ONE TURN MAY FIT ANOTHER OF THE SAME BASE, which takes it between the first
// one's look and its drop: it runs on in the box, and the first one is told its own reason and starts
// in a new box.
//
// Mutation: drop the box off the look alone, and the other turn's job dies with it.
func TestATurnABoxDoesNotFitLeavesItToOneThatTookIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		rig.withCap(2)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		base := logbook.endedTurn(t, "t2", "s-t2", "t2's")
		var decided []LaunchDecision
		req := continuingBase("t4", frozenReadOf(logbook, base))
		req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
		req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
		fits := provider.key
		provider.key = "setup-2"
		next := func(then func()) {
			store.mu.Lock()
			defer store.mu.Unlock()
			store.listed = then
		}
		// THE SECOND LISTING IS THE TAKE'S OWN, after the one that holds the budget.
		next(func() {
			next(func() {
				provider.key = fits
				// ANOTHER CONVERSATION'S, which goes on from t2 as well.
				other := continuingBase("t3", frozenReadOf(logbook, base))
				other.Turn.ConversationKey = "C2"
				other.Session = runnerWrote(t, rig, other.Base, other.Turn.TurnID, nil)
				if _, err := rig.coordinator.Launch(t.Context(), m, other); err != nil {
					t.Errorf("launching t3: %v", err)
				}
			})
		})
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("launching t4: %v", err)
		}
		if got := rig.get("t3").SandboxID; got != run.SandboxID {
			t.Fatalf("the premise: t3 runs in %s, want the kept box %s", got, run.SandboxID)
		}
		if len(decided) != 1 || decided[0].Moved != executorkeep.BoxMismatch || rig.get("t4").SandboxID == run.SandboxID {
			t.Errorf("t4 was told %+v and runs in %s; want a new box, for its setup", decided, rig.get("t4").SandboxID)
		}
		if r, ok := store.record(run.SandboxID); !ok || r.TakenBy != "t3" || r.Gone != "" ||
			slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Errorf("t3's box has the record %+v (%v) and the deleted are %v; want it t3's still", r, ok, provider.KilledIDs())
		}
	})
}

// A NEXT TURN IS TOLD WHAT THE TAKE FOUND OF ITS LAST TURN'S BOX: one whose
// container was made again runs in that box, handed the lead saying what went
// with the old container, and counts `recreated`; one whose home is gone runs
// in a new box, handed the lead saying so, counts `fresh/gone`, and leaves the
// record's tombstone saying gone. Mutation: hand Brief to a recreated box,
// count it in place, or take a gone box's failure as `failed`, and this goes
// red.
func TestANextTurnIsToldWhatTheTakeFoundOfItsBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		found  executorkeep.BoxOutcome
		gone   bool
		brief  string
		counts string
	}{
		"its container made again": {found: executorkeep.BoxRecreated,
			brief: "in the box your last turn left, made again, then the fresh brief", counts: "recreated/"},
		"its home gone": {found: executorkeep.BoxInPlace, gone: true,
			brief: "your last turn's box is gone, then the fresh brief", counts: "fresh/gone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := settled(rig, "t2")
				if !keeps(t, rig.coordinator, run) {
					t.Fatal("the box was not kept")
				}
				finish(t, rig, "t2")
				rig.coordinator.syncSeat(t.Context(), "swe")
				provider.mu.Lock()
				provider.found = tc.found
				provider.mu.Unlock()
				if tc.gone {
					provider.homeGone(run.SandboxID)
				}
				var decided []LaunchDecision
				launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), &decided)
				started := rig.runner.Started()
				if last := started[len(started)-1]; last.Brief != tc.brief {
					t.Errorf("the next turn was handed %q, want %q", last.Brief, tc.brief)
				}
				if got := meter.said(); !slices.Equal(got, []string{"fresh/not_kept", tc.counts}) {
					t.Errorf("the next turns' boxes were counted %v, want %s second", got, tc.counts)
				}
				inBox := rig.get("t3").SandboxID == run.SandboxID
				if !tc.gone {
					if !inBox || len(decided) != 1 || !decided[0].InPlace || !decided[0].Recreated {
						t.Errorf("the next turn ran in its box: %v, its caller told %+v; want in place, recreated",
							inBox, decided)
					}
					return
				}
				if inBox || len(decided) != 1 || decided[0].Moved != executorkeep.BoxGone || decided[0].InPlace {
					t.Errorf("the next turn ran in its box: %v, its caller told %+v; want a new box, its last gone",
						inBox, decided)
				}
				if r, ok := store.record(run.SandboxID); !ok || r.Gone != executorkeep.BoxGone {
					t.Errorf("the gone box's record = %+v (%v), want its tombstone saying gone", r, ok)
				}
			})
		})
	}
}

// AN END NAMES THE NODE THAT KEPT ITS BOX ONLY ONCE EVERY LOG READER READS ONE
// (executordomain.KeptOnEndNeeds): before, an older applier would defer it.
// Meanwhile a next turn that finds no record of its last turn's box here, and
// no node named, cannot tell one kept elsewhere from none kept: it is handed
// the plain new-box lead and counts `fresh/unknown_host`. Mutation: name the
// node whatever the readers read, or count such a turn `not_kept`, and this
// goes red.
func TestAnEndNamesItsKeepingNodeOnlyOnceEveryReaderReadsIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, meter, m := keepingNode(t, 32<<30)
		keptOnRead(rig, false)
		var decided []LaunchDecision
		req := continuingBase("t2", frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's")))
		req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
		req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != req.Session.Replaced {
			t.Errorf("the run was handed %q, want the plain new-box lead", last.Brief)
		}
		if len(decided) != 1 || decided[0].Moved != "" || decided[0].InPlace {
			t.Errorf("the launch's caller was told %+v, want a new box, said no more of", decided)
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/unknown_host"}) {
			t.Errorf("the next turn's box was counted %v, want fresh/unknown_host", got)
		}
		run := settled(rig, "t2")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the box was not kept")
		}
		if on := rig.coordinator.keptOn(t.Context(), run); on != "" {
			t.Errorf("an end names node %q as keeping its box while a reader reads no such end", on)
		}
		keptOnRead(rig, true)
		if on := rig.coordinator.keptOn(t.Context(), run); on != "node-a" {
			t.Errorf("an end names node %q once every reader reads one, want node-a", on)
		}
	})
}

// A NODE WHOSE BUDGET IS 0 KEEPS NO BOX AND HANDS NONE OUT: its settled turn's
// box is reclaimed before any work on it (the keeper never stops or scrubs
// it), and a next turn finding a box kept under an earlier, larger budget
// finds it evicted, never takes it. Mutation: drop keepable's budget check,
// and the keeper keeps the box first; drop the take's budget pass, and the
// next turn runs in the box.
func TestANodeWithABudgetOfZeroKeepsNoBoxAndHandsNoneOut(t *testing.T) {
	t.Parallel()
	settle := func(t *testing.T, rig *coordRig, turn string) PendingRun {
		t.Helper()
		run0 := rig.get(turn)
		if stamped, err := rig.pending.StampCapture(t.Context(), turn,
			SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
				State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		run := rig.get(turn)
		if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone(turn) {
			t.Fatal("the turn's settled ending did not finish")
		}
		return run
	}
	t.Run("its turn's box", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, store, _, m := keepingNode(t, 0)
			launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
			run := settle(t, rig, "t2")
			if _, kept := provider.keptOf(run.SandboxID); kept {
				t.Error("the keeper stopped and scrubbed a box a budget of 0 cannot keep")
			}
			if !slices.Contains(provider.KilledIDs(), run.SandboxID) {
				t.Error("the box was not reclaimed")
			}
			if r, ok := store.record(run.SandboxID); ok {
				t.Errorf("a box not kept is recorded: %+v", r)
			}
		})
	})
	t.Run("a box kept under a larger budget", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
			launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
			run := settle(t, rig, "t2")
			if r, ok := store.record(run.SandboxID); !ok || !r.waiting() {
				t.Fatalf("the box was not kept under the larger budget: %+v (%v)", r, ok)
			}
			// A REVISION SETS THE BUDGET TO 0, as a node's configuration is applied.
			zero, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: provider},
				Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxesMaxBytes: 0, KeptBoxes: store})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			rig.coordinator.SetManager(zero)
			launchBase(t, rig, zero, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
			if got := rig.get("t3").SandboxID; got == run.SandboxID {
				t.Fatal("the next turn ran in a box a budget of 0 does not allow")
			}
			if r, ok := store.record(run.SandboxID); !ok || r.Gone != executorkeep.BoxEvicted {
				t.Errorf("its record = %+v (%v), want its tombstone saying evicted", r, ok)
			}
			if got := meter.said(); !slices.Equal(got, []string{"fresh/not_kept", "fresh/evicted"}) {
				t.Errorf("the next turns' boxes were counted %v", got)
			}
		})
	})
}

// olderBy is since dated d earlier on the runs bucket's clock: a box that
// much older than its row says.
func olderBy(since coord.Stored[coord.InRuns], d time.Duration) coord.Stored[coord.InRuns] {
	return coord.StoredOn[coord.InRuns](since.Shown().Add(-d))
}
