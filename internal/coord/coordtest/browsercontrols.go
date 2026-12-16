package coordtest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// BrowserControlStore is a lease store and the browser controls it keeps: one
// store, two surfaces, as [RunNodeStatusRecords] pairs a lease store with its
// records. A control is a lease, so the cases hold the two to each other.
type BrowserControlStore interface {
	coord.Backend
	coord.BrowserControls
}

// RunBrowserControls is the contract suite every [coord.BrowserControls] must
// pass. open returns at least one handle on one EMPTY store, for [Run]'s
// reason, and a replicated store's on different members, for [RunShared]'s: a
// case of one handle uses the first, and the shared cases spread their calls
// across them all. Lapsing is the harness's, as in [Run].
func RunBrowserControls(t *testing.T, open func(t *testing.T) []BrowserControlStore) {
	t.Helper()
	for _, c := range browserControlCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var handles []BrowserControlStore
			h := newHarness(t, func(t *testing.T) coord.Backend {
				if handles = open(t); len(handles) == 0 {
					t.Fatal("RunBrowserControls: open returned no handle")
				}
				return handles[0]
			})
			if live := h.listLive(coord.ClassBrowserControl); len(live) != 0 {
				t.Fatalf("open must return an empty store, got %d live browser control(s): %v",
					len(live), resources(live))
			}
			c.fn(&controlHarness{harness: h, handles: handles})
		})
	}
}

// controlHarness is a lease harness over a store's first handle, and every
// handle open returned.
type controlHarness struct {
	*harness
	handles []BrowserControlStore
}

type controlCase struct {
	name string
	fn   func(h *controlHarness)
}

// aLaunch is one executor launch a case takes the browser of.
type aLaunch struct{ launch, turn, seat uuid.UUID }

func newLaunch() aLaunch { return aLaunch{uuid.New(), uuid.New(), uuid.New()} }

// take is p taking the launch's browser.
func (l aLaunch) take(p aPerson) coord.BrowserControlTake {
	return coord.BrowserControlTake{Launch: l.launch, Turn: l.turn, Seat: l.seat, Owner: p.owner, Holder: p.holder}
}

// aPerson is one person taking a browser: who owns the take, and the seat
// everybody watching sees them by.
type aPerson struct {
	owner  coord.BrowserControlOwner
	holder coord.BrowserControlHolder
}

// newPerson is a person of their own, who acts as seat.
func newPerson(seat string) aPerson {
	return aPerson{
		owner: coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
			Take: uuid.New()},
		holder: coord.BrowserControlHolder{Seat: seat},
	}
}

// retake is the same person in the same session under a new take gesture.
func (p aPerson) retake() aPerson {
	p.owner.Take = uuid.New()
	return p
}

// elsewhere is the same person, under the same take id, in another session.
func (p aPerson) elsewhere() aPerson {
	p.owner.Credential = iam.SessionName(uuid.NewString())
	return p
}

// handle is the case's i-th handle, wrapping round the ones open returned.
func (h *controlHarness) handle(i int) BrowserControlStore { return h.handles[i%len(h.handles)] }

// takeOn takes t's launch through b, failing the case on an error.
func (h *controlHarness) takeOn(b BrowserControlStore, t coord.BrowserControlTake,
	ttl time.Duration) (coord.BrowserControl, coord.BrowserControlTaken) {

	h.t.Helper()
	h.lastClaimAt, h.lastClaimTTL, h.travelled = time.Now(), ttl, false
	control, taken, err := b.TakeBrowserControl(h.ctx, t, ttl)
	switch {
	case err != nil:
		h.t.Fatalf("TakeBrowserControl(%s by %s): %v", t.Launch, t.Owner.Key(), err)
	case !taken.Valid():
		h.t.Fatalf("TakeBrowserControl(%s by %s) answered %q, which is no outcome", t.Launch,
			t.Owner.Key(), taken)
	case control.Launch != t.Launch:
		h.t.Fatalf("TakeBrowserControl(%s) answered launch %s's control", t.Launch, control.Launch)
	}
	return control, taken
}

// taken takes t's launch through the first handle and fails the case unless a
// new tenure began for t's owner, which it answers.
func (h *controlHarness) taken(t coord.BrowserControlTake, ttl time.Duration) coord.BrowserControlTenure {
	h.t.Helper()
	control, taken := h.takeOn(h.handle(0), t, ttl)
	held, ok := control.Held()
	switch {
	case taken != coord.ControlTaken:
		h.t.Fatalf("a take by %s answered %q, want %q", t.Owner.Key(), taken, coord.ControlTaken)
	case !ok || held.Owner != t.Owner || held.Holder != t.Holder || held.Epoch < 1:
		h.t.Fatalf("a take by %s answered %+v as the tenure it began", t.Owner.Key(), control.Current)
	case held.TakenAt.IsZero() || held.TakenAt.Location() != time.UTC:
		h.t.Fatalf("a take's tenure began at %v, want an instant the store stamped, in UTC", held.TakenAt)
	}
	return held
}

// read reads launch's record through b, failing the case unless it has one.
func (h *controlHarness) read(b BrowserControlStore, launch uuid.UUID) coord.BrowserControl {
	h.t.Helper()
	control, found, err := b.BrowserControl(h.ctx, launch)
	switch {
	case err != nil:
		h.t.Fatalf("BrowserControl(%s): %v", launch, err)
	case !found || control.Launch != launch:
		h.t.Fatalf("BrowserControl(%s) = (%+v, %v), want its record", launch, control, found)
	}
	return control
}

// renewOn renews through b, failing the case on an error.
func (h *controlHarness) renewOn(b BrowserControlStore, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, ttl time.Duration) (coord.BrowserControl, bool) {

	h.t.Helper()
	control, renewed, err := b.RenewBrowserControl(h.ctx, launch, owner, epoch, ttl)
	if err != nil {
		h.t.Fatalf("RenewBrowserControl(%s by %s at %d): %v", launch, owner.Key(), epoch, err)
	}
	return control, renewed
}

// endOn ends through b, failing the case on an error.
func (h *controlHarness) endOn(b BrowserControlStore, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, by coord.BrowserControlEnd) (coord.BrowserControl, bool) {

	h.t.Helper()
	control, ended, err := b.EndBrowserControl(h.ctx, launch, owner, epoch, by)
	if err != nil {
		h.t.Fatalf("EndBrowserControl(%s by %s at %d as %s): %v", launch, owner.Key(), epoch, by, err)
	}
	return control, ended
}

// answerOn marks a tenure answered through b, failing the case on an error.
func (h *controlHarness) answerOn(b BrowserControlStore, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, ttl time.Duration) (coord.BrowserControl, bool) {

	h.t.Helper()
	control, answered, err := b.AnswerBrowserControl(h.ctx, launch, owner, epoch, ttl)
	if err != nil {
		h.t.Fatalf("AnswerBrowserControl(%s by %s at %d): %v", launch, owner.Key(), epoch, err)
	}
	return control, answered
}

