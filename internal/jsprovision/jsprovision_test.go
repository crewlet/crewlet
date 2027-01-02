package jsprovision

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// fast is a [Timing] scaled so a branch only an EXHAUSTED window reaches is
// reached in under a second.
//
// It keeps every relation the production numbers keep
// ([TestEveryTimingKeepsTheRelationsTheMechanismRestsOn]), because the cases
// discriminate on those relations: a hung ask plus its pause must fit twice in
// a read-back, and the cadences must be far enough apart to tell which ran.
//
// The cadences are forty times apart, wider than production's four, as the
// cadence case's margin: a late timer on a loaded runner stretches the 5 ms
// pause, and a swapped cadence passes only if lateness alone carries 5 ms
// past 200.
var fast = Timing{
	Budget:         2 * time.Second,
	Sequence:       5 * time.Second,
	Lookup:         time.Second,
	AskTerm:        40 * time.Millisecond,
	ReAsk:          200 * time.Millisecond,
	ReadBack:       600 * time.Millisecond,
	ReadTerm:       40 * time.Millisecond,
	OwnTerm:        40 * time.Millisecond,
	PlacementRetry: 5 * time.Millisecond,
}

// settle is [SettleWith] for an ask that reads back nothing but its error,
// which is every case here: what they discriminate on is the error and the
// cadence, not a value.
func settle(ctx context.Context, tm Timing, ask func(context.Context) error) error {
	_, err := SettleWith(ctx, tm, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, ask(ctx)
	})
	return err
}

// read is [ReadWith] for the same kind of ask.
func read(ctx context.Context, tm Timing, one func(context.Context) error) error {
	_, err := ReadWith(ctx, tm, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, one(ctx)
	}, nil)
	return err
}

// relationsBroken lists every relation between a [Timing]'s fields that the
// mechanism rests on and tm does not keep.
func relationsBroken(tm Timing) []string {
	var broken []string
	check := func(ok bool, format string, args ...any) {
		if !ok {
			broken = append(broken, fmt.Sprintf(format, args...))
		}
	}
	// ONE ATTEMPT IS BOUNDED WELL INSIDE ITS WINDOW, or a hung ask is the
	// whole read-back — the single lookup the re-asking replaced.
	check(tm.ReadTerm < tm.ReadBack,
		"one attempt gets %v of a %v window, so a hung ask is the whole read-back",
		tm.ReadTerm, tm.ReadBack)
	// AT LEAST TWO UNANSWERED ASKS FIT, or the re-asking never happens on
	// the condition it was written for: a hung ask costs ReadTerm and then
	// waits ReAsk before the next one.
	check(tm.ReadTerm+tm.ReAsk < tm.ReadBack,
		"a hung ask plus its %v pause is %v of a %v window, leaving room for no "+
			"second ask", tm.ReAsk, tm.ReadTerm+tm.ReAsk, tm.ReadBack)
	// AN ANSWERED NOT-FOUND IS POLLED MANY TIMES OVER, which is the
	// propagation delay the window was sized for.
	check(tm.PlacementRetry*10 <= tm.ReadBack,
		"a %v read-back holds fewer than ten %v polls", tm.ReadBack, tm.PlacementRetry)
	// A DESTROYED REQUEST WAITS LONGER THAN AN ANSWERED REFUSAL — see
	// [ReAsk]: re-sent at the placement cadence, a broker whose JetStream
	// is not serving yet is asked four times a second for every object.
	check(tm.ReAsk > tm.PlacementRetry,
		"a destroyed request is re-sent after %v and an answered refusal after %v",
		tm.ReAsk, tm.PlacementRetry)
	// A READ-BACK IS FAR SHORTER THAN A CREATE, or it inherits the
	// provisioning budget and multiplies a failing boot's time to say so.
	check(tm.ReadBack < tm.Budget,
		"a read-back gets %v against a create's %v", tm.ReadBack, tm.Budget)
	// A CONSUMER ITS MAKER ALONE READS IS TAKEN FOR LOST WITHIN THE TIME IT IS
	// GIVEN, or its term says nothing.
	check(tm.OwnTerm <= tm.AskTerm,
		"a consumer its maker alone reads is taken for lost after %v of the %v it is given",
		tm.OwnTerm, tm.AskTerm)
	return broken
}

// EVERY TIMING KEEPS THE RELATIONS THE MECHANISM RESTS ON: both topologies'
// production timings and the scaled one the cases run at.
//
// [ReadTerm] bounds ONE attempt so a hung request cannot spend the whole
// window, and [ReadBack] bounds the run of them; a term at or above the window
// makes the first hung ask the entire read-back. The scaled timing is held to
// the same list because one that broke a relation would exercise some other
// mechanism: a read-back fitting one ask cannot show the re-ask, and crossed
// cadences cannot show which ran.
func TestEveryTimingKeepsTheRelationsTheMechanismRestsOn(t *testing.T) {
	t.Parallel()
	for name, tm := range map[string]Timing{
		"solo":      Clustered(false).Timing(),
		"clustered": Clustered(true).Timing(),
		"the cases": fast,
	} {
		for _, broken := range relationsBroken(tm) {
			t.Errorf("%s: %s", name, broken)
		}
	}
}

// EACH TOPOLOGY'S TIMING CARRIES THE NUMBERS THIS PACKAGE NAMES, field by
// field.
//
// THE CASE THE SCALED ONES CANNOT BE. The mechanism's cases run at [fast], and
// the relation test above is symmetric in the names — so a [Clustered.Timing]
// that handed ReAsk's second to PlacementRetry and PlacementRetry's quarter to
// ReAsk would pass all of them, and every production read-back would re-send a
// destroyed request four times a second. Only a comparison against the named
// numbers sees which number reached which role.
func TestEachTopologysTimingCarriesTheNumbersThisPackageNames(t *testing.T) {
	t.Parallel()
	for _, clustered := range []bool{false, true} {
		want := Timing{
			Budget:         Budget(clustered),
			Sequence:       SequenceBudget(clustered),
			Lookup:         LookupBudget,
			AskTerm:        AskTerm(clustered),
			ReAsk:          ReAsk,
			ReadBack:       ReadBack,
			ReadTerm:       ReadTerm,
			OwnTerm:        OwnTerm(clustered),
			PlacementRetry: PlacementRetry,
		}
		if got := Clustered(clustered).Timing(); got != want {
			t.Errorf("clustered=%v: Timing() = %+v, want %+v", clustered, got, want)
		}
	}

	// AND THE PACKAGE-LEVEL VERBS RUN AT ONE TOPOLOGY'S CADENCES FOR BOTH,
	// which is right only while the cadences do not branch on one: what
	// those verbs read is the cadences, the window, the read term, and the
	// write term their caller hands them.
	solo, clustered := Clustered(false).Timing(), Clustered(true).Timing()
	if solo.ReAsk != clustered.ReAsk || solo.ReadBack != clustered.ReadBack ||
		solo.ReadTerm != clustered.ReadTerm || solo.PlacementRetry != clustered.PlacementRetry {
		t.Errorf("the cadences now differ by topology (solo %+v, clustered %+v), and "+
			"Settle, Read, Ask and Place run every caller at the solo ones", solo, clustered)
	}
	if got := withTerm(time.Hour); got.AskTerm != time.Hour ||
		got.ReAsk != ReAsk || got.PlacementRetry != PlacementRetry {
		t.Errorf("Ask and Place run at %+v, want the production cadences and the "+
			"caller's term", got)
	}
}

// A TIMING WITH ANY FIELD UNSET IS REFUSED BY EVERY METHOD, BY THE FIELD IT
// LACKS, and asks nothing.
//
// Read as a setting, a zero window is a read-back that asks once into a
// context already over and reports what that produced, and a zero cadence is
// a loop that re-sends with no pause at all. And a zero BOUND — Budget,
// Sequence, Lookup, which no method reads — is a context its caller derived
// already expired, handed to a method that would ask on it and report the
// deadline as the broker's answer; so every method refuses every field, and
// each field is taken away from an otherwise production timing in turn.
func TestATimingWithAnyFieldUnsetIsRefused(t *testing.T) {
	t.Parallel()
	asked := 0
	ask := func(context.Context) error { asked++; return nil }
	methods := map[string]func(Timing) error{
		"SettleWith": func(tm Timing) error { return settle(t.Context(), tm, ask) },
		"Ask":        func(tm Timing) error { return tm.Ask(t.Context(), ask, nil) },
		"ReadWith":   func(tm Timing) error { return read(t.Context(), tm, ask) },
		"Place":      func(tm Timing) error { return tm.Place(t.Context(), ask, nil) },
		"MakeOwn": func(tm Timing) error {
			_, err := MakeOwn(t.Context(), tm, func(ctx context.Context, _ string) (struct{}, error) {
				return struct{}{}, ask(ctx)
			}, func(string, struct{}) {})
			return err
		},
	}
	unset := map[string]func(*Timing){
		"Budget":         func(tm *Timing) { tm.Budget = 0 },
		"Sequence":       func(tm *Timing) { tm.Sequence = 0 },
		"Lookup":         func(tm *Timing) { tm.Lookup = 0 },
		"AskTerm":        func(tm *Timing) { tm.AskTerm = 0 },
		"ReAsk":          func(tm *Timing) { tm.ReAsk = 0 },
		"ReadBack":       func(tm *Timing) { tm.ReadBack = 0 },
		"ReadTerm":       func(tm *Timing) { tm.ReadTerm = 0 },
		"OwnTerm":        func(tm *Timing) { tm.OwnTerm = 0 },
		"PlacementRetry": func(tm *Timing) { tm.PlacementRetry = -time.Second },
		// A LINK FOLLOWED WITH NOTHING BEYOND IT: a ceiling held while the
		// link moves and capped at nothing past its span.
		"Beyond": func(tm *Timing) { tm.Progress, tm.Beyond = stillLink, 0 },
	}
	// EVERY FIELD BUT Progress, Renewals, Heavy, Behind AND Handled, whose zeros are
	// settings (a read on time alone, one that hears of no drop, one asked at one
	// pace, one whose term is waited out), so a field added to Timing and to nothing
	// here fails rather than going unchecked.
	if fields := reflect.TypeFor[Timing]().NumField(); len(unset)+5 != fields {
		t.Fatalf("Timing has %d fields and this case unsets %d", fields, len(unset))
	}
	for field, take := range unset {
		tm := Clustered(true).Timing()
		take(&tm)
		for method, call := range methods {
			if err := call(tm); err == nil || !strings.Contains(err.Error(), "Timing."+field) {
				t.Errorf("%s on a timing without %s answered %v, want a refusal "+
					"naming Timing.%s", method, field, err, field)
			}
		}
	}
	for method, call := range methods {
		if err := call(Timing{}); err == nil || !strings.Contains(err.Error(), "Timing.") {
			t.Errorf("%s on a zero Timing answered %v, want a refusal naming a field",
				method, err)
		}
	}
	if asked != 0 {
		t.Errorf("a timing with a field unset asked %d time(s), want none", asked)
	}
}

