package advisordomain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
)

// A HOLD LAPSES AT ITS SPAN FROM THE DISMISSAL'S STAMP ON THE LOG'S CLOCK,
// whatever the writers' own clocks read: every node stores the same lapse, and
// an opening is held a second before it and admitted past its microsecond, on
// writers three hours ahead and behind.
//
// Mutations: store the record's broker instant with no span, or the span
// before it, and the stored lapse is not the stamp plus the span; judge the
// hold on the writer's own clock and the opening a second early is admitted.
func TestAHoldLapsesAtItsSpanFromTheLogsStampWhateverTheWritersClockReads(t *testing.T) {
	t.Parallel()
	log := openAdvisorLog(t)
	a, b := newWriteNode(t, log, "data-1"), newWriteNode(t, log, "data-2")
	a.advance(-3 * time.Hour)
	b.advance(3 * time.Hour)
	first := opening(idleKey, advisordomain.SeverityCosts, writerClock)
	a.open(first)
	a.move(personCall("ada"), idleKey, dismissal(first.Episode, advisordomain.SeverityCosts, time.Hour))
	b.drain()
	var lapse time.Time
	for _, n := range []*writeNode{a, b} {
		_, lines := n.finding(first.Episode)
		stamp := lines[len(lines)-1].At
		k := n.key(idleKey)
		if lines[len(lines)-1].Event != advisordomain.EventClosed || !k.HoldUntil.Equal(stamp.Add(time.Hour)) {
			t.Fatalf("the hold lapses at %v after a dismissal stamped %v (%s), want the stamp plus its hour",
				k.HoldUntil, stamp, lines[len(lines)-1].Event)
		}
		lapse = k.HoldUntil
	}
	again := opening(idleKey, advisordomain.SeverityCosts, writerClock.Add(time.Minute))
	for _, n := range []*writeNode{a, b} {
		n.logClock.set(lapse.Add(-time.Second))
		if _, err := n.writer.Open(t.Context(), engineCall(), again, advisordomain.NoIfMatch); !errors.Is(err, advisordomain.ErrHeld) {
			t.Errorf("an opening a second before the hold lapses on the log's clock: %v, want ErrHeld", err)
		}
	}
	b.logClock.set(lapse.Add(time.Microsecond))
	b.open(again)
}

// AN UNREAD LOG CLOCK LIFTS NO HOLD: an opening a dated hold covers is held,
// saying the clock could not be read, and the clock is read only for such an
// opening; a graver one, one under a hold for good and one on a key with no
// hold are decided without it.
//
// Mutations: read a failed clock as one past every lapse and the covered
// opening is admitted; read the clock for every opening and the count moves.
func TestAnUnreadLogClockLiftsNoHold(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	first := opening(idleKey, advisordomain.SeverityCosts, writerClock)
	n.open(first)
	n.move(personCall("ada"), idleKey, dismissal(first.Episode, advisordomain.SeverityCosts, time.Hour))
	forGood := opening(starvedKey, advisordomain.SeverityCosts, writerClock)
	n.open(forGood)
	n.move(personCall("ada"), starvedKey, dismissal(forGood.Episode, advisordomain.SeverityCosts, 0))
	n.logClock.fail(errors.New("the stream's leader is unreachable"))

	covered := opening(idleKey, advisordomain.SeverityNote, writerClock.Add(time.Minute))
	_, err := n.writer.Open(t.Context(), engineCall(), covered, advisordomain.NoIfMatch)
	if !errors.Is(err, advisordomain.ErrHeld) || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("an opening under a dated hold on an unread clock: %v, want ErrHeld naming the clock", err)
	}
	if got := n.logClock.count(); got != 1 {
		t.Fatalf("the covered opening read the log's clock %d times, want once", got)
	}
	n.open(opening(idleKey, advisordomain.SeverityBlocks, writerClock.Add(time.Minute)))
	if _, err := n.writer.Open(t.Context(), engineCall(), opening(starvedKey, advisordomain.SeverityCosts,
		writerClock.Add(time.Minute)), advisordomain.NoIfMatch); !errors.Is(err, advisordomain.ErrHeld) {
		t.Errorf("an opening under a hold for good: %v, want ErrHeld", err)
	}
	n.open(opening(poolKey, advisordomain.SeverityNote, writerClock))
	if got := n.logClock.count(); got != 1 {
		t.Errorf("openings no dated hold covers read the log's clock %d more times, want none", got-1)
	}
}