// withdrawOn withdraws a tenure through b, failing the case on an error.
func (h *controlHarness) withdrawOn(b BrowserControlStore, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64) (coord.BrowserControl, bool) {

	h.t.Helper()
	control, withdrawn, err := b.WithdrawBrowserControl(h.ctx, launch, owner, epoch)
	if err != nil {
		h.t.Fatalf("WithdrawBrowserControl(%s by %s at %d): %v", launch, owner.Key(), epoch, err)
	}
	return control, withdrawn
}

// answered marks p's live tenure at epoch answered through the first handle,
// holding it for ttl, and fails the case unless it was.
func (h *controlHarness) answered(l aLaunch, p aPerson, epoch int64, ttl time.Duration) {
	h.t.Helper()
	if _, answered := h.answerOn(h.handle(0), l.launch, p.owner, epoch, ttl); !answered {
		h.t.Fatalf("the owner's answer of its live tenure at epoch %d was refused", epoch)
	}
}

// requireOver fails the case unless a take by p was answered ended, its record
// carrying p's tenure at epoch answered and ended as by.
func (h *controlHarness) requireOver(what string, control coord.BrowserControl, taken coord.BrowserControlTaken,
	p aPerson, epoch int64, by coord.BrowserControlEnd) {

	h.t.Helper()
	end, over := control.AnsweredEnd(p.owner)
	switch {
	case taken != coord.ControlEnded:
		h.t.Fatalf("%s: answered %q holding %+v, want %q", what, taken, control.Current, coord.ControlEnded)
	case !over || end.Epoch != epoch || end.EndedBy != by:
		h.t.Fatalf("%s: the answer carries %+v as the owner's answered end, want epoch %d ended %s", what, end,
			epoch, by)
	}
}

// requireSameRecord fails the case unless after reads as before did, every
// tenure's instants included, which a write of an ended record moves.
func (h *controlHarness) requireSameRecord(what string, before, after coord.BrowserControl) {
	h.t.Helper()
	if !reflect.DeepEqual(before, after) {
		h.t.Fatalf("%s: the record moved from %+v to %+v, want it as it was", what, before, after)
	}
}

// requireAnswered fails the case unless control is held by p at epoch, marked
// answered as want says.
func (h *controlHarness) requireAnswered(what string, control coord.BrowserControl, p aPerson, epoch int64,
	want bool) {

	h.t.Helper()
	h.requireHeldBy(what, control, p, epoch)
	if control.Current.Answered != want {
		h.t.Fatalf("%s: the tenure reads answered %v, want %v", what, control.Current.Answered, want)
	}
}

