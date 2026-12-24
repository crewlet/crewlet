package schedule

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
)

// lossyQueue is a broker whose inbox answers can be lost: the wake is in the
// seat's inbox and the publish says it failed.
type lossyQueue struct {
	*fakeQueue
	lost bool

	// sent runs beside each inbox publish.
	sent func()
}

func (q *lossyQueue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	err := q.fakeQueue.Publish(ctx, topic, ev)
	if !strings.HasSuffix(topic, ".inbox") {
		return err
	}
	if q.sent != nil {
		q.sent()
	}
	if q.lost {
		return errors.New("the broker did not acknowledge")
	}
	return err
}

// A PUBLISH NOBODY ANSWERED IS SENT AGAIN, under the event id and the trace of the
// first, since any of them may be the one in the seat's inbox; and the history
// says fired only of a fire that was. Mutation: give each send an id of its own,
// and the seat works the fire once for every one of them.
func TestAFireWhosePublishFailedIsSentAgainUnderOneEventID(t *testing.T) {
	t.Parallel()
	q := &lossyQueue{fakeQueue: newQueue(), lost: true}
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	h, history := onFleet(t, fleet, roleOrg(), func(o *Options) { o.Publisher = q })
	h.seed(tickAt(8, 59, 30))
	for s := range 3 {
		if got := h.tick(tickAt(9, 0, 10+10*s)); got != 0 || len(history.Rows()) != 0 {
			t.Fatalf("Tick = %d with %v in the history, want none of a fire that may be nowhere", got, history.Rows())
		}
	}
	// ITS CLAIM IS ITS OWN ALREADY, so a claim store gone meanwhile holds up nothing.
	q.lost, fleet.silent = false, true
	if got := h.tick(tickAt(9, 0, 40)); got != 1 {
		t.Fatalf("Tick = %d once the broker answered, want the fire", got)
	}
	if got := h.tick(tickAt(9, 0, 50)); got != 0 {
		t.Fatalf("the fire was sent again after it was answered for")
	}
	sends := q.inboxTasks()
	if len(sends) != 4 {
		t.Fatalf("%d sends, want one a tick", len(sends))
	}
	for _, s := range sends {
		if s.ev.ID != sends[0].ev.ID || s.ev.TraceID != sends[0].ev.TraceID {
			t.Fatalf("one fire went out as event %s of trace %s and as %s of %s", sends[0].ev.ID,
				sends[0].ev.TraceID, s.ev.ID, s.ev.TraceID)
		}
	}
	rows := history.Rows()
	if len(rows) != 1 || rows[0].Outcome != OutcomeFired || rows[0].TraceID != sends[0].ev.TraceID {
		t.Fatalf("the history holds %v, want the fire once under the trace its turn runs in", rows)
	}
}

// A CLAIMED FIRE THAT IS NOT SENT AFTER ALL IS RECORDED AS WHAT IT CAME TO, though
// its claim is spent, and under the trace of the wake the seat may hold all the
// same. Mutation: ask for the claim's answer again and take a refusal for somebody
// else's fire, and the history never hears of it; leave the trace out, and a turn
// that ran is one no row leads to.
func TestAFireClaimedAndNeverSentIsRecorded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at     time.Time
		paused bool
		want   Outcome
	}{
		"too late to run":  {tickAt(11, 0, 30), false, OutcomeSkippedCatchup},
		"paused meanwhile": {tickAt(9, 0, 30), true, OutcomeSkippedPaused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paused, q := false, &lossyQueue{fakeQueue: newQueue(), lost: true}
			h, history := onFleet(t, &silentFleet{Fleet: memory.NewFleet()}, roleOrg(), func(o *Options) {
				o.Publisher = q
				o.Paused = func(uuid.UUID) (bool, error) { return paused, nil }
			})
			h.seed(tickAt(8, 59, 30))
			h.tick(tickAt(9, 0, 10))
			paused = c.paused
			h.tick(c.at)
			rows, landed := history.Rows(), q.inboxTasks()
			if len(rows) != 1 || rows[0].Outcome != c.want || h.waiting() != 0 {
				t.Fatalf("the history holds %v with %d waiting, want one %s", rows, h.waiting(), c.want)
			}
			if len(landed) != 1 || rows[0].TraceID != landed[0].ev.TraceID {
				t.Fatalf("the row names trace %q of %d wakes, want the one that landed", rows[0].TraceID, len(landed))
			}
		})
	}
}

