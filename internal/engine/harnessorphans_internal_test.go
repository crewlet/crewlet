package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
)

// ring has the rig's node hold the key id alone, as a node of another keyring.
func (r *pendingRig) ring(id string) {
	r.t.Helper()
	cipher := valueRing(r.t, id)
	r.cipher = func() secrets.Cipher { return cipher }
}

// others is the fleet's other live nodes.
func (r *pendingRig) others(nodes map[string]*coord.HarnessReads) {
	r.nodes = func(context.Context) (map[string]*coord.HarnessReads, error) { return nodes, nil }
}

func (r *pendingRig) turns() {
	r.t.Helper()
	if err := r.turn(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

// WHAT THE DUTY'S HOLDER CANNOT OPEN IS APPLIED BY A NODE THAT CAN, on that
// node's own turn once its oldest has waited an hour, and not before: until then
// it is the duty's.
//
// Mutations, each red: turn only on the duty's holder; take what has not waited;
// stop at a set that does not open here.
func TestEveryNodeAppliesWhatItOpens(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.ring("k2")
	first := capturedOf(1, 10)
	first.Handle, first.Provenance.Turn, first.Launch, first.MintedAt = "ana", "t0", "l", r.now
	if err := r.file(t.Context(), r.writes.OpID(first), first); err != nil {
		t.Fatal(err)
	}
	r.ring("k1")
	r.now = r.now.Add(time.Minute)
	r.take(r.run("t1"))
	r.log.err = nil

	// The duty's holder, which has neither key.
	r.ring("k3")
	r.now = r.now.Add(harnessPendingTurnAge)
	if _, err := r.sweep(t.Context()); !errors.Is(err, errPendingNotHere) || len(r.heads()) != 2 {
		t.Fatalf("the duty's sweep answered %v with %d waiting, want that it opens neither", err, len(r.heads()))
	}
	r.ring("k1")
	r.turns()
	if len(r.heads()) != 2 {
		t.Fatalf("%d wait after a turn an hour from the take, want both: it is the duty's until then", len(r.heads()))
	}
	r.now = r.now.Add(time.Minute)
	r.turns()
	if heads, said := r.heads(), r.says("t1"); len(heads) != 1 || heads[0].ID.Handle != "ana" || len(said) != 0 {
		t.Errorf("after the turn %+v wait and the run says %v, want ana's alone and nothing", heads, said)
	}
}

// stands takes this node's turns for as long as a finding must have stood.
func (r *pendingRig) stands() {
	r.t.Helper()
	r.turns()
	for range harnessPendingOrphanStood / maintenance.Interval {
		r.now = r.now.Add(maintenance.Interval)
		r.turns()
	}
}

// silentListing answers a listing of every seat's with an error.
type silentListing struct{ coord.HarnessPendings }

func (s silentListing) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	if handle == "" {
		return coord.HarnessPendingListing{}, errors.New("the store did not answer")
	}
	return s.HarnessPendings.ListHarnessPending(ctx, handle)
}

// unlisted takes n turns, one each interval, that cannot list the queue.
func (r *pendingRig) unlisted(n int) {
	r.t.Helper()
	answering := r.store
	r.store = silentListing{answering}
	for range n {
		if err := r.turn(r.t.Context()); err == nil {
			r.t.Fatal("premise: a turn that could not list the queue did not say so")
		}
		r.now = r.now.Add(maintenance.Interval)
	}
	r.store = answering
}

// fullOfKeyGone fills seat swe's bound with captures sealed under k1, a day and more
// old, and one of now under k3, which a take waits behind: the rig's node holds k2.
func fullOfKeyGone(t *testing.T) *pendingRig {
	t.Helper()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	for i := range coord.MaxHarnessPendingCaptures - 2 {
		r.waits("swe", fmt.Sprintf("f%d", i), "k1", 10)
	}
	r.log.err = nil
	r.now = r.now.Add(harnessPendingOrphan + time.Hour)
	r.held()
	return r
}

// held files one more of swe's that a take waits behind: too young to be lost, and
// sealed under k3, which the rig's node, left holding k2, does not.
func (r *pendingRig) held() {
	r.t.Helper()
	r.waits("swe", "held", "k3", 10)
	r.ring("k2")
}

// WHAT NO LIVE NODE OPENS ENDS WHERE A CAPTURE THAT MUST WAIT HAS NO ROOM: at the
// seat's bound the oldest is dropped, named on its run, and the new one waits. It is
// left, and the new one refused, while a live node may open it (one that holds its
// key, or a build too old to say), while the nodes cannot be read, and until this
// node's turns have found it so for an hour: a day since the take is not a day in
// which it could be applied.
//
// Mutations, each red: end it by its age alone; take a silent node as one that
// cannot, or one of an older build that holds its key as one that can; end it at
// the first turn; count from the first finding to now; keep a finding across a turn
// that failed; trust one however long ago; end it where the nodes are not read; do
// not ask them again as it ends.
func TestWhatNoLiveNodeOpensEndsAtTheSeatsBound(t *testing.T) {
	t.Parallel()
	lacks := map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{"k2"}}}
	stands := (*pendingRig).stands
	for name, c := range map[string]struct {
		arrange func(*pendingRig)
		ends    bool
	}{
		"no live node holds its key": {func(r *pendingRig) { r.others(lacks); stands(r) }, true},
		"this node is alone":         {stands, true},
		"another holds its key": {func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{"k1"}}})
			stands(r)
		}, false},
		// NOBODY APPLIES IT UNTIL THAT NODE IS UPGRADED: past the day, each new take
		// refused behind it would be lost in its place.
		"another holds its key, its build a version older": {func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion - 1, Keys: []string{"k1"}}})
			stands(r)
		}, true},
		"another is too old to say": {func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": lacks["n2"], "n3": nil})
			stands(r)
		}, false},
		"found so only now": {func(r *pendingRig) { r.others(lacks); r.turns() }, false},
		"never found so":    {func(r *pendingRig) { r.others(lacks) }, false},
		"found so once, then no turn for an hour": {func(r *pendingRig) {
			r.others(lacks)
			r.turns()
			r.now = r.now.Add(harnessPendingOrphanStood)
		}, false},
		"found so for half an hour, then half an hour with no turn": {func(r *pendingRig) {
			r.others(lacks)
			r.turns()
			for range 2 {
				r.now = r.now.Add(maintenance.Interval)
				r.turns()
			}
			r.now = r.now.Add(harnessPendingOrphanStood - 2*maintenance.Interval)
		}, false},
		"found so for an hour, then no turn for more than half an hour": {func(r *pendingRig) {
			r.others(lacks)
			stands(r)
			r.now = r.now.Add(2*maintenance.Interval + time.Minute)
		}, false},
		"found so once, then an hour the queue was not listed": {func(r *pendingRig) {
			r.others(lacks)
			r.turns()
			r.unlisted(4)
		}, false},
		"found so again only after a turn that could not list": {func(r *pendingRig) {
			r.others(lacks)
			for range 3 {
				r.turns()
				r.now = r.now.Add(maintenance.Interval)
			}
			r.unlisted(1)
			r.turns()
		}, false},
		"its key back as it ends": {func(r *pendingRig) {
			r.others(lacks)
			stands(r)
			r.others(map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{"k1"}}})
		}, false},
		"the nodes not read as it ends": {func(r *pendingRig) {
			r.others(lacks)
			stands(r)
			r.nodes = silentNodes
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := fullOfKeyGone(t)
			c.arrange(r)
			before := r.heads()
			left := r.take(r.run("t2"))
			after := r.heads()
			first := slices.ContainsFunc(after, func(h coord.HarnessPendingHead) bool { return h.Turn == "t1" })
			if !c.ends {
				if len(after) != len(before) || !first || r.says("t1")["t1.md"] != executorkeep.LeftPending ||
					len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftUnapplied {
					t.Errorf("%d waited and %d do, the oldest %v; the new one came to %+v, want all left and it refused",
						len(before), len(after), first, left)
				}
				return
			}
			if len(after) != len(before) || first || r.says("t1")["t1.md"] != executorkeep.LeftUnapplied {
				t.Errorf("%d waited and %d do, the oldest %v, its run saying %v; want it alone ended by name",
					len(before), len(after), first, r.says("t1"))
			}
			if len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftPending {
				t.Errorf("the new one came to %+v, want it to wait", left)
			}
		})
	}
}

