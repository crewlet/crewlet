package redeliver_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/redeliver"
)

var t0 = time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)

// onRegistry is a delivery memory whose clock a case sets, and set moves it.
func onRegistry(at time.Time) (*coordmemory.Fleet, func(time.Time)) {
	var registry atomic.Int64
	registry.Store(at.UnixNano())
	store := coordmemory.NewFleet()
	store.Clock = func() time.Time { return time.Unix(0, registry.Load()).UTC() }
	return store, func(at time.Time) { registry.Store(at.UnixNano()) }
}

// taken is the memory's stamp of an instant it took a write at.
func taken(at time.Time) coord.Stored[coord.InDeliveries] {
	return coord.StoredOn[coord.InDeliveries](at)
}

// THE MEMORY OUTLASTS EVERY WINDOW A VENDOR REDELIVERS IN: a record that
// lapsed first would take a redelivery for a new delivery.
func TestTheMemoryOutlastsEveryVendorsRedeliveryWindow(t *testing.T) {
	t.Parallel()
	for name, horizon := range map[string]time.Duration{
		"github": github.DeliveryHorizon, "gitlab": gitlab.EventHorizon, "a module": module.MaxHorizon,
	} {
		if coord.DeliveryRetention <= horizon {
			t.Errorf("coord.DeliveryRetention %v does not outlast %s's %v redelivery window",
				coord.DeliveryRetention, name, horizon)
		}
	}
}

// ONLY WHAT A REDELIVERY CAN CURE IS OWED: no answer or a 5xx, on a delivery
// no try of which succeeded. A 4xx is the edge refusing the delivery itself.
func TestPendingAsksOnlyForADeliveryNoTryOfWhichSucceededAndWhoseNewestFailedRetryably(t *testing.T) {
	t.Parallel()
	got := redeliver.Pending("github", "", []redeliver.Attempt{
		{ID: "away", Attempt: "1", At: t0, Status: 0},
		{ID: "away", Attempt: "2", At: t0.Add(time.Minute), Status: 503, Redelivery: true},
		{ID: "refused", Attempt: "3", At: t0, Status: 401},
		{ID: "cured", Attempt: "4", At: t0, Status: 503},
		{ID: "cured", Attempt: "5", At: t0.Add(time.Minute), Status: 202, Redelivery: true},
		{ID: "proxy", Attempt: "6", At: t0.Add(2 * time.Minute), Status: 502},
		{ID: "", Attempt: "7", At: t0, Status: 503},
	})
	want := []redeliver.Failure{
		{Key: "github|proxy", Attempt: "6", At: t0.Add(2 * time.Minute)},
		{Key: "github|away", Attempt: "2", At: t0.Add(time.Minute), Asked: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Pending = %+v, want %+v", got, want)
	}
}

// WHAT ONE ADDRESS IS OWED SAYS NOTHING OF ANOTHER'S: a vendor may number each app's copy of
// an event alike, so a failure stands under the key the edge remembers that address's by.
func TestAFailureIsKeptUnderTheAddressItWasSentTo(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, agent := range []string{"", "sre", "eng"} {
		owed := redeliver.Pending("desk", agent, []redeliver.Attempt{{ID: "1", Attempt: "1", At: t0}})
		if len(owed) != 1 || owed[0].Key != redeliver.DeliveryKey("desk", agent, "1") {
			t.Fatalf("at %q's address %+v is owed", agent, owed)
		}
		if other, had := seen[owed[0].Key]; had {
			t.Errorf("%q's is kept as %q's", agent, other)
		}
		seen[owed[0].Key] = agent
	}
}

// AN ID OF ANY LENGTH HAS A KEY THAT THE MEMORY TAKES, and one of its own: without one the
// edge would take the delivery again, or one delivery for another.
func TestAnIDOfAnyLengthIsRemembered(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	fits := strings.Repeat("y", coord.MaxDeliveryKeyBytes-len("desk/ada|"))
	long := strings.Repeat("x", 4*coord.MaxDeliveryKeyBytes)
	if key := redeliver.DeliveryKey("desk", "ada", fits); key != "desk/ada|"+fits {
		t.Errorf("an id that fits stands as %q", key)
	}
	seen := map[string]bool{}
	for _, id := range []string{fits, fits + "y", long + "1", long + "2"} {
		key := redeliver.DeliveryKey("desk", "ada", id)
		if err := store.RememberDelivery(t.Context(), key); err != nil || seen[key] || key != redeliver.DeliveryKey("desk", "ada", id) {
			t.Errorf("an id of %d characters has the key %q: %v", len(id), key, err)
		}
		seen[key] = true
	}
	if redeliver.DeliveryKey("desk", "ada", long) == redeliver.DeliveryKey("desk", "sam", long) {
		t.Error("two agents' copies of one long id have one key")
	}
}

// fakeTarget is a hook whose vendor the case scripts.
type fakeTarget struct {
	mu   sync.Mutex
	name string
	// credential defaults to the name, one credential per hook.
	credential string
	pace       time.Duration
	sync       bool
	off        bool
	wakeErr    error
	failures   []redeliver.Failure
	failOn     map[string]error
	// takes is the memory a synchronous vendor's redelivery reaches.
	takes   *coordmemory.Fleet
	calls   []string
	askedAt []time.Time
}

func (f *fakeTarget) Name() string        { return f.name }
func (f *fakeTarget) Pace() time.Duration { return f.pace }
func (f *fakeTarget) Synchronous() bool   { return f.sync }

func (f *fakeTarget) Credential() string {
	if f.credential != "" {
		return f.credential
	}
	return f.name
}

func (f *fakeTarget) Wake(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "wake")
	if !f.off {
		return false, nil
	}
	return true, f.wakeErr
}