// strictHistory is a history that writes only on a live context, or not at all:
// at once where it is broken, and never answering where it hangs.
type strictHistory struct {
	*MemoryLedger
	broken, hangs bool
}

func (l *strictHistory) Record(ctx context.Context, run Run) error {
	if l.broken {
		return errors.New("no space left on device")
	}
	if l.hangs {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return l.MemoryLedger.Record(ctx, run)
}

// A FIRE THAT WENT OUT IS IN THE HISTORY WHATEVER ENDED ITS TICK, and stays sent
// where the history cannot be written. Mutation: write the row on the tick's
// context, and a fire sent as the budget ends has none; fail the fire with the
// row, and a full disk is a company whose schedules stop.
func TestAFiresRowOutlivesItsTickAndNeverUndoesIt(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]bool{"the tick ends as it goes out": false, "the disk is full": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			history := &strictHistory{MemoryLedger: NewMemoryLedger(), broken: broken}
			claimer, err := NewSharedClaimer(memory.NewFleet(), history)
			if err != nil {
				t.Fatalf("NewSharedClaimer: %v", err)
			}
			ctx, end := context.WithCancel(t.Context())
			defer end()
			q := &lossyQueue{fakeQueue: newQueue(), sent: end}
			h := build(t, roleOrg(), func(o *Options) { o.Ledger, o.Publisher = claimer, q })
			h.seed(tickAt(8, 59, 30))
			owed := map[bool]int{true: 1}[broken] // the row, for a later tick to write
			if got := h.s.Tick(ctx, tickAt(9, 0, 10)); got != 1 || h.waiting() != owed {
				t.Fatalf("Tick = %d with %d waiting, want the fire sent and %d", got, h.waiting(), owed)
			}
			if got := h.tick(tickAt(9, 0, 20)); got != 0 || len(q.inboxTasks()) != 1 {
				t.Fatalf("the next tick sent %d, %d in all, want the one", got, len(q.inboxTasks()))
			}
			if got := len(history.Rows()); got != 1 && !broken {
				t.Fatalf("the history holds %d rows, want the fire's", got)
			}
		})
	}
}

// A HISTORY THAT HANGS costs a tick its budget and one row's bound, never the
// scheduler: the fires go out, the rest on the next tick, and the duty outlasts a
// tick on which the follow-ups' rows hang too. Mutation: write the row with no
// bound of its own, and the first one is the last thing this node does.
func TestAHistoryThatHangsDoesNotHoldTheScheduler(t *testing.T) {
	t.Parallel()
	if longest := 2 * (claimBudget + recordBudget); longest >= DutyTTL(DefaultTick) {
		t.Fatalf("a tick may take %v, past the duty's %v", longest, DutyTTL(DefaultTick))
	}
	synctest.Test(t, func(t *testing.T) {
		claimer, err := NewSharedClaimer(memory.NewFleet(), &strictHistory{MemoryLedger: NewMemoryLedger(), hangs: true})
		if err != nil {
			t.Fatalf("NewSharedClaimer: %v", err)
		}
		h := build(t, seatsOrg(1, manySchedules(5)...), func(o *Options) { o.Ledger = claimer })
		h.seed(tickAt(8, 59, 30))
		start := time.Now()
		first := h.tick(tickAt(9, 0, 10))
		if took := time.Since(start); first == 0 || took > claimBudget+recordBudget {
			t.Fatalf("the tick sent %d fires in %v, want some within %v", first, took, claimBudget+recordBudget)
		}
		h.tick(tickAt(9, 0, 20))
		h.tick(tickAt(9, 0, 30))
		if got := len(h.q.inboxTasks()); got != 5 {
			t.Fatalf("%d fires sent after three ticks, want all five sent once", got)
		}
	})
}