// crowdedPendings is a store that holds others' bytes beside its own, and says when
// it ended one.
type crowdedPendings struct {
	coord.HarnessPendings
	others int64
	ended  func()
}

func (s crowdedPendings) PurgeHarnessPending(ctx context.Context, id coord.HarnessPendingID, version uint64) (bool,
	error) {
	held, err := s.HarnessPendings.PurgeHarnessPending(ctx, id, version)
	if s.ended != nil {
		s.ended()
	}
	return held, err
}

func (s crowdedPendings) HarnessPendingBytes(ctx context.Context) (int64, error) {
	held, err := s.HarnessPendings.HarnessPendingBytes(ctx)
	return held + s.others, err
}

// crowd has other seats fill the company's bound to the last byte.
func (r *pendingRig) crowd() {
	r.t.Helper()
	held, err := r.fleet.HarnessPendingBytes(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	r.store = crowdedPendings{HarnessPendings: r.fleet, others: harnessPendingBound(r.seats()) - held}
}

// waits files a capture of so many bytes for handle, sealed under the key id.
func (r *pendingRig) waits(handle, turn, id string, size int) {
	r.t.Helper()
	r.ring(id)
	c := capturedOf(1, size)
	c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, turn, "l", r.now
	if err := r.file(r.t.Context(), r.writes.OpID(c), c); err != nil {
		r.t.Fatal(err)
	}
}

// fillTo files one more of swe's under k1, so that about free bytes are left of
// its bound.
func (r *pendingRig) fillTo(turn string, free int) {
	r.t.Helper()
	left := coord.MaxHarnessPendingSeatBytes - free
	for _, h := range r.heads() {
		left -= h.Bytes
	}
	r.waits("swe", turn, "k1", left*3/4)
}

func (r *pendingRig) waiting() []string {
	r.t.Helper()
	var turns []string
	for _, h := range r.heads() {
		turns = append(turns, h.Turn)
	}
	return turns
}

// lostAhead has the rig's node hold k2 alone, a day and more later, every capture
// under k1 opened by no live node and found so by its turns, and one under k3 by n2.
func (r *pendingRig) lostAhead() {
	r.t.Helper()
	r.others(map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{"k3"}}})
	r.ring("k2")
	r.now = r.now.Add(harnessPendingOrphan + time.Hour)
	r.stands()
	r.log.ops, r.log.turns = nil, nil
}

// dropped is the runs the log was told lost their memory, in that order.
func (r *pendingRig) dropped() []string {
	var turns []string
	for _, turn := range r.log.turns {
		if len(turn.Files) == 0 && turn.LeftOut.More > 0 {
			turns = append(turns, turn.Provenance.Turn)
		}
	}
	return turns
}

// came is what became of the one file a take left out, "" where it left none.
func came(left executorkeep.LeftOuts) executorkeep.LeftOutReason {
	if len(left.Files) == 0 {
		return ""
	}
	return left.Files[0].Why
}