// A CLUSTER STILL FORMING is the one error worth waiting out, and telling it
// from the rest is what keeps a config mistake from becoming a two-minute hang
// with the same message at the end.
func TestOnlyAPlacementFailureIsWaitedOut(t *testing.T) {
	t.Parallel()
	placement := &jetstream.APIError{
		ErrorCode: errCodeNoPeers, Code: 400,
		Description: "no suitable peers for placement",
	}
	if !Unplaceable(placement) {
		t.Fatal("a placement failure is not recognised")
	}
	// WRAPPED, because that is how it arrives: the caller adds the stream
	// or bucket name before anything sees it.
	if !Unplaceable(errors.Join(errors.New("ensure stream CREWLET_AGENT"), placement)) {
		t.Fatal("a wrapped placement failure is not recognised")
	}

	for _, err := range []error{
		nil,
		errors.New("connection refused"),
		&jetstream.APIError{ErrorCode: jetstream.JSErrCodeBadRequest, Code: 400,
			Description: "subject overlaps with an existing stream"},
		&jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamNotFound, Code: 404},
	} {
		if Unplaceable(err) {
			t.Fatalf("%v was treated as a forming cluster", err)
		}
	}
}

// A CREATE THAT LANDED BUT IS NOT VISIBLE YET is a different question from a
// create the leader refused, and the two must not be confused: one is waited
// out by a lookup and the other by a create, and each waiting on the other's
// error waits for something nobody is going to do.
func TestNotYetVisibleIsNotAPlacementFailure(t *testing.T) {
	t.Parallel()

	// THE SHAPE THAT BROKE A CLUSTERED BOOT: the create of this very
	// stream had just succeeded, and the lookup that followed it said
	// 404.
	notFound := &jetstream.APIError{
		ErrorCode: jetstream.JSErrCodeStreamNotFound, Code: 404,
		Description: "stream not found",
	}
	if !NotYetVisible(notFound) {
		t.Error("a stream that has not propagated yet is not recognised")
	}
	if !NotYetVisible(jetstream.ErrBucketNotFound) {
		t.Error("a bucket that has not propagated yet is not recognised")
	}
	// WRAPPED, because that is how it reaches the caller.
	if !NotYetVisible(errors.Join(
		errors.New(`open the log "CREWLET_USAGE_LOG"`), notFound)) {
		t.Error("a wrapped not-found is not recognised")
	}

	// AND THE TWO PREDICATES ARE DISJOINT. A lookup must not wait out a
	// placement failure, and a create must not wait out a not-found.
	placement := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}
	if NotYetVisible(placement) {
		t.Error("a placement failure was treated as a propagation delay")
	}
	if Unplaceable(notFound) {
		t.Error("a propagation delay was treated as a placement failure")
	}

	for _, err := range []error{
		nil,
		errors.New("connection refused"),
		&jetstream.APIError{ErrorCode: jetstream.JSErrCodeBadRequest, Code: 400},
	} {
		if NotYetVisible(err) {
			t.Errorf("%v was treated as a propagation delay", err)
		}
	}
}

// A CLUSTERED CREATE GETS MORE THAN A SOLO ONE, which is the whole reason this
// package exists: one flat number was measured failing a clustered boot while
// being enormous for a solo one.
func TestAClusteredCreateIsGivenLongerThanASoloOne(t *testing.T) {
	t.Parallel()
	if Budget(true) <= Budget(false) {
		t.Errorf("clustered gets %v and solo %v — the asymmetry this package "+
			"exists for is gone", Budget(true), Budget(false))
	}

	// AT LEAST AS PATIENT AS THE WAIT IT SITS BEHIND. A create runs after
	// the readiness wait has already spent up to a minute on the same
	// cluster for the same reason, so a create that gave up sooner would
	// be declaring wedged a group the layer below was still willing to
	// wait for. The number is jetstream's clusterReadyTimeout; it is
	// spelled here because a Go test cannot reach another package's
	// unexported constant, and a change to it must be reflected here.
	const clusterReadyTimeout = 60 * time.Second
	if Budget(true) < clusterReadyTimeout {
		t.Errorf("a clustered create gets %v, which is less patient than the "+
			"%v readiness wait it runs after", Budget(true), clusterReadyTimeout)
	}
}

// THE SEQUENCE IS BOUNDED, AND BY MORE THAN ONE CREATE — because a bring-up is
// many creates in a row and the per-create budget bounds only the term. This
// is the pairing that stopped the real worst case being the product: without
// it, raising the term multiplied a limit nobody had declared.
func TestASequenceIsBoundedAboveOneCreateAndBelowTheirSum(t *testing.T) {
	t.Parallel()

	// fleetBuckets is how many buckets OpenFleet opens in a row. Spelled
	// here for the same reason clusterReadyTimeout is above: it is the
	// count this ceiling was sized against.
	const fleetBuckets = 14

	for _, clustered := range []bool{false, true} {
		seq, one := SequenceBudget(clustered), Budget(clustered)
		if seq <= one {
			t.Errorf("clustered=%v: a whole sequence gets %v and one create "+
				"%v — a sequence that cannot outlast a single slow create "+
				"fails a boot the create itself would have survived",
				clustered, seq, one)
		}
		// AND IT IS A REAL CEILING. The point is to be BELOW the sum of
		// the terms; a sequence budget at or above it bounds nothing
		// that the per-create budgets did not already bound.
		if seq >= one*fleetBuckets {
			t.Errorf("clustered=%v: a whole sequence gets %v, which is not "+
				"less than %d creates at %v each — it bounds nothing",
				clustered, seq, fleetBuckets, one)
		}
	}
}

// THE TWO BUDGETS FOLLOW THE TOPOLOGY FACT, and a caller that holds one reads
// the same numbers the package functions give.
//
// It used to be inferred from the replica count, which reported a member
// naming peers at `replicas: 1` — a configuration this repository permits — as
// solo, handing a create that waits on a real metadata group the local
// file-store budget.
func TestTheBudgetsFollowWhetherTheBrokerHasPeers(t *testing.T) {
	t.Parallel()
	for _, clustered := range []bool{false, true} {
		c := Clustered(clustered)
		if got, want := c.Budget(), Budget(clustered); got != want {
			t.Errorf("Clustered(%v).Budget() = %v, want %v", clustered, got, want)
		}
		if got, want := c.SequenceBudget(), SequenceBudget(clustered); got != want {
			t.Errorf("Clustered(%v).SequenceBudget() = %v, want %v", clustered, got, want)
		}
	}
	if Clustered(true).Budget() <= Clustered(false).Budget() {
		t.Error("a clustered create is no more patient than a solo one")
	}
}

// A READ-BACK RE-ASKS while the object is not visible yet, and gives back the
// ASK'S error rather than a deadline of its own.
//
// Four read-backs on the provisioning path had the one-shot form and all four
// sit inside the window by construction — each is asking whether a create just
// landed. A single lookup answers at one arbitrary instant inside it.
//
// AT [fast], because the last half waits out a whole window.
func TestAReadBackReAsksWhileTheObjectIsNotVisibleYet(t *testing.T) {
	t.Parallel()

	// NOT VISIBLE, THEN VISIBLE: the answer is the later one.
	calls := 0
	err := settle(t.Context(), fast, func(context.Context) error {
		calls++
		if calls < 3 {
			return jetstream.ErrStreamNotFound
		}
		return nil
	})
	if err != nil {
		t.Errorf("an object that appeared on the third look reported %v", err)
	}
	if calls != 3 {
		t.Errorf("asked %d times, want 3", calls)
	}

	// ANYTHING ELSE IS TERMINAL AT ONCE — waiting out a placement failure
	// would be waiting for something nobody is going to do.
	calls = 0
	placement := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}
	if err := settle(t.Context(), fast, func(context.Context) error {
		calls++
		return placement
	}); !errors.Is(err, placement) {
		t.Errorf("a placement failure came back as %v", err)
	}
	if calls != 1 {
		t.Errorf("a terminal error was re-asked %d times", calls)
	}

	// AND AN OBJECT THAT NEVER APPEARS reports the broker's own not-found,
	// which names it, rather than a bare deadline.
	err = settle(t.Context(), fast, func(context.Context) error { return jetstream.ErrStreamNotFound })
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("an absent object reported %v, want the not-found that names it", err)
	}
}

// A READ-BACK STAYS SHORT. It is an ordinary metadata read against a group
// that has just proven it works, and inheriting the provisioning budget would
// multiply a failing boot's time to say so.
func TestAReadBackIsFarShorterThanACreate(t *testing.T) {
	t.Parallel()
	if ReadBack >= Budget(false) {
		t.Errorf("a read-back gets %v against a solo create's %v", ReadBack, Budget(false))
	}
	// AND THE RETRY CADENCE FITS INSIDE IT MANY TIMES OVER, or the wait is
	// one poll long and the tolerance is decoration.
	if PlacementRetry*10 > ReadBack {
		t.Errorf("a %v read-back holds fewer than ten %v polls",
			ReadBack, PlacementRetry)
	}
}

