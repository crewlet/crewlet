package control

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
)

// end has the owner of launch's tenure at epoch end it as by on s, as the
// node serving them, or the job's own idle, would.
func end(t *testing.T, s *store, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
	by coord.BrowserControlEnd) {
	t.Helper()
	if _, ended, err := s.EndBrowserControl(t.Context(), launch, owner, epoch, by); err != nil || !ended {
		t.Fatalf("end launch %s's browser at epoch %d as %s: %v, %v", launch, epoch, by, ended, err)
	}
}

// endedOf is the ended command a job queues for epoch, in words, numbered seq.
func endedOf(seq, epoch int64, words string) browser.Command {
	return browser.Command{Seq: seq, Kind: browser.CommandEnded, Epoch: epoch, Words: words}
}

// toldOf is the told command a job queues for epoch, numbered seq: a wait
// told the model of its end.
func toldOf(seq, epoch int64) browser.Command {
	return browser.Command{Seq: seq, Kind: browser.CommandTold, Epoch: epoch}
}

// tenureAt is the tenure of launch's lease on s that e, an end a wait
// answered, tells of: the one whose holder, start, end and how it ended it
// names, each tenure a case reads this way held by a seat of its own.
func tenureAt(t *testing.T, s *store, launch uuid.UUID, e End) coord.BrowserControlTenure {
	t.Helper()
	control, found, err := s.Backend.BrowserControl(t.Context(), launch)
	if err != nil || !found {
		t.Fatalf("read launch %s's browser control: %v, %v", launch, found, err)
	}
	tenures := control.Earlier
	if control.Current != nil {
		tenures = append(slices.Clone(tenures), *control.Current)
	}
	for _, tenure := range tenures {
		if tenure.Holder.Seat == e.By && tenure.TakenAt.Equal(e.From) && tenure.EndedAt.Equal(e.To) &&
			tenure.EndedBy == e.EndedBy && tenure.Ended() {
			return tenure
		}
	}
	t.Fatalf("launch %s's record carries no tenure a wait's end %+v tells of", launch, e)
	return coord.BrowserControlTenure{}
}

// sameCommands reports whether a and b carry the same commands in order: a
// batch's events make a command no == compares.
func sameCommands(a, b []browser.Command) bool {
	return slices.EqualFunc(a, b, func(x, y browser.Command) bool { return reflect.DeepEqual(x, y) })
}

