package coordtest

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the valve ---------------------------------------------------------- //

var valveCases = []fleetCase{{
	// The reason this moved off the node's own database. Four nodes on one
	// company each ran their own counter, so a seat configured for five
	// notifications a second could emit twenty.
	name: "one bucket is one count however many callers share it",
	fn: func(h *fleetHarness) {
		at := h.now()
		for i := range 3 {
			if !h.allow("seat:ceo", 3, time.Second, at) {
				h.t.Fatalf("call %d was refused inside the limit", i+1)
			}
		}
		if h.allow("seat:ceo", 3, time.Second, at) {
			h.t.Fatal("a fourth call passed a limit of three")
		}
	},
}, {
	name: "a fresh window starts at zero",
	fn: func(h *fleetHarness) {
		at := h.now()
		for range 2 {
			h.allow("seat:ceo", 2, time.Second, at)
		}
		if h.allow("seat:ceo", 2, time.Second, at) {
			h.t.Fatal("the window did not close")
		}
		if !h.allow("seat:ceo", 2, time.Second, at.Add(time.Second)) {
			h.t.Fatal("the next window inherited the previous one's count")
		}
	},
}, {
	// The window is FIXED, so two instants inside one window share a count
	// whether or not they are the same instant. A sliding window would let
	// a caller pace itself past the limit.
	name: "two instants inside one window share the count",
	fn: func(h *fleetHarness) {
		at := h.now().Truncate(time.Second)
		if !h.allow("seat:ceo", 1, time.Second, at) {
			h.t.Fatal("the first call was refused")
		}
		if h.allow("seat:ceo", 1, time.Second, at.Add(900*time.Millisecond)) {
			h.t.Fatal("a later instant in the same window got its own count")
		}
	},
}, {
	// THE RATE STORE'S WIDEST WINDOW IS ONE COUNT, and one past it is
	// counted too, in the store that keeps windows up to a day: a backend
	// that kept a window shorter than its caller counts over would restart
	// the count mid-window (the Dashboard Assistant's turn rate is per
	// minute), and one that refused a window it can keep would turn a
	// caller's rate into an error.
	name: "the rate store's widest window is one count, and one past it is counted too",
	fn: func(h *fleetHarness) {
		at := h.now().Truncate(coord.MaxRateWindow)
		if !h.allow("assistant.turn:p", 1, coord.MaxRateWindow, at) {
			h.t.Fatal("the first call in the widest window was refused")
		}
		if h.allow("assistant.turn:p", 1, coord.MaxRateWindow, at.Add(coord.MaxRateWindow-time.Second)) {
			h.t.Fatal("a later instant in the widest window got its own count")
		}
		wider := coord.MaxRateWindow + time.Second
		start := h.now().Truncate(wider)
		if !h.allow("assistant.turn:q", 1, wider, start) {
			h.t.Fatal("the first call in a window just past coord.MaxRateWindow was refused")
		}
		if h.allow("assistant.turn:q", 1, wider, start.Add(wider-time.Second)) {
			h.t.Fatal("a window just past coord.MaxRateWindow restarted its count mid-window")
		}
	},
}, {
	// A seat's atlas records are counted in a DAY'S window
	// (internal/agent/builtin's AtlasRecordsPerDay). A backend that kept a
	// window only as long as the valve's seconds would forget the day's
	// count between two records an hour apart and hand the day back its
	// whole allowance.
	// The window is the UTC day: midnight to midnight.
	name: "a day's window is one count from one UTC midnight to the next",
	fn: func(h *fleetHarness) {
		midnight := h.now().Truncate(24 * time.Hour)
		if midnight.Hour() != 0 || midnight.Minute() != 0 {
			h.t.Fatalf("a day's window starts at %s, not at a UTC midnight", midnight)
		}
		if !h.allow("atlas-records:ceo", 2, 24*time.Hour, midnight) {
			h.t.Fatal("the day's first charge was refused")
		}
		if !h.allow("atlas-records:ceo", 2, 24*time.Hour, midnight.Add(23*time.Hour)) {
			h.t.Fatal("a charge late in the day was refused with room left")
		}
		if h.allow("atlas-records:ceo", 2, 24*time.Hour, midnight.Add(24*time.Hour-time.Second)) {
			h.t.Fatal("a third charge in the day passed a limit of two: the day's count was forgotten")
		}
		if !h.allow("atlas-records:ceo", 2, 24*time.Hour, midnight.Add(24*time.Hour)) {
			h.t.Fatal("the next day inherited the previous one's count")
		}
	},
}, {
	// A window's record is its name, its width and its start, so a name
	// counted at two widths keeps two counts — at the instant both windows
	// start at as much as at any other.
	name: "one name counted at two widths keeps two counts",
	fn: func(h *fleetHarness) {
		midnight := h.now().Truncate(24 * time.Hour)
		if !h.allow("seat:ceo", 1, time.Second, midnight) {
			h.t.Fatal("the second-wide window's first call was refused")
		}
		if !h.allow("seat:ceo", 1, 24*time.Hour, midnight) {
			h.t.Fatal("the day-wide window shares the second-wide window's count")
		}
	},
}, {
	// No backend keeps a window past coord.MaxCounterWindow until it
	// closes, so counting one would restart it mid-window: an error, which
	// a caller cannot mistake for room or for a full window.
	name: "a window longer than a day is refused",
	fn: func(h *fleetHarness) {
		ok, err := h.f.Allow(h.ctx, "too-long", 1, coord.MaxCounterWindow+time.Hour, h.now())
		if err == nil || ok {
			h.t.Fatalf("Allow over a %s window = (%v, %v), want an error", coord.MaxCounterWindow+time.Hour,
				ok, err)
		}
	},
}, {
	name: "buckets do not share a count",
	fn: func(h *fleetHarness) {
		at := h.now()
		h.allow("seat:ceo", 1, time.Second, at)
		if !h.allow("seat:cto", 1, time.Second, at) {
			h.t.Fatal("one seat's notifications closed another seat's valve")
		}
	},
}, {
	// Concurrency is the whole point: the counter has to be atomic, or the
	// fleet's combined rate is whatever the last writer happened to see.
	// ACROSS FOUR NODES, and EXACTLY the limit with no error: every race a
	// caller loses is another caller's increment, so contention ends in an
	// answer — room, or a full window — and never in "could not say", which
	// the notification path takes as open. A limit above sixteen, so a
	// backend that bounds its retries by a count it guessed is found out.
	name: "concurrent callers on every node pass exactly the limit",
	fn: func(h *fleetHarness) {
		const limit, callers = 24, 64
		at := h.now()
		nodes := h.nodes(4)
		var (
			wg      sync.WaitGroup
			allowed atomic.Int32
		)
		errs := make(chan error, callers)
		for i := range callers {
			wg.Go(func() {
				ok, err := nodes[i%len(nodes)].Allow(h.ctx, "seat:hot", limit, time.Second, at)
				switch {
				case err != nil:
					errs <- err
				case ok:
					allowed.Add(1)
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			h.t.Fatalf("a caller under contention was told the valve could not say: %v", err)
		}
		if got := allowed.Load(); got != limit {
			h.t.Fatalf("%d of %d concurrent callers passed a limit of %d, want exactly %d",
				got, callers, limit, limit)
		}
	},
}}

// ---- the delivery claims ------------------------------------------------ //

var claimCases = []fleetCase{{
	// A third-party app retrying a delivery to a DIFFERENT ingress node found no
	// claim on the node-local store, and the same push woke the seat twice.
	name: "only the first caller claims a delivery",
	fn: func(h *fleetHarness) {
		if !h.claim("hub|abc123", time.Minute) {
			h.t.Fatal("the first claim was refused")
		}
		if h.claim("hub|abc123", time.Minute) {
			h.t.Fatal("a second caller claimed the same delivery")
		}
	},
}, {
	name: "different deliveries do not collide",
	fn: func(h *fleetHarness) {
		h.claim("hub|abc123", time.Minute)
		if !h.claim("hub|def456", time.Minute) {
			h.t.Fatal("one delivery's claim suppressed another")
		}
	},
}, {
	// A released claim must be RE-CLAIMABLE. A tombstone that still
	// refused would swallow an operator's deliberate replay for the whole
	// retention window, which is the failure mode a purge exists to avoid.
	name: "a released claim can be made again",
	fn: func(h *fleetHarness) {
		h.claim("plane|xyz", time.Minute)
		if err := h.f.Release(h.ctx, "plane|xyz"); err != nil {
			h.t.Fatalf("Release: %v", err)
		}
		if !h.claim("plane|xyz", time.Minute) {
			h.t.Fatal("a released delivery could not be claimed again")
		}
	},
}, {
	// EACH CLAIM LAPSES AT ITS OWN TTL. A webhook claims for five minutes
	// and a seat's pickup cooldown for up to thirty, in one store; a backend
	// that held every claim for its bucket's age would swallow a webhook
	// replay for the cooldown's window, and one that held every claim for
	// the shortest would offer a seat work before its cooldown ends.
	//
	// It jumps the store's clock rather than waiting: the TTL is the
	// record's, judged on the store's clock (ADR-0210), so a backend that
	// judged on its caller's clock could not pass it.
	name: "a claim lapses at its own ttl and can then be taken again once",
	fn: func(h *fleetHarness) {
		h.report(CheckClaimLapsesAtItsOwnTTL(h.ctx, h.f.Claim, h.jump))
	},
}, {
	// REFUSED, never clamped: a claim the store cannot keep for as long as
	// it was asked lets through the duplicate it was sized to stop.
	name: "a claim longer than the store can keep is refused",
	fn: func(h *fleetHarness) {
		won, err := h.f.Claim(h.ctx, "hub|forever", 1000*time.Hour)
		if !errors.Is(err, coord.ErrTTLTooLong) {
			h.t.Fatalf("Claim(1000h) = (%v, %v), want an error wrapping coord.ErrTTLTooLong", won, err)
		}
		if won {
			h.t.Fatal("a refused claim reported a win")
		}
	},
}, {
	name: "releasing a claim nobody made is not an error",
	fn: func(h *fleetHarness) {
		if err := h.f.Release(h.ctx, "never|claimed"); err != nil {
			h.t.Fatalf("Release on an unclaimed key: %v", err)
		}
	},
}, {
	// FAILS OPEN is the caller's polarity, and it only works if a lost
	// race and a store that could not answer are distinguishable. An empty
	// key is the one argument fault a backend can catch locally.
	name: "an unnamed record is an error, not a race somebody else won",
	fn:   func(h *fleetHarness) { h.report(CheckUnnamedRecordsAreRefused(h.ctx, h.f)) },
}, {
	// AND A RACE SOMEBODY ELSE WON IS NOT AN OUTAGE, above all over a
	// record just removed: a create over the marker a removal leaves is a
	// compare-and-set every loser of which was beaten by a first writer.
	// The check covers every verb whose record can be removed, not just
	// the claims — see it for why — and a replicated stream is where it
	// bites, which internal/queue/jetstream/jetstreamtest carries it to.
	name: "creates racing over a removed record are races, never outages",
	fn: func(h *fleetHarness) {
		h.report(CheckCreatesOverARemovedRecordAreRaces(h.ctx, h.f, h.now()))
	},
}, {
	name: "exactly one of many concurrent callers claims",
	fn: func(h *fleetHarness) {
		var wg sync.WaitGroup
		won := make(chan bool, 16)
		for range 16 {
			wg.Go(func() {
				ok, err := h.f.Claim(h.ctx, "slack|race", time.Minute)
				won <- err == nil && ok
			})
		}
		wg.Wait()
		close(won)
		winners := 0
		for ok := range won {
			if ok {
				winners++
			}
		}
		if winners != 1 {
			h.t.Fatalf("%d callers claimed one delivery, want exactly 1", winners)
		}
	},
}}

// ---- the spend claims ---------------------------------------------------- //

var spendClaimCases = []fleetCase{{
	// A SPEND CLAIM LAPSES AT ITS OWN TTL, on the spends bucket's clock, as a
	// delivery claim does on the claims bucket's.
	name: "a spend claim lapses at its own ttl and can then be taken again once",
	fn: func(h *fleetHarness) {
		h.report(CheckClaimLapsesAtItsOwnTTL(h.ctx, h.f.ClaimSpend, h.jump))
	},
}, {
	// HELD FOR THE WHOLE LIFE A SETUP STATE'S RECORD NEEDS, and refused past
	// it rather than clamped: a spent marker the store cannot keep for as
	// long as asked lets a spent link open again.
	name: "a spend claim as long as the spends bucket's age is held, a longer one refused",
	fn: func(h *fleetHarness) {
		if won, err := h.f.ClaimSpend(h.ctx, "trip|spent", coord.MaxSpendClaimTTL); err != nil || !won {
			h.t.Fatalf("ClaimSpend(coord.MaxSpendClaimTTL) = (%v, %v), want a win", won, err)
		}
		h.jump(coord.MaxSpendClaimTTL - time.Minute)
		if won, err := h.f.ClaimSpend(h.ctx, "trip|spent", coord.MaxSpendClaimTTL); err != nil || won {
			h.t.Fatalf("a second ClaimSpend inside the spends bucket's age = (%v, %v), want it held", won, err)
		}
		won, err := h.f.ClaimSpend(h.ctx, "trip|forever", 1000*time.Hour)
		if !errors.Is(err, coord.ErrTTLTooLong) || won {
			h.t.Fatalf("ClaimSpend(1000h) = (%v, %v), want an error wrapping coord.ErrTTLTooLong", won, err)
		}
	},
}, {
	// APART FROM THE DELIVERY CLAIMS: one key in both is two records, so a
	// webhook's dedupe never reads as a spent link, nor the reverse.
	name: "a spend claim and a delivery claim of one key are apart",
	fn: func(h *fleetHarness) {
		if !h.claim("github-app-state:abc", time.Minute) {
			h.t.Fatal("the delivery claim was refused")
		}
		if won, err := h.f.ClaimSpend(h.ctx, "github-app-state:abc", time.Minute); err != nil || !won {
			h.t.Fatalf("ClaimSpend of a key only the claims hold = (%v, %v), want a win", won, err)
		}
	},
}, {
	// LOOKED UP AS IT STANDS, AND NOT MADE BY THAT: whoever asks after a claim that nobody made
	// is told so however often, and it can be made afterwards.
	name: "a spend claim is looked up without being made",
	fn: func(h *fleetHarness) {
		looks := func(when string, want bool) {
			h.t.Helper()
			for range 2 {
				if stands, err := h.f.SpendClaimed(h.ctx, "trip|out"); err != nil || stands != want {
					h.t.Fatalf("%s: SpendClaimed = (%v, %v), want %v", when, stands, err, want)
				}
			}
		}
		claims := func(when string, ttl time.Duration) {
			h.t.Helper()
			if won, err := h.f.ClaimSpend(h.ctx, "trip|out", ttl); err != nil || !won {
				h.t.Fatalf("%s: ClaimSpend = (%v, %v), want a win", when, won, err)
			}
		}
		if !h.claim("trip|out", 10*time.Minute) {
			h.t.Fatal("the delivery claim was refused")
		}
		looks("only a delivery was claimed", false)
		claims("once it was looked up", time.Minute)
		looks("claimed", true)
		h.jump(2 * time.Minute)
		looks("lapsed", false)
		claims("once it lapsed", 10*time.Minute) // past the jump: [StoreClockJumper]
		looks("claimed again", true)
		if err := h.f.ReleaseSpend(h.ctx, "trip|out"); err != nil {
			h.t.Fatalf("ReleaseSpend: %v", err)
		}
		looks("released", false)
		if stands, err := h.f.SpendClaimed(h.ctx, ""); err == nil {
			h.t.Fatalf("SpendClaimed of no key answered %v with no error", stands)
		}
	},
}, {
	name: "a released spend claim can be made again, and an unnamed one is an error",
	fn: func(h *fleetHarness) {
		if won, err := h.f.ClaimSpend(h.ctx, "trip|issued", time.Minute); err != nil || !won {
			h.t.Fatalf("ClaimSpend = (%v, %v), want a win", won, err)
		}
		if err := h.f.ReleaseSpend(h.ctx, "trip|issued"); err != nil {
			h.t.Fatalf("ReleaseSpend: %v", err)
		}
		if won, err := h.f.ClaimSpend(h.ctx, "trip|issued", time.Minute); err != nil || !won {
			h.t.Fatalf("ClaimSpend after ReleaseSpend = (%v, %v), want a win", won, err)
		}
		if won, err := h.f.ClaimSpend(h.ctx, "", time.Minute); err == nil {
			h.t.Fatalf("ClaimSpend of no key answered %v with no error", won)
		}
	},
}}

// ---- the completion ledger ---------------------------------------------- //

var ledgerCases = []fleetCase{{
	// A redelivery that landed on a peer had no ledger to consult, so the
	// turn ran again — which is what the ledger exists to stop.
	name: "a recorded key is worked for every reader",
	fn: func(h *fleetHarness) {
		h.record("ceo", "wk-1", "turn-a", h.now())
		got := h.worked("ceo", "wk-1", "wk-2")
		if !got["wk-1"] {
			h.t.Fatal("a recorded key came back unworked")
		}
		if got["wk-2"] {
			h.t.Fatal("an unrecorded key came back worked")
		}
	},
}, {
	name: "scopes do not see each other's work",
	fn: func(h *fleetHarness) {
		h.record("ceo", "wk-1", "turn-a", h.now())
		if h.worked("cto", "wk-1")["wk-1"] {
			h.t.Fatal("one seat's completion suppressed another seat's turn")
		}
	},
}, {
	// FIRST WRITER WINS, and losing is not an error: two nodes completing
	// one trigger is the case being collapsed, not a failure to report.
	name: "recording a key twice is not an error",
	fn: func(h *fleetHarness) {
		h.record("ceo", "wk-1", "turn-a", h.now())
		h.record("ceo", "wk-1", "turn-b", h.now().Add(time.Second))
		if !h.worked("ceo", "wk-1")["wk-1"] {
			h.t.Fatal("the key stopped being worked after a second record")
		}
	},
}, {
	// WHEN A KEY WAS WORKED is the first record's instant: the work pickup
	// spaces a recheck from the end of the item's last pickup by it.
	name: "a worked key says when its first record was made",
	fn: func(h *fleetHarness) {
		first := h.now().Add(-time.Hour).UTC().Truncate(time.Second)
		h.record("ceo", "wk-1", "turn-a", first)
		h.record("ceo", "wk-1", "turn-b", h.now())
		got := h.workedAt("ceo", "wk-1", "wk-2")
		if at, ok := got["wk-1"]; !ok || !at.Equal(first) {
			h.t.Fatalf("a key first recorded at %s answered %s (worked %v)", first, at, ok)
		}
		if _, ok := got["wk-2"]; ok {
			h.t.Fatal("an unrecorded key came back worked")
		}
		if _, ok := h.workedAt("cto", "wk-1")["wk-1"]; ok {
			h.t.Fatal("one seat's completion answered for another seat")
		}
	},
}, {
	// WHO WORKED A KEY is the first record's detail: a skipped delivery names
	// the turn whose run read it (internal/engine's skipJoined).
	name: "a worked key says which record worked it first",
	fn: func(h *fleetHarness) {
		h.record("ceo", "wk-1", "turn-a", h.now())
		h.record("ceo", "wk-1", "turn-b", h.now().Add(time.Second))
		got := h.workedBy("ceo", "wk-1", "wk-2")
		if by, ok := got["wk-1"]; !ok || by != "turn-a" {
			h.t.Fatalf("a key first recorded by turn-a answered %q (worked %v)", by, ok)
		}
		if _, ok := got["wk-2"]; ok {
			h.t.Fatal("an unrecorded key came back worked")
		}
		if _, ok := h.workedBy("cto", "wk-1")["wk-1"]; ok {
			h.t.Fatal("one seat's completion answered for another seat")
		}
	},
}, {
	name: "asking about no keys is not an error",
	fn: func(h *fleetHarness) {
		if got := h.worked("ceo"); len(got) != 0 {
			h.t.Fatalf("an empty query answered %v", got)
		}
	},
}, {
	name: "concurrent records of one key all succeed",
	fn: func(h *fleetHarness) {
		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for i := range 16 {
			wg.Go(func() {
				errs <- h.f.Record(h.ctx, "ceo", "wk-race",
					fmt.Sprintf("turn-%d", i), h.now())
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				h.t.Fatalf("a concurrent Record failed: %v", err)
			}
		}
		if !h.worked("ceo", "wk-race")["wk-race"] {
			h.t.Fatal("the key is not worked after 16 concurrent records")
		}
	},
}}

// ---- the scheduled-fire claims ----------------------------------------- //

// claimFire is one claim of its own, as another node's or another tick's is.
func (h *fleetHarness) claimFire(minute, runner string, at time.Time) bool {
	h.t.Helper()
	return h.claimFireAs(uuid.New(), minute, runner, at)
}

func (h *fleetHarness) claimFireAs(claim uuid.UUID, minute, runner string, at time.Time) bool {
	h.t.Helper()
	won, err := h.f.ClaimFire(h.ctx, minute, coord.FireClaim{Runner: runner, ID: claim, At: at})
	if err != nil {
		h.t.Fatalf("ClaimFire(%s, %q): %v", minute, runner, err)
	}
	return won
}

func (h *fleetHarness) fireMinuteClaimed(minute string) bool {
	h.t.Helper()
	return len(h.fireMinuteRunners(minute)) > 0
}

// fireMinuteRunners is who holds the minute, sorted.
func (h *fleetHarness) fireMinuteRunners(minute string) []string {
	h.t.Helper()
	held := []string{}
	for _, claim := range h.fireMinuteClaims(minute) {
		held = append(held, claim.Runner)
	}
	return slices.Sorted(slices.Values(held))
}

func (h *fleetHarness) fireMinuteClaims(minute string) []coord.FireClaim {
	h.t.Helper()
	held, err := h.f.FireMinuteClaims(h.ctx, minute)
	if err != nil {
		h.t.Fatalf("FireMinuteClaims(%s): %v", minute, err)
	}
	return held
}

func (h *fleetHarness) fireMark(node coord.Fleet) coord.FireMark {
	h.t.Helper()
	m, err := node.FireMark(h.ctx)
	if err != nil {
		h.t.Fatalf("FireMark: %v", err)
	}
	return m
}

// moveFireMark answers where m landed, zero for a move another writer beat.
func (h *fleetHarness) moveFireMark(node coord.Fleet, m coord.FireMark) uint64 {
	h.t.Helper()
	revision, moved, err := node.MoveFireMark(h.ctx, m)
	if err != nil || moved != (revision != 0) {
		h.t.Fatalf("MoveFireMark(%+v) = %d, %v, %v", m, revision, moved, err)
	}
	return revision
}

var fireCases = []fleetCase{{
	// The reason this moved off the node's own database. The scheduler is a
	// singleton DUTY, so it MOVES: a lease lapse, a drain, a rolling
	// upgrade. The new holder read an empty ledger and its catchup pass
	// re-fired everything the previous holder had already claimed.
	name: "a fire one node claimed is refused to the next holder of the duty",
	fn: func(h *fleetHarness) {
		minute := "role|cto|standup|20260314T0900"
		if !h.claimFire(minute, "cto", h.now()) {
			h.t.Fatal("the first claim lost")
		}
		// A different node, a different tick, the same identity.
		if h.claimFire(minute, "cto", h.now().Add(time.Minute)) {
			h.t.Error("the same fire was claimed twice, so every company gets two standups")
		}
	},
}, {
	// A claim whose answer was lost may have landed. Its maker asks again
	// under the same id and has to be told the fire is its own: refused, it
	// drops a fire nobody else sends either.
	name: "a claim asked again finds itself, and nobody else's",
	fn: func(h *fleetHarness) {
		minute := "role|cto|standup|20260314T0900"
		mine := uuid.New()
		if !h.claimFireAs(mine, minute, "cto", h.now()) {
			h.t.Fatal("the first claim lost")
		}
		if !h.claimFireAs(mine, minute, "cto", h.now().Add(time.Minute)) {
			h.t.Error("a claim asked again was refused its own record")
		}
		if h.claimFire(minute, "cto", h.now()) {
			h.t.Error("another claim was granted a fire that is held")
		}
		if !h.claimFireAs(mine, minute, "cto-2", h.now()) {
			h.t.Error("the id is one runner's claim and refused another runner's fire")
		}
	},
}, {
	name: "a distinct identity is its own claim",
	fn: func(h *fleetHarness) {
		at := h.now()
		// Every component of the identity is part of the key. An `each`
		// fan-out mints one per member precisely so a slow member cannot
		// suppress its siblings, and the minute stamp is what lets the
		// next tick of the same schedule run at all.
		for _, c := range []struct{ minute, runner string }{
			{"role|cto|standup|20260314T0900", "cto"},
			{"role|cto|standup|20260314T0900", "cto-2"},
			{"role|cto|standup|20260314T0901", "cto"},
			{"role|cto|retro|20260314T0900", "cto"},
			{"unit|platform|standup|20260314T0900", "cto"},
		} {
			if !h.claimFire(c.minute, c.runner, at) {
				h.t.Errorf("ClaimFire(%s, %q) was refused, so a distinct fire was suppressed",
					c.minute, c.runner)
			}
		}
	},
}, {
	// A catchup skip resolved no runner and claims the minute under an
	// EMPTY one. That has to be a claim of its own: refused a second time,
	// and colliding with no named runner in either order, or recording the
	// skip would spend the claim a corrected later tick needs.
	name: "an empty runner is a claim of its own beside every named one",
	fn: func(h *fleetHarness) {
		minute := "role|cto|standup|20260314T0900"
		if !h.claimFire(minute, "", h.now()) {
			h.t.Fatal("the skip's claim lost on an empty minute")
		}
		if h.claimFire(minute, "", h.now()) {
			h.t.Error("the skip's claim was granted twice")
		}
		if !h.claimFire(minute, "cto", h.now()) {
			h.t.Error("a runner's claim lost to the skip's, so the skip suppressed a fire")
		}
		other := "role|cto|standup|20260314T1000"
		if !h.claimFire(other, "cto", h.now()) || !h.claimFire(other, "", h.now()) {
			h.t.Error("a skip's claim lost to a runner's claim on the same minute")
		}
	},
}, {
	// The question the catchup pass asks after a restart. A minute any
	// runner was claimed for ran, or was held back on purpose, and must
	// not read as missed: a skip written for it puts the same tick in the
	// schedule's history twice.
	name: "a minute reads claimed once any runner of it is, and only then",
	fn: func(h *fleetHarness) {
		minute := "unit|platform|standup|20260314T0900"
		if h.fireMinuteClaimed(minute) {
			h.t.Fatal("a minute nobody claimed reads claimed")
		}
		h.claimFire(minute, "eng-2", h.now())
		if !h.fireMinuteClaimed(minute) {
			h.t.Error("a minute a runner was claimed for reads unclaimed, so the catchup " +
				"pass records the fire it sent as missed")
		}

		skipped := "unit|platform|standup|20260315T0900"
		h.claimFire(skipped, "", h.now())
		if !h.fireMinuteClaimed(skipped) {
			h.t.Error("a minute a skip was recorded for reads unclaimed, so every restart " +
				"records it again")
		}
	},
}, {
	// A fire some of a unit's members ran and others did not is missed by the
	// others alone, so the answer is each holder by its own name, whatever
	// characters it has, and a skip's by none.
	name: "a minute names every runner that holds it",
	fn: func(h *fleetHarness) {
		minute := "unit|platform|standup|20260314T0900"
		want := []string{"", "_eng", "eng-2", "eng.3|x", "größe"}
		for _, runner := range want {
			h.claimFire(minute, runner, h.now())
		}
		h.claimFire("unit|platform|standup|20260314T0901", "eng-4", h.now())
		if got := h.fireMinuteRunners(minute); !slices.Equal(got, want) {
			h.t.Errorf("FireMinuteClaims names %q, want %q", got, want)
		}
	},
}, {
	// What the duty's next holder goes by: an open claim says what is still to be
	// done and under which id and trace, and says nothing more once its fire is
	// dealt with. Only the claim itself is finished: not another's, and not a
	// skip's beside it.
	name: "a claim is open until its own id finishes it",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		minute := "unit|platform|standup|20260314T0900"
		open := coord.OpenFire{Outcome: "fired", TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331"}
		ids := map[string]uuid.UUID{"eng-1": uuid.New(), "eng-2": uuid.New(), "": uuid.New()}
		for runner, id := range ids {
			if won, err := nodes[0].ClaimFire(h.ctx, minute, coord.FireClaim{Runner: runner, ID: id, At: h.now(),
				Open: &open}); err != nil || !won {
				h.t.Fatalf("claim for %q = %v, %v", runner, won, err)
			}
		}
		if !h.claimFire(minute, "eng-3", h.now()) {
			h.t.Fatal("a claim that is not open lost")
		}
		stillOpen := func() []string {
			out := []string{}
			for _, claim := range h.fireMinuteClaims(minute) {
				if claim.Open == nil {
					continue
				}
				if out = append(out, claim.Runner); claim.ID != ids[claim.Runner] || *claim.Open != open {
					h.t.Errorf("the open claim of %q reads %s, %+v; want its maker's %s, %+v", claim.Runner,
						claim.ID, *claim.Open, ids[claim.Runner], open)
				}
			}
			return slices.Sorted(slices.Values(out))
		}
		finish := func(runner string, id uuid.UUID, want ...string) {
			h.t.Helper()
			if err := nodes[1].FinishFire(h.ctx, minute, runner, id); err != nil {
				h.t.Fatalf("FinishFire(%q): %v", runner, err)
			}
			if got := stillOpen(); !slices.Equal(got, want) {
				h.t.Errorf("open after finishing %q: %q, want %q", runner, got, want)
			}
		}
		finish("eng-1", uuid.New(), "", "eng-1", "eng-2")
		finish("eng-1", ids["eng-1"], "", "eng-2")
		finish("eng-1", ids["eng-1"], "", "eng-2")
		finish("nobody", uuid.New(), "", "eng-2")
		finish("", ids[""], "eng-2")
		if h.claimFire(minute, "eng-1", h.now()) {
			h.t.Error("a finished fire was claimed again, so it is sent twice")
		}
		if !h.claimFireAs(ids["eng-1"], minute, "eng-1", h.now()) {
			h.t.Error("a claim nobody was to finish does not know its own id")
		}
		// ASKED AGAIN AFTER A LOST ANSWER, an open claim is its maker's until
		// somebody has dealt with its fire.
		for runner, want := range map[string]bool{"eng-1": false, "eng-2": true} {
			won, err := nodes[0].ClaimFire(h.ctx, minute, coord.FireClaim{Runner: runner, ID: ids[runner], At: h.now(),
				Open: &open})
			if err != nil || won != want {
				h.t.Errorf("the open claim of %q asked for again = %v, %v; want %v", runner, won, err, want)
			}
		}
	},
}, {
	// The seat was paused when the claim was made and its answer lost, and is not
	// any more when its maker asks again: whoever takes it over has to send the fire,
	// not record the skip. Nobody else's claim is written over, nor a finished one.
	name: "an open claim says what its maker asked for last",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		minute, id := "unit|platform|standup|20260314T0900", uuid.New()
		skip := coord.OpenFire{Outcome: "skipped_paused"}
		fire := coord.OpenFire{Outcome: "fired", TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331"}
		ask := func(id uuid.UUID, open *coord.OpenFire, want bool) {
			h.t.Helper()
			won, err := nodes[0].ClaimFire(h.ctx, minute, coord.FireClaim{Runner: "eng", ID: id, At: h.now(), Open: open})
			if err != nil || won != want {
				h.t.Fatalf("ClaimFire = %v, %v; want %v", won, err, want)
			}
		}
		says := func(want *coord.OpenFire) {
			h.t.Helper()
			held, err := nodes[1].FireMinuteClaims(h.ctx, minute)
			if err != nil || len(held) != 1 || held[0].ID != id {
				h.t.Fatalf("the minute holds %+v, %v; want the one claim %s", held, err, id)
			}
			if got := held[0].Open; (got == nil) != (want == nil) || got != nil && *got != *want {
				h.t.Errorf("the claim is open for %+v, want %+v", got, want)
			}
		}
		ask(id, &skip, true)
		ask(id, &fire, true)
		says(&fire)
		ask(uuid.New(), &skip, false)
		says(&fire)
		ask(id, nil, true)
		says(&fire)
		if err := nodes[1].FinishFire(h.ctx, minute, "eng", id); err != nil {
			h.t.Fatalf("FinishFire: %v", err)
		}
		ask(id, &skip, false)
		says(nil)
	},
}, {
	// Each minute's read is its own. The neighbours vary one part of the
	// minute at a time, and one of them EXTENDS the minute's text, which is
	// the shape a prefix match on a joined key gets wrong.
	name: "a claim on another minute does not answer for this one",
	fn: func(h *fleetHarness) {
		minute := "role|cto|standup|20260314T0900"
		for _, neighbour := range []string{
			"role|cto|standup|20260314T0901",
			"role|cto|standups|20260314T0900",
			"role|cto|standup|20260314T0900|cto",
			"role|cto|standup|20260314T0900.cto",
			"role|ct|standup|20260314T0900",
		} {
			h.claimFire(neighbour, "cto", h.now())
			h.claimFire(neighbour, "", h.now())
		}
		if h.fireMinuteClaimed(minute) {
			h.t.Error("a minute nobody claimed reads claimed because a neighbouring minute was")
		}
	},
}, {
	// FAILS CLOSED is the caller's polarity, and it only works if a lost
	// race and an unreachable store are distinguishable. An empty minute is
	// the one argument fault this can catch locally, and on the read it
	// matters as much: answered "unclaimed", it writes a skip.
	name: "an unnamed minute is an error, not a lost race or an empty answer",
	fn: func(h *fleetHarness) {
		if won, err := h.f.ClaimFire(h.ctx, "role|cto|standup|20260314T0900", coord.FireClaim{Runner: "cto"}); err == nil || won {
			h.t.Errorf("a claim with no id = %v, %v; want an error, since every such claim is the same one", won, err)
		}
		won, err := h.f.ClaimFire(h.ctx, "", coord.FireClaim{Runner: "cto", ID: uuid.New()})
		if err == nil {
			h.t.Error("ClaimFire accepted an empty minute")
		}
		if won {
			h.t.Error("ClaimFire granted an empty minute")
		}
		held, err := h.f.FireMinuteClaims(h.ctx, "")
		if err == nil {
			h.t.Error("FireMinuteClaims answered for an empty minute")
		}
		if len(held) > 0 {
			h.t.Errorf("FireMinuteClaims said %v hold an empty minute", held)
		}
		if err := h.f.FinishFire(h.ctx, "", "cto", uuid.New()); err == nil {
			h.t.Error("FinishFire finished a fire of no minute")
		}
	},
}, {
	// The scheduler's duty moves, and what its last holder had settled moves
	// with it, through any node's handle; a holder that read before another
	// moved the mark never writes over it.
	name: "the mark is moved at the revision it was read at, by one node",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		if m := h.fireMark(nodes[0]); !m.Through.IsZero() || m.Revision != 0 {
			h.t.Fatalf("a fleet that settled nothing holds the mark %+v", m)
		}
		ids := []byte("schedule-one-two")
		through := h.now().Add(-time.Hour)
		landed := h.moveFireMark(nodes[0], coord.FireMark{Through: through, Schedules: ids})
		if landed == 0 {
			h.t.Fatal("the first move was refused")
		}
		read := h.fireMark(nodes[1])
		if !read.Through.Equal(through) || string(read.Schedules) != string(ids) || read.Revision != landed {
			h.t.Fatalf("a peer reads the mark as %+v, want %v for %q at %d", read, through, ids, landed)
		}
		if h.moveFireMark(nodes[1], coord.FireMark{Through: through.Add(time.Minute)}) != 0 {
			h.t.Error("a move that read no mark wrote over one")
		}
		read.Through = through.Add(2 * time.Minute)
		if h.moveFireMark(nodes[1], read) == 0 {
			h.t.Error("a move at the revision read was refused")
		}
		if h.moveFireMark(nodes[0], coord.FireMark{Through: through, Revision: landed}) != 0 {
			h.t.Error("a holder moved back a mark another had moved since")
		}
		if got := h.fireMark(nodes[0]); !got.Through.Equal(read.Through) {
			h.t.Errorf("the mark reads %v, want the last move's %v", got.Through, read.Through)
		}
	},
}, {
	// A node whose clock runs ahead settles nothing of the future: what its
	// mark says past the store's clock would keep every other node from judging
	// those minutes.
	name: "a mark ahead of the store's clock reads as of when it was stored",
	fn: func(h *fleetHarness) {
		ahead := time.Now().Add(48 * time.Hour)
		h.moveFireMark(h.f, coord.FireMark{Through: ahead})
		//fixedwait:stated an instant two days ahead against one the store took now, a day apart at least
		if got := h.fireMark(h.f); !got.Through.Before(ahead.Add(-24*time.Hour)) || got.Through.IsZero() {
			h.t.Errorf("a mark two days ahead reads %v, want the store's instant", got.Through)
		}
	},
}, {
	// Dropped, it reads as never written, whatever its revision was, and the
	// next node to start one is granted it. No claim is dropped with it, and no
	// minute reads claimed for it.
	name: "a dropped mark reads as none, and leaves the claims",
	fn: func(h *fleetHarness) {
		minute := "role|cto|standup|20260314T0900"
		h.claimFire(minute, "cto", h.now())
		landed := h.moveFireMark(h.f, coord.FireMark{Through: h.now()})
		for range 2 { // the second finds none
			if err := h.f.DropFireMark(h.ctx); err != nil {
				h.t.Fatalf("DropFireMark: %v", err)
			}
		}
		if m := h.fireMark(h.f); !m.Through.IsZero() || m.Revision != 0 {
			h.t.Errorf("a dropped mark reads %+v", m)
		}
		if h.moveFireMark(h.f, coord.FireMark{Through: h.now(), Revision: landed}) != 0 {
			h.t.Error("a holder that read the mark before it was dropped wrote it back")
		}
		if h.moveFireMark(h.f, coord.FireMark{Through: h.now()}) == 0 {
			h.t.Error("a mark could not be started again after a drop")
		}
		if !h.fireMinuteClaimed(minute) || h.fireMinuteClaimed("mark") {
			h.t.Error("the mark and the claims answer for each other")
		}
	},
}, {
	name: "a mark that says nothing, or too much, is refused",
	fn: func(h *fleetHarness) {
		for name, m := range map[string]coord.FireMark{
			"no instant":    {},
			"part of an id": {Through: h.now(), Schedules: []byte("abc")},
			"too many": {Through: h.now(),
				Schedules: make([]byte, (coord.FireMarkSchedules+1)*coord.FireMarkIDBytes)},
		} {
			if _, moved, err := h.f.MoveFireMark(h.ctx, m); err == nil || moved {
				h.t.Errorf("%s: MoveFireMark = %v, %v; want it refused", name, moved, err)
			}
		}
	},
}}

// ---- the custody claims ------------------------------------------------ //

func (h *fleetHarness) claimCustody(batch, node string) string {
	h.t.Helper()
	keeper, err := h.f.ClaimCustody(h.ctx, batch, node)
	if err != nil {
		h.t.Fatalf("ClaimCustody(%s, %s): %v", batch, node, err)
	}
	return keeper
}

var custodyCases = []fleetCase{{
	// THE WHOLE POINT: two data nodes wrote one batch, and exactly one of
	// them keeps it. The one that claimed second is told who did, which is
	// what it deletes its own copy on.
	name: "the first claimant keeps a batch and the second is told who does",
	fn: func(h *fleetHarness) {
		if got := h.claimCustody("batch-1", "data-a"); got != "data-a" {
			h.t.Fatalf("the first claim answered %q, want the claimant", got)
		}
		if got := h.claimCustody("batch-1", "data-b"); got != "data-a" {
			h.t.Errorf("a second node's claim answered %q, want data-a — answered "+
				"itself, it would keep a second copy of a batch data-a keeps", got)
		}
	},
}, {
	// A node that crashed after claiming settles its copy at boot by
	// claiming AGAIN, and must be told it keeps it — or it deletes the
	// one copy the fleet has.
	name: "the keeper claiming again is told it keeps the batch",
	fn: func(h *fleetHarness) {
		h.claimCustody("batch-2", "data-a")
		if got := h.claimCustody("batch-2", "data-a"); got != "data-a" {
			h.t.Errorf("the keeper's second claim answered %q, want itself", got)
		}
	},
}, {
	name: "each batch is its own decision",
	fn: func(h *fleetHarness) {
		h.claimCustody("batch-3", "data-a")
		if got := h.claimCustody("batch-4", "data-b"); got != "data-b" {
			h.t.Errorf("a claim on another batch answered %q, want its own claimant", got)
		}
	},
}, {
	// CONCURRENT CLAIMS AGREE: every claimant is told the same keeper, or
	// two of them would each keep — or each delete — their copy.
	name: "racing claims are all told one keeper",
	fn: func(h *fleetHarness) {
		const claimants = 8
		answers := make(chan string, claimants)
		var wg sync.WaitGroup
		for i := range claimants {
			wg.Go(func() {
				keeper, err := h.f.ClaimCustody(h.ctx, "batch-race", fmt.Sprintf("data-%d", i))
				if err != nil {
					h.t.Errorf("ClaimCustody: %v", err)
					return
				}
				answers <- keeper
			})
		}
		wg.Wait()
		close(answers)
		var keeper string
		for got := range answers {
			if keeper == "" {
				keeper = got
			}
			if got != keeper {
				h.t.Fatalf("racing claims were told %q and %q — two nodes keep or "+
					"lose one batch", keeper, got)
			}
		}
	},
}, {
	// The caller's mistake, never coord.ErrCustodyUndecidable: that is the
	// one DEFINITE claim error, a fact about a record the store holds, and
	// a keeper acknowledges the delivery and steps over the batch on it —
	// so a backend that spent it on a malformed claim would have a batch
	// nobody claimed left unsettled as though the fleet had a record of it.
	name: "an unnamed batch or claimant is an error, not a keeper",
	fn: func(h *fleetHarness) {
		for _, c := range [][2]string{{"", "data-a"}, {"batch-5", ""}} {
			keeper, err := h.f.ClaimCustody(h.ctx, c[0], c[1])
			if err == nil || keeper != "" {
				h.t.Errorf("ClaimCustody(%q, %q) = (%q, %v), want an error and no keeper",
					c[0], c[1], keeper, err)
			}
			if errors.Is(err, coord.ErrCustodyUndecidable) {
				h.t.Errorf("ClaimCustody(%q, %q) = %v, which says the store holds a "+
					"record of the batch's keeper nothing can read — it holds none", c[0], c[1], err)
			}
		}
	},
}}