func (f *fakeTarget) Failed(context.Context) ([]redeliver.Failure, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "failed")
	return slices.Clone(f.failures), nil
}

func (f *fakeTarget) Redeliver(ctx context.Context, failure redeliver.Failure) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "ask "+failure.Key)
	f.askedAt = append(f.askedAt, time.Now())
	if err := f.failOn[failure.Key]; err != nil {
		return err
	}
	if f.takes != nil {
		return f.takes.RememberDelivery(ctx, failure.Key)
	}
	return nil
}

func (f *fakeTarget) asks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if len(c) > 4 && c[:4] == "ask " {
			out = append(out, c[4:])
		}
	}
	return out
}

func failures(keys ...string) []redeliver.Failure {
	out := make([]redeliver.Failure, 0, len(keys))
	for i, key := range keys {
		out = append(out, redeliver.Failure{Key: key, Attempt: strconv.Itoa(i + 1), At: t0})
	}
	return out
}

// remembering is when the cases' memory began: before every failure they
// script, so only a case about it meets a failure the memory cannot vouch for.
var remembering = t0.Add(-30 * 24 * time.Hour)

// catchUp is a catch-up over store, whose edge record says the memory began
// at [remembering].
func catchUp(t *testing.T, store *coordmemory.Fleet, targets ...redeliver.Target) *redeliver.CatchUp {
	t.Helper()
	rec, err := store.EdgeServing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version == 0 {
		seed := coord.EdgeRecord{RememberedSince: taken(remembering)}
		if _, _, err := store.MarkEdgeServing(t.Context(), seed); err != nil {
			t.Fatal(err)
		}
	}
	return &redeliver.CatchUp{
		Targets: func(context.Context) []redeliver.Target { return targets },
		Memory:  store, Claims: store, Edge: store,
	}
}

// drainOne is one hook's round, its credential its own.
func drainOne(t *testing.T, store *coordmemory.Fleet, target redeliver.Target) redeliver.Outcome {
	t.Helper()
	outs := catchUp(t, store).Drain(t.Context(), remembering, target)
	if len(outs) != 1 {
		t.Fatalf("a round over one hook gave %d outcomes", len(outs))
	}
	return outs[0]
}

// A DELIVERY THE FLEET TOOK, OR ONE ASKED FOR MaxAsks TIMES, IS NOT ASKED FOR.
func TestADrainSkipsWhatTheFleetTookAndWhatWasAskedForMaxAsksTimes(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	if err := store.RememberDelivery(t.Context(), "github|taken"); err != nil {
		t.Fatal(err)
	}
	spent := redeliver.Failure{Key: "github|spent", Attempt: "9", At: t0, Asked: redeliver.MaxAsks}
	target := &fakeTarget{name: "hook", failures: append(failures("github|taken", "github|owed"), spent)}
	out := drainOne(t, store, target)
	if got := target.asks(); !slices.Equal(got, []string{"github|owed"}) || out.Skipped != 2 {
		t.Fatalf("asked for %v and skipped %d, want only github|owed and two skipped", got, out.Skipped)
	}
}