// A STALLED CREATE SAYS SO, because the failure this closes was a member that
// emitted nothing at all for 28 seconds and then died: the log could not name
// the object it was on, how many it had already done, or whether it was moving.
func TestSlowWorkIsReportedOnceAndFastWorkIsSilent(t *testing.T) {
	t.Parallel()

	// THE FIRING HALF, at a threshold short enough to assert. It is the
	// half that only runs when something is wrong, so it is the half that
	// would otherwise be a claim.
	fired := make(chan time.Duration, 1)
	stopSlow := whenSlowAfter(t.Context(), time.Millisecond,
		func(after time.Duration) { fired <- after })
	select {
	case got := <-fired:
		if got != time.Millisecond {
			t.Errorf("reported a wait of %v, want the threshold it crossed", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("work that outlived its threshold produced no line at all, " +
			"which is the silence this exists to remove")
	}
	stopSlow()

	// AND THE FAST HALF IS SILENT, which is what runs on every healthy
	// create on every boot.
	var reports atomic.Int32
	stop := WhenSlow(t.Context(), func(time.Duration) { reports.Add(1) })
	stop()
	if got := reports.Load(); got != 0 {
		t.Errorf("work that finished at once produced %d line(s); every healthy "+
			"create on every boot goes through here", got)
	}

	// AND STOP IS A BARRIER. A report arriving after the call it described
	// has returned is a line attributed to the wrong object — and in a test
	// sink, one arriving after the case that owned it ended.
	//
	// ASSERTED BY THE RACE DETECTOR rather than by a poll, because that is
	// what the guarantee actually is: `written` is a PLAIN int, the
	// watcher writes it and this goroutine reads it after stop returns. If
	// stop does not wait for the watcher those two are unordered, and -race
	// says so. A threshold of zero makes the watcher fire at once, so the
	// two really do run together.
	started, proceed := make(chan struct{}), make(chan struct{})
	written := 0
	stop = whenSlowAfter(t.Context(), 0, func(time.Duration) {
		close(started)
		<-proceed
		written++
	})
	<-started // the watcher is inside report, so stop really has to wait
	close(proceed)
	stop()
	if written != 1 {
		t.Errorf("one slow call produced %d lines, want exactly one", written)
	}
}

// A CANCELLED CALLER IS NOT REPORTED ON either: the work stopped because
// somebody asked it to, which is not the silence this exists to describe.
func TestCancelledWorkIsNotReportedAsSlow(t *testing.T) {
	t.Parallel()
	var reports atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	stop := WhenSlow(ctx, func(time.Duration) { reports.Add(1) })
	cancel()
	stop()
	if got := reports.Load(); got != 0 {
		t.Errorf("a cancelled wait produced %d line(s)", got)
	}
}

// THE THRESHOLD SITS INSIDE THE BUDGET IT DESCRIBES, or the line it exists to
// emit arrives after the failure it was meant to explain.
func TestTheSlowThresholdFitsInsideEveryBudget(t *testing.T) {
	t.Parallel()
	for _, clustered := range []bool{false, true} {
		if SlowAfter >= Budget(clustered) {
			t.Errorf("clustered=%v: a create is called slow at %v and gives up "+
				"at %v, so the breadcrumb never lands before the error does",
				clustered, SlowAfter, Budget(clustered))
		}
	}
}

// A CONSUMER THAT HAS NOT PROPAGATED is the same propagation delay a stream or
// a bucket is, and leaving it out of the predicate defeated the retry on the
// one object a seat's mailbox is made of.
func TestAConsumerNotYetVisibleIsAPropagationDelay(t *testing.T) {
	t.Parallel()
	if !NotYetVisible(jetstream.ErrConsumerNotFound) {
		t.Error("a durable consumer that has not propagated is not recognised, " +
			"so its read-back gives up on the first 404")
	}
	// AND IT IS STILL NOT A PLACEMENT FAILURE: the two predicates stay
	// disjoint, or a lookup would wait for peers nobody is bringing.
	if Unplaceable(jetstream.ErrConsumerNotFound) {
		t.Error("a consumer propagation delay was treated as a placement failure")
	}
}

// A CANCELLED CALLER STOPS THE RE-ASKING AT ONCE.
//
// Which is also exactly why a caller must hand this the context that bounds
// its BOOT and never the one that bounds its create: given a deadline that has
// already expired — which is the state the timeout half of a peer race leaves
// it in — this asks once, finds the window closed and gives up, so the
// re-asking is dead on the very paths it was written for.
func TestCancellingTheCallerStopsTheReAsking(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := 0
	start := time.Now()
	err := settle(ctx, Clustered(false).Timing(), func(context.Context) error {
		calls++
		return jetstream.ErrStreamNotFound
	})
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("reported %v, want the ask's own error", err)
	}
	if calls != 1 {
		t.Errorf("a cancelled caller was asked %d times, want 1", calls)
	}
	if waited := time.Since(start); waited > ReadBack/2 {
		t.Errorf("a cancelled caller waited %v, close to the whole %v window",
			waited, ReadBack)
	}
}

// THE WINDOW BOUNDS THE LOOKUPS, NOT ONLY THE GAPS BETWEEN THEM, and what
// comes back at the end of it still names the object.
//
// The halves are one case because the second is what the first costs. A window
// the CALLER built separately left each attempt free to block past it, and the
// metadata read that hangs is what is slow on an unsettled group. Bounding the
// attempts means the interrupted one returns a DEADLINE, which says nothing
// about the object: `stream not found` tells an operator which stream, while
// `context deadline exceeded` sends them to look at the cluster.
func TestTheWindowBoundsEachLookupAndTheAnswerStillNamesTheObject(t *testing.T) {
	t.Parallel()

	// EVERY ATTEMPT CARRIES A DEADLINE, and it is this function's window
	// rather than the caller's: the caller here has none at all.
	var seen time.Time
	if err := settle(t.Context(), Clustered(false).Timing(), func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("an attempt ran with no deadline of its own, so one " +
				"blocked lookup outlives the whole window")
		}
		seen = deadline
		return nil
	}); err != nil {
		t.Fatalf("a visible object reported %v", err)
	}
	if got := time.Until(seen); got > ReadBack {
		t.Errorf("an attempt got %v, more than the %v window it runs inside", got, ReadBack)
	}

	// AND THE ANSWER IS THE OBJECT'S. This ask says not-found, then
	// blocks until the window closes and reports what its context says —
	// which is the shape a real metadata read takes when the group is
	// slow. The not-found is the last thing anything said about the
	// stream, so it is what comes back. At [fast], because the ask waits
	// the whole window out.
	// ATOMIC: a request blocked on its context stays outstanding while the
	// next is asked, so two of them may count at once.
	var calls atomic.Int64
	err := settle(t.Context(), fast, func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			return jetstream.ErrStreamNotFound
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an absent object reported this function's own patience (%v) "+
			"rather than the not-found that names it", err)
	}
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("reported %v, want the broker's own not-found", err)
	}
}

// A CALLER'S OWN DEADLINE STILL WINS when it is shorter than the window.
//
// [context.WithTimeout] only ever shortens, and this is the property that
// makes a sequence ceiling mean anything: a read-back that could extend past
// the budget its caller is working inside would be a hole in every aggregate
// bound above it.
func TestTheCallersDeadlineWinsWhenItIsShorter(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := settle(ctx, Clustered(false).Timing(), func(context.Context) error { return jetstream.ErrStreamNotFound })
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("reported %v, want the ask's own error", err)
	}
	if waited := time.Since(start); waited >= ReadBack {
		t.Errorf("a caller with a %v deadline was held for %v, the whole %v window",
			20*time.Millisecond, waited, ReadBack)
	}
}

// THE TWO PREDICATES ARE DISJOINT, which is what lets a create failure be
// routed to exactly one of waiting for peers and waiting for propagation.
//
// # Why that matters at the create sites
//
// A create that came back [Unplaceable] was REFUSED by the metadata leader, so
// nothing was placed and nothing can become visible: a read-back there spends
// the whole window asking after an object nobody made, and then appends a
// not-found to an error that already said what was wrong. Every create site
// therefore returns an unplaceable error before the read-back — and if these
// predicates overlapped, that gate would swallow the propagation case the
// read-back exists for.
func TestPlacementAndPropagationAreDisjoint(t *testing.T) {
	t.Parallel()

	placement := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}
	if !Unplaceable(placement) {
		t.Fatal("a placement refusal is not recognised as one")
	}
	if NotYetVisible(placement) {
		t.Error("a placement refusal reads as a propagation delay, so a create " +
			"the cluster refused would be waited out as if the object existed")
	}

	for _, absent := range []error{
		jetstream.ErrStreamNotFound,
		jetstream.ErrBucketNotFound,
		jetstream.ErrConsumerNotFound,
	} {
		if !NotYetVisible(absent) {
			t.Errorf("%v is not recognised as a propagation delay, so its "+
				"read-back gives up on the first 404", absent)
		}
		if Unplaceable(absent) {
			t.Errorf("%v reads as a placement refusal, so the gate before the "+
				"read-back would return it instead of waiting it out", absent)
		}
	}
}

// A PLACEMENT REFUSAL IS WAITED OUT, and the answer at the end names it.
//
// # Why this is one helper and not four loops
//
// Because three of the four creates had the loop and the fourth did not, and
// the fourth was a durable consumer — placed by the same metadata group, on
// the same stream, at the same moment of the same boot as the stream that had
// it. So the clustered budget bought the consumer creates nothing: the single
// condition the budget exists to wait out was the condition they returned on
// immediately, and a node could fail its boot on "no suitable peers" while the
// group it was asking was still forming.
func TestAPlacementRefusalIsWaitedOut(t *testing.T) {
	t.Parallel()

	placement := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}

	// IT CLEARS: the members arrive and the create succeeds. At [fast],
	// because each refusal waits a placement cadence out.
	calls, announced := 0, 0
	err := fast.Place(t.Context(), func(context.Context) error {
		calls++
		if calls < 3 {
			return placement
		}
		return nil
	}, func() { announced++ })
	if err != nil {
		t.Errorf("a create that succeeded on the third attempt reported %v", err)
	}
	if calls != 3 {
		t.Errorf("tried %d times, want 3", calls)
	}
	// ANNOUNCED ONCE, not per poll: the useful facts are that this
	// started and whether it ended.
	if announced != 1 {
		t.Errorf("said it was waiting %d times, want exactly one line", announced)
	}

	// ANYTHING ELSE IS TERMINAL AT ONCE. Waiting out a bad configuration
	// turns a mistake into a two-minute hang with the same message at the
	// end.
	calls = 0
	bad := errors.New("invalid consumer config")
	if err := fast.Place(t.Context(), func(context.Context) error {
		calls++
		return bad
	}, nil); !errors.Is(err, bad) {
		t.Errorf("a terminal create error came back as %v", err)
	}
	if calls != 1 {
		t.Errorf("a terminal error was retried %d times", calls)
	}

	// AND A BUDGET THAT RUNS OUT REPORTS THE REFUSAL, not its own
	// deadline: "no suitable peers" names the condition to go and look
	// at, and "deadline exceeded" names nothing.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = fast.Place(ctx, func(context.Context) error { return placement }, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an exhausted budget reported its own deadline (%v) rather "+
			"than the refusal that explains it", err)
	}
	if !errors.Is(err, placement) {
		t.Errorf("reported %v, want the placement refusal", err)
	}
}

