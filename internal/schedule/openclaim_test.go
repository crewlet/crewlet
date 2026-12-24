package schedule

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/org"
)

// at0900 is the minute of o's first schedule at 09:00.
func at0900(o *org.Organization) string {
	return FireMinuteKey(Entries(o)[0].fireKey(FireLabel(tickAt(9, 0, 0), time.UTC), "").FireMinute)
}

// openOn is who holds a claim on the minute that nobody has finished, sorted.
func openOn(t *testing.T, fleet *silentFleet, minute string) string {
	t.Helper()
	claims, err := fleet.Fleet.FireMinuteClaims(t.Context(), minute)
	if err != nil {
		t.Fatalf("FireMinuteClaims: %v", err)
	}
	var out []string
	for _, c := range claims {
		if c.Open != nil {
			out = append(out, c.Runner+" "+c.Open.Outcome)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// leftBy plants a claim on the 09:00 of o's first schedule as a process that died
// before finishing it left it, and answers its id.
func leftBy(t *testing.T, fleet *silentFleet, o *org.Organization, runner string, open *coord.OpenFire) uuid.UUID {
	t.Helper()
	id := uuid.New()
	won, err := fleet.Fleet.ClaimFire(t.Context(), at0900(o), coord.FireClaim{Runner: runner, ID: id, At: tickAt(9, 0, 0), Open: open})
	if err != nil || !won {
		t.Fatalf("plant the claim of %q: %v, %v", runner, won, err)
	}
	return id
}

const (
	leftTrace = "0af7651916cd43dd8448eb211c80319c"
	leftSpan  = "b7ad6b7169203331"
)

// A FIRE A LOST PROCESS HAD CLAIMED IS FINISHED BY THE NEXT ONE, wherever the first
// one stopped: sent under the same event id and trace while it is in time, so the
// seat works it once, and recorded as missed after. Mutation: take a held claim for
// a fire somebody dealt with, and it is neither sent nor in any history.
func TestAFireALostProcessHadClaimedIsFinished(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		unanswered, refuse, deaf, unfinished bool
		before                               int
	}{
		"its claim landed, unanswered":         {unanswered: true},
		"its publish was refused":              {refuse: true},
		"its publish landed, unanswered":       {deaf: true, before: 1},
		"it was sent, and its claim left open": {unfinished: true, before: 1},
	} {
		for when, late := range map[string]struct {
			at   time.Time
			sent int
			want string
		}{
			"in time":  {tickAt(9, 5, 0), 1, "0900 fired"},
			"too late": {tickAt(17, 0, 0), 0, "0900 missed by qa"},
		} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				fleet := &silentFleet{Fleet: memory.NewFleet(), silent: c.unanswered, lands: true, unfinished: c.unfinished}
				lost, _ := onFleet(t, fleet, roleOrg())
				if c.refuse {
					lost.q.refuse[seatInbox("qa")] = errors.New("refused")
				}
				lost.q.deaf = c.deaf
				lost.downSince(tickAt(8, 59, 30))
				lost.tick(tickAt(9, 0, 10))
				first := lost.q.inboxTasks()
				if len(first) != c.before || openOn(t, fleet, at0900(lost.org)) != "qa fired" {
					t.Fatalf("the lost process left %d sends and open claims %q; want %d and its own", len(first),
						openOn(t, fleet, at0900(lost.org)), c.before)
				}
				fleet.silent, fleet.unfinished = false, false

				next, history := onFleet(t, fleet, roleOrg())
				if got := next.tick(late.at); got != late.sent {
					t.Fatalf("the next process sent %d fires, want %d", got, late.sent)
				}
				claims, err := fleet.FireMinuteClaims(t.Context(), at0900(lost.org))
				if err != nil || len(claims) != 1 || claims[0].Open != nil {
					t.Fatalf("the minute holds %+v, %v; want the one claim, finished", claims, err)
				}
				rows := history.Rows()
				next.ledger.inner = history
				if got := next.history(); got != late.want || rows[0].TraceID == "" {
					t.Fatalf("the history holds %q under trace %q, want %q under the fire's", got, rows[0].TraceID, late.want)
				}
				for _, sent := range slices.Concat(first, next.q.inboxTasks()) {
					if sent.ev.ID != claims[0].ID || sent.ev.TraceID != rows[0].TraceID || sent.ev.SpanID != rows[0].SpanID {
						t.Errorf("a send carries id %s and trace %s/%s; want the claim's %s and the history's %s/%s",
							sent.ev.ID, sent.ev.TraceID, sent.ev.SpanID, claims[0].ID, rows[0].TraceID, rows[0].SpanID)
					}
				}
				if next.tick(late.at.Add(10 * time.Second)); len(history.Rows()) != 1 {
					t.Errorf("the history holds %v after another tick, want one row", history.Rows())
				}
			})
		}
	}
}