// WHAT ENDS MAKES ROOM FOR THE NEW ONE, at both bounds alike and with as few as that
// takes, from the oldest; and none ends where all of the lost would not make it. One
// a live node may open, or that is not lost yet, never does, whose bytes count for
// nothing; nor does one for a capture that is applied, that fits or that changes
// nothing, and another seat's never does.
//
// Mutations, each red: end what there is though it is too little; end one more than
// it takes; judge one bound alone; end for a capture that changes nothing; end one
// that is not lost; count the room of one that opens here; stop at one that is held;
// ask the live nodes once for all.
func TestWhatEndsMakesRoomForTheNewOne(t *testing.T) {
	t.Parallel()
	sized := func(size int) func(*sandbox.MemoryCapture) {
		return func(c *sandbox.MemoryCapture) { c.Changes = capturedOf(1, size).Changes }
	}
	filled := func(r *pendingRig, from int) {
		for i := range coord.MaxHarnessPendingCaptures - from {
			r.waits("swe", fmt.Sprintf("o%02d", i+from), "k1", 10)
		}
	}
	const applied, waits, refused = "", executorkeep.LeftPending, executorkeep.LeftUnapplied
	for name, c := range map[string]struct {
		waits func(*pendingRig)
		held  bool              // a take waits behind one more, though all these are lost
		crowd bool              // the company's bound is full too
		then  func(*pendingRig) // once the lost ones have stood
		as    func(*sandbox.MemoryCapture)
		ended []string
		left  int // how many wait after it, the new one among them
		came  executorkeep.LeftOutReason
	}{
		"nothing holds it up, whatever its size": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10<<10)
			for i := range 5 {
				r.waits("swe", fmt.Sprintf("o%d", i+2), "k2", 1<<20)
			}
		}, as: sized(1200 << 10), left: 1, came: applied},
		"the lost one is too little, before two that are held": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 100<<10)
			r.waits("swe", "o2", "k3", 3<<20)
			r.waits("swe", "o3", "k3", 2200<<10)
		}, as: sized(1 << 20), left: 3, came: refused},
		"the next is lost a day too late": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10)
		}, then: func(r *pendingRig) {
			r.waits("swe", "o2", "k1", 3<<20)
			r.waits("swe", "o3", "k1", 2300<<10)
			r.ring("k2")
		}, as: sized(1 << 20), left: 3, came: refused},
		"many small files, wider than their text": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 60<<10)
			r.waits("swe", "o2", "k1", 60<<10)
			r.waits("swe", "o3", "k1", 60<<10)
			r.waits("swe", "o4", "k1", 3<<20)
			r.fillTo("o5", 100<<10)
		}, held: true, as: func(c *sandbox.MemoryCapture) {
			c.Changes = nil
			for i := range 400 {
				f := capturedOf(1, 40).Changes[0]
				f.Path = fmt.Sprintf("skills/%s/reference/%03d-%s.md", strings.Repeat("s", 40), i, strings.Repeat("n", 60))
				f.Base = &executorkeep.FileBase{Digest: f.Digest}
				c.Changes = append(c.Changes, f)
			}
		}, ended: []string{"o1", "o2"}, left: 5, came: waits},
		"it fits as it is": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 100<<10)
			r.waits("swe", "o2", "k1", 3<<20)
			r.fillTo("o3", 30<<10)
		}, held: true, as: sized(10), left: 5, came: waits},
		"it changes nothing": {waits: func(r *pendingRig) { filled(r, 1) }, held: true, as: func(c *sandbox.MemoryCapture) {
			c.Changes = nil
			c.LeftOut.Add("big.md", executorkeep.LeftNoRoom)
		}, left: coord.MaxHarnessPendingCaptures, came: executorkeep.LeftNoRoom},
		"the company's bound, and the oldest is enough": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 64<<10)
			r.waits("swe", "o2", "k1", 64<<10)
		}, held: true, crowd: true, as: sized(10), ended: []string{"o1"}, left: 3, came: waits},
		"the company's bound, and all of them are too small": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10)
			r.waits("swe", "o2", "k1", 10)
		}, held: true, crowd: true, as: sized(64 << 10), left: 3, came: refused},
		"the company's bound, and only another seat's is lost": {waits: func(r *pendingRig) {
			r.waits("ana", "o1", "k1", 64<<10)
			r.waits("swe", "o2", "k3", 64<<10)
		}, crowd: true, as: sized(10), left: 2, came: refused},
		"the company's bound, and the lost one is behind one that is held": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k3", 10)
			r.waits("swe", "o2", "k1", 64<<10)
		}, crowd: true, as: sized(10), ended: []string{"o2"}, left: 2, came: waits},
		"one between them opens here, applied and still filed": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10)
			unmarked := r.run("o2")
			unmarked.Changes = capturedOf(1, 64<<10).Changes
			r.ring("k2")
			if err := r.file(r.t.Context(), r.writes.OpID(unmarked), unmarked); err != nil {
				r.t.Fatal(err)
			}
			r.waits("swe", "o3", "k1", 64<<10)
		}, held: true, crowd: true, as: sized(40 << 10), ended: []string{"o1", "o3"}, left: 3, came: waits},
		"one that opens here waits behind one that is held": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k3", 10)
			r.waits("swe", "o2", "k2", 64<<10)
			r.waits("swe", "o3", "k1", 64<<10)
		}, crowd: true, as: sized(40 << 10), ended: []string{"o3"}, left: 3, came: waits},
		"both bounds, and the seat's alone would take one": {waits: func(r *pendingRig) {
			r.waits("swe", "o00", "k1", 10)
			r.waits("swe", "o01", "k1", 64<<10)
			filled(r, 3)
		}, held: true, crowd: true, as: sized(8 << 10), ended: []string{"o00", "o01"},
			left: coord.MaxHarnessPendingCaptures - 1, came: waits},
		"both bounds, and the company's needs one that is held": {waits: func(r *pendingRig) {
			r.waits("swe", "o00", "k1", 10)
			r.waits("swe", "o01", "k3", 64<<10)
			filled(r, 2)
		}, crowd: true, as: sized(64 << 10), left: coord.MaxHarnessPendingCaptures, came: refused},
		"the second's key comes back as the first ends": {waits: func(r *pendingRig) {
			r.waits("swe", "o00", "k1", 10)
			r.waits("swe", "o01", "k1", 64<<10)
			filled(r, 3)
		}, held: true, crowd: true, then: func(r *pendingRig) {
			key, crowd := "k3", r.store.(crowdedPendings)
			crowd.ended = func() { key = "k1" }
			r.store = crowd
			r.nodes = func(context.Context) (map[string]*coord.HarnessReads, error) {
				return map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{key}}}, nil
			}
		}, as: sized(8 << 10), ended: []string{"o00"}, left: coord.MaxHarnessPendingCaptures - 1, came: refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c.waits(r)
			r.lostAhead()
			if c.held {
				r.held()
			}
			if c.crowd {
				r.crowd()
			}
			if c.then != nil {
				c.then(r)
			}
			taken := r.run("new")
			c.as(&taken)
			left := r.take(taken)
			if ended, still := r.dropped(), r.waiting(); !slices.Equal(ended, c.ended) || len(still) != c.left ||
				came(left) != c.came {
				t.Errorf("%v ended, %d wait and the new one came to %q; want %v, %d and %q", ended, len(still), came(left),
					c.ended, c.left, c.came)
			}
		})
	}
}