// A CONSUMER STILL CLOSING IS WAITED OUT, then made. A create meeting a
// consumer of its name the broker is still deleting is answered "consumer does
// not exist"; read back as a peer's race, it asked after a consumer nobody was
// making for the whole [ReadBack], so a change feed reopening after its
// consumer was deleted stayed shut five seconds. It names no peer awaited, and
// once the budget runs out it is a refusal, not a read-back.
//
// Mutation: leave [ConsumerClosing] out of [Timing.Place]'s retry, and the
// create is tried once; out of [Refused], and a spent budget reads back.
func TestAConsumerStillClosingIsCreatedOnceItsDeleteEnds(t *testing.T) {
	t.Parallel()

	calls, announced := 0, 0
	err := fast.Place(t.Context(), func(context.Context) error {
		calls++
		if calls < 3 {
			return jetstream.ErrConsumerDoesNotExist
		}
		return nil
	}, func() { announced++ })
	if err != nil || calls != 3 {
		t.Errorf("a create made on its third attempt reported %v after %d attempts, want nil after 3",
			err, calls)
	}
	if announced != 0 {
		t.Errorf("said it was awaiting peers %d times for a consumer closing, want none", announced)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = fast.Place(ctx, func(context.Context) error { return jetstream.ErrConsumerDoesNotExist }, nil)
	if !errors.Is(err, jetstream.ErrConsumerDoesNotExist) || !Refused(err) {
		t.Errorf("a budget spent on a consumer still closing reported %v (refused %v), want the "+
			"broker's answer, refused with no read-back", err, Refused(err))
	}
}

// WHAT A DELETED CONSUMER LEFT IS NOT THE END OF ITS NAME: a create it fails, or one that
// took it over, is deleted again and made again, any other answer is the create's own, and
// a budget spent says what the disk said.
//
// Mutations: retry only one of the two; create again without the delete; answer the
// context's end.
func TestAConsumerIsMadeAgainOverWhatItsNameLeft(t *testing.T) {
	t.Parallel()

	failed := &jetstream.APIError{ErrorCode: jetstream.JSErrCodeConsumerCreate, Code: 500,
		Description: "rename o.dat.tmp o.dat: no such file or directory"}
	left := []error{failed, fmt.Errorf("%w: delivered through 4", ErrLeftover)}
	creates, deletes := 0, 0
	remove := func(context.Context) error { deletes++; return nil }
	err := fast.Remake(t.Context(), remove, func(context.Context) error {
		if creates++; creates <= len(left) {
			return left[creates-1]
		}
		return nil
	}, nil)
	if err != nil || creates != 3 || deletes != 2 {
		t.Errorf("Remake answered %v after %d create(s) and %d delete(s), want nil after 3 and 2",
			err, creates, deletes)
	}

	creates, deletes = 0, 0
	refused := &jetstream.APIError{ErrorCode: errCodeInvalidConfig, Code: 400}
	err = fast.Remake(t.Context(), remove, func(context.Context) error { creates++; return refused }, nil)
	if !errors.Is(err, refused) || creates != 1 || deletes != 0 {
		t.Errorf("a create refused for itself answered %v after %d create(s) and %d delete(s), want its "+
			"refusal after 1 and 0", err, creates, deletes)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err = fast.Remake(ctx, remove, func(context.Context) error { return failed }, nil); !errors.Is(err, failed) {
		t.Errorf("a budget spent on a broken disk answered %v, want the disk's own words", err)
	}
}

// SILENCE IS NOT AN ANSWER, and telling it from one is what stops a slow
// metadata group failing a boot.
//
// This is [internal/coord]'s three-valued rule at the broker: "it is there",
// "it is not there" and "nobody said" are three facts. Every provisioning path
// here used to read the last two as one, so a member whose existence probe
// went unanswered reported `ensure stream CREWLET_CONFIG: context deadline
// exceeded` and refused to start — on a cluster where nothing was wrong.
func TestSilenceIsNotAnAnswer(t *testing.T) {
	t.Parallel()

	for _, err := range []error{
		context.DeadlineExceeded,
		nats.ErrTimeout,
		nats.ErrNoResponders,
		// WRAPPED, because that is how it arrives: every caller adds
		// the object's name before anything sees it.
		fmt.Errorf("ensure stream CREWLET_CONFIG: %w", context.DeadlineExceeded),
		errors.Join(errors.New("open crewlet_channels"), nats.ErrNoResponders),
	} {
		if !Unanswered(context.Background(), err) {
			t.Errorf("%v was read as an answer: a broker that did not reply "+
				"has not said the object is absent", err)
		}
	}

	for _, err := range []error{
		nil,
		// A CANCELLED CONTEXT IS THE CALLER GIVING UP, not the broker
		// staying quiet. Falling through to a create on it would spend
		// a doomed round trip arguing with a decision already made.
		context.Canceled,
		fmt.Errorf("shutting down: %w", context.Canceled),
		// THESE ARE ANSWERS. "Not found" is the broker saying so, and a
		// placement refusal is it saying why it will not act.
		jetstream.ErrStreamNotFound,
		jetstream.ErrBucketNotFound,
		jetstream.ErrConsumerNotFound,
		&jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400,
			Description: "no suitable peers for placement"},
		errors.New("nats: authorization violation"),
	} {
		if Unanswered(context.Background(), err) {
			t.Errorf("%v was read as silence: it is an answer, and carrying on "+
				"to a create would turn it into a second round trip ending in "+
				"a worse message", err)
		}
	}
}

// THE THREE PREDICATES NAME THREE DIFFERENT FACTS, and no error is two of
// them.
//
// Each has its own remedy: [Unplaceable] is waited out by [Place] because more
// members may arrive, [NotYetVisible] is re-asked by [Settle] because the
// object exists and this member has not seen it yet, and [Unanswered] falls
// through to the create because nothing was learned at all. An error matching
// two would take whichever branch was written first, which is how a rule with
// three cases decays into one with two.
func TestTheProvisioningPredicatesAreDisjoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want [4]bool // Unplaceable, NotYetVisible, Unanswered, ConsumerClosing
	}{
		{"placement refusal", &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400},
			[4]bool{true, false, false, false}},
		// A STORAGE CLAUSE INSIDE THE SAME CODE IS STILL PLACEMENT —
		// see [TestAPlacementRefusalIsWaitedOutWhateverItsReason] for
		// why the prose does not reclassify it.
		{"placement refusal naming storage", &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400,
			Description: "no suitable peers for placement, insufficient storage"},
			[4]bool{true, false, false, false}},
		// AND A RESERVATION THE BROKER REFUSED IS NONE OF THE THREE: it
		// is terminal, and [OutOfCapacity] is the predicate for it.
		{"refused reservation", &jetstream.APIError{ErrorCode: errCodeOutOfStore, Code: 500,
			Description: "insufficient storage resources available"},
			[4]bool{false, false, false, false}},
		{"stream not found", jetstream.ErrStreamNotFound, [4]bool{false, true, false, false}},
		{"bucket not found", jetstream.ErrBucketNotFound, [4]bool{false, true, false, false}},
		{"consumer not found", jetstream.ErrConsumerNotFound, [4]bool{false, true, false, false}},
		{"deadline", context.DeadlineExceeded, [4]bool{false, false, true, false}},
		{"nats timeout", nats.ErrTimeout, [4]bool{false, false, true, false}},
		{"no responders", nats.ErrNoResponders, [4]bool{false, false, true, false}},
		// A CREATE MEETING A CONSUMER OF ITS NAME STILL CLOSING, which only
		// the create's own retry ends: no peer's create explains it.
		{"consumer closing", jetstream.ErrConsumerDoesNotExist, [4]bool{false, false, false, true}},
		{"a real refusal", errors.New("nats: authorization violation"),
			[4]bool{false, false, false, false}},
	} {
		got := [4]bool{Unplaceable(tc.err), NotYetVisible(tc.err), Unanswered(context.Background(), tc.err),
			ConsumerClosing(tc.err)}
		if got != tc.want {
			t.Errorf("%s: Unplaceable/NotYetVisible/Unanswered/ConsumerClosing = %v, want %v",
				tc.name, got, tc.want)
		}
	}
}

// A LOOKUP IS SIZED BY THE SERVER'S OWN HOLD WINDOW, not by the create it
// precedes: sharing one deadline let an unanswered lookup spend the whole
// clustered [Budget]. The anchor is nats-server's raft timing: an election
// runs to maxElectionTimeout, a group notices lost quorum after
// lostQuorumInterval and re-checks on lostQuorumCheckInterval. Past their sum
// the server has decided, so waiting longer will not answer.
//
// The constants are spelled here because a Go test cannot reach a vendored
// package's unexported ones; a change to them must be reflected here.
func TestALookupIsSizedByTheServersHoldWindow(t *testing.T) {
	t.Parallel()

	const (
		maxElectionTimeout      = 9 * time.Second
		lostQuorumInterval      = 10 * time.Second
		lostQuorumCheckInterval = 10 * time.Second
	)
	hold := maxElectionTimeout + lostQuorumInterval + lostQuorumCheckInterval

	if LookupBudget < hold {
		t.Errorf("a lookup gets %v, which is less than the %v the server may "+
			"hold a metadata request for — so a probe can be abandoned while "+
			"the thing that would have answered it is still running",
			LookupBudget, hold)
	}

	// AND IT IS SHORTER THAN A CREATE'S, which is the whole point: a read
	// that waits as long as a raft round trip is a read nobody sized.
	if LookupBudget >= Budget(true) {
		t.Errorf("a lookup gets %v and a clustered create %v — the lookup is "+
			"not cheaper, so splitting them bought nothing", LookupBudget, Budget(true))
	}

	// AND A WHOLE BRING-UP STILL OUTLASTS ONE OF EACH. A boot that could
	// not afford a slow lookup followed by its create would fail on the
	// first object that needed both.
	for _, clustered := range []bool{false, true} {
		if got := SequenceBudget(clustered); got <= LookupBudget+Budget(clustered) {
			t.Errorf("clustered=%v: the sequence gets %v, which is not more "+
				"than one lookup (%v) plus one create (%v)",
				clustered, got, LookupBudget, Budget(clustered))
		}
	}
}