// EVERY END QUEUES THE ENGINE'S WORDS ONCE, AND AN UNTOLD END: a person's
// control the job read live and then reads ended, by a write the watch hears,
// has an ended queued, its epoch and the engine's words, in the move that
// drops its hold, so the first answer stating no hold carries it; later reads,
// a watch begun again among them, queue nothing more for that epoch; a wait
// after six ends answers the newest coord.MaxBrowserControlEnds each once,
// oldest first; with nothing passed, the newest that many endeds wait, and of
// five waits' tolds, numbered from 1, none refused; a poll's after passes them.
//
// Mutations, each red: queue an ended, or keep an untold end, at every read
// that finds the record's tenure ended; drop the hold before queueing its
// end's words; keep every untold end, or every told.
func TestEveryEndQueuesTheEnginesWordsOnceAndAnUntoldEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, err := c.Open(JobOptions{Launch: launch, Turn: "run-1", Seat: "dev", Boundary: provenance.NewBoundary()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { j.Close(false) })
		var mu sync.Mutex
		var woken []Poll
		j.Attach(func() {
			if p, err := j.Poll(0, browser.MaxPollAnswerBytes); err == nil {
				mu.Lock()
				woken = append(woken, p)
				mu.Unlock()
			}
		})
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		mu.Lock()
		held := slices.ContainsFunc(woken, func(p Poll) bool { return p.Hold != nil && p.Hold.Epoch == epoch })
		woken = nil
		mu.Unlock()
		if !held {
			t.Fatalf("the take of epoch %d woke the hub with no answer stating it", epoch)
		}
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		words := endWords(j.boundary, tenureOf(t, s, launch, epoch))
		mu.Lock()
		at := slices.IndexFunc(woken, func(p Poll) bool { return p.Hold == nil })
		var first Poll
		if at >= 0 {
			first = woken[at]
		}
		mu.Unlock()
		if want := []browser.Command{endedOf(1, epoch, words)}; at < 0 || !sameCommands(first.Commands, want) ||
			first.Cursor != 1 {
			t.Fatalf("the first answer stating no hold carried %+v at cursor %d, want %+v at 1: the end's words "+
				"in the move that drops its hold", first.Commands, first.Cursor, want)
		}
		s.sever()
		synctest.Wait()
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		if p, err := j.Poll(0, browser.MaxPollAnswerBytes); err != nil || len(p.Commands) != 1 || p.Cursor != 1 {
			t.Errorf("reads after the end, a watch begun again among them, left %+v at cursor %d (%v), want "+
				"epoch %d's ended alone", p.Commands, p.Cursor, err, epoch)
		}

		var want []browser.Command
		epochs := []int64{epoch}
		for i, holder := range []string{"kim", "lee", "max", "ned", "oli"} {
			seq := int64(2 + i)
			owner, epoch := take(t, s, launch, holder)
			synctest.Wait()
			end(t, s, launch, owner, epoch, coord.ControlRevoked)
			synctest.Wait()
			want = append(want, endedOf(seq, epoch, endWords(j.boundary, tenureOf(t, s, launch, epoch))))
			epochs = append(epochs, epoch)
		}
		got, err := j.Wait(t.Context(), time.Minute)
		var told []int64
		for _, e := range got.Ends {
			told = append(told, tenureAt(t, s, launch, e).Epoch)
		}
		if newest := epochs[len(epochs)-coord.MaxBrowserControlEnds:]; err != nil ||
			got.Outcome != OutcomeEnded || !slices.Equal(told, newest) {
			t.Errorf("a wait after six ends answered %s with the ends of epochs %v (%v), want the newest %d, %v, "+
				"one an end, oldest first", got.Outcome, told, err, coord.MaxBrowserControlEnds, newest)
		}
		want = want[len(want)-coord.MaxBrowserControlEnds:]
		for i, epoch := range epochs[len(epochs)-coord.MaxBrowserControlEnds:] {
			want = append(want, toldOf(int64(7+i), epoch))
		}
		p, err := j.Poll(0, browser.MaxPollAnswerBytes)
		if err != nil || !sameCommands(p.Commands, want) || p.Cursor != 10 {
			t.Errorf("six ends none passed and a wait told left %+v at cursor %d (%v), want the newest %d of each, "+
				"%+v at 10", p.Commands, p.Cursor, err, coord.MaxBrowserControlEnds, want)
		}
		if p, err := j.Poll(p.Cursor, browser.MaxPollAnswerBytes); err != nil || len(p.Commands) != 0 ||
			p.Commands == nil || p.Cursor != 10 {
			t.Errorf("a poll naming cursor 10 was answered %#v at cursor %d (%v), want no commands, [] not nil, "+
				"at 10", p.Commands, p.Cursor, err)
		}

		want = nil
		for i, holder := range []string{"pia", "quin", "ray", "sam", "tia"} {
			owner, epoch := take(t, s, launch, holder)
			synctest.Wait()
			end(t, s, launch, owner, epoch, coord.ControlReleased)
			synctest.Wait()
			j.Report(reportOf(epoch, 0, i+1))
			if got, err := j.Wait(t.Context(), time.Minute); err != nil || len(got.Ends) != 1 {
				t.Fatalf("a wait after %s's reported end answered %+v (%v), want her end alone", holder, got, err)
			}
			seq := int64(11 + 2*i)
			want = append(want, endedOf(seq, epoch, endWords(j.boundary, tenureOf(t, s, launch, epoch))),
				toldOf(seq+1, epoch))
		}
		if p, err := j.Poll(10, browser.MaxPollAnswerBytes); err != nil || !sameCommands(p.Commands, want[2:]) ||
			p.Cursor != 20 {
			t.Errorf("five ends each told by a wait, none passed, left %+v at cursor %d (%v), want the newest %d "+
				"of each kind, %+v at 20", p.Commands, p.Cursor, err, coord.MaxBrowserControlEnds, want[2:])
		}
	})
}