// A SEAT WITH A LOST KEY GOES ON LEARNING, take after take, and what is lost goes on
// waiting for its key: where what waits behind opens here, where the company's bound
// is full, and where another live node holds the next, once that node's own turn has
// applied it.
//
// Mutation: stop at a lost one.
func TestASeatBehindALostKeyLearnsAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		waits func(*pendingRig)
		crowd bool
		size  int
		first executorkeep.LeftOutReason // what the first take comes to; every later one is applied
		lost  []string
	}{
		"the rest opens here": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10<<10)
			for i := range 5 {
				r.waits("swe", fmt.Sprintf("o%d", i+2), "k2", 1<<20)
			}
		}, size: 1200 << 10, lost: []string{"o1"}},
		"the company's bound is full": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 10)
			r.waits("swe", "o2", "k1", 10)
		}, crowd: true, size: 64 << 10, lost: []string{"o1", "o2"}},
		"another node holds the next": {waits: func(r *pendingRig) {
			r.waits("swe", "o1", "k1", 100<<10)
			r.waits("swe", "o2", "k3", 3<<20)
			r.waits("swe", "o3", "k3", 2200<<10)
		}, size: 1 << 20, first: executorkeep.LeftUnapplied, lost: []string{"o1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c.waits(r)
			if c.crowd {
				r.crowd()
			}
			r.lostAhead()
			want := c.first
			for day := range 3 {
				taken := r.run(fmt.Sprintf("new%d", day))
				taken.Changes = capturedOf(1, c.size).Changes
				if got := came(r.take(taken)); got != want {
					t.Fatalf("the take of day %d came to %q, want %q; %v wait", day, got, want, r.waiting())
				}
				want = ""
				r.ring("k3") // the other node, on its own turn
				r.turns()
				r.ring("k2")
				if still := r.waiting(); !slices.Equal(still, c.lost) || len(r.dropped()) != 0 {
					t.Fatalf("%v still wait after day %d and %v ended, want %v and none", still, day, r.dropped(), c.lost)
				}
				for range 24 * time.Hour / maintenance.Interval {
					r.now = r.now.Add(maintenance.Interval)
					r.turns()
				}
			}
		})
	}
}

// NOTHING ENDS WHILE A NODE COULD NOT READ ITS END: this node's turns found the
// oldest lost for an hour, then a node of an older build joined before the next turn.
// Mutation: make room whatever the drain stopped at.
func TestNothingEndsBesideANodeThatWouldNotReadIt(t *testing.T) {
	t.Parallel()
	r := fullOfKeyGone(t)
	reads := harnessReaders{reads: true}
	r.writes.readers = func(context.Context, bool) harnessReaders { return reads }
	r.stands()
	r.log.ops = nil
	reads = harnessReaders{below: "node n3"}
	if left := r.take(r.run("new")); came(left) != executorkeep.LeftUnapplied || len(r.log.ops) != 0 ||
		len(r.heads()) != coord.MaxHarnessPendingCaptures {
		t.Errorf("the new one came to %+v, the log was told %v and %d wait; want it refused, nothing told and all as they were",
			left, r.log.ops, len(r.heads()))
	}
}

// NOR ON A READ OF THE LIVE NODES THAT FAILED, though the next one answers: a drain
// that could read them would have passed the lost one, and nothing need end.
// Mutation: make room behind one whose nodes were not read.
func TestNothingEndsWhereTheDrainDidNotReadTheNodes(t *testing.T) {
	t.Parallel()
	r := fullOfKeyGone(t)
	r.stands()
	r.log.ops = nil
	answers, asked := r.nodes, 0
	r.nodes = func(ctx context.Context) (map[string]*coord.HarnessReads, error) {
		if asked++; asked == 1 {
			return silentNodes(ctx)
		}
		return answers(ctx)
	}
	if left := r.take(r.run("new")); came(left) != executorkeep.LeftUnapplied || len(r.dropped()) != 0 ||
		len(r.heads()) != coord.MaxHarnessPendingCaptures || asked == 0 {
		t.Errorf("the new one came to %+v, %v ended and %d wait, the nodes asked %d times; want it refused and all as they were",
			left, r.dropped(), len(r.heads()), asked)
	}
}