// A REQUEST NOBODY ANSWERED IS SENT AGAIN, which is the only remedy that
// works when the reply does not exist.
//
// nats-server drops a routed metadata request outright in more than one place
// — a non-leader with no assignment returns without replying, and apiDispatch
// drains its whole queue at the request limit — so the caller is waiting on a
// reply nobody will send. Waiting longer was measured buying exactly nothing,
// at two minutes a time.
func TestAnUnansweredRequestIsAskedAgain(t *testing.T) {
	t.Parallel()

	var asks atomic.Int64
	// SILENT TWICE, then answered: the shape of a group that elects a
	// leader while the caller is asking. At [fast], because each silence
	// costs a term and a pause.
	err := fast.Ask(t.Context(), func(ctx context.Context) error {
		if asks.Add(1) <= 2 {
			<-ctx.Done() // the reply never comes; the term expires
			return ctx.Err()
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("Ask returned %v, want the answer the third request got", err)
	}
	if got := asks.Load(); got != 3 {
		t.Errorf("the request was sent %d times, want 3 — a request that was "+
			"destroyed has to be re-issued, not waited on", got)
	}
}

// A READ ANSWERED LATE IS TAKEN, NOT THROWN AWAY — by a read and by a
// read-back alike, which ask the one way.
//
// The server queues a read for a pool of workers and answers it when one takes
// it, so behind a backlog it answers late rather than never. Every request
// here is answered half a term after its term ends: thrown away at its term,
// each one was abandoned before its answer came, every re-ask joined the same
// queue a term behind it, and the read failed at its caller's deadline over a
// leader that answered everything it was asked. Kept outstanding, the first
// request's answer is taken while the second waits — and every request has
// ended by the time the call returns, so none outlives it.
func TestALateReadIsTakenRatherThanAbandoned(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]func(context.Context, func(context.Context) (int64, error)) (int64, error){
		"a read": func(ctx context.Context, one func(context.Context) (int64, error)) (int64, error) {
			return ReadWith(ctx, fast, one, nil)
		},
		"a read-back": func(ctx context.Context, one func(context.Context) (int64, error)) (int64, error) {
			return SettleWith(ctx, fast, one)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			late := fast.ReadTerm + fast.ReadTerm/2
			// TEN REQUESTS' WORTH OF DEADLINE, the read-back's own window
			// inside it: an abandoned request reaches the end of neither
			// with an answer.
			ctx, cancel := context.WithTimeout(t.Context(), 10*(fast.ReadTerm+fast.ReAsk))
			defer cancel()
			var asks, outstanding atomic.Int64
			got, err := ask(ctx, func(ctx context.Context) (int64, error) {
				n := asks.Add(1)
				outstanding.Add(1)
				defer outstanding.Add(-1)
				select {
				case <-time.After(late):
					return n, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			})
			if err != nil {
				t.Fatalf("a read answered %v late, after its %v term, failed: %v", late,
					fast.ReadTerm, err)
			}
			if got != 1 {
				t.Errorf("the answer taken was request %d's, want the first's — the one "+
					"presumed lost at its term and answered after it", got)
			}
			if n := outstanding.Load(); n != 0 {
				t.Errorf("%d request(s) still running after the call returned", n)
			}
		})
	}
}

// A DROPPED READ IS ASKED AGAIN AT THE READ TERM, never at a write's.
//
// The server answers a read when it processes it or never, so a read held for
// the term that spans a write's election waits on a reply that does not exist
// — measured costing a fleet's boot sixteen idle seconds on one stream lookup.
// The write term here is an hour: a Read that waited it would sit until the
// case's own deadline and report that instead of the third request's answer.
func TestADroppedReadIsAskedAgainAtTheReadTerm(t *testing.T) {
	t.Parallel()

	tm := fast
	tm.AskTerm = time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var asks atomic.Int64
	err := read(ctx, tm, func(ctx context.Context) error {
		if asks.Add(1) <= 2 {
			<-ctx.Done() // dropped on arrival; nothing will ever answer it
			return ctx.Err()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Read returned %v after %d request(s), want the answer the third "+
			"got — a dropped read waited out a write's term rather than its own",
			err, asks.Load())
	}
	if got := asks.Load(); got != 3 {
		t.Errorf("the read was sent %d times, want 3", got)
	}
}

// A READ NOBODY EVER ANSWERS ENDS AT THE LOOKUP CEILING, whatever its caller
// set: none at all, or a deadline longer than the ceiling.
//
// Past the ceiling the server answers a read in any state its group is in, so
// silence there is a broker this side cannot reach, and asking on finds out
// nothing. With no ceiling of its own a read for a caller with no deadline —
// the trim tick, on its node's lifetime, whose loop also evaluates the node's
// alarms — was asked for ever. The ceiling's ending is silence: the caller's
// own context is alive, so [Unanswered] reads it as a read nobody answered.
func TestAReadNobodyAnswersEndsAtTheLookupCeiling(t *testing.T) {
	t.Parallel()
	for name, caller := range map[string]func(context.Context) (context.Context, context.CancelFunc){
		"with no deadline": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithCancel(ctx)
		},
		"with a deadline past the ceiling": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, time.Hour)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := caller(t.Context())
			defer cancel()
			var asks atomic.Int64
			done := make(chan error, 1)
			start := time.Now()
			go func() {
				done <- read(ctx, fast, func(ctx context.Context) error {
					asks.Add(1)
					<-ctx.Done() // nobody answers, ever
					return ctx.Err()
				})
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * fast.Lookup):
				cancel()
				<-done
				t.Fatalf("a read nobody answers was still being asked %v later, "+
					"ten times its %v ceiling (%d requests)", 10*fast.Lookup,
					fast.Lookup, asks.Load())
			}
			if took := time.Since(start); took < fast.Lookup {
				t.Errorf("the read gave up after %v, before its %v ceiling", took, fast.Lookup)
			}
			if !Unanswered(ctx, err) {
				t.Errorf("the ceiling ended the read with %v, which the caller "+
					"whose context is still alive cannot read as silence", err)
			}
			if n := asks.Load(); n < 2 {
				t.Errorf("the read was asked %d time(s) before its ceiling, want it "+
					"asked again while nobody answered", n)
			}
		})
	}
}

// A READ THAT WAS ONE REQUEST KEEPS THAT REQUEST'S BOUND for a caller with no
// deadline — asked again inside it — and nothing else: a caller's own
// deadline is its bound, and the lookup ceiling ends every read whichever is
// longer.
//
// A caller with no deadline of a read that was one request was sized against
// the client's own default for it — a pod's startup window counts each such
// read at five seconds — so hedging the read must not stretch it to the
// ceiling. IN A SYNCTEST BUBBLE, so each end and each request is exact: the
// cadence is a request every term and re-ask (240 ms at the cases' timing),
// and a read held to the ceiling instead ends twenty times later.
func TestAReadThatWasOneRequestKeepsItsBound(t *testing.T) {
	t.Parallel()
	const bound = 500 * time.Millisecond
	wide := fast
	wide.Lookup = 20 * bound
	for _, c := range []struct {
		name string
		tm   Timing
		// deadline is the caller's own, none where zero.
		deadline, bound time.Duration
		// ends is when the read ends, asks how many requests it sent by
		// then, and silent whether its ending is silence to its caller
		// rather than the caller's own deadline.
		ends   time.Duration
		asks   int64
		silent bool
	}{
		{"with no deadline, at the bound", wide, 0, bound, bound, 3, true},
		{"with a deadline past the bound, at the deadline", wide, 3 * bound, bound, 3 * bound, 7, false},
		{"with a bound past the ceiling, at the ceiling", fast, 0, 20 * fast.Lookup, fast.Lookup, 5, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if c.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, c.deadline)
					defer cancel()
				}
				var asks atomic.Int64
				start := time.Now()
				_, err := ReadBoundedWith(ctx, c.tm, c.bound, func(ctx context.Context) (struct{}, error) {
					asks.Add(1)
					<-ctx.Done() // nobody answers, ever
					return struct{}{}, ctx.Err()
				}, nil)
				if took := time.Since(start); took != c.ends {
					t.Errorf("the read ended after %v, want %v", took, c.ends)
				}
				if got := Unanswered(ctx, err); got != c.silent {
					t.Errorf("the read ended with %v, which its caller reads as silence: %v, "+
						"want %v", err, got, c.silent)
				}
				if n := asks.Load(); n != c.asks {
					t.Errorf("the read was asked %d time(s), want %d: one every %v until it "+
						"ended", n, c.asks, c.tm.ReadTerm+c.tm.ReAsk)
				}
			})
		})
	}
}

// A BOUND OF ZERO IS REFUSED, NAMED, before anything is asked: it is a deadline
// already past, which no caller chose — a read handed it would report the
// broker's silence for a question it never sent.
func TestAReadBoundOfZeroIsRefused(t *testing.T) {
	t.Parallel()
	asked := false
	_, err := ReadBoundedWith(t.Context(), fast, 0, func(context.Context) (struct{}, error) {
		asked = true
		return struct{}{}, nil
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "DefaultTimeout") {
		t.Errorf("a bound of zero returned %v, want a refusal naming the client's DefaultTimeout", err)
	}
	if asked {
		t.Error("a read with a bound of zero was asked")
	}
}

// lagging is a context whose deadline has passed while its Done is still open:
// what every context with a deadline is from that instant until the runtime
// runs the timer that ends it, which a stalled process does late.
type lagging struct {
	context.Context
	deadline time.Time
}

func (c lagging) Deadline() (time.Time, bool) { return c.deadline, true }

// lateBy is a context of parent's whose deadline falls deadline from now and
// which ends lag after it ([lagging]).
func lateBy(parent context.Context, deadline, lag time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, deadline+lag)
	return lagging{Context: ctx, deadline: time.Now().Add(deadline)}, cancel
}