// A HELD KEY OUTLIVES ITS EPISODES UNTIL ITS HOLD LAPSES ON THE LOG'S CLOCK:
// the expiry that takes the dismissed episode keeps the key while the hold
// stands at the expiry's own stamp, and the next takes it once it has lapsed.
//
// Mutation: store the dismissal's broker instant as the lapse and the first
// expiry takes the key a day early.
func TestTheExpiryKeepsAHeldKeyUntilItsHoldLapsesOnTheLogsClock(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	o := opening(idleKey, advisordomain.SeverityCosts, t0)
	e.apply(record(t, idleKey, advisordomain.OpOpen, "open", o), t0)
	hold := 100 * 24 * time.Hour
	e.apply(record(t, idleKey, advisordomain.OpMove, "dismiss", dismissal(o.Episode, advisordomain.SeverityCosts, hold)), t0)
	keys := `SELECT COUNT(*) FROM advisor_keys`
	for _, c := range []struct {
		after time.Duration
		want  int
	}{{hold - 24*time.Hour, 1}, {hold + time.Microsecond, 0}} {
		at := t0.Add(c.after)
		day, expiry := advisordomain.ExpiryFor(at)
		e.apply(recordBy(t, advisordomain.RetentionSubject(day), advisordomain.OpExpire, "expire-"+day.Format("0102"),
			expiry, engine), at)
		if got := e.count(`SELECT COUNT(*) FROM advisor_findings`); got != 0 {
			t.Fatalf("the expiry at %v kept %d dismissed episodes, want none", at, got)
		}
		if got := e.count(keys); got != c.want {
			t.Errorf("the expiry %v after the dismissal kept %d held keys, want %d", c.after, got, c.want)
		}
	}
}

// A HOLD STANDS THROUGH ITS STORED LAPSE'S WHOLE MICROSECOND (ADR-0210): the
// lapse is counted from the dismissal's raw broker instant, which may lie up
// to a microsecond after the stored one, so an opening on the log's clock at
// the stored lapse or anywhere in its microsecond is held, and one at the next
// is admitted. Mutation: lapse the hold at the stored value (`<=`) and the
// opening at it is admitted early.
func TestAHoldStandsThroughItsStoredLapsesMicrosecond(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	first := opening(idleKey, advisordomain.SeverityCosts, writerClock)
	n.open(first)
	n.move(personCall("ada"), idleKey, dismissal(first.Episode, advisordomain.SeverityCosts, time.Hour))
	lapse := n.key(idleKey).HoldUntil
	again := opening(idleKey, advisordomain.SeverityCosts, writerClock.Add(time.Minute))
	for _, inside := range []time.Duration{0, time.Microsecond - time.Nanosecond} {
		n.logClock.set(lapse.Add(inside))
		if _, err := n.writer.Open(t.Context(), engineCall(), again, advisordomain.NoIfMatch); !errors.Is(err, advisordomain.ErrHeld) {
			t.Errorf("an opening %s past the stored lapse, inside its microsecond: %v, want ErrHeld", inside, err)
		}
	}
	n.logClock.set(lapse.Add(time.Microsecond))
	n.open(again)
}

// THE EXPIRY KEEPS A HELD KEY THROUGH ITS STORED LAPSE'S WHOLE MICROSECOND
// (ADR-0210), on the expiry record's own broker instant at the nanosecond: at
// the stored lapse or inside its microsecond the key stays, and at the next it
// goes. Mutation: delete at the stored value (`<=`) and the key goes early.
func TestTheExpiryKeepsAHeldKeyThroughItsStoredLapsesMicrosecond(t *testing.T) {
	t.Parallel()
	hold := 100 * 24 * time.Hour
	for _, c := range []struct {
		past time.Duration
		want int
	}{{0, 1}, {time.Microsecond - time.Nanosecond, 1}, {time.Microsecond, 0}} {
		e := newEstate(t)
		o := opening(idleKey, advisordomain.SeverityCosts, t0)
		e.apply(record(t, idleKey, advisordomain.OpOpen, "open", o), t0)
		e.apply(record(t, idleKey, advisordomain.OpMove, "dismiss", dismissal(o.Episode, advisordomain.SeverityCosts, hold)), t0)
		at := t0.Add(hold + c.past)
		day, expiry := advisordomain.ExpiryFor(at)
		e.apply(recordBy(t, advisordomain.RetentionSubject(day), advisordomain.OpExpire, "expire", expiry, engine), at)
		if got := e.count(`SELECT COUNT(*) FROM advisor_keys`); got != c.want {
			t.Errorf("the expiry %s past the stored lapse kept %d held keys, want %d", c.past, got, c.want)
		}
	}
}

// A DISMISSAL'S HOLD IS STAMPED AT THE VERSION THAT READS IT AS A SPAN: a
// span or a hold for good is version 5, so a build that read a hold as an
// instant retains the record rather than applying a hold it cannot read.
//
// Mutation: drop either row from versionedFields and its record is stamped
// below 5.
func TestADismissalsHoldIsStampedAtTheVersionThatReadsItAsASpan(t *testing.T) {
	t.Parallel()
	for _, hold := range []advisordomain.Hold{
		{For: time.Hour, Reason: "wont_fix", Severity: advisordomain.SeverityCosts},
		{ForGood: true, Reason: "wrong", Severity: advisordomain.SeverityCosts},
	} {
		body, err := rawRecord(findingOn(idleKey), "data-1", "op-hold", advisordomain.OpMove, sentinel(),
			advisordomain.Move{Episode: suiteEpisode(idleKey), Event: advisordomain.EventClosed,
				State: advisordomain.StateDismissed, Reason: advisordomain.ReasonDismissedWontFix, Hold: &hold})
		if err != nil {
			t.Fatal(err)
		}
		env, err := advisordomain.DecodeEnvelope(body)
		if err != nil {
			t.Fatal(err)
		}
		if env.V != 5 {
			t.Errorf("a dismissal holding %+v is stamped version %d, want 5", hold, env.V)
		}
	}
}