// A DATABASE A LOST CAPTURE CHANGES TOO IS TAKEN ALL THE SAME, sealed once, with what
// means nothing without it: applied, and where the take waits behind another, waiting
// whole. A lost one is not ahead of it.
//
// Mutations, each red: stop at the lost one; count it as ahead.
func TestADatabaseBehindALostOneIsTaken(t *testing.T) {
	t.Parallel()
	const at, other, content = "db/state.sqlite", "db/logs.sqlite", "a store's bytes"
	store := func(path string) executorkeep.FileChange {
		return executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
			Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Binary: true}
	}
	kept := []executorkeep.Together{{Path: at, Digest: executorkeep.FileDigest(content), With: []string{"of"}}}
	for name, c := range map[string]struct {
		together []executorkeep.Together
		held     bool
	}{
		"alone":                                  {},
		"with all that rests on it":              {together: kept},
		"alone, and waiting":                     {held: true},
		"with all that rests on it, and waiting": {together: kept, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			first := capturedOf(1, 10)
			first.Provenance.Turn, first.Launch, first.MintedAt = "o1", "l", r.now
			waiting := store(at)
			waiting.Object = &executorkeep.SealedObject{ContentKey: "k1", Object: objstore.Object{
				Key: objstore.KeyAt(r.now), Hash: objstore.HashOf([]byte(content)), Size: 64}}
			first.Changes = append(first.Changes, waiting)
			if err := r.file(t.Context(), r.writes.OpID(first), first); err != nil {
				t.Fatal(err)
			}
			r.lostAhead()
			want, wait := 0, []string{"o1"}
			if c.held {
				r.held()
				want, wait = 3, []string{"o1", "held", "new"}
			}
			sealed := 0
			r.seals.now = func() time.Time { sealed++; return r.now }
			taken := r.run("new")
			taken.Changes, taken.Together = append(taken.Changes, store(other), store(at)), c.together
			open := &sandbox.HarnessStore{Size: int64(len(content)), Digest: executorkeep.FileDigest(content),
				Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}
			taken.Stores = map[string]*sandbox.HarnessStore{at: open, other: open}
			left := r.take(taken)
			if len(left.Files) != want || slices.ContainsFunc(left.Files, func(f executorkeep.LeftOut) bool {
				return f.Why != executorkeep.LeftPending
			}) || !slices.Equal(r.waiting(), wait) || len(r.dropped()) != 0 || sealed != 2 {
				t.Errorf("the take came to %+v, %v wait, %v ended and %d databases were sealed; want %d files waiting, %v, "+
					"none and two", left.Files, r.waiting(), r.dropped(), sealed, want, wait)
			}
		})
	}
}

// NOR IS ONE NO LIVE NODE OPENS AHEAD OF IT BEFORE THAT COUNTS AS LOST, in its first
// day or an hour after a node starts: the take's database waits with the rest, and
// is applied once the other is passed. One another node may open, or one with the
// nodes not read, is ahead, so a database not made from its copy is named.
//
// Mutations, each red: count only a lost one as not ahead; count none that does not
// open here; count one so where the nodes are not read.
func TestADatabaseBehindOneNoNodeOpensWaitsWithTheRest(t *testing.T) {
	t.Parallel()
	const at, content = "db/state.sqlite", "a store's bytes"
	holding := func(key string) func(*pendingRig) {
		return func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{key}}})
		}
	}
	for name, c := range map[string]struct {
		nodes func(*pendingRig)
		want  executorkeep.LeftOutReason
	}{
		"no node opens it":     {holding("k3"), executorkeep.LeftPending},
		"another node does":    {holding("k1"), executorkeep.LeftChangedMeanwhile},
		"the nodes not read":   {func(r *pendingRig) { r.nodes = silentNodes }, executorkeep.LeftChangedMeanwhile},
		"this node, not alone": {func(r *pendingRig) { r.ring("k1"); r.log.err = errNoNodeServes }, executorkeep.LeftChangedMeanwhile},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			database := func(content string) executorkeep.FileChange {
				return executorkeep.FileChange{Path: at, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
					Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Binary: true}
			}
			first, waiting := capturedOf(1, 10), database("another's bytes")
			first.Provenance.Turn, first.Launch, first.MintedAt = "o1", "l", r.now
			waiting.Object = &executorkeep.SealedObject{ContentKey: "k1", Object: objstore.Object{
				Key: objstore.KeyAt(r.now), Hash: objstore.HashOf([]byte(content)), Size: 64}}
			first.Changes = append(first.Changes, waiting)
			if err := r.file(t.Context(), r.writes.OpID(first), first); err != nil {
				t.Fatal(err)
			}
			r.ring("k2")
			c.nodes(r)
			take := r.run("new")
			take.Changes = append(take.Changes, database(content))
			take.Stores = map[string]*sandbox.HarnessStore{at: {Size: int64(len(content)), Digest: executorkeep.FileDigest(content),
				Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}}
			r.take(take)
			want := map[string]executorkeep.LeftOutReason{"new.md": executorkeep.LeftPending, at: c.want}
			if said := r.says("new"); !maps.Equal(said, want) || !slices.Equal(r.waiting(), []string{"o1", "new"}) {
				t.Errorf("the run says %v and %v wait, want %v behind o1", said, r.waiting(), want)
			}
		})
	}
}