// NOTHING IS ASKED AGAIN ONCE ITS DEADLINE HAS PASSED, though its context
// cannot say so yet: not by a read's hedge, a write's re-ask, a placement's
// retry, nor a read-back's next question.
//
// A loop took ctx.Done for the only word on the deadline, but the runtime
// closes it only when it runs the deadline's timer, late on a stalled process
// ([overdue]); the loop then asked past its caller's deadline. Each case's
// context is [lagging], its deadline midway through the pause before the
// request that must not go out and its ending after that request comes due,
// IN A SYNCTEST BUBBLE so all fall exactly there. A request due AT the
// deadline is not sent either. The loop ends when its context does, returning
// what it returns then, with the context's error set beside it.
func TestNothingIsAskedAgainOnceItsDeadlineHasPassed(t *testing.T) {
	t.Parallel()
	placement := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}
	cadence := fast.ReadTerm + fast.ReAsk
	reading := func(ctx context.Context, one func(context.Context) error) error {
		return read(ctx, fast, one)
	}
	heardNothing := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for _, c := range []struct {
		name string
		// due is when the request that must not go out comes due,
		// deadline when the caller's deadline falls — inside the pause
		// before it, or at it — and ends when the context ends, after
		// both.
		due, deadline, ends time.Duration
		// loop asks one on ctx at [fast], and answer is what each request
		// it sends is told.
		loop   func(ctx context.Context, one func(context.Context) error) error
		answer func(ctx context.Context) error
		// sent is how many requests go out, every one before the
		// deadline, and want what the loop returns once ctx ends.
		sent int64
		want error
	}{
		{"a read's hedge, its deadline midway through the pause",
			2 * cadence, 2*cadence - fast.ReAsk/2, 2*cadence + fast.ReAsk/2,
			reading, heardNothing, 2, context.DeadlineExceeded},
		{"a read's hedge, its deadline at the re-ask",
			2 * cadence, 2 * cadence, 2*cadence + fast.ReAsk/2,
			reading, heardNothing, 2, context.DeadlineExceeded},
		{"a write's re-ask, after a silence at once",
			fast.ReAsk, fast.ReAsk / 2, fast.ReAsk * 3 / 2,
			func(ctx context.Context, one func(context.Context) error) error {
				return fast.Ask(ctx, one, nil)
			},
			func(context.Context) error { return nats.ErrNoResponders },
			1, nats.ErrNoResponders},
		{"a placement's retry, after a refusal",
			fast.PlacementRetry, fast.PlacementRetry / 2, fast.PlacementRetry * 3 / 2,
			func(ctx context.Context, one func(context.Context) error) error {
				return fast.Place(ctx, one, nil)
			},
			func(context.Context) error { return placement },
			1, placement},
		{"a read-back's next question, after a not-found",
			fast.PlacementRetry, fast.PlacementRetry / 2, fast.PlacementRetry * 3 / 2,
			func(ctx context.Context, one func(context.Context) error) error {
				return settle(ctx, fast, one)
			},
			func(context.Context) error { return jetstream.ErrStreamNotFound },
			1, jetstream.ErrStreamNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := lateBy(t.Context(), c.deadline, c.ends-c.deadline)
				defer cancel()
				var sent atomic.Int64
				start := time.Now()
				err := c.loop(ctx, func(ctx context.Context) error {
					if err := ctx.Err(); err != nil {
						return err // nats.go sends nothing on a context that has ended
					}
					sent.Add(1)
					return c.answer(ctx)
				})
				if n := sent.Load(); n != c.sent {
					t.Errorf("%d requests went out, want %d: the one due at %v, with the deadline "+
						"at %v that its context could not yet report, was sent", n, c.sent, c.due,
						c.deadline)
				}
				if !errors.Is(err, c.want) {
					t.Errorf("the loop returned %v, want %v: what it returns when its context ends",
						err, c.want)
				}
				if took := time.Since(start); took != c.ends || ctx.Err() == nil {
					t.Errorf("the loop returned after %v with its context's error %v, want at "+
						"%v, the context's ending, with that ending set beside what it "+
						"returned", took, ctx.Err(), c.ends)
				}
			})
		})
	}
}

