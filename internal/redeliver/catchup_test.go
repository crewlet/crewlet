package redeliver_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// A FAILURE FROM BEFORE THE MEMORY BEGAN IS NOT ASKED FOR: a person may have
// resent it while nothing remembered, and GitLab lists failures only.
func TestAFailureFromBeforeTheMemoryBeganIsNotAsked(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	target := &fakeTarget{name: "hook", failures: []redeliver.Failure{
		{Key: "gitlab|before", Attempt: "1", At: t0.Add(-time.Minute)},
		{Key: "gitlab|after", Attempt: "2", At: t0.Add(time.Minute)},
	}}
	out := catchUp(t, store).Drain(t.Context(), t0, target)[0]
	if got := target.asks(); !slices.Equal(got, []string{"gitlab|after"}) || out.Older != 1 {
		t.Fatalf("asked for %v with %d older, want only the failure after the memory began", got, out.Older)
	}
}

// WITH NO RECORD OF WHEN THE MEMORY BEGAN, IT BEGINS NOW: the first start
// after an upgrade, or after the bucket was lost, asks for nothing older.
func TestARoundWithNoRecordOfTheMemoryAsksForNothingOlderThanItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		failed := time.Now().Add(-time.Hour)
		target := &fakeTarget{name: "hook", failures: []redeliver.Failure{
			{Key: "gitlab|resent-by-a-person", Attempt: "1", At: failed},
		}}
		c := &redeliver.CatchUp{
			Targets: func(context.Context) []redeliver.Target { return []redeliver.Target{target} },
			Memory:  store, Claims: store, Edge: store,
		}
		c.Run(t.Context())
		if got := target.asks(); len(got) != 0 {
			t.Fatalf("with no record of the memory, a round asked for %v", got)
		}
		began := coord.EdgeRecord{RememberedSince: taken(failed.Add(-time.Hour))}
		if _, _, err := store.MarkEdgeServing(t.Context(), began); err != nil {
			t.Fatal(err)
		}
		c.Run(t.Context())
		if got := target.asks(); len(got) == 0 {
			t.Fatal("once the memory's start is recorded before the failure, nothing was asked")
		}
	})
}

// THE MEMORY'S START IS WRITTEN ONCE, WITH THE RECORD: the memory stamps the
// first revision, later beats carry it, and a record that was lost starts it
// again.
func TestABeatRecordsWhenTheMemoryBeganOnceAndAgainAfterALoss(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, set := onRegistry(t0)
	for _, at := range []time.Time{t0, t0.Add(time.Minute), t0.Add(3 * time.Hour)} {
		set(at)
		if err := redeliver.Beat(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _ := store.EdgeServing(ctx); !rec.RememberedSince.Equal(taken(t0)) {
		t.Fatalf("after three beats the memory began at %v, want the first beat's %v", rec.RememberedSince, t0)
	}
	later := t0.Add(5 * time.Hour)
	lost, _ := onRegistry(later)
	if err := redeliver.Beat(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if rec, _ := lost.EdgeServing(ctx); !rec.RememberedSince.Equal(taken(later)) {
		t.Fatalf("a lost record's first beat began the memory at %v, want %v", rec.RememberedSince, later)
	}
}

// recordingClaims is the fleet's claims, recorded, refusing with err if set.
type recordingClaims struct {
	*coordmemory.Fleet
	mu       sync.Mutex
	err      error
	claimed  []string
	released []string
}

func (r *recordingClaims) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false, r.err
	}
	r.claimed = append(r.claimed, key)
	return r.Fleet.Claim(ctx, key, ttl)
}

func (r *recordingClaims) Release(ctx context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = append(r.released, key)
	return r.Fleet.Release(ctx, key)
}

// THE HOOKS OF ONE CREDENTIAL SHARE ONE CLAIM, released once drained, and
// a claim store that cannot answer fails closed: two nodes draining with one
// credential would spend one rate limit twice.
func TestTheHooksOfOneCredentialShareOneClaimThatFailsClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		a := &fakeTarget{name: "a", credential: "token", failures: failures("github|a")}
		b := &fakeTarget{name: "b", credential: "token", failures: failures("github|b")}
		claims := &recordingClaims{Fleet: store}
		c := catchUp(t, store, a, b)
		c.Claims = claims
		c.Run(t.Context())
		want := []string{"redeliver|token", "redeliver|token"}
		if !slices.Equal(claims.claimed, want) || !slices.Equal(claims.released, want) {
			t.Fatalf("claimed %v and released %v, want one claim a round, each released", claims.claimed, claims.released)
		}

		down := &fakeTarget{name: "c", failures: failures("github|c")}
		broken := catchUp(t, store, down)
		broken.Claims = &recordingClaims{Fleet: store, err: errors.New("broker unreachable")}
		broken.Run(t.Context())
		if got := down.asks(); len(got) != 0 {
			t.Fatalf("with the claim store down, a node asked for %v", got)
		}
	})
}

// ONE PACE SPACES EVERY ASK SPENT ON A CREDENTIAL, across its hooks.
func TestOnePaceSpacesTheAsksOfEveryHookOfACredential(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		a := &fakeTarget{name: "a", credential: "token", pace: 13 * time.Second, failures: failures("gitlab|a1", "gitlab|a2")}
		b := &fakeTarget{name: "b", credential: "token", pace: 13 * time.Second, failures: failures("gitlab|b1", "gitlab|b2")}
		start := time.Now()
		catchUp(t, store).Drain(t.Context(), remembering, a, b)
		got := make([]time.Duration, 0, 4)
		for _, at := range append(slices.Clone(a.askedAt), b.askedAt...) {
			got = append(got, at.Sub(start))
		}
		want := []time.Duration{0, 13 * time.Second, 26 * time.Second, 39 * time.Second}
		if !slices.Equal(got, want) {
			t.Fatalf("asks went at %v, want %v", got, want)
		}
	})
}