// A DATABASE THAT IS NOT SEALED IN TIME COSTS ITSELF ALONE: the rest of the take has
// a write's whole time left on the log, with a queue or without one, and where that
// does not answer the time to be filed.
//
// Mutations, each red: seal it on all the time before the filing, or on the take's.
func TestAStoreSealedTooSlowlyCostsTheRestNothing(t *testing.T) {
	t.Parallel()
	const at, text = "db/state.sqlite", "t1.md"
	for name, c := range map[string]struct {
		alone bool // the company keeps no queue
		err   error
		want  map[string]executorkeep.LeftOutReason
	}{
		"the log answers":              {want: map[string]executorkeep.LeftOutReason{at: executorkeep.LeftNoRoom}},
		"the log answers, no queue":    {alone: true, want: map[string]executorkeep.LeftOutReason{at: executorkeep.LeftNoRoom}},
		"the log answers nothing":      {err: errNoNodeServes, want: map[string]executorkeep.LeftOutReason{at: executorkeep.LeftNoRoom, text: executorkeep.LeftPending}},
		"nothing answers and no queue": {alone: true, err: errNoNodeServes, want: map[string]executorkeep.LeftOutReason{at: executorkeep.LeftNoRoom, text: executorkeep.LeftUnapplied}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newPendingRig(t)
				r.log.err = c.err
				if c.alone {
					r.fleet.HoldHarnessPending(0)
				}
				var had time.Duration
				r.log.within = func(ctx context.Context) {
					by, _ := ctx.Deadline()
					had = time.Until(by)
				}
				take := storeTaken(r.run("t1"), func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				})
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				left, _, waits := r.queued().ApplyMemory(ctx, take)
				got := map[string]executorkeep.LeftOutReason{}
				for _, f := range left.Files {
					got[f.Path] = f.Why
				}
				filed := c.err != nil && !c.alone
				if !maps.Equal(got, c.want) || waits != filed || (len(r.heads()) > 0) != filed || had < harnessPendingWrite {
					t.Errorf("it came to %v, waiting %v with %d filed, the log given %s; want %v, waiting %v, and a write's %s",
						got, waits, len(r.heads()), had, c.want, filed, harnessPendingWrite)
				}
			})
		})
	}
}

// NOR DOES IT COST THE ROOM THE REST MAKES TO WAIT, behind a capture that is held.
//
// Mutation, red: seal on all the time there is where something is ahead.
func TestAStoreSealedTooSlowlyLeavesTimeToMakeRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPendingRig(t)
		for i := range coord.MaxHarnessPendingCaptures - 1 {
			r.waits("swe", fmt.Sprintf("f%02d", i), "k1", 10)
		}
		r.lostAhead()
		r.held()
		var had time.Duration
		r.log.within = func(ctx context.Context) {
			by, _ := ctx.Deadline()
			had = time.Until(by)
		}
		take := storeTaken(r.run("new"), func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		left, _, waits := r.queued().ApplyMemory(ctx, take)
		want := map[string]executorkeep.LeftOutReason{"new.md": executorkeep.LeftPending, "db/state.sqlite": executorkeep.LeftNoRoom}
		got := map[string]executorkeep.LeftOutReason{}
		for _, f := range left.Files {
			got[f.Path] = f.Why
		}
		if !maps.Equal(got, want) || !waits || !slices.Equal(r.dropped(), []string{"f00"}) || had <= 0 {
			t.Errorf("it came to %v, waiting %v, with %v ended in the %s left; want %v, waiting, and f00 ended in time",
				got, waits, r.dropped(), had, want)
		}
	})
}

// A TAKE WITH LITTLE TIME LEFT STILL ASKS THE STORE, on half of it: one that answers
// at once costs the run no database.
//
// Mutation, red: keep a write's whole time whatever is left.
func TestAStoreIsSealedInWhatLittleTimeIsLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPendingRig(t)
		r.fleet.HoldHarnessPending(0)
		take := storeTaken(r.run("new"), context.Context.Err)
		ctx, cancel := context.WithTimeout(t.Context(), harnessPendingWrite/2)
		defer cancel()
		left, as, _ := r.queued().ApplyMemory(ctx, take)
		if !left.Empty() || as != executorkeep.TakeFinal || len(r.seals.stores) != 1 {
			t.Errorf("it came to %+v as %q with %d databases sealed, want all kept", left, as, len(r.seals.stores))
		}
	})
}

// storeTaken is c with a database its run made, read once asked says nothing.
func storeTaken(c sandbox.MemoryCapture, asked func(context.Context) error) sandbox.MemoryCapture {
	const at, content = "db/state.sqlite", "a store's bytes"
	digest := executorkeep.FileDigest(content)
	c.Changes = append(c.Changes, executorkeep.FileChange{Path: at, Kind: executorkeep.FileMemory,
		Format: executorkeep.WholeFile.Name(), Digest: digest, Size: int64(len(content)), Binary: true})
	c.Stores = map[string]*sandbox.HarnessStore{at: {Size: int64(len(content)), Digest: digest,
		Open: func(ctx context.Context) (io.ReadCloser, error) {
			if err := asked(ctx); err != nil {
				return nil, err
			}
			return io.NopCloser(strings.NewReader(content)), nil
		}}}
	return c
}

// A GAP OF TURNS STARTS THE HOUR AGAIN: what this node found before one says
// nothing of the time between. Mutation: keep the first finding across it.
func TestAGapOfTurnsStartsTheHourAgain(t *testing.T) {
	t.Parallel()
	var o harnessOrphans
	at := time.Now()
	o.found([]string{"a"}, at)
	at = at.Add(harnessPendingOrphanStood)
	o.found([]string{"a"}, at)
	if stood := o.stood("a", at); stood != 0 {
		t.Errorf("found twice an hour apart with no turn between, it has stood %s, want nothing", stood)
	}
}

// AN ENDED ONE THAT WOULD STAY FILED ENDS FOR NO ROOM: its take has not marked its
// run yet, so its record waits for that and frees nothing, and the next ends in its
// place. Mutation: leave the row unasked.
func TestOneItsTakeHasNotMarkedMakesNoRoom(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	unmarked := r.run("t0")
	r.ring("k1")
	if err := r.file(t.Context(), r.writes.OpID(unmarked), unmarked); err != nil {
		t.Fatal(err)
	}
	for i := range coord.MaxHarnessPendingCaptures - 2 {
		r.waits("swe", fmt.Sprintf("f%02d", i), "k1", 10)
	}
	r.lostAhead()
	r.held()
	r.log.judge = func(executordomain.HarnessTurn) error {
		if len(r.log.turns) > coord.MaxHarnessPendingCaptures {
			return errors.New("more ended than wait: the take makes room for ever")
		}
		return nil
	}
	left := r.take(r.run("new"))
	if still := r.waiting(); came(left) != executorkeep.LeftPending || !slices.Equal(r.dropped(), []string{"f00"}) ||
		len(still) != coord.MaxHarnessPendingCaptures || still[0] != "t0" {
		t.Errorf("the new one came to %+v, %v ended and %v wait; want it to wait, f00 ended and t0 still filed", left,
			r.dropped(), still)
	}
}