// AND A WRITE IS NOT CUT AT IT, because a write's reply is HELD: the server
// answers a create once the object it made has a leader, an election after the
// request arrived. Cut at the read term, every accepted create would be
// abandoned just before its answer and asked again into the same wait.
func TestAHeldWriteIsNotCutAtTheReadTerm(t *testing.T) {
	t.Parallel()

	tm := fast
	tm.ReadTerm, tm.AskTerm = 10*time.Millisecond, 5*time.Second
	// Bounded, because a loop cutting every request short re-asks for as
	// long as its context allows, and the case should say so rather than
	// hang.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	var asks atomic.Int64
	err := tm.Ask(ctx, func(ctx context.Context) error {
		asks.Add(1)
		select {
		case <-time.After(100 * time.Millisecond): // the leader answers
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, nil)
	if err != nil {
		t.Fatalf("Ask returned %v, want the held reply", err)
	}
	if got := asks.Load(); got != 1 {
		t.Errorf("the write was sent %d times, want 1 — its first request was "+
			"abandoned at the read term while its reply was still coming", got)
	}
}

// A READ IS GIVEN FAR LESS THAN A WRITE, on both topologies, at the production
// numbers: a dropped read costs one read term and a pause, and that has to be
// well short of the term a write waits for its held reply, or the split bought
// nothing. And the production read term is the one the readiness wait and every
// read-back share, so the number is pinned here once.
func TestAReadIsGivenFarLessThanAWrite(t *testing.T) {
	t.Parallel()

	if ReadTerm != time.Second {
		t.Errorf("ReadTerm is %v, want the server's one-second hbInterval it is "+
			"anchored to", ReadTerm)
	}
	for _, clustered := range []bool{false, true} {
		tm := Clustered(clustered).Timing()
		if dropped := tm.ReadTerm + tm.ReAsk; dropped*4 > tm.AskTerm {
			t.Errorf("clustered=%v: a dropped read costs %v against a write's %v "+
				"term — not even a quarter of it", clustered, dropped, tm.AskTerm)
		}
		if tm.Lookup < 10*(tm.ReadTerm+tm.ReAsk) {
			t.Errorf("clustered=%v: a %v lookup ceiling re-asks a dropped read "+
				"fewer than ten times", clustered, tm.Lookup)
		}
	}
}

// AND ANY ANSWER ENDS IT, including one the caller will not like.
//
// [Unanswered] is the only condition re-asked. An auth failure, a bad subject
// or a placement refusal is the broker having spoken, and re-sending it would
// turn a configuration mistake into a loop — and would hide the refusal
// [Place] exists to wait out.
func TestAnAnsweredRequestIsNotAskedAgain(t *testing.T) {
	t.Parallel()

	for _, answer := range []error{
		nil,
		jetstream.ErrStreamNotFound,
		errors.New("nats: authorization violation"),
		&jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400},
	} {
		var asks atomic.Int64
		got := Ask(t.Context(), time.Minute, func(context.Context) error {
			asks.Add(1)
			return answer
		}, nil)
		if !errors.Is(got, answer) {
			t.Errorf("Ask returned %v, want the answer %v", got, answer)
		}
		if n := asks.Load(); n != 1 {
			t.Errorf("answer %v was asked %d times, want 1", answer, n)
		}
	}
}

// A CALLER'S OWN DEADLINE ENDS IT TOO, rather than being read as silence.
//
// The two deadlines produce the identical error value and mean opposite
// things: a term this package set means the request is gone and the next will
// be answered; the caller's means nobody is waiting for the answer any more.
// Re-asking on the second spends requests on a context that is already done.
func TestAskStopsWhenTheCallersOwnDeadlineExpires(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()

	var asks atomic.Int64
	start := time.Now()
	err := Ask(ctx, time.Hour, func(ctx context.Context) error {
		asks.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Ask returned %v, want the deadline that actually expired", err)
	}
	// ONE REQUEST. The term is an hour, so the only thing that can have
	// ended the attempt is the caller's own ceiling — and that must not
	// look like a destroyed request.
	if got := asks.Load(); got != 1 {
		t.Errorf("the request was sent %d times after the caller's deadline "+
			"expired, want 1", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Ask took %v to notice the caller's deadline", elapsed)
	}
}

// A WRITE WHOSE CALLER SET NO DEADLINE STOPS AT THE BUDGET: asked again while
// unanswered, it would otherwise ask a broker that never answers for good
// (#2482). Never answered here, it returns the silence once the budget ends.
//
// Mutation: ask without the budget's ceiling, and it never returns.
func TestAWriteWithNoDeadlineStopsAtTheBudget(t *testing.T) {
	t.Parallel()
	tm := fast
	tm.Budget = 10 * tm.AskTerm
	var asks atomic.Int64
	done := make(chan error, 1)
	go func() {
		done <- tm.Write(context.WithoutCancel(t.Context()), func(ctx context.Context) error {
			asks.Add(1)
			<-ctx.Done()
			return nats.ErrTimeout
		}, nil)
	}()
	select {
	case err := <-done:
		if !Unanswered(t.Context(), err) {
			t.Fatalf("the write returned %v, want the silence it met", err)
		}
	case <-time.After(fast.Budget): //fixedwait:liveness
		t.Fatalf("the write was still asking %v after its budget of %v", fast.Budget, tm.Budget)
	}
	if asks.Load() < 1 {
		t.Fatal("the write never asked")
	}
}

// AND A CREATE THE BROKER NEVER ANSWERED IS RE-ISSUED THROUGH [Place].
//
// This is the path the end-to-end failure actually died on: the create sat on
// one call for the whole clustered budget, so the placement refusal this loop
// waits for never arrived to be waited for. Routing it through [Ask] is what
// makes the budget buy attempts instead of one long silence.
func TestAPlacementLoopReissuesADestroyedCreate(t *testing.T) {
	t.Parallel()

	// THE OUTER CONTEXT IS BOUNDED TOO, so a Place that stopped giving each
	// attempt its own term fails here in seconds rather than hanging until
	// the package timeout — a mutation that hangs is one nobody diagnoses.
	//
	// Five seconds against a run that costs about a quarter of one at
	// [fast]: one destroyed attempt (its term), a ReAsk pause, a refusal, a
	// PlacementRetry pause, then the answer. The margin is a loaded
	// runner's; an attempt with no term of its own outlives all of it.
	outer, cancelOuter := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelOuter()

	var creates atomic.Int64
	err := fast.Place(outer, func(ctx context.Context) error {
		switch creates.Add(1) {
		case 1: // destroyed: no reply at all
			<-ctx.Done()
			return ctx.Err()
		case 2: // answered, and refusing: the condition Place waits out
			return &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}
		default:
			return nil
		}
	}, nil)
	if err != nil {
		t.Fatalf("Place returned %v, want the create that finally landed", err)
	}
	if got := creates.Load(); got != 3 {
		t.Errorf("the create was attempted %d times, want 3 — one destroyed, "+
			"one refused, one answered", got)
	}
}

// THE SAME ERROR VALUE FROM TWO DEADLINES MEANS OPPOSITE THINGS, and only the
// parent can tell them apart.
//
// [context.DeadlineExceeded] from a term this package set means the request
// was destroyed and the next one will be answered. The identical value from
// the CALLER's own deadline (the boot's sequence ceiling, an operator's
// Ctrl-C) means nobody is waiting any more; reading it as the first sends a
// doomed request and reports its result instead of the expired ceiling.
//
// [Ask]'s own cases cannot guard this: its select on ctx.Done() ends the loop
// either way, so the predicate is exercised directly.
func TestUnansweredTellsThisPackagesDeadlineFromTheCallers(t *testing.T) {
	t.Parallel()

	// A LIVE PARENT: our own term expired, so the request is gone and the
	// next one is worth sending.
	if !Unanswered(t.Context(), context.DeadlineExceeded) {
		t.Error("a deadline under a live caller was not read as a destroyed " +
			"request — this is the whole condition the re-ask exists for")
	}

	// AN EXPIRED PARENT: the caller's ceiling is what ran out. There is
	// nobody to answer to any more.
	spent, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if Unanswered(spent, context.DeadlineExceeded) {
		t.Error("a deadline under a caller whose own deadline had passed was " +
			"read as a destroyed request: falling through on that spends a " +
			"second doomed round trip on a context that is already done")
	}

	// AND nats.go's OWN TWO ARE UNCONDITIONAL, because neither can be
	// produced by a caller's deadline — the parent has nothing to say.
	for _, err := range []error{nats.ErrTimeout, nats.ErrNoResponders} {
		if !Unanswered(spent, err) {
			t.Errorf("%v under an expired caller was not read as silence: it "+
				"is the broker's own report of no reply, not a deadline", err)
		}
	}
}

// A READ-BACK NOBODY ANSWERED IS ASKED AGAIN, and it is asked at the cadence a
// destroyed request gets rather than the one a refusal the server ANSWERED
// gets.
//
// [Settle] serves two conditions now. A not-found is an ANSWER and clears on
// this member's next metadata update, which is worth polling four times a
// second. A request nobody replied to was DESTROYED, and what has to change is
// which member holds the group — [ReAsk] is that interval, and the two must not
// share one cadence: `nats.ErrNoResponders` comes back in microseconds, so at
// the placement cadence a broker whose JetStream is not serving yet is asked
// four times a second, for each of the objects a boot provisions, which is the
// load ReAsk exists to remove.
func TestAnUnansweredReadBackIsReAskedAtItsOwnCadence(t *testing.T) {
	t.Parallel()

	// A REPLY THAT NEVER CAME, then the object. The answer is the later
	// one: silence is not "absent". At [fast] throughout, whose cadences
	// are forty times apart where production's are four — see it for why
	// that margin is what keeps the half below biting on a loaded runner.
	calls := 0
	err := settle(t.Context(), fast, func(context.Context) error {
		calls++
		if calls < 3 {
			return nats.ErrNoResponders
		}
		return nil
	})
	if err != nil {
		t.Errorf("an object found after two unanswered asks reported %v", err)
	}
	if calls != 3 {
		t.Errorf("asked %d times, want 3", calls)
	}

	// AND THE GAP IS ReAsk, NOT PlacementRetry. Two unanswered asks that
	// each return at once must still be at least one ReAsk apart: measured
	// against the elapsed time rather than the field, so swapping the
	// cadence back is what turns this red.
	calls = 0
	start := time.Now()
	_ = settle(t.Context(), fast, func(context.Context) error {
		calls++
		if calls < 2 {
			return nats.ErrNoResponders
		}
		return nil
	})
	if waited := time.Since(start); waited < fast.ReAsk {
		t.Errorf("an unanswered ask was re-issued after %v, inside the %v a "+
			"destroyed request gets; the placement cadence is for a refusal "+
			"the server answered", waited, fast.ReAsk)
	}
}

// AND WHEN NOBODY EVER ANSWERS, THE CALLER IS TOLD THAT rather than handed
// this function's own patience.
//
// The last ask is the one the window interrupts, so it comes back as a bare
// [context.DeadlineExceeded] — which is what [Settle] promises never to
// return, and the undiagnosable shape [LookupBudget] records having produced.
// What the object last said is the honest answer, and when it never said
// anything, the silence is.
func TestAReadBackNobodyEverAnsweredNamesTheSilence(t *testing.T) {
	t.Parallel()

	// EVERY ASK UNANSWERED, and the LAST one cut off mid-flight by the
	// window rather than returning: that attempt comes back as the
	// window's own deadline, which is not an answer and must not be
	// reported as one.
	// ATOMIC, for the reason the window case above gives.
	var calls atomic.Int64
	err := settle(t.Context(), fast, func(ctx context.Context) error {
		if calls.Add(1) <= 2 {
			return nats.ErrNoResponders
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a read-back nobody ever answered reported %v, want the "+
			"no-responders that says the broker is not serving yet", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the caller was handed this function's own deadline: %v", err)
	}

	// A NOT-FOUND STILL OUTRANKS IT: the object DID answer once, and what
	// it said names it.
	err = settle(t.Context(), fast, func(ctx context.Context) error {
		return jetstream.ErrStreamNotFound
	})
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("an absent object reported %v, want its own not-found", err)
	}
}

// A CEILING THAT DOES NOT FIT IS TERMINAL AND IS NOT A CLUSTER STILL FORMING.
//
// Both are create refusals from the same call, and waiting answers only one: a
// forming cluster gains members, a storage limit gains nothing. Confusing them
// costs the whole provisioning budget, and a read-back after it appends a
// not-found for an object nobody made, naming `CREWLET_PAGES_LOG` for a limit
// the other logs had already spent.
//
// BOTH CODES, because which one a broker answers with is decided by where its
// streams live, not by what went wrong; naming one certifies half the rule.
func TestACeilingThatDoesNotFitIsTerminal(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]*jetstream.APIError{
		"a file-backed broker": {
			ErrorCode: errCodeOutOfStore, Code: 500,
			Description: "insufficient storage resources available",
		},
		"a memory-backed broker": {
			ErrorCode: errCodeOutOfMemory, Code: 500,
			Description: "insufficient memory resources available",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !OutOfCapacity(refusal) {
				t.Fatal("the refusal is not recognised, so a limit that will " +
					"never change is waited out for the whole provisioning " +
					"budget and then reported as a cluster that never formed")
			}
			// WRAPPED, because that is how it arrives: the caller adds
			// the stream or bucket name before anything sees it.
			if !OutOfCapacity(errors.Join(
				errors.New("ensure stream CREWLET_PAGES_LOG"), refusal)) {
				t.Fatal("a wrapped refusal is not recognised")
			}
			if Unplaceable(refusal) {
				t.Fatal("it was also read as a cluster still forming; the two " +
					"predicates are disjoint and no caller orders them")
			}
		})
	}
}

// A SERVER IN NO CLUSTER NEVER KEEPS A SECOND COPY, so its refusal is no cluster still forming, which would be waited out.
func TestAServerInNoClusterIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	refusal := errors.Join(errors.New("create stream CREWLET_PAGES_LOG"), &jetstream.APIError{ErrorCode: 10074, Code: 500,
		Description: "replicas > 1 not supported in non-clustered mode"})
	if !Unclustered(refusal) || Unplaceable(refusal) {
		t.Errorf("of the broker's refusal of a second copy: unclustered %t, still forming %t, want the first alone", Unclustered(refusal), Unplaceable(refusal))
	}
	if forming := (&jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400}); Unclustered(forming) || Unclustered(nil) {
		t.Error("a cluster still forming, or no refusal at all, is taken for a server in none")
	}
}

// AND A PLACEMENT REFUSAL IS NOT, WHATEVER REASON IT CARRIES.
//
// [errCodeNoPeers] is one code over every reason the metadata leader's peer
// selection accumulated, flattened into prose across the peers the group HAS
// (never a member that has not joined, which is what makes a bring-up's
// storage-only verdict one peer speaking for the rest) — and the
// room it weighed is another member's disk, which this node cannot read. So a
// storage clause there is not this node's ceiling refused: an offline peer may
// still arrive, a member whose tags do not match may still be starting, and a
// terminal message could only quote a budget that is not the one that refused.
// The unknown direction is the one that matters — a new upstream reason read
// as terminal would fail a boot that used to succeed on the retry.
func TestAPlacementRefusalIsWaitedOutWhateverItsReason(t *testing.T) {
	t.Parallel()
	for name, description := range map[string]string{
		"nothing but the prefix":  "no suitable peers for placement",
		"a peer with no room":     "no suitable peers for placement, insufficient storage",
		"a peer that may return":  "no suitable peers for placement, peer offline, insufficient storage",
		"tags that may be fixed":  "no suitable peers for placement, insufficient storage, tags not matched ['eu']",
		"a reason nobody has met": "no suitable peers for placement, some future reason",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refusal := &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400,
				Description: description}
			if OutOfCapacity(refusal) {
				t.Errorf("%q was declared terminal, so a condition that clears "+
					"by waiting fails the boot instead", description)
			}
			if !Unplaceable(refusal) {
				t.Errorf("%q is no longer waited out", description)
			}
		})
	}
	// A CONSUMER'S HAS A CODE OF ITS OWN, and words that sound like a limit.
	consumer := &jetstream.APIError{ErrorCode: errCodeNoConsumerPeers, Code: 503, Description: "insufficient resources"}
	if !Unplaceable(consumer) || OutOfCapacity(consumer) {
		t.Errorf("a consumer that has no server yet is waited out: %t, and a ceiling refused: %t",
			Unplaceable(consumer), OutOfCapacity(consumer))
	}
}