// THE SPAN GOES WITH THE TRACE, or the second send's turn hangs from a span that
// was never recorded. Mutation: keep the trace id alone.
func TestAFireTakenOverIsSentUnderItsOwnSpan(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	o := roleOrg()
	id := leftBy(t, fleet, o, "qa", &coord.OpenFire{Outcome: "fired", TraceID: leftTrace, SpanID: leftSpan})
	h, _ := onFleet(t, fleet, o)
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	sent := h.q.inboxTasks()
	if len(sent) != 1 {
		t.Fatalf("sent %d fires, want the one taken over", len(sent))
	}
	got := events.TraceContext{TraceID: sent[0].ev.TraceID, SpanID: sent[0].ev.SpanID}
	if want := (events.TraceContext{TraceID: leftTrace, SpanID: leftSpan}); got != want || sent[0].ev.ID != id {
		t.Fatalf("sent as %s under %+v, want %s under %+v", sent[0].ev.ID, got, id, want)
	}
}

// A SKIP ITS MAKER DIED ON STAYS THAT SKIP, and is never sent: the seat was paused
// when its fire came due, whoever resumed it since. Mutation: take every open claim
// for a fire to send.
func TestASkipALostProcessHadClaimedStaysASkip(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]time.Time{"in time": tickAt(9, 0, 10), "too late": tickAt(17, 0, 0)} {
		fleet := &silentFleet{Fleet: memory.NewFleet()}
		o := roleOrg()
		leftBy(t, fleet, o, "qa", &coord.OpenFire{Outcome: "skipped_paused"})
		h, history := onFleet(t, fleet, o)
		h.downSince(tickAt(8, 59, 30))
		sent := h.tick(at)
		h.ledger.inner = history
		if got, open := h.history(), openOn(t, fleet, at0900(o)); sent != 0 || got != "0900 skipped_paused" || open != "" {
			t.Errorf("%s: sent %d, the history holds %q and %q is open; want the paused skip, finished", name, sent, got, open)
		}
	}
}

// A CLAIM THIS BUILD CANNOT FINISH IS LEFT AS IT IS, held: one that says nothing of
// what it was for, and one made for something only a newer build does. Mutation:
// send it all the same.
func TestAClaimForSomethingUnknownIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]*coord.OpenFire{"finished": nil, "a newer build's": {Outcome: "handed_on", TraceID: leftTrace}} {
		for _, at := range []time.Time{tickAt(9, 0, 10), tickAt(17, 0, 0)} {
			fleet := &silentFleet{Fleet: memory.NewFleet()}
			o := roleOrg()
			leftBy(t, fleet, o, "qa", open)
			h, history := onFleet(t, fleet, o)
			h.downSince(tickAt(8, 59, 30))
			if sent := h.tick(at); sent != 0 || len(history.Rows()) != 0 {
				t.Errorf("%s, judged at %v: sent %d with %v in the history, want neither", name, at, sent, history.Rows())
			}
			if got := fleet.marks.through(); !got.Equal(at) {
				t.Errorf("%s: the mark stands at %v, held up by a claim nobody here can finish", name, got)
			}
		}
	}
}