// A RATE LIMIT ENDS THE CREDENTIAL'S ROUND AND RESTS IT for the wait its
// vendor named, while another credential's hooks are still drained; a failed
// ask stops only its own hook.
func TestARateLimitEndsTheCredentialsRoundAndAFailedAskOnlyItsHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		limited := &fakeTarget{name: "limited", credential: "token", failures: failures("github|a"),
			failOn: map[string]error{"github|a": &redeliver.RateLimited{After: 10 * time.Minute, Err: errors.New("403")}}}
		next := &fakeTarget{name: "next", credential: "token", failures: failures("github|b")}
		refused := &fakeTarget{name: "refused", credential: "app", failures: failures("github|c"),
			failOn: map[string]error{"github|c": errors.New("422")}}
		other := &fakeTarget{name: "other", credential: "app", failures: failures("github|d")}
		catchUp(t, store, limited, next, refused, other).Run(t.Context())
		if got := len(limited.asks()); got != 1 || len(next.calls) != 0 {
			t.Fatalf("the limited credential asked %d times and its next hook was called %v, "+
				"want one ask and no call, the rest resting past the second round", got, next.calls)
		}
		if len(refused.asks()) != 2 || len(other.asks()) != 2 {
			t.Fatalf("the other credential asked %v and %v, want each hook in both rounds",
				refused.asks(), other.asks())
		}
	})
}

// ONE HOOK THAT STILL FAILS HOLDS NO OTHER OF ITS TARGET BACK, since a vendor
// counts each hook's failures by itself: several may bring to one address. A
// limit is the credential's and ends them all, also after such a failure.
func TestOfAnAddressWithSeveralHooksOnlyTheFailingOneIsLetBe(t *testing.T) {
	t.Parallel()
	owed := failures("m|a", "m|b", "m|c", "m|d", "m|e")
	for i, hook := range []string{"web", "web", "api", "docs", "infra"} {
		owed[i].Hook = hook
	}
	several := &fakeTarget{name: "several", failures: owed, failOn: map[string]error{"m|a": redeliver.ErrStillFailing,
		"m|d": &redeliver.RateLimited{After: time.Hour, Err: errors.New("429")}}}
	next := &fakeTarget{name: "next", credential: "several", failures: failures("m|f")}
	outs := catchUp(t, coordmemory.NewFleet()).Drain(t.Context(), remembering, several, next)
	if got := several.asks(); !slices.Equal(got, []string{"m|a", "m|c", "m|d"}) || len(next.calls) > 0 || len(outs) != 1 {
		t.Fatalf("asked for %v, then of the next hook %v; want nothing more of web, and nothing after the limit", got, next.calls)
	}
	limited, ok := errors.AsType[*redeliver.RateLimited](outs[0].Stopped)
	if !ok || limited.After != time.Hour || !errors.Is(outs[0].Stopped, redeliver.ErrStillFailing) || outs[0].Asked != 1 {
		t.Errorf("it came to %+v, want both the failing hook and the limit, and one taken ask", outs[0])
	}
}

// A ROUND THAT IS OVER ASKS FOR NOTHING MORE, through none of its hooks: each
// ask would fail, and look as if the hook still did.
func TestARoundThatIsOverAsksThroughNoOtherHook(t *testing.T) {
	t.Parallel()
	owed := failures("m|a", "m|b")
	owed[0].Hook, owed[1].Hook = "web", "api"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ending := &endingTarget{fakeTarget: fakeTarget{name: "several", failures: owed}, cancel: cancel}
	outs := catchUp(t, coordmemory.NewFleet()).Drain(ctx, remembering, ending)
	if got := ending.asks(); !slices.Equal(got, []string{"m|a"}) || len(outs) != 1 || !errors.Is(outs[0].Stopped, context.Canceled) {
		t.Fatalf("asked for %v, and it came to %+v; want the one ask the round ended in", got, outs)
	}
}

// endingTarget is one in whose first ask the round ends.
type endingTarget struct {
	fakeTarget
	cancel context.CancelFunc
}

func (e *endingTarget) Redeliver(ctx context.Context, f redeliver.Failure) error {
	e.cancel()
	return errors.Join(e.fakeTarget.Redeliver(ctx, f), ctx.Err())
}

// A ROUND ASKS AT MOST MaxAsksPerRound TIMES WITH ONE CREDENTIAL, across
// its hooks.
func TestARoundAsksACredentialAtMostItsLimit(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	keys := make([]string, redeliver.MaxAsksPerRound)
	for i := range keys {
		keys[i] = "github|" + strconv.Itoa(i)
	}
	full := &fakeTarget{name: "full", credential: "token", failures: failures(keys...)}
	late := &fakeTarget{name: "late", credential: "token", failures: failures("github|late")}
	outs := catchUp(t, store).Drain(t.Context(), remembering, full, late)
	if len(full.asks()) != redeliver.MaxAsksPerRound || len(late.asks()) != 0 ||
		len(outs) != 2 || !errors.Is(outs[1].Stopped, redeliver.ErrRoundFull) {
		t.Fatalf("asked %d and %d (outcomes %+v), want the limit, then a full round",
			len(full.asks()), len(late.asks()), outs)
	}
}