// THE FIRST FAILED ASK STOPS THE HOOK: GitLab counts each failed delivery
// toward switching the hook off, so asking on would switch it off.
func TestADrainStopsAtTheFirstAskThatFails(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	target := &fakeTarget{
		name: "hook", failures: failures("gitlab|a", "gitlab|b", "gitlab|c"),
		failOn: map[string]error{"gitlab|b": errors.New("422")},
	}
	out := drainOne(t, store, target)
	if got := target.asks(); !slices.Equal(got, []string{"gitlab|a", "gitlab|b"}) || out.Stopped == nil {
		t.Fatalf("asked for %v (stopped: %v), want a and b, then a stop", got, out.Stopped)
	}
}

// A SYNCHRONOUS REDELIVERY THE FLEET DID NOT TAKE IS A FAILED ASK: GitLab
// answers a resend once the engine has, and a 5xx answer is still a 201.
func TestASynchronousRedeliveryTheFleetDidNotTakeStopsTheHook(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	target := &fakeTarget{name: "hook", sync: true, failures: failures("gitlab|a", "gitlab|b")}
	out := drainOne(t, store, target)
	if got := target.asks(); !slices.Equal(got, []string{"gitlab|a"}) || !errors.Is(out.Stopped, redeliver.ErrStillFailing) {
		t.Fatalf("asked for %v (stopped: %v), want one ask and a stop", got, out.Stopped)
	}
	taking := &fakeTarget{name: "hook", sync: true, takes: store, failures: failures("gitlab|c", "gitlab|d")}
	if out := drainOne(t, store, taking); out.Stopped != nil || out.Asked != 2 {
		t.Fatalf("a hook whose resends were taken stopped (%v) after %d asks", out.Stopped, out.Asked)
	}
}

// A HOOK ITS VENDOR SWITCHED OFF IS WOKEN BEFORE ANYTHING IS ASKED: GitLab
// refuses to resend through a hook it holds off.
func TestADrainWakesASwitchedOffHookBeforeItAsks(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	target := &fakeTarget{name: "hook", off: true, failures: failures("gitlab|a")}
	out := drainOne(t, store, target)
	if !out.Woke || !slices.Equal(target.calls, []string{"wake", "failed", "ask gitlab|a"}) {
		t.Fatalf("woke %v with calls %v, want the wake first", out.Woke, target.calls)
	}
	stuck := &fakeTarget{name: "hook", off: true, wakeErr: errors.New("422"), failures: failures("gitlab|a")}
	if out := drainOne(t, store, stuck); out.Stopped == nil || len(stuck.asks()) != 0 {
		t.Fatalf("a hook that stayed off was asked %v (stopped: %v)", stuck.asks(), out.Stopped)
	}
}

// ASKS ARE SPACED AT THE HOOK'S PACE: GitLab allows five resends a minute for
// every hook of a group, and a sixth is refused.
func TestAsksAreSpacedAtTheHooksPace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		target := &fakeTarget{name: "hook", pace: 13 * time.Second, off: true,
			failures: failures("gitlab|a", "gitlab|b", "gitlab|c")}
		start := time.Now()
		drainOne(t, store, target)
		want := []time.Duration{13 * time.Second, 26 * time.Second, 39 * time.Second}
		for i, at := range target.askedAt {
			if got := at.Sub(start); got != want[i] {
				t.Errorf("ask %d went at %v, want %v (the wake counts as an ask)", i+1, got, want[i])
			}
		}
	})
}

// OF TWO NODES STARTING TOGETHER, ONE DRAINS A HOOK: each asks under the
// hook's fleet claim, so the vendor is asked once.
func TestOfTwoNodesStartingTogetherOneDrainsAHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		target := &fakeTarget{name: "hook", pace: time.Second, failures: failures("github|a", "github|b")}
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for _, node := range []*redeliver.CatchUp{catchUp(t, store, target), catchUp(t, store, target)} {
			wg.Go(func() { node.Run(ctx) })
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		got := target.asks()
		cancel()
		wg.Wait()
		if len(got) != 2 {
			t.Fatalf("the first round asked %v, want each delivery once", got)
		}
	})
}