// WHAT ONE RUNNER'S CLAIM SAYS IS ITS OWN: the finished one ran, the open one is
// sent or recorded under its trace, and the member nobody claimed for is missed by
// name. Mutation: count an open claim as handled, or take over one of them for all.
func TestAMinuteIsSettledRunnerByRunner(t *testing.T) {
	t.Parallel()
	o := unitOrg(org.TargetEach)
	runners := Entries(o)[0].Runners(o)
	if len(runners) != 2 {
		t.Fatalf("the unit has runners %q, want two", runners)
	}
	for i, left := range runners {
		other := runners[1-i]
		for name, c := range map[string]struct {
			at       time.Time
			finished bool
			want     string
		}{
			"the other not claimed":       {at: tickAt(17, 0, 0), want: "0900 missed by qa-dev, 0900 missed by qa-lead"},
			"the other finished":          {at: tickAt(17, 0, 0), finished: true, want: "0900 missed by " + left},
			"the other finished, in time": {at: tickAt(9, 0, 10), finished: true, want: "0900 fired"},
		} {
			fleet := &silentFleet{Fleet: memory.NewFleet()}
			leftBy(t, fleet, o, left, &coord.OpenFire{Outcome: "fired", TraceID: leftTrace, SpanID: leftSpan})
			if c.finished {
				leftBy(t, fleet, o, other, nil)
			}
			h, history := onFleet(t, fleet, o)
			h.downSince(tickAt(8, 59, 30))
			h.tick(c.at)
			for _, row := range history.Rows() {
				if want := map[bool]string{true: leftTrace}[row.TargetHandle == left]; row.TraceID != want {
					t.Errorf("%s left open, %s: the row of %s names trace %q, want %q", left, name,
						row.TargetHandle, row.TraceID, want)
				}
			}
			h.ledger.inner = history
			if got, open := h.history(), openOn(t, fleet, at0900(o)); got != c.want || open != "" {
				t.Errorf("%s left open, %s: the history holds %q with %q open, want %q and none", left, name, got, open, c.want)
			}
		}
	}
}

// NOTHING A TICK SETTLED STAYS OPEN, or the next holder settles it a second time,
// and what no tick comes back to is never open. Mutation: leave out the second
// write, or claim a person's ask open.
func TestNothingSettledStaysOpen(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at    time.Time
		apply func(*Options)
		want  string
	}{
		"sent":   {at: tickAt(9, 0, 10), want: "0900 fired"},
		"missed": {at: tickAt(17, 0, 0), want: "0900 missed"},
		"paused": {at: tickAt(9, 0, 10), want: "0900 skipped_paused", apply: func(o *Options) {
			o.Paused = func(uuid.UUID) (bool, error) { return true, nil }
		}},
		"held": {at: tickAt(9, 0, 10), want: "0900 skipped_held", apply: func(o *Options) {
			o.Held = func() (bool, error) { return true, nil }
		}},
	} {
		fleet := &silentFleet{Fleet: memory.NewFleet()}
		apply := []func(*Options){}
		if c.apply != nil {
			apply = append(apply, c.apply)
		}
		h, history := onFleet(t, fleet, roleOrg(), apply...)
		h.downSince(tickAt(8, 59, 30))
		h.tick(c.at)
		h.ledger.inner = history
		if got, open := h.history(), openOn(t, fleet, at0900(h.org)); got != c.want || open != "" {
			t.Errorf("%s: the history holds %q with %q open, want %q and none", name, got, open, c.want)
		}
	}
}