// hangingLog is a log that does not answer for some seats.
type hangingLog struct {
	*harnessLog
	seats []string
}

func (h hangingLog) ApplyHarnessTurn(ctx context.Context, call executordomain.Call,
	turn executordomain.HarnessTurn) (executordomain.HarnessResult, error) {

	if slices.Contains(h.seats, turn.Handle) {
		<-ctx.Done()
		return executordomain.HarnessResult{}, ctx.Err()
	}
	return h.harnessLog.ApplyHarnessTurn(ctx, call, turn)
}

// SETS THAT USE UP A TURN NEVER KEEP IT FROM THE REST: the next starts with those
// this node's turns have not come to, as the duty's sweep does, since what only
// this node opens no other's makes up for, and in an order apart from the duty's,
// whose sweep runs beside it. Mutations, each red: go through them by name; share
// the duty's order.
func TestTheNextTurnStartsWhereTheLastStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPendingRig(t)
		slow := []string{"a", "b", "c", "d", "e", "e2"}
		for _, seat := range append(slices.Clone(slow), "f") {
			r.waits(seat, "t-"+seat, "k1", 10)
			r.now = r.now.Add(time.Second)
		}
		r.writes.log = hangingLog{r.log, slow}
		r.now = r.now.Add(2 * harnessPendingTurnAge)
		_ = r.turn(t.Context())
		if !slices.Contains(r.waiting(), "t-f") {
			t.Fatal("premise: the slow sets did not use the first turn up")
		}
		r.now = r.now.Add(maintenance.Interval)
		_ = r.turn(t.Context())
		if slices.Contains(r.waiting(), "t-f") {
			t.Errorf("%v wait after a second turn, want the last seat's applied", r.waiting())
		}
		if r.swept.sweeps != 0 {
			t.Errorf("this node's turns counted as %d of the duty's sweeps", r.swept.sweeps)
		}
	})
}

// A BUILT NODE TAKES TURNS UNTIL IT STOPS. Mutations, each red: start none as the
// engine is built; leave them running at its stop.
func TestABuiltNodeTakesTurnsUntilItStops(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	e.harnessTurns.mu.Lock()
	done := e.harnessTurns.done
	e.harnessTurns.mu.Unlock()
	if done == nil {
		t.Fatal("the node takes no turns at the harness memory that waits")
	}
	select {
	case <-done:
		t.Fatal("its turns ended while it runs")
	default:
	}
	e.Stop(context.WithoutCancel(t.Context()))
	select {
	case <-done:
	default:
		t.Error("its turns go on after it stopped")
	}
}

// A TAKE PASSES WHAT IS LOST, which goes on waiting: the take is applied at once, and
// so is all that opens here behind the lost one, by this node's turns too. One that
// may still be applied is waited for: taken within the day, opened by a live node or
// by one that does not say, not found lost for an hour, or with the nodes not read.
// Its key back, a passed one is applied after all, as of its filing.
//
// Mutations, each red: pass whatever does not open here; pass none; pass one where
// the nodes are not read; end what is passed; judge a turn by the oldest, lost or
// not.
func TestATakePassesWhatIsLost(t *testing.T) {
	t.Parallel()
	holds := func(id string) map[string]*coord.HarnessReads {
		return map[string]*coord.HarnessReads{"n2": {Version: coord.HarnessPendingVersion, Keys: []string{id}}}
	}
	behind := func(r *pendingRig) {
		r.waits("swe", "o2", "k2", 10)
		r.now = r.now.Add(2 * harnessPendingTurnAge)
	}
	for name, c := range map[string]struct {
		then   func(*pendingRig)
		passes bool
	}{
		"lost":                             {then: func(*pendingRig) {}, passes: true},
		"lost, and one behind it":          {then: func(r *pendingRig) { behind(r); r.stands() }, passes: true},
		"a live node holds its key":        {then: func(r *pendingRig) { r.others(holds("k1")) }},
		"a live node does not say":         {then: func(r *pendingRig) { r.others(map[string]*coord.HarnessReads{"n2": nil}) }},
		"not found lost for an hour":       {then: func(r *pendingRig) { r.orphans.found(nil, r.now) }},
		"the nodes cannot be read":         {then: func(r *pendingRig) { r.nodes = silentNodes }},
		"taken within the day, and stands": {then: func(r *pendingRig) { r.now = r.heads()[0].ID.TakenAt.Add(harnessPendingOrphan) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.waits("swe", "o1", "k1", 10)
			r.lostAhead()
			c.then(r)
			if still := r.waiting(); !slices.Equal(still, []string{"o1"}) {
				t.Fatalf("%v wait before the take, want o1 alone, this node's turns having applied the rest", still)
			}
			left := r.take(r.run("new"))
			if !c.passes {
				if came(left) != executorkeep.LeftPending || !slices.Equal(r.waiting(), []string{"o1", "new"}) {
					t.Errorf("the new one came to %+v and %v wait, want it to wait behind o1", left, r.waiting())
				}
				return
			}
			if len(left.Files) != 0 || !slices.Equal(r.waiting(), []string{"o1"}) || len(r.dropped()) != 0 {
				t.Fatalf("the new one came to %+v, %v wait and %v ended; want it applied, o1 waiting and none ended", left,
					r.waiting(), r.dropped())
			}
			filed := r.heads()[0].FiledAt
			r.ring("k1")
			r.turns()
			last := r.log.turns[len(r.log.turns)-1]
			if len(r.heads()) != 0 || last.Provenance.Turn != "o1" || !last.FiledAt.Equal(filed) {
				t.Errorf("its key back, %v wait and the last applied is %s as of %s, want none and o1 as of %s", r.waiting(),
					last.Provenance.Turn, last.FiledAt, filed)
			}
		})
	}
}