// AND NEITHER PREDICATE FIRES ON AN ERROR THAT IS NOT THE BROKER'S ANSWER.
func TestNeitherRefusalPredicateFiresOnAnOrdinaryError(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		errors.New("insufficient storage resources available"),
		context.DeadlineExceeded,
		nats.ErrNoResponders,
	} {
		if OutOfCapacity(err) {
			t.Errorf("%v was read as a ceiling the broker refused", err)
		}
		if Unplaceable(err) {
			t.Errorf("%v was read as a cluster still forming", err)
		}
	}
}

// A CREATE REFUSED FOR HAVING NO APPLICABLE LIMIT IS ITS OWN FACT.
//
// Unclassified, 10120 fell through to the read-back kept for a peer that won
// the race, spending [ReadBack] on an object the broker refused to make and
// appending `(and it is not there: stream not found)` to the real cause.
//
// It is not a third arm of OutOfCapacity because the remedy differs: that one
// means the ceiling does not fit a limit that exists, and names it and
// `stream.store_max_bytes`. Here the account is tiered with no limit for this
// node's replica class, so the lever is `stream.replicas` or the tier
// declarations; folded in, the refusal would offer a field that changes
// nothing.
func TestACreateWithNoApplicableLimitIsClassifiedOnItsOwn(t *testing.T) {
	t.Parallel()
	refusal := &jetstream.APIError{ErrorCode: errCodeNoLimits, Code: 400,
		Description: "no JetStream default or applicable tiered limit present"}

	if !NoApplicableLimit(refusal) {
		t.Fatal("the refusal is not recognised, so it reaches a caller's " +
			"read-back and is reported as an object that is not there")
	}
	// WRAPPED, because that is how it arrives: the caller adds the object's
	// name before anything sees it.
	if !NoApplicableLimit(errors.Join(
		errors.New("ensure stream CREWLET_PAGES_LOG"), refusal)) {
		t.Fatal("a wrapped refusal is not recognised")
	}

	// DISJOINT FROM EVERY OTHER ANSWER THIS PATH CLASSIFIES. Each has its
	// own remedy, and an error matching two takes whichever branch was
	// written first.
	for name, matched := range map[string]bool{
		"OutOfCapacity": OutOfCapacity(refusal),
		"Unplaceable":   Unplaceable(refusal),
		"NotYetVisible": NotYetVisible(refusal),
		"Unanswered":    Unanswered(context.Background(), refusal),
	} {
		if matched {
			t.Errorf("the refusal is also %s, so it is answered with that "+
				"condition's remedy — and a limit table is not freed by "+
				"waiting, not fitted into by a smaller ceiling, and not "+
				"about to become visible", name)
		}
	}

	// AND NOTHING ELSE IS IT.
	for _, err := range []error{
		nil,
		errors.New("connection refused"),
		&jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400,
			Description: "no suitable peers for placement, insufficient storage"},
		&jetstream.APIError{ErrorCode: errCodeOutOfStore, Code: 500,
			Description: "insufficient storage resources available"},
		&jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamNotFound, Code: 404},
	} {
		if NoApplicableLimit(err) {
			t.Errorf("%v was read as an account with no applicable limit, "+
				"which sends an operator to `stream.replicas` over something "+
				"else entirely", err)
		}
	}
}

// AND THE CLAUSE NAMES THE CLASS AND THE TWO LEVERS, AND NOT THE ONE THAT WOULD
// BE WRONG.
//
// The broker's own words are `no JetStream default or applicable tiered limit
// present`: no class, no field, and nothing to do about it. What an operator
// needs is which replica class was asked for — the account's limits are
// per-class and this node's number is `stream.replicas` — and that the two
// things that move are that field and the account's declarations. What they
// must NOT be offered is `stream.store_max_bytes`, which bounds an embedded
// broker and is read by nobody on the topology this refusal comes from.
func TestTheNoApplicableLimitClauseNamesTheClassAndNotTheCapacityLever(t *testing.T) {
	t.Parallel()
	got := NoApplicableLimitDetail(3)
	for _, needle := range []string{"R3", "stream.replicas", "TIERED"} {
		if !strings.Contains(got, needle) {
			t.Errorf("the clause does not mention %q:\n%s", needle, got)
		}
	}
	if strings.Contains(got, "store_max_bytes") {
		t.Errorf("the clause offers the capacity lever, which bounds an "+
			"embedded broker and is read by nobody on the external cluster "+
			"this refusal comes from:\n%s", got)
	}
	// A ZERO IS ONE REPLICA, the way the server reads it when it picks the
	// tier (server/jetstream.go, tierName) — so the class named here is the
	// class the refusal was decided against.
	if zero := NoApplicableLimitDetail(0); !strings.Contains(zero, "R1") {
		t.Errorf("an unset replica count named a class the server never "+
			"looks up:\n%s", zero)
	}
}

// A CONSUMER THAT THE BROKER REFUSED SAYS WHAT SOMEBODY CAN DO ABOUT IT, and
// for which stream: the broker's own words name neither. No other error gets
// any of these.
//
// Mutations: say nothing where a stream has too few servers, or leave out their own limit; say it of a
// stream that can be placed nowhere.
func TestAConsumersRefusalSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for code, wants := range map[jetstream.ErrorCode][]string{
		errCodeMaxConsumers:    {"limits { default_max_consumers: -1 }"},
		errCodeNoConsumerPeers: {"start the broker's servers that are away, or add one", "limits { max_ha_assets }"},
	} {
		said := ConsumerRefusal("ORDERS", fmt.Errorf("create it: %w", &jetstream.APIError{ErrorCode: code}))
		for _, want := range append(wants, " — ORDERS ") {
			if !strings.Contains(said, want) {
				t.Errorf("refused with %d it says %q, want %q", code, said, want)
			}
		}
	}
	for name, err := range map[string]error{
		"a stream placed nowhere": &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400},
		"nobody answered":         context.DeadlineExceeded,
		"none":                    nil,
	} {
		if said := ConsumerRefusal("ORDERS", err); said != "" {
			t.Errorf("%s: it says %q, want nothing", name, said)
		}
	}
}

// A CREATE THE BROKER REFUSED ON THE REQUEST ALONE IS NOT READ BACK, and one a
// peer's race can explain still is.
//
// The two lists are the two halves of the risk [Refused] weighs: a refusal
// missed spends [ReadBack] on an object nobody made; a race's shape taken
// turns a peer that won into a node that refuses to boot. The second matters
// most: every answer a create can return while a peer makes the same object,
// the generic consumer-create failure included.
//
// The codes are this package's spelling; that they are the pinned server's is
// held by internal/queue/jetstream's
// TestTheRefusalsNotReadBackAreThePinnedServersCodes.
func TestOnlyARefusalNoRaceCanProduceSkipsTheReadBack(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"no suitable peers":       &jetstream.APIError{ErrorCode: errCodeNoPeers, Code: 400},
		"none for a consumer":     &jetstream.APIError{ErrorCode: errCodeNoConsumerPeers, Code: 503},
		"no room in the file":     &jetstream.APIError{ErrorCode: errCodeOutOfStore, Code: 500},
		"no room in memory":       &jetstream.APIError{ErrorCode: errCodeOutOfMemory, Code: 500},
		"no applicable limit":     &jetstream.APIError{ErrorCode: errCodeNoLimits, Code: 400},
		"an invalid stream":       &jetstream.APIError{ErrorCode: errCodeInvalidConfig, Code: 500},
		"overlapping subjects":    &jetstream.APIError{ErrorCode: errCodeSubjectOverlap, Code: 400},
		"the most streams":        &jetstream.APIError{ErrorCode: errCodeMaxStreams, Code: 400},
		"the most consumers":      &jetstream.APIError{ErrorCode: errCodeMaxConsumers, Code: 400},
		"a wrapped refusal":       fmt.Errorf("ensure stream CREWLET_NS_CREWLET: %w", &jetstream.APIError{ErrorCode: errCodeSubjectOverlap, Code: 400}),
		"a refusal joined to one": errors.Join(errors.New("open crewlet_claims"), &jetstream.APIError{ErrorCode: errCodeMaxStreams, Code: 400}),
	} {
		if !Refused(err) {
			t.Errorf("%s (%v) is read back, so the boot spends a read-back window "+
				"asking after an object the broker refused to make", name, err)
		}
		// AND IT IS NEITHER OF THE TWO CONDITIONS A READ-BACK WAITS OUT, or
		// the classification would depend on which arm a caller wrote first.
		if NotYetVisible(err) || Unanswered(context.Background(), err) {
			t.Errorf("%s (%v) is a refusal and also a condition a read-back "+
				"waits out", name, err)
		}
	}

	for name, err := range map[string]error{
		"a name already in use":           jetstream.ErrStreamNameAlreadyInUse,
		"a consumer configured otherwise": jetstream.ErrConsumerExists,
		"the generic consumer failure":    &jetstream.APIError{ErrorCode: jetstream.JSErrCodeConsumerCreate, Code: 500},
		"a group that is not available":   &jetstream.APIError{ErrorCode: 10008, Code: 503},
		"a create nobody answered":        context.DeadlineExceeded,
		"the client's own timeout":        nats.ErrTimeout,
		"nobody serving yet":              nats.ErrNoResponders,
		"a stream not found":              jetstream.ErrStreamNotFound,
		"something not the broker's":      errors.New("connection closed"),
		"no error":                        nil,
	} {
		if Refused(err) {
			t.Errorf("%s (%v) is taken as a refusal, so a create a peer's race "+
				"can explain is never read back and the node that lost the race "+
				"refuses to boot", name, err)
		}
	}
}