// A CLAIM THAT COULD NOT BE ENDED IS ENDED LATER, by the node that knows what became
// of its fire, though the duty has left it, and the mark waits until it is. Mutation:
// forget it once the fire is sent or skipped, and the next holder settles it again.
func TestAClaimThatCouldNotBeEndedIsEndedLater(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at     time.Time
		sent   int
		paused bool
	}{
		"sent":   {at: tickAt(9, 0, 10), sent: 1},
		"paused": {at: tickAt(9, 0, 10), paused: true},
		"missed": {at: tickAt(17, 0, 0)},
	} {
		for _, moved := range []bool{false, true} {
			holds := true
			fleet := &silentFleet{Fleet: memory.NewFleet(), unfinished: true}
			h, history := onFleet(t, fleet, roleOrg(), func(o *Options) {
				o.Duty = func(context.Context) (bool, error) { return holds, nil }
				o.Paused = func(uuid.UUID) (bool, error) { return c.paused, nil }
			})
			h.downSince(tickAt(8, 59, 30))
			if got := h.tick(c.at); got != c.sent {
				t.Fatalf("%s: sent %d fires, want %d", name, got, c.sent)
			}
			if got := fleet.marks.through(); !got.Before(tickAt(9, 0, 0)) { //fixedwait:stated instants the case names
				t.Errorf("%s: the mark stands at %v, past a claim that is open", name, got)
			}
			fleet.unfinished, holds = false, !moved
			if got := h.tick(c.at.Add(10 * time.Second)); got != 0 || h.waiting() != 0 {
				t.Errorf("%s, the duty moved %v: sent %d fires with %d waiting, want the claim ended and nothing else",
					name, moved, got, h.waiting())
			}
			if open := openOn(t, fleet, at0900(h.org)); open != "" {
				t.Errorf("%s, the duty moved %v: %q is still open", name, moved, open)
			}
			peer, again := onFleet(t, fleet, roleOrg())
			if got := peer.tick(c.at.Add(20 * time.Second)); got != 0 || len(history.Rows()) != 1 || len(again.Rows()) != 0 {
				t.Errorf("%s, the duty moved %v: the next holder sent %d fires and recorded %v beside %v, want none",
					name, moved, got, again.Rows(), history.Rows())
			}
		}
	}
}

// NOTHING WAITS FOR A CLAIM THE STORE HAS FORGOTTEN: there is none left to end.
// Mutation: keep it, and the mark stands before its fire for good.
func TestAForgottenClaimIsNotEnded(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), unfinished: true}
	h, _ := onFleet(t, fleet, roleOrg(org.Schedule{Name: "yearly", Cron: "0 9 8 6 *", Task: "x"}))
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 10)); got != 1 || h.waiting() != 1 {
		t.Fatalf("sent %d fires with %d waiting, want one whose claim is to be ended", got, h.waiting())
	}
	at := tickAt(9, 0, 0).Add(coord.FireRetention)
	if h.tick(at); h.waiting() != 0 || !fleet.marks.through().Equal(at) {
		t.Fatalf("%d fires wait with the mark at %v, want none and the tick's %v", h.waiting(), fleet.marks.through(), at)
	}
}

// OF TWO NODES THAT BOTH LIVE ONLY THE DUTY'S HOLDER GOES ON WITH A FIRE, and what
// both sent carries one id. Mutation: keep a claimed fire on the node the duty
// left, and it sends it beside the holder.
func TestAFireItsMakerStillHasGoesToTheNextHolder(t *testing.T) {
	t.Parallel()
	holds := true
	book := &followUpBook{}
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	h, _ := onFleet(t, fleet, roleOrg(), withBook(book), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return holds, nil }
	})
	h.q.deaf = true
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	h.q.deaf, holds = false, false
	book.put(followUpOf("qa", tickAt(9, 0, 30), ""))
	peer, _ := onFleet(t, fleet, roleOrg())
	if got := peer.tick(tickAt(9, 1, 0)); got != 1 {
		t.Fatalf("the next holder sent %d fires, want the one left to it", got)
	}
	if got := h.tick(tickAt(9, 1, 10)); got != 0 || h.waiting() != 0 {
		t.Fatalf("the node the duty left sent %d fires and keeps %d, want none", got, h.waiting())
	}
	was, is := h.q.inboxTasks(), peer.q.inboxTasks()
	if len(was) != 1 || len(is) != 1 || was[0].ev.ID != is[0].ev.ID {
		t.Fatalf("the two nodes sent %v and %v, want one send each under one id", was, is)
	}
}