// AN END READ WITH THE NEXT TAKE IS QUEUED BESIDE IT: one read finding the
// tenure the job read live ended and a later one live, both written while the
// watch heard neither, queues the first's ended in the move that states the
// second, so the box is told how the first ended in the engine's words rather
// than only that a later hold took its place.
//
// Mutation: queue an ended only where a read finds no tenure live.
func TestAnEndReadWithTheNextTakeIsQueuedBesideIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, first := take(t, s, launch, "jane")
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != first {
			t.Fatalf("a take of epoch %d is stated as %+v", first, hold)
		}
		s.deafen()
		end(t, s, launch, owner, first, coord.ControlReleased)
		_, second := take(t, s, launch, "kim")
		wakes := j.wakes.Load()
		s.sever()
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		want := []browser.Command{endedOf(1, first, endWords(j.boundary, tenureOf(t, s, launch, first)))}
		p, err := j.Poll(0, browser.MaxPollAnswerBytes)
		if err != nil || p.Hold == nil || p.Hold.Epoch != second || !sameCommands(p.Commands, want) {
			t.Errorf("the read after a watch begun again, finding epoch %d released and %d taken, answers %+v "+
				"(%v); want epoch %d stated beside %+v", first, second, p, err, second, want)
		}
		if j.wakes.Load() == wakes {
			t.Error("the read finding the release and the take woke no hub")
		}
	})
}

// AN END READ ONLY AFTER ITS LEASE TURNED UNREAD IS STILL QUEUED: a lapse is
// no write, so the read that finds it is the one asked as the word of the last
// live read runs out; the answer turning the lease unread then, as at an
// outage past that word, states no hold and carries no command, and the box
// lets the hold go in its own words. Once a read finds how the tenure ended,
// its ended is queued in the engine's words and the hub woken, though the
// hold the answer states has not moved. So for a panel that stops renewing,
// and for a release written while the store answered no read.
//
// Mutations, each red: queue nothing for an end read after the lease turned
// unread; wake the hub only when the hold its answer states moves.
func TestAnEndReadOnlyAfterItsLeaseTurnedUnreadIsStillQueued(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		unread := func(what string, j *opened, wakes int32) {
			t.Helper()
			p, err := j.Poll(0, browser.MaxPollAnswerBytes)
			if err != nil || p.Hold != nil || len(p.Commands) != 0 || j.wakes.Load() == wakes {
				t.Fatalf("%s, its read in flight or failing, the job answers %+v (%v), woken %v; want no hold and "+
					"no command, the hub woken", what, p, err, j.wakes.Load() != wakes)
			}
		}
		queued := func(what string, j *opened, epoch int64, by coord.BrowserControlEnd, wakes int32) {
			t.Helper()
			tenure := tenureOf(t, s, j.launch, epoch)
			want := []browser.Command{endedOf(1, epoch, endWords(j.boundary, tenure))}
			p, err := j.Poll(0, browser.MaxPollAnswerBytes)
			if tenure.EndedBy != by || err != nil || p.Hold != nil || !sameCommands(p.Commands, want) {
				t.Errorf("%s, ended %s, the job answers %+v (%v); want no hold and %+v, the end as %s", what,
					tenure.EndedBy, p, err, want, by)
			}
			if j.wakes.Load() == wakes {
				t.Errorf("%s queued its ended and woke no hub", what)
			}
		}

		lapsing := open(t, c, uuid.New())
		synctest.Wait()
		_, epoch := take(t, s, lapsing.launch, "jane")
		synctest.Wait()
		s.hold()
		wakes := lapsing.wakes.Load()
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		unread("a TTL past a take nobody renewed", lapsing, wakes)
		wakes = lapsing.wakes.Load()
		s.release()
		synctest.Wait()
		queued("the read asked as that TTL ran out", lapsing, epoch, coord.ControlLapsed, wakes)

		releasing := open(t, c, uuid.New())
		synctest.Wait()
		owner, epoch := take(t, s, releasing.launch, "kim")
		synctest.Wait()
		s.fail(true)
		end(t, s, releasing.launch, owner, epoch, coord.ControlReleased)
		wakes = releasing.wakes.Load()
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		unread("a TTL past the last good read, a release since", releasing, wakes)
		wakes = releasing.wakes.Load()
		s.fail(false)
		time.Sleep(paceCeiling + paceCeiling/5)
		synctest.Wait()
		queued("the first read to land once the store answered", releasing, epoch, coord.ControlReleased, wakes)
	})
}