// THE SECOND ROUND ASKS AGAIN ONE CLAIM'S LIFE LATER: a redelivery the first
// round sent into a claim a stopped node held was answered 503.
func TestTheSecondRoundAsksAgainOnceAClaimsLifeHasPassed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		target := &fakeTarget{name: "hook", failures: failures("github|a")}
		start := time.Now()
		catchUp(t, store, target).Run(t.Context())
		if len(target.askedAt) != 2 {
			t.Fatalf("asked %d times, want once a round", len(target.askedAt))
		}
		if got := target.askedAt[1].Sub(start); got != redeliver.SecondRound {
			t.Fatalf("the second round asked at %v, want %v", got, redeliver.SecondRound)
		}
		if redeliver.SecondRound <= coord.ClaimTTL {
			t.Fatalf("the second round at %v comes before a claim of %v lapses", redeliver.SecondRound, coord.ClaimTTL)
		}
	})
}

// AN HOUR WITH NO NODE SERVING IS RECORDED ONCE, AND A SHORTER GAP NEVER,
// each counted on the delivery memory's clock (ADR-0210): every beat moves
// the record, whichever node writes it, since no node's clock enters it.
//
// Mutation: stamp the absence's start or end on a node's clock, or skip a
// beat a later stamp already passed, and this is red.
func TestABeatAfterAnHourWithNoNodeServingRecordsTheAbsence(t *testing.T) {
	t.Parallel()
	store, set := onRegistry(t0)
	ctx := t.Context()
	short := t0.Add(59 * time.Minute)
	for _, at := range []time.Time{t0, short} {
		set(at)
		if err := redeliver.Beat(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _ := store.EdgeServing(ctx); rec.Away() || !rec.StoredAt.Equal(taken(short)) {
		t.Fatalf("after a 59-minute gap the record is %+v, want stamped at %v and no absence", rec, short)
	}
	back := short.Add(61 * time.Minute)
	set(back)
	if err := redeliver.Beat(ctx, store); err != nil {
		t.Fatal(err)
	}
	rec, _ := store.EdgeServing(ctx)
	if !rec.Away() || !rec.AwayFrom.Equal(taken(short)) || !rec.AwayUntil.Equal(taken(back)) {
		t.Fatalf("after a 61-minute gap the record is %+v, want an absence from %v to %v", rec, short, back)
	}
	set(back.Add(time.Minute))
	if err := redeliver.Beat(ctx, store); err != nil {
		t.Fatal(err)
	}
	again, _ := store.EdgeServing(ctx)
	if !again.AwayFrom.Equal(taken(short)) || !again.AwayUntil.Equal(taken(back)) ||
		!again.StoredAt.Equal(taken(back.Add(time.Minute))) {
		t.Fatalf("a later beat left %+v, want the absence %v..%v kept and the record moved", again, short, back)
	}
}

// AN APP IS QUIET WHEN IT TOOK NOTHING SINCE THE EDGE CAME BACK, the edge's
// absence and the app's delivery both stamped by the delivery memory, so they
// compare on its one clock (ADR-0210).
func TestQuietAppsNamesTheAppsThatTookNothingSinceTheEdgeReturned(t *testing.T) {
	t.Parallel()
	store, set := onRegistry(t0)
	ctx := t.Context()
	remember := func(handle string, at time.Time) {
		set(at)
		if err := store.RememberDelivery(ctx, redeliver.AppKey("slack", handle)); err != nil {
			t.Fatal(err)
		}
	}
	remember("before", t0)
	back := t0.Add(2 * time.Hour)
	for _, at := range []time.Time{t0, back} {
		set(at)
		if err := redeliver.Beat(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	remember("after", back.Add(time.Minute))
	set(back.Add(time.Hour))
	_, quiet, err := redeliver.QuietApps(ctx, store, store, "slack", []string{"after", "before", "never"})
	if err != nil || !slices.Equal(quiet, []string{"before", "never"}) {
		t.Fatalf("QuietApps = %v, %v, want before and never", quiet, err)
	}
	if _, quiet, _ := redeliver.QuietApps(ctx, coordmemory.NewFleet(), store, "slack", []string{"never"}); quiet != nil {
		t.Fatalf("with no absence recorded, %v read as quiet", quiet)
	}
	set(back.Add(coord.DeliveryRetention))
	if _, quiet, _ := redeliver.QuietApps(ctx, store, store, "slack", []string{"never"}); quiet != nil {
		t.Fatalf("a retention after the absence, when quiet reads as idle, %v read as quiet", quiet)
	}
}