// A CLAIM IS TAKEN OVER ONLY IF ITS HOLDER CAN BE READ: unread, the fire waits and
// the mark with it. Mutation: take the silence for a finished claim.
func TestAHeldFireWhoseClaimCannotBeReadWaits(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), unread: true}
	o := roleOrg()
	leftBy(t, fleet, o, "qa", &coord.OpenFire{Outcome: "fired", TraceID: leftTrace, SpanID: leftSpan})
	h, _ := onFleet(t, fleet, o)
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 10)); got != 0 || h.waiting() != 1 {
		t.Fatalf("sent %d fires with %d waiting, want the one to ask about again", got, h.waiting())
	}
	fleet.unread = false
	if got := h.tick(tickAt(9, 0, 20)); got != 1 {
		t.Fatalf("sent %d fires once the claim could be read, want one", got)
	}
}

// AN OPEN CLAIM OF A SCHEDULE THAT IS GONE HOLDS NOBODY UP: it is not judged, and
// the mark passes it, so no later holder meets it. Mutation: keep the mark before
// every open claim.
func TestAnOpenClaimOfAScheduleThatIsGoneIsPassed(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	was := roleOrg()
	leftBy(t, fleet, was, "qa", &coord.OpenFire{Outcome: "fired", TraceID: leftTrace, SpanID: leftSpan})
	h, history := onFleet(t, fleet, was)
	h.downSince(tickAt(8, 59, 30))
	h.reload(roleOrg(org.Schedule{Name: "other", Cron: "0 1 * * *", Task: "x"}))
	if got := h.tick(tickAt(9, 0, 10)); got != 0 || len(history.Rows()) != 0 {
		t.Fatalf("sent %d fires of a schedule that is gone, with %v in the history", got, history.Rows())
	}
	if got := fleet.marks.through(); !got.Equal(tickAt(9, 0, 10)) {
		t.Fatalf("the mark stands at %v, held up by a schedule nobody declares", got)
	}
}

// A FIRE IS SENT AGAIN ONLY WHILE A TURN OF THE FIRST SEND IS REMEMBERED. How late a
// fire may be sent has two bounds, the catchup ceiling and the claims' memory,
// whichever is less, and the completion ledger remembers for no less than the
// second, counted from a turn that ended after the fire was due. Mutation: keep
// claims longer than completions, or send a fire past its claim's memory.
func TestAFireIsSentAgainOnlyWhileItsTurnIsRemembered(t *testing.T) {
	t.Parallel()
	if coord.FireRetention > coord.LedgerRetention {
		t.Fatalf("a claim is kept %v and a completion %v: a fire sent again after its completion is forgotten runs twice",
			coord.FireRetention, coord.LedgerRetention)
	}
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	o := roleOrg(org.Schedule{Name: "yearly", Cron: "0 9 8 6 *", Task: "x"})
	leftBy(t, fleet, o, "qa", &coord.OpenFire{Outcome: "fired", TraceID: leftTrace, SpanID: leftSpan})
	h, history := onFleet(t, fleet, o, func(o *Options) {
		o.ClaimRetention, o.CatchupMax = coord.FireRetention, 2*coord.FireRetention
	})
	h.downSince(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 0).Add(coord.FireRetention)); got != 0 || len(history.Rows()) != 0 {
		t.Fatalf("sent %d fires as old as the claims are kept, with %v in the history; want neither", got, history.Rows())
	}
	h.restart()
	h.settled(tickAt(8, 59, 30), h.s.judge(t.Context(), h.org, time.UTC, Entries(h.org)))
	if got := h.tick(tickAt(9, 0, 0).Add(coord.FireRetention - time.Second)); got != 1 {
		t.Fatalf("sent %d fires a second younger, want the one under this catchup ceiling", got)
	}
}