// silentNodes is the live nodes where the store does not answer.
func silentNodes(context.Context) (map[string]*coord.HarnessReads, error) {
	return nil, errors.New("the store is silent")
}

// WHILE NOTHING CAN BE APPLIED NO CAPTURE IS FOUND ORPHANED: an upgrade that held
// every node back does not count towards the hour. Mutation: leave the gate out of
// a turn.
func TestAnUpgradesTimeIsNotTimeACaptureStood(t *testing.T) {
	t.Parallel()
	r := fullOfKeyGone(t)
	reads := harnessReaders{reads: true}
	r.writes.readers = func(context.Context, bool) harnessReaders { return reads }
	r.turns()
	reads = harnessReaders{below: "node n2"}
	r.now = r.now.Add(maintenance.Interval)
	r.turns()
	reads = harnessReaders{reads: true}
	r.now = r.now.Add(maintenance.Interval)
	r.turns()
	for _, h := range r.heads() {
		if stood := r.orphans.stood(h.ID.OpID, r.now); stood != 0 {
			t.Fatalf("%s has stood %s across an upgrade, want its time to start again", h.Turn, stood)
		}
	}
}

// listingTimes is a store that keeps when every seat's was listed.
type listingTimes struct {
	coord.HarnessPendings
	at *[]time.Time
}

func (s listingTimes) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	*s.at = append(*s.at, time.Now())
	return s.HarnessPendings.ListHarnessPending(ctx, handle)
}

// A NODE TAKES ITS FIRST TURN AT ITS OWN INSTANT AND ONE EACH INTERVAL AFTER,
// until it is stopped. Mutations, each red: take the first at once; take one
// alone; take none.
func TestANodesTurnsComeEachInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPendingRig(t)
		var at []time.Time
		r.store = listingTimes{r.fleet, &at}
		ctx, stop := context.WithCancel(t.Context())
		start, done := time.Now(), make(chan struct{})
		go func() {
			defer close(done)
			r.takeTurns(ctx, 4*time.Minute)
		}()
		time.Sleep(4*time.Minute + 2*maintenance.Interval + time.Second)
		synctest.Wait()
		stop()
		<-done
		if want := []time.Time{start.Add(4 * time.Minute), start.Add(4*time.Minute + maintenance.Interval),
			start.Add(4*time.Minute + 2*maintenance.Interval)}; !slices.EqualFunc(at, want, time.Time.Equal) {
			t.Errorf("turns came at %v, want %v", at, want)
		}
	})
}

// WHAT THE OTHER NODES CAN OPEN IS READ OFF THEIR STATUS RECORDS: this node's own
// is left out, a live node with no counted record is one that does not say, and
// the alarm names the oldest capture's key that nobody says it holds.
//
// Mutations, each red: count this node; leave a silent node out; name a key
// another node holds.
func TestTheLiveNodesSayWhatTheyOpen(t *testing.T) {
	t.Parallel()
	backend, fleet := coordmem.New(), coordmem.NewFleet()
	for node, keys := range map[string][]string{"n1": {"k1"}, "n2": {"k2"}, "n3": nil} {
		lease, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Hour, Preferred: node, Ungated: true})
		if err != nil || lease == nil {
			t.Fatalf("%s's presence: %v", node, err)
		}
		if keys == nil {
			continue
		}
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: node, Epoch: lease.Epoch,
			At: time.Now(), HarnessReads: &coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: keys}}); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{backends: &Backends{Coord: backend, Fleet: fleet}, testNode: "n1"}
	nodes, err := e.liveHarnessReads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	silent, listed := nodes["n3"]
	if len(nodes) != 2 || nodes["n2"] == nil || !slices.Equal(nodes["n2"].Keys, []string{"k2"}) || !listed || silent != nil {
		t.Fatalf("read %+v, want n2's key and n3 not saying", nodes)
	}
	now := time.Now()
	heads := []coord.HarnessPendingHead{
		{ID: coord.HarnessPendingID{OpID: "c", TakenAt: now}, Keys: []string{"k8"}},
		{ID: coord.HarnessPendingID{OpID: "b", TakenAt: now.Add(-time.Hour)}, Keys: []string{"k2", "k9"}},
		{ID: coord.HarnessPendingID{OpID: "a", TakenAt: now.Add(-2 * time.Hour)}, Keys: []string{"k1"}},
	}
	if got := missingKey(heads, valueRing(t, "k1"), nodes); got != "k9" {
		t.Errorf("the missing key is %q, want k9: k1 is this node's, k2 is n2's and k8 is newer", got)
	}
	if got := missingKey(heads[2:], valueRing(t, "k1"), nodes); got != "" {
		t.Errorf("the missing key is %q where this node holds it, want none", got)
	}
}

// A NODE SAYS EVERY KEY OF ITS RING, by id alone, and one with no keyring says
// that it holds none. Mutation: say the active key alone.
func TestANodeSaysEveryKeyOfItsRing(t *testing.T) {
	t.Parallel()
	e := &Engine{boot: &config.Bootstrap{Secrets: config.Secrets{ActiveKeyID: "k2",
		Keys: []config.SecretKey{{ID: "k1", Material: "m1"}, {ID: "k2", Material: "m2"}}}}}
	if got := e.harnessReads(); got.Version != coord.HarnessPendingVersion || !slices.Equal(got.Keys, []string{"k1", "k2"}) {
		t.Errorf("it says %+v, want both ids at this build's version", got)
	}
	if got := (&Engine{boot: &config.Bootstrap{}}).harnessReads(); got == nil || len(got.Keys) != 0 {
		t.Errorf("without a keyring it says %+v, want that it holds none", got)
	}
	if got := (&Engine{}).harnessReads(); got != nil {
		t.Errorf("without a bootstrap it says %+v, want nothing", got)
	}
}