// untilDefinite asks call again on an unknown under ctx, as its caller would:
// a compare-and-swap outrun by its racer, or another owner's claim still
// minting, is answered unknown, and asked again once it settles. The case's
// own deadline bounds it.
func untilDefinite[T any](ctx context.Context, call func() (coord.BrowserControl, T, error)) (coord.BrowserControl,
	T, error) {

	for {
		control, answer, err := call()
		if err == nil || !errors.Is(err, coord.ErrUnavailable) || ctx.Err() != nil {
			return control, answer, err
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
}

// ended ends a live tenure through the first handle, failing the case unless
// it ended.
func (h *controlHarness) ended(l aLaunch, p aPerson, epoch int64, by coord.BrowserControlEnd) {
	h.t.Helper()
	if _, ended := h.endOn(h.handle(0), l.launch, p.owner, epoch, by); !ended {
		h.t.Fatalf("the owner's end of epoch %d as %s was refused", epoch, by)
	}
}

// requireEnded fails the case unless control has epoch ended as by, at an
// instant the store stamped, in UTC; it answers the tenure.
func (h *controlHarness) requireEnded(what string, control coord.BrowserControl, epoch int64,
	by coord.BrowserControlEnd) coord.BrowserControlTenure {

	h.t.Helper()
	t, ok := control.Of(epoch)
	switch {
	case !ok:
		h.t.Fatalf("%s: epoch %d is not on the record, which holds %+v and carries %+v", what, epoch,
			control.Current, control.Earlier)
	case t.EndedBy != by:
		h.t.Fatalf("%s: epoch %d ended as %q, want %q", what, epoch, t.EndedBy, by)
	case t.EndedAt.IsZero() || t.EndedAt.Location() != time.UTC:
		h.t.Fatalf("%s: epoch %d ended at %v, want an instant the store stamped, in UTC", what, epoch, t.EndedAt)
	}
	return t
}

// requireHeldBy fails the case unless control is held by p at epoch.
func (h *controlHarness) requireHeldBy(what string, control coord.BrowserControl, p aPerson, epoch int64) {
	h.t.Helper()
	held, ok := control.Held()
	if !ok || held.Owner != p.owner || held.Holder != p.holder || held.Epoch != epoch {
		h.t.Fatalf("%s: held by %+v, want %s at epoch %d", what, control.Current, p.owner.Key(), epoch)
	}
}

// takeUntilDefinite takes t's launch through b, asking again on an unknown as
// a person's panel does ([untilDefinite]).
func (h *controlHarness) takeUntilDefinite(b BrowserControlStore,
	t coord.BrowserControlTake) (coord.BrowserControl, coord.BrowserControlTaken, error) {

	return untilDefinite(h.ctx, func() (coord.BrowserControl, coord.BrowserControlTaken, error) {
		return b.TakeBrowserControl(h.ctx, t, LongTTL)
	})
}

// race has racers take one launch at once across the case's handles, each
// until it is answered definitely, and holds the answers to one tenure:
// exactly one taken, every other held naming its owner, holder and epoch.
func (h *controlHarness) race(handles int) {
	h.t.Helper()
	const racers = 16
	type answer struct {
		p       aPerson
		control coord.BrowserControl
		taken   coord.BrowserControlTaken
		err     error
	}
	l := newLaunch()
	answers := make([]answer, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		answers[i].p = newPerson(fmt.Sprintf("racer-%d", i))
		b := h.handle(i % handles)
		wg.Go(func() {
			<-start
			answers[i].control, answers[i].taken, answers[i].err = h.takeUntilDefinite(b, l.take(answers[i].p))
		})
	}
	close(start)
	h.await(&wg, fmt.Sprintf("%d people taking one browser at once", racers))

	winner := -1
	for i, a := range answers {
		switch {
		case a.err != nil:
			h.t.Fatalf("racer %d was never answered definitely: %v", i, a.err)
		case a.taken == coord.ControlTaken && winner >= 0:
			h.t.Fatalf("racers %d and %d both took one browser", winner, i)
		case a.taken == coord.ControlTaken:
			winner = i
		case a.taken != coord.ControlHeld:
			h.t.Fatalf("racer %d was answered %q, want %q or %q", i, a.taken, coord.ControlTaken, coord.ControlHeld)
		}
	}
	if winner < 0 {
		h.t.Fatalf("%d racers took one browser and none was answered %q", racers, coord.ControlTaken)
	}
	won, _ := answers[winner].control.Held()
	for i, a := range answers {
		if i != winner {
			h.requireHeldBy(fmt.Sprintf("racer %d's answer", i), a.control, answers[winner].p, won.Epoch)
		}
	}
	h.requireHeldBy("the record after the race", h.read(h.handle(0), l.launch), answers[winner].p, won.Epoch)
}

// watchControls starts a watch of b's browser controls that ends with the case.
func (h *controlHarness) watchControls(b BrowserControlStore) <-chan coord.BrowserControlWrite {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.ctx)
	h.t.Cleanup(cancel)
	writes, err := b.WatchBrowserControls(ctx)
	if err != nil {
		h.t.Fatalf("WatchBrowserControls: %v", err)
	}
	return writes
}

// requireControlWrite fails the case unless the watch's next write is want.
func (h *controlHarness) requireControlWrite(writes <-chan coord.BrowserControlWrite, what string,
	want coord.BrowserControlWrite) {

	h.t.Helper()
	select {
	case got, open := <-writes:
		switch {
		case !open:
			h.t.Fatalf("the watch closed before %s was heard", what)
		case got != want:
			h.t.Fatalf("%s was heard as %+v, want %+v", what, got, want)
		}
	case <-time.After(watchBound): //fixedwait:liveness
		h.t.Fatalf("%s was not heard within %v", what, watchBound)
	}
}

// handleOf is a seat handle of n bytes, of the three kinds of byte a handle
// holds: a letter, a digit and a hyphen.
func handleOf(n int) string {
	return strings.Repeat("ada-1815-", n)[:n]
}

// wrongOwners are the owners and epochs a renewal or an end of p's tenure at
// epoch must be refused for: another person, another session, another take,
// and p at another epoch.
func wrongOwners(p aPerson, epoch int64) []struct {
	what  string
	owner coord.BrowserControlOwner
	epoch int64
} {
	return []struct {
		what  string
		owner coord.BrowserControlOwner
		epoch int64
	}{
		{"another person", newPerson("grace").owner, epoch},
		{"the owner in another session", p.elsewhere().owner, epoch},
		{"the owner under another take", p.retake().owner, epoch},
		{"the owner at another epoch", p.owner, epoch + 1},
	}
}

// browserControlCases certify [coord.BrowserControls]: that a control is one
// owner's at a time, fenced by an epoch from the class's counter, judged on
// the store's clock, and that how each tenure ended reads back.
var browserControlCases = []controlCase{
	{"one_racer_takes_a_browser_and_the_other_is_told_who_holds_it", func(h *controlHarness) {
		h.race(1)
	}},

	{"a_retried_take_by_its_owner_is_the_same_tenure", func(h *controlHarness) {
		// A retried PUT is one take: the panel's retry after a lost answer
		// keeps the epoch its first attempt began, and its start.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		control, taken := h.takeOn(h.handle(0), l.take(ada), LongTTL)
		again, _ := control.Held()
		switch {
		case taken != coord.ControlKept:
			h.t.Fatalf("the owner's retried take answered %q, want %q", taken, coord.ControlKept)
		case again.Epoch != first.Epoch || again.Owner != ada.owner:
			h.t.Fatalf("the retried take holds %+v, want the first tenure at epoch %d", control.Current, first.Epoch)
		case !again.TakenAt.Equal(first.TakenAt):
			h.t.Fatalf("the retried take began at %v, want the first tenure's %v", again.TakenAt, first.TakenAt)
		}
	}},

	{"an_answered_tenure_keeps_its_mark_through_every_later_write_and_is_never_withdrawn", func(h *controlHarness) {
		// THE MARK IS WHAT A WITHDRAWAL IS REFUSED BY: a take's retry keeps the
		// tenure, so a write of it that dropped the mark would let a lost ask of
		// the take end a tenure another ask was answered for.
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), WindowTTL)
		if first.Answered {
			h.t.Fatal("a take's new tenure reads answered before anybody answered it")
		}
		control, answered := h.answerOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if !answered {
			h.t.Fatal("the owner's answer of its live tenure was refused")
		}
		h.requireAnswered("the answer, as written", control, ada, first.Epoch, true)
		// THE MARK HOLDS THE TENURE FOR ITS TTL, as every write of a lease does.
		h.lapsePast(WindowTTL)
		h.requireAnswered("the answered tenure past the take's TTL", h.read(h.handle(0), l.launch), ada,
			first.Epoch, true)
		before := h.mustHold(resource, ada.owner.Key())
		if control, answered = h.answerOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL); !answered {
			h.t.Fatal("a second answer of the answered tenure was refused")
		}
		h.requireAnswered("a second answer", control, ada, first.Epoch, true)
		h.requireUnchanged("a second answer, which has nothing to write", before, h.get(resource))
		control, taken := h.takeOn(h.handle(0), l.take(ada), LongTTL)
		if taken != coord.ControlKept {
			h.t.Fatalf("the owner's retried take answered %q, want %q", taken, coord.ControlKept)
		}
		h.requireAnswered("a retried take", control, ada, first.Epoch, true)
		control, renewed := h.renewOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if !renewed {
			h.t.Fatal("the owner's renewal was refused")
		}
		h.requireAnswered("a renewal", control, ada, first.Epoch, true)
		before = h.mustHold(resource, ada.owner.Key())
		control, withdrawn := h.withdrawOn(h.handle(0), l.launch, ada.owner, first.Epoch)
		if withdrawn {
			h.t.Fatal("an answered tenure was withdrawn")
		}
		h.requireAnswered("a refused withdrawal's answer", control, ada, first.Epoch, true)
		h.requireUnchanged("a refused withdrawal", before, h.get(resource))
		// ITS OWNER'S OWN END ENDS IT, and the end, carried forward, keeps the
		// mark; the next tenure has none.
		h.ended(l, ada, first.Epoch, coord.ControlReleased)
		if end := h.requireEnded("the owner's end", h.read(h.handle(0), l.launch), first.Epoch,
			coord.ControlReleased); !end.Answered {
			h.t.Fatal("the end of an answered tenure reads unanswered")
		}
		next := h.taken(l.take(newPerson("grace")), LongTTL)
		if next.Answered {
			h.t.Fatal("the next take's tenure reads answered")
		}
		if carried, _ := h.read(h.handle(0), l.launch).Of(first.Epoch); !carried.Answered {
			h.t.Fatalf("the carried end reads as %+v, want it answered", carried)
		}
	}},

	{"an_unanswered_tenure_is_withdrawn_released_and_is_then_answered_nothing", func(h *controlHarness) {
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), LongTTL)
		control, withdrawn := h.withdrawOn(h.handle(0), l.launch, ada.owner, first.Epoch)
		if !withdrawn {
			h.t.Fatal("the owner's withdrawal of its unanswered tenure was refused")
		}
		written := h.requireEnded("the withdrawal, as written", control, first.Epoch, coord.ControlReleased)
		read := h.requireEnded("the withdrawal, read back", h.read(h.handle(0), l.launch), first.Epoch,
			coord.ControlReleased)
		if !read.EndedAt.Equal(written.EndedAt) || read.Answered {
			h.t.Fatalf("the withdrawal was answered %+v and reads back %+v", written, read)
		}
		h.mustBeUnheld(resource)
		control, answered := h.answerOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if answered {
			h.t.Fatal("a withdrawn tenure was answered")
		}
		h.requireEnded("a refused answer's answer", control, first.Epoch, coord.ControlReleased)
		if _, withdrawn = h.withdrawOn(h.handle(0), l.launch, ada.owner, first.Epoch); withdrawn {
			h.t.Fatal("a withdrawn tenure was withdrawn again")
		}
		// THE SAME TAKE ASKED AGAIN IS TAKEN AFRESH, as a lapse's is.
		if again := h.taken(l.take(ada), LongTTL); again.Epoch <= first.Epoch || again.Answered {
			h.t.Fatalf("the take asked again holds %+v, want a new unanswered tenure past epoch %d", again,
				first.Epoch)
		}
	}},

	{"a_take_asked_again_once_its_answered_tenure_ended_is_answered_that_end_and_writes_nothing",
		func(h *controlHarness) {
			// A TAKE IS ONE GESTURE: asked again once the hold an ask of it was
			// answered for has ended, however it ended, it begins no second hold,
			// through whichever handle.
			for _, by := range coord.BrowserControlEnds {
				l, ada := newLaunch(), newPerson("ada")
				first := h.taken(l.take(ada), LongTTL)
				if by == coord.ControlLapsed {
					h.answered(l, ada, first.Epoch, ShortTTL)
					h.lapse()
				} else {
					h.answered(l, ada, first.Epoch, LongTTL)
					h.ended(l, ada, first.Epoch, by)
				}
				before := h.read(h.handle(0), l.launch)
				for i := range h.handles {
					control, taken := h.takeOn(h.handle(i), l.take(ada), LongTTL)
					h.requireOver(fmt.Sprintf("a take asked again once its tenure ended %s, through handle %d",
						by, i), control, taken, ada, first.Epoch, by)
				}
				h.requireSameRecord("takes asked again once their tenure ended "+string(by), before,
					h.read(h.handle(0), l.launch))
				h.mustBeUnheld(coord.BrowserControlResource(l.launch))
			}
		}},

	{"an_answered_end_answers_the_take_whoever_holds_the_browser_while_the_record_carries_it_spent",
		func(h *controlHarness) {
			// THE ANSWER IS THE GESTURE'S, so another owner's hold does not turn
			// it into held; and it lasts as long as the record carries the take
			// spent, past the four ends a box tells: through
			// coord.MaxBrowserControlSpent later marked tenures, the next take
			// carrying it out, after which the take is answered as any take the
			// record holds nothing of.
			l, ada := newLaunch(), newPerson("ada")
			resource := coord.BrowserControlResource(l.launch)
			first := h.taken(l.take(ada), LongTTL)
			h.answered(l, ada, first.Epoch, LongTTL)
			h.ended(l, ada, first.Epoch, coord.ControlReleased)
			for i := range coord.MaxBrowserControlSpent {
				later := newPerson(fmt.Sprintf("later-%d", i))
				held := h.taken(l.take(later), LongTTL)
				h.answered(l, later, held.Epoch, LongTTL)
				before := h.mustHold(resource, later.owner.Key())
				control, taken := h.takeOn(h.handle(i), l.take(ada), LongTTL)
				what := fmt.Sprintf("the take asked again while later tenure %d holds the browser", i)
				h.requireOver(what, control, taken, ada, first.Epoch, coord.ControlReleased)
				h.requireHeldBy(what, control, later, held.Epoch)
				h.requireUnchanged(what, before, h.get(resource))
				h.ended(l, later, held.Epoch, coord.ControlReleased)
			}
			control, taken := h.takeOn(h.handle(0), l.take(ada), LongTTL)
			h.requireOver("the take asked again over the last later tenure's end", control, taken, ada,
				first.Epoch, coord.ControlReleased)
			next := newPerson("next")
			held := h.taken(l.take(next), LongTTL)
			if end, carried := h.read(h.handle(0), l.launch).AnsweredEnd(ada.owner); carried {
				h.t.Fatalf("the record past %d later marked tenures still carries the answered end at epoch %d",
					coord.MaxBrowserControlSpent, end.Epoch)
			}
			control, taken = h.takeOn(h.handle(0), l.take(ada), LongTTL)
			if taken != coord.ControlHeld {
				h.t.Fatalf("the take asked again once its end was carried out answered %q while another holds "+
					"the browser, want %q", taken, coord.ControlHeld)
			}
			h.requireHeldBy("the take asked again once its end was carried out", control, next, held.Epoch)
			h.ended(l, next, held.Epoch, coord.ControlReleased)
			if again := h.taken(l.take(ada), LongTTL); again.Epoch <= held.Epoch {
				h.t.Fatalf("the take asked again once its end was carried out holds epoch %d, want past %d",
					again.Epoch, held.Epoch)
			}
		}},

	{"no_tenure_that_ended_unanswered_carries_an_answered_end_out", func(h *controlHarness) {
		// ONLY A MARKED TENURE SPENDS ITS TAKE, so the tenures that end unmarked
		// (a failed ask's withdrawn one, as when a store flaps, a lapse or an
		// end nobody was answered for) push no spent take out however many
		// follow it, past both the ends' bound and the spent takes'.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		h.answered(l, ada, first.Epoch, LongTTL)
		h.ended(l, ada, first.Epoch, coord.ControlReleased)
		bo := newPerson("bo")
		for i := range coord.MaxBrowserControlSpent + coord.MaxBrowserControlEnds + 1 {
			bo = bo.retake()
			switch i % 3 {
			case 0:
				held := h.taken(l.take(bo), LongTTL)
				if _, withdrawn := h.withdrawOn(h.handle(i), l.launch, bo.owner, held.Epoch); !withdrawn {
					h.t.Fatalf("the withdrawal of unanswered tenure %d was refused", i)
				}
			case 1:
				h.taken(l.take(bo), ShortTTL)
				h.lapse()
			default:
				held := h.taken(l.take(bo), LongTTL)
				h.ended(l, bo, held.Epoch, coord.ControlJobEnded)
			}
			control, taken := h.takeOn(h.handle(i), l.take(ada), LongTTL)
			h.requireOver(fmt.Sprintf("the take asked again after %d unanswered tenures", i+1), control, taken,
				ada, first.Epoch, coord.ControlReleased)
		}
	}},

	{"a_take_whose_tenure_ended_unanswered_is_taken_afresh", func(h *controlHarness) {
		// NOBODY WAS ANSWERED FOR IT, so the gesture is still owed its answer:
		// a lapse or an end of a tenure no ask marked is no answer to a take.
		for _, by := range []coord.BrowserControlEnd{coord.ControlLapsed, coord.ControlJobEnded} {
			l, ada := newLaunch(), newPerson("ada")
			var first coord.BrowserControlTenure
			if by == coord.ControlLapsed {
				first = h.taken(l.take(ada), ShortTTL)
				h.lapse()
			} else {
				first = h.taken(l.take(ada), LongTTL)
				h.ended(l, ada, first.Epoch, by)
			}
			again := h.taken(l.take(ada), LongTTL)
			if again.Epoch <= first.Epoch || again.Answered {
				h.t.Fatalf("the take asked again once its unanswered tenure ended %s holds %+v, want a new "+
					"unanswered tenure past epoch %d", by, again, first.Epoch)
			}
			h.requireEnded("the unanswered tenure the take began afresh over", h.read(h.handle(0), l.launch),
				first.Epoch, by)
		}
	}},

	{"a_take_racing_the_end_of_its_answered_tenure_is_kept_or_ended_and_never_taken", func(h *controlHarness) {
		// DECIDED ON THE RECORD ITS CLAIM WRITES OVER: a take that read the
		// tenure live writes at that record's revision, which the end's write
		// refuses or follows; one that read it ended writes nothing. Either way
		// no second tenure begins, whichever handle each goes through.
		const rounds = 16
		for round := range rounds {
			l, ada := newLaunch(), newPerson("ada")
			first := h.taken(l.take(ada), LongTTL)
			h.answered(l, ada, first.Epoch, LongTTL)
			var (
				wg              sync.WaitGroup
				control         coord.BrowserControl
				taken           coord.BrowserControlTaken
				ended           bool
				takeErr, endErr error
			)
			start := make(chan struct{})
			wg.Go(func() {
				<-start
				control, taken, takeErr = untilDefinite(h.ctx, func() (coord.BrowserControl,
					coord.BrowserControlTaken, error) {
					return h.handle(round).TakeBrowserControl(h.ctx, l.take(ada), LongTTL)
				})
			})
			wg.Go(func() {
				<-start
				_, ended, endErr = untilDefinite(h.ctx, func() (coord.BrowserControl, bool, error) {
					return h.handle(round+1).EndBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch,
						coord.ControlReleased)
				})
			})
			close(start)
			h.await(&wg, "a take and the end of its answered tenure at once")
			what := fmt.Sprintf("round %d", round)
			switch {
			case takeErr != nil || endErr != nil:
				h.t.Fatalf("%s was never answered definitely: take %v, end %v", what, takeErr, endErr)
			case !ended:
				h.t.Fatalf("%s: the owner's end of its live tenure was refused", what)
			case taken == coord.ControlKept:
				h.requireAnswered(what+", kept", control, ada, first.Epoch, true)
			default:
				h.requireOver(what+", ended", control, taken, ada, first.Epoch, coord.ControlReleased)
			}
			read := h.read(h.handle(round+2), l.launch)
			if end := h.requireEnded(what+", read back", read, first.Epoch, coord.ControlReleased); read.Current == nil ||
				read.Current.Epoch != first.Epoch || !end.Answered {
				h.t.Fatalf("%s: the record holds %+v, want the answered tenure at epoch %d, ended, and no other",
					what, read.Current, first.Epoch)
			}
		}
	}},

	{"only_the_owner_answers_or_withdraws_and_only_at_its_live_epoch", func(h *controlHarness) {
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), WindowTTL)
		before := h.mustHold(resource, ada.owner.Key())
		for _, wrong := range wrongOwners(ada, first.Epoch) {
			control, answered := h.answerOn(h.handle(0), l.launch, wrong.owner, wrong.epoch, LongTTL)
			if answered {
				h.t.Fatalf("an answer by %s was granted", wrong.what)
			}
			h.requireAnswered("a refused answer's answer", control, ada, first.Epoch, false)
			control, withdrawn := h.withdrawOn(h.handle(0), l.launch, wrong.owner, wrong.epoch)
			if withdrawn {
				h.t.Fatalf("a withdrawal by %s was granted", wrong.what)
			}
			h.requireAnswered("a refused withdrawal's answer", control, ada, first.Epoch, false)
			h.requireUnchanged("an answer and a withdrawal by "+wrong.what, before, h.get(resource))
		}
		// A LAPSED TENURE is neither: only a take, at a new epoch, comes back.
		h.lapsePast(WindowTTL)
		control, answered := h.answerOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if answered {
			h.t.Fatal("a lapsed tenure was answered")
		}
		h.requireEnded("a lapsed tenure's refused answer", control, first.Epoch, coord.ControlLapsed)
		if _, withdrawn := h.withdrawOn(h.handle(0), l.launch, ada.owner, first.Epoch); withdrawn {
			h.t.Fatal("a lapsed tenure was withdrawn")
		}
		h.mustBeUnheld(resource)
	}},

	{"an_answer_and_a_withdrawal_racing_one_tenure_never_both_land", func(h *controlHarness) {
		// THE LINEARIZATION POINT OF A TAKE'S RETRY: each is one
		// compare-and-set on the record, whichever handle, and so whichever
		// member, it goes through, so exactly one lands.
		const rounds = 16
		for round := range rounds {
			l, ada := newLaunch(), newPerson("ada")
			first := h.taken(l.take(ada), LongTTL)
			var (
				wg                  sync.WaitGroup
				answered, withdrawn bool
				answerErr, endErr   error
			)
			start := make(chan struct{})
			wg.Go(func() {
				<-start
				_, answered, answerErr = untilDefinite(h.ctx, func() (coord.BrowserControl, bool, error) {
					return h.handle(round).AnswerBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch, LongTTL)
				})
			})
			wg.Go(func() {
				<-start
				_, withdrawn, endErr = untilDefinite(h.ctx, func() (coord.BrowserControl, bool, error) {
					return h.handle(round+1).WithdrawBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch)
				})
			})
			close(start)
			h.await(&wg, "an answer and a withdrawal of one tenure at once")
			switch read := h.read(h.handle(round+2), l.launch); {
			case answerErr != nil || endErr != nil:
				h.t.Fatalf("round %d was never answered definitely: answer %v, withdrawal %v", round, answerErr,
					endErr)
			case answered == withdrawn:
				h.t.Fatalf("round %d: answered %v and withdrawn %v, want exactly one", round, answered, withdrawn)
			case answered:
				h.requireAnswered(fmt.Sprintf("round %d, answered", round), read, ada, first.Epoch, true)
			default:
				if end := h.requireEnded(fmt.Sprintf("round %d, withdrawn", round), read, first.Epoch,
					coord.ControlReleased); end.Answered {
					h.t.Fatalf("round %d: the withdrawn tenure reads answered", round)
				}
			}
		}
	}},

	{"the_same_person_under_another_take_or_session_is_held_against_them", func(h *controlHarness) {
		// TWO TABS ARE TWO OWNERS: one cookie, two takes. Answered kept, the
		// second tab would hold the first's epoch and its input be answered
		// from the record of the first's.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		for what, other := range map[string]aPerson{
			"another take in the same session": ada.retake(),
			"the same take in another session": ada.elsewhere(),
		} {
			control, taken := h.takeOn(h.handle(0), l.take(other), LongTTL)
			if taken != coord.ControlHeld {
				h.t.Fatalf("%s answered %q, want %q", what, taken, coord.ControlHeld)
			}
			h.requireHeldBy(what, control, ada, first.Epoch)
		}
	}},

	{"a_lapsed_control_is_taken_over_at_a_higher_epoch_and_reads_lapsed", func(h *controlHarness) {
		l, ada, grace := newLaunch(), newPerson("ada"), newPerson("grace")
		first := h.taken(l.take(ada), ShortTTL)
		h.lapse()
		second := h.taken(l.take(grace), LongTTL)
		if second.Epoch <= first.Epoch {
			h.t.Fatalf("the takeover holds epoch %d, not past the lapsed tenure's %d", second.Epoch, first.Epoch)
		}
		lapsed := h.requireEnded("the lapsed tenure", h.read(h.handle(0), l.launch), first.Epoch, coord.ControlLapsed)
		if lapsed.Owner != ada.owner || lapsed.Holder != ada.holder {
			h.t.Fatalf("the lapsed tenure reads as %+v, want Ada's", lapsed)
		}
	}},

	{"only_the_owner_renews_and_only_at_its_epoch", func(h *controlHarness) {
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), WindowTTL)
		before := h.mustHold(resource, ada.owner.Key())
		for _, wrong := range wrongOwners(ada, first.Epoch) {
			control, renewed := h.renewOn(h.handle(0), l.launch, wrong.owner, wrong.epoch, LongTTL)
			if renewed {
				h.t.Fatalf("a renewal by %s was granted", wrong.what)
			}
			h.requireHeldBy("a refused renewal's answer", control, ada, first.Epoch)
			h.stillLive(resource)
			h.requireUnchanged("a renewal by "+wrong.what, before, h.get(resource))
		}
		control, renewed := h.renewOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if !renewed {
			h.t.Fatal("the owner's renewal of its live tenure was refused")
		}
		h.requireHeldBy("the owner's renewal, as written", control, ada, first.Epoch)
		h.lapsePast(WindowTTL)
		h.requireHeldBy("the renewed tenure past its first TTL", h.read(h.handle(0), l.launch), ada, first.Epoch)
	}},

	{"a_lapsed_tenure_cannot_be_renewed_and_says_it_lapsed", func(h *controlHarness) {
		// A renewal across a lapse would re-cover a gap nothing held: only a
		// take, at a new epoch, comes back from one.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), ShortTTL)
		h.lapse()
		control, renewed := h.renewOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL)
		if renewed {
			h.t.Fatal("a lapsed tenure was renewed")
		}
		h.requireEnded("a refused renewal's answer", control, first.Epoch, coord.ControlLapsed)
		h.mustBeUnheld(coord.BrowserControlResource(l.launch))
	}},

	{"only_the_owner_ends_its_tenure_and_the_end_keeps_its_cause", func(h *controlHarness) {
		// A hand-back, since a tombstone that names no cause reads as released.
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), LongTTL)
		before := h.mustHold(resource, ada.owner.Key())
		for _, wrong := range wrongOwners(ada, first.Epoch) {
			control, ended := h.endOn(h.handle(0), l.launch, wrong.owner, wrong.epoch, coord.ControlHandedBack)
			if ended {
				h.t.Fatalf("an end by %s was granted", wrong.what)
			}
			h.requireHeldBy("a refused end's answer", control, ada, first.Epoch)
			h.requireUnchanged("an end by "+wrong.what, before, h.get(resource))
		}
		control, ended := h.endOn(h.handle(0), l.launch, ada.owner, first.Epoch, coord.ControlHandedBack)
		if !ended {
			h.t.Fatal("the owner's end of its live tenure was refused")
		}
		answered := h.requireEnded("the owner's end, as written", control, first.Epoch, coord.ControlHandedBack)
		read := h.requireEnded("the owner's end, read back", h.read(h.handle(0), l.launch), first.Epoch,
			coord.ControlHandedBack)
		if !read.EndedAt.Equal(answered.EndedAt) {
			h.t.Fatalf("the end was answered at %v and reads back at %v", answered.EndedAt, read.EndedAt)
		}
		h.mustBeUnheld(resource)
		control, ended = h.endOn(h.handle(0), l.launch, ada.owner, first.Epoch, coord.ControlReleased)
		if ended {
			h.t.Fatal("an ended tenure was ended again")
		}
		h.requireEnded("a second end's answer", control, first.Epoch, coord.ControlHandedBack)
	}},

	{"every_written_cause_reads_back_and_a_lapse_is_never_written", func(h *controlHarness) {
		for _, by := range coord.BrowserControlEnds {
			if !by.Written() {
				continue
			}
			l, ada := newLaunch(), newPerson("ada")
			first := h.taken(l.take(ada), LongTTL)
			h.ended(l, ada, first.Epoch, by)
			h.requireEnded("an end written as "+string(by), h.read(h.handle(0), l.launch), first.Epoch, by)
		}
		// A LAPSE IS THE STORE'S TO READ: written by a node, it would say a
		// tenure ran out that the store still holds.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		for _, by := range []coord.BrowserControlEnd{coord.ControlLapsed, "expired", ""} {
			_, ended, err := h.handle(0).EndBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch, by)
			if err == nil || ended || errors.Is(err, coord.ErrUnavailable) {
				h.t.Fatalf("an end as %q answered (%v, %v), want an error naming a caller's mistake", by, ended, err)
			}
			h.requireHeldBy("the tenure after an end as "+string(by), h.read(h.handle(0), l.launch), ada, first.Epoch)
		}
	}},

	{"an_end_stays_readable_after_a_ttl_and_through_four_later_tenures", func(h *controlHarness) {
		type end struct {
			p     aPerson
			epoch int64
			by    coord.BrowserControlEnd
		}
		l := newLaunch()
		var ends []end
		endAs := func(name string, by coord.BrowserControlEnd, ttl time.Duration) {
			p := newPerson(name)
			t := h.taken(l.take(p), ttl)
			h.ended(l, p, t.Epoch, by)
			ends = append(ends, end{p, t.Epoch, by})
		}
		endAs("one", coord.ControlReleased, LongTTL)
		endAs("two", coord.ControlHandedBack, LongTTL)
		three := newPerson("three")
		lapsed := h.taken(l.take(three), ShortTTL)
		h.lapse()
		ends = append(ends, end{three, lapsed.Epoch, coord.ControlLapsed})
		endAs("four", coord.ControlIdle, LongTTL)
		endAs("five", coord.ControlRevoked, WindowTTL)
		// AFTER A TTL the newest end is still the record's own.
		h.lapsePast(WindowTTL)
		h.requireEnded("the newest end, a TTL later", h.read(h.handle(0), l.launch), ends[4].epoch,
			coord.ControlRevoked)

		six := newPerson("six")
		live := h.taken(l.take(six), LongTTL)
		control := h.read(h.handle(0), l.launch)
		h.requireHeldBy("the sixth take", control, six, live.Epoch)
		if len(control.Earlier) != coord.MaxBrowserControlEnds {
			h.t.Fatalf("the record carries %d ends, want the %d newest", len(control.Earlier),
				coord.MaxBrowserControlEnds)
		}
		for i, got := range control.Earlier {
			want := ends[len(ends)-1-i]
			if got.Epoch != want.epoch || got.Owner != want.p.owner {
				h.t.Fatalf("carried end %d is epoch %d of %s, want %d of %s, newest first", i, got.Epoch,
					got.Owner.Key(), want.epoch, want.p.owner.Key())
			}
			h.requireEnded(fmt.Sprintf("carried end %d", i), control, want.epoch, want.by)
		}
		if t, ok := control.Of(ends[0].epoch); ok {
			h.t.Fatalf("the fifth end back is still carried: %+v", t)
		}
	}},

	{"every_browser_control_mints_from_its_class_counter", func(h *controlHarness) {
		// A COUNTER PER LAUNCH would leave a record per launch for ever, and
		// start every launch's tokens at 1.
		first, second := newLaunch(), newLaunch()
		var highest int64
		for i := range 3 {
			p := newPerson(fmt.Sprintf("person-%d", i))
			t := h.taken(first.take(p), LongTTL)
			h.ended(first, p, t.Epoch, coord.ControlReleased)
			highest = max(highest, t.Epoch)
		}
		next := h.taken(second.take(newPerson("grace")), LongTTL)
		if next.Epoch <= highest {
			h.t.Fatalf("a second launch's first take holds epoch %d, not past the first launch's %d", next.Epoch,
				highest)
		}
	}},

	{"a_write_to_a_control_wakes_the_watch_with_its_launch", func(h *controlHarness) {
		writes := h.watchControls(h.handle(0))
		h.claim(coord.SeatResource(seatID("ceo")), coord.AcquireOptions{Owner: "node-a/1", TTL: LongTTL})
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		write := coord.BrowserControlWrite{Launch: l.launch, Epoch: first.Epoch}
		h.requireControlWrite(writes, "the take", write)
		if _, answered := h.answerOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL); !answered {
			h.t.Fatal("the owner's answer was refused")
		}
		h.requireControlWrite(writes, "the answer", write)
		if _, renewed := h.renewOn(h.handle(0), l.launch, ada.owner, first.Epoch, LongTTL); !renewed {
			h.t.Fatal("the owner's renewal was refused")
		}
		h.requireControlWrite(writes, "the renewal", write)
		h.ended(l, ada, first.Epoch, coord.ControlHandedBack)
		h.requireControlWrite(writes, "the end", write)
	}},

	{"a_control_keeps_its_launch_turn_seat_owner_and_holder_whole", func(h *controlHarness) {
		l := newLaunch()
		ada := newPerson(handleOf(iam.MaxLogin))
		first := h.taken(l.take(ada), LongTTL)
		control := h.read(h.handle(0), l.launch)
		if control.Turn != l.turn || control.Seat != l.seat {
			h.t.Fatalf("the record names turn %s and seat %s, want %s and %s", control.Turn, control.Seat,
				l.turn, l.seat)
		}
		h.requireHeldBy("the live tenure, read back", control, ada, first.Epoch)
		h.ended(l, ada, first.Epoch, coord.ControlHandedBack)
		h.taken(l.take(newPerson("grace")), LongTTL)
		carried, ok := h.read(h.handle(0), l.launch).Of(first.Epoch)
		if !ok || carried.Owner != ada.owner || carried.Holder != ada.holder {
			h.t.Fatalf("the carried end reads as %+v, want Ada's whole", carried)
		}
	}},

	{"a_take_that_breaks_the_records_rules_writes_nothing", func(h *controlHarness) {
		l, ada := newLaunch(), newPerson("ada")
		for _, bad := range []struct {
			what string
			edit func(*coord.BrowserControlTake)
			ttl  time.Duration
		}{
			{"a nil launch", func(t *coord.BrowserControlTake) { t.Launch = uuid.Nil }, LongTTL},
			{"a nil turn", func(t *coord.BrowserControlTake) { t.Turn = uuid.Nil }, LongTTL},
			{"a nil seat", func(t *coord.BrowserControlTake) { t.Seat = uuid.Nil }, LongTTL},
			{"a nil person", func(t *coord.BrowserControlTake) { t.Owner.Person = uuid.Nil }, LongTTL},
			{"a nil take", func(t *coord.BrowserControlTake) { t.Owner.Take = uuid.Nil }, LongTTL},
			{"a machine token", func(t *coord.BrowserControlTake) {
				t.Owner.Credential = iam.MachineTokenName(uuid.NewString())
			}, LongTTL},
			{"no credential", func(t *coord.BrowserControlTake) { t.Owner.Credential = "" }, LongTTL},
			{"no holder seat", func(t *coord.BrowserControlTake) { t.Holder.Seat = "" }, LongTTL},
			{"a holder seat a byte past iam.MaxLogin", func(t *coord.BrowserControlTake) {
				t.Holder.Seat = handleOf(iam.MaxLogin + 1)
			}, LongTTL},
			{"a person's login for a holder seat", func(t *coord.BrowserControlTake) { t.Holder.Seat = "ada.lovelace" },
				LongTTL},
			{"a machine's handle for a holder seat", func(t *coord.BrowserControlTake) { t.Holder.Seat = "ci:release" },
				LongTTL},
			{"a display name for a holder seat", func(t *coord.BrowserControlTake) { t.Holder.Seat = "Ada Lovelace" },
				LongTTL},
			{"a TTL of zero", nil, 0},
			{"a TTL past coord.MaxDutyTTL", nil, coord.MaxDutyTTL + time.Second},
		} {
			take := l.take(ada)
			if bad.edit != nil {
				bad.edit(&take)
			}
			_, taken, err := h.handle(0).TakeBrowserControl(h.ctx, take, bad.ttl)
			switch {
			case err == nil:
				h.t.Fatalf("a take with %s was answered %q, want an error", bad.what, taken)
			case errors.Is(err, coord.ErrUnavailable):
				h.t.Fatalf("a take with %s answered %v: a caller's mistake read as an outage", bad.what, err)
			}
			if live := h.listLive(coord.ClassBrowserControl); len(live) != 0 {
				h.t.Fatalf("a take with %s left %v held", bad.what, resources(live))
			}
			if _, found, err := h.handle(0).BrowserControl(h.ctx, l.launch); err != nil || found {
				h.t.Fatalf("a take with %s left a record: (%v, %v)", bad.what, found, err)
			}
		}
	}},

	{"a_renewal_end_or_read_that_breaks_the_records_rules_is_an_error_and_writes_nothing", func(h *controlHarness) {
		// A CALLER'S MISTAKE IS AN ERROR, NEVER "NOT LIVE FOR THAT OWNER": sent
		// on, a renewal at epoch 0 or by a machine token finds no such tenure
		// and is answered a definite false, which its caller reads as control
		// lost rather than as its own bug.
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), LongTTL)
		before := h.mustHold(resource, ada.owner.Key())
		mistaken := func(what string, answered bool, err error) {
			h.t.Helper()
			switch {
			case err == nil || answered:
				h.t.Fatalf("%s answered (%v, %v), want an error", what, answered, err)
			case errors.Is(err, coord.ErrUnavailable):
				h.t.Fatalf("%s answered %v: a caller's mistake read as an outage", what, err)
			}
			h.requireUnchanged(what, before, h.get(resource))
		}
		owner := func(edit func(*coord.BrowserControlOwner)) coord.BrowserControlOwner {
			o := ada.owner
			edit(&o)
			return o
		}
		for _, bad := range []struct {
			what   string
			launch uuid.UUID
			owner  coord.BrowserControlOwner
			epoch  int64
		}{
			{"a nil launch", uuid.Nil, ada.owner, first.Epoch},
			{"epoch 0", l.launch, ada.owner, 0},
			{"a nil person", l.launch, owner(func(o *coord.BrowserControlOwner) { o.Person = uuid.Nil }), first.Epoch},
			{"a nil take", l.launch, owner(func(o *coord.BrowserControlOwner) { o.Take = uuid.Nil }), first.Epoch},
			{"a machine token", l.launch, owner(func(o *coord.BrowserControlOwner) {
				o.Credential = iam.MachineTokenName(uuid.NewString())
			}), first.Epoch},
			{"no credential", l.launch, owner(func(o *coord.BrowserControlOwner) { o.Credential = "" }), first.Epoch},
		} {
			_, renewed, err := h.handle(0).RenewBrowserControl(h.ctx, bad.launch, bad.owner, bad.epoch, LongTTL)
			mistaken("a renewal with "+bad.what, renewed, err)
			_, ended, err := h.handle(0).EndBrowserControl(h.ctx, bad.launch, bad.owner, bad.epoch,
				coord.ControlReleased)
			mistaken("an end with "+bad.what, ended, err)
			_, answered, err := h.handle(0).AnswerBrowserControl(h.ctx, bad.launch, bad.owner, bad.epoch, LongTTL)
			mistaken("an answer with "+bad.what, answered, err)
			_, withdrawn, err := h.handle(0).WithdrawBrowserControl(h.ctx, bad.launch, bad.owner, bad.epoch)
			mistaken("a withdrawal with "+bad.what, withdrawn, err)
		}
		for _, ttl := range []time.Duration{0, coord.MaxDutyTTL + time.Second} {
			_, renewed, err := h.handle(0).RenewBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch, ttl)
			mistaken(fmt.Sprintf("a renewal for %v", ttl), renewed, err)
			_, answered, err := h.handle(0).AnswerBrowserControl(h.ctx, l.launch, ada.owner, first.Epoch, ttl)
			mistaken(fmt.Sprintf("an answer for %v", ttl), answered, err)
		}
		_, found, err := h.handle(0).BrowserControl(h.ctx, uuid.Nil)
		mistaken("a read of a nil launch", found, err)
		h.requireHeldBy("the tenure after every mistaken call", h.read(h.handle(0), l.launch), ada, first.Epoch)
	}},

	{"a_control_is_a_lease_the_lease_surface_agrees_with", func(h *controlHarness) {
		l, ada := newLaunch(), newPerson("ada")
		resource := coord.BrowserControlResource(l.launch)
		first := h.taken(l.take(ada), LongTTL)
		lease := h.mustHold(resource, ada.owner.Key())
		if lease.Epoch != first.Epoch {
			h.t.Fatalf("the lease is at epoch %d and the control at %d", lease.Epoch, first.Epoch)
		}
		h.requireResources("the live browser controls", h.listLive(coord.ClassBrowserControl), resource)
		if owner, err := coord.Holder(h.ctx, h.b, resource); err != nil || owner != ada.owner.Key() {
			h.t.Fatalf("coord.Holder = (%q, %v), want %q", owner, err, ada.owner.Key())
		}
		left, err := coord.TimeLeft(h.ctx, h.b, coord.ClassBrowserControl)
		if err != nil {
			h.t.Fatalf("coord.TimeLeft(%s): %v", coord.ClassBrowserControl, err)
		}
		if d := left(*lease); d <= 0 || d > LongTTL {
			h.t.Fatalf("a control taken for %v has %v left on the store's clock", LongTTL, d)
		}
		h.ended(l, ada, first.Epoch, coord.ControlReleased)
		h.requireResources("the live browser controls after the end", h.listLive(coord.ClassBrowserControl))
		if owner, err := coord.Holder(h.ctx, h.b, resource); err != nil || owner != "" {
			h.t.Fatalf("coord.Holder after the end = (%q, %v), want nobody", owner, err)
		}
	}},

	{"a_take_on_one_handle_is_held_on_another_and_its_end_reads_whole_there", func(h *controlHarness) {
		// SHARED: each verb through another handle, which on a replicated
		// store is another member.
		l, ada, grace := newLaunch(), newPerson("ada"), newPerson("grace")
		control, taken := h.takeOn(h.handle(0), l.take(ada), LongTTL)
		first, _ := control.Held()
		if taken != coord.ControlTaken {
			h.t.Fatalf("the first take answered %q", taken)
		}
		control, taken = h.takeOn(h.handle(1), l.take(grace), LongTTL)
		if taken != coord.ControlHeld {
			h.t.Fatalf("a take through another handle answered %q, want %q", taken, coord.ControlHeld)
		}
		h.requireHeldBy("a take through another handle", control, ada, first.Epoch)
		h.requireHeldBy("a read through a third", h.read(h.handle(2), l.launch), ada, first.Epoch)
		if _, ended := h.endOn(h.handle(1), l.launch, ada.owner, first.Epoch, coord.ControlHandedBack); !ended {
			h.t.Fatal("the owner's end through another handle was refused")
		}
		read := h.read(h.handle(2), l.launch)
		h.requireEnded("the end, read through a third handle", read, first.Epoch, coord.ControlHandedBack)
		if _, held := read.Held(); held {
			h.t.Fatalf("an ended control reads as held: %+v", read.Current)
		}
	}},

	{"two_handles_racing_one_launch_never_both_hold_it", func(h *controlHarness) {
		h.race(len(h.handles))
	}},

	{"every_verb_answers_a_store_it_cannot_reach_as_unknown", func(h *controlHarness) {
		// A context that has ended stands in for a store the call could not
		// reach. No verb may answer definitely: false, nothing found and no
		// write are facts about who holds a browser, which it does not know.
		l, ada := newLaunch(), newPerson("ada")
		first := h.taken(l.take(ada), LongTTL)
		ctx, cancel := context.WithCancel(h.ctx)
		cancel()
		b := h.handle(0)
		for _, v := range []struct {
			name string
			call func() (bool, error)
		}{
			{"TakeBrowserControl", func() (bool, error) {
				_, taken, err := b.TakeBrowserControl(ctx, l.take(ada), LongTTL)
				return taken != "", err
			}},
			{"RenewBrowserControl", func() (bool, error) {
				_, renewed, err := b.RenewBrowserControl(ctx, l.launch, ada.owner, first.Epoch, LongTTL)
				return renewed, err
			}},
			{"EndBrowserControl", func() (bool, error) {
				_, ended, err := b.EndBrowserControl(ctx, l.launch, ada.owner, first.Epoch, coord.ControlReleased)
				return ended, err
			}},
			{"AnswerBrowserControl", func() (bool, error) {
				_, answered, err := b.AnswerBrowserControl(ctx, l.launch, ada.owner, first.Epoch, LongTTL)
				return answered, err
			}},
			{"WithdrawBrowserControl", func() (bool, error) {
				_, withdrawn, err := b.WithdrawBrowserControl(ctx, l.launch, ada.owner, first.Epoch)
				return withdrawn, err
			}},
			{"BrowserControl", func() (bool, error) {
				_, found, err := b.BrowserControl(ctx, l.launch)
				return found, err
			}},
			{"WatchBrowserControls", func() (bool, error) {
				writes, err := b.WatchBrowserControls(ctx)
				return writes != nil, err
			}},
		} {
			answered, err := v.call()
			if err == nil || !errors.Is(err, coord.ErrUnavailable) || answered {
				h.t.Fatalf("%s on a store it could not reach answered (%v, %v), want only an error wrapping "+
					"coord.ErrUnavailable", v.name, answered, err)
			}
		}
		h.requireHeldBy("the tenure after every verb failed", h.read(b, l.launch), ada, first.Epoch)
	}},
}