// AN ANSWER CARRIES EVERY WAITING COMMAND THAT FITS ITS ROOM, THE FIRST ALWAYS:
// with no count of its own, an answer carries the waiting commands in order
// while what they, the hold and the cursor add to its hub's own fields fits
// the room the hub leaves, so the whole answer stays within
// browser.MaxPollAnswerBytes as encoding/json writes it, and the next would
// not; the first goes even where it alone passes the room, since a box would
// otherwise never be told; the cursor is the last carried, or with none
// waiting the newest numbered; and an after passes what it names.
//
// Mutations, each red: carry only the first; count no hold against the room;
// carry none past the room, the first included.
func TestAnAnswerCarriesEveryWaitingCommandThatFitsItsRoom(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("w", browser.MaxHoldWordsBytes)
	hold := &browser.Hold{Job: uuid.NewString(), Epoch: 9, TTLMS: 30_000, Refusal: words, Cut: words, Lost: words}
	own := browser.PollAnswer{V: browser.WireVersion, Hub: strings.Repeat("a", 32), Level: 12345,
		Watch: browser.Watch{On: true, FPS: browser.WatchFPS}, Commands: []browser.Command{}}
	length := func(a browser.PollAnswer) int {
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	room := browser.MaxPollAnswerBytes - length(own)
	answer := func(cursor int64, carried []browser.Command) browser.PollAnswer {
		a := own
		a.Hold, a.Cursor, a.Commands = hold, cursor, carried
		return a
	}
	var q commandQueue
	for epoch := int64(1); epoch <= 4; epoch++ {
		q.ended(epoch, words)
	}
	if cursor, carried := q.fit(room, hold); len(carried) != 4 || cursor != 4 ||
		length(answer(cursor, carried)) > browser.MaxPollAnswerBytes {
		t.Errorf("four commands beside the largest hold carried %d at cursor %d, %d bytes; want all four at 4, "+
			"within %d", len(carried), cursor, length(answer(cursor, carried)), browser.MaxPollAnswerBytes)
	}
	two := length(answer(2, q.waiting[:2])) - length(own)
	three := length(answer(3, q.waiting[:3])) - length(own)
	for _, r := range []int{two, three - 1} {
		if cursor, carried := q.fit(r, hold); !sameCommands(carried, q.waiting[:2]) || cursor != 2 {
			t.Errorf("a room of %d bytes, two commands taking %d beside the hold and three %d, carried %d at "+
				"cursor %d; want two at 2", r, two, three, len(carried), cursor)
		}
	}
	if cursor, carried := q.fit(10, hold); !sameCommands(carried, q.waiting[:1]) || cursor != 1 {
		t.Errorf("a room too small for any command carried %d at cursor %d, want the first at 1", len(carried),
			cursor)
	}
	q.pass(3)
	if cursor, carried := q.fit(room, nil); !sameCommands(carried, []browser.Command{endedOf(4, 4, words)}) ||
		cursor != 4 {
		t.Errorf("after 3 the answer carried %+v at cursor %d, want the fourth alone at 4", carried, cursor)
	}
	q.pass(4)
	if cursor, carried := q.fit(room, nil); len(carried) != 0 || carried == nil || cursor != 4 {
		t.Errorf("with every command passed the answer carried %#v at cursor %d, want none, [] not nil, at the "+
			"newest numbered, 4", carried, cursor)
	}
}
