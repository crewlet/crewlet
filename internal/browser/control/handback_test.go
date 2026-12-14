package control

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// pollOf is j's poll answer from the first command, failing t on an answer
// that is no hold at all.
func pollOf(t *testing.T, j *opened) Poll {
	t.Helper()
	p, err := j.Poll(0, browser.MaxPollAnswerBytes)
	if err != nil {
		t.Fatalf("the job's poll answers %v, want what it read", err)
	}
	return p
}

// handedNote is a note a person hands a seat's browser back with, two lines.
const handedNote = "Signed in and approved the invoice.\nThe export is in Downloads."

// A HAND-BACK ENDS THE LEASE BEFORE IT RELEASES THE BOX: the job writes the
// tenure's end handed_back, a compare-and-set at its epoch for its owner,
// before it queues anything, so while the write is out the hold is stated and
// nothing waits for the box; once the write answers true, the person's result
// and note are told with the end in the move that drops the hold, the run's
// record keeps the result and the trace both. A store that does not answer
// the write ends nothing here, queues nothing, and is answered unsettled,
// since an answer lost may have ended it.
//
// Mutations, each red: queue the end's words before the write; answer a write
// the store did not answer as one another end beat.
func TestAHandBackEndsTheLeaseBeforeItReleasesTheBox(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		if hold := holdOf(t, j); hold == nil || hold.Epoch != epoch {
			t.Fatalf("the job states %+v, want the take's epoch %d", hold, epoch)
		}
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}

		s.failEnds(true)
		if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputUnsettled {
			t.Errorf("a hand-back whose write the store did not answer was answered %s (%s), want %s", result,
				why, InputUnsettled)
		}
		synctest.Wait()
		if p := pollOf(t, j); p.Hold == nil || len(p.Commands) != 0 {
			t.Errorf("after a hand-back the store did not answer, the job states %+v with %+v queued, want its "+
				"hold and nothing queued", p.Hold, p.Commands)
		}
		if tenureOf(t, s, launch, epoch).Ended() {
			t.Fatal("a write the store did not answer ended the tenure")
		}
		s.failEnds(false)

		s.holdEnds()
		var result InputResult
		var handing sync.WaitGroup
		handing.Go(func() { result, _ = j.HandBack(t.Context(), owner, epoch, said) })
		synctest.Wait()
		if p := pollOf(t, j); p.Hold == nil || len(p.Commands) != 0 {
			t.Errorf("while the hand-back's write was out the job stated %+v with %+v queued, want its hold and "+
				"nothing queued", p.Hold, p.Commands)
		}
		wakes := j.wakes.Load()
		s.releaseEnds()
		handing.Wait()
		synctest.Wait()
		ended := tenureOf(t, s, launch, epoch)
		if result != InputDelivered || ended.EndedBy != coord.ControlHandedBack {
			t.Fatalf("the hand-back was answered %s and the store holds it ended %q, want %s and %q", result,
				ended.EndedBy, InputDelivered, coord.ControlHandedBack)
		}
		want := []browser.Command{endedOf(1, epoch, handedWords(j.boundary, "dev", ended, browser.HandBackDone,
			handedNote))}
		if p := pollOf(t, j); p.Hold != nil || !sameCommands(p.Commands, want) || j.wakes.Load() == wakes {
			t.Errorf("once the write answered the job stated %+v with %+v queued, woken %v, want no hold and "+
				"%+v in the move that dropped it", p.Hold, p.Commands, j.wakes.Load() != wakes, want)
		}
		time.Sleep(HoldReportWait)
		synctest.Wait()
		if traced := b.traced(); len(traced) != 1 || traced[0].Tenure != ended ||
			traced[0].Result != browser.HandBackDone || traced[0].Note != handedNote {
			t.Errorf("the hold was traced %+v, want one trace of the ended tenure with the person's result and "+
				"note", traced)
		}
		kept := b.recorded()
		if len(kept) == 0 || !kept[len(kept)-1].ended || kept[len(kept)-1].held.Tenure != ended ||
			kept[len(kept)-1].held.Result != browser.HandBackDone {
			t.Errorf("the run's record was written %+v, want its end last with the person's result", kept)
		}
	})
}

// A HAND-BACK WHOSE END ANOTHER WROTE DELIVERS NO NOTE: where the tenure the
// job last read live had ended before the hand-back's write came, as the node
// serving the person ends it handed_back once no holder answered, or as they
// let it go, the write answers false and the hand-back is answered
// control_not_held. The end is told as the read the job then asks finds it,
// in its own words, never with the person's result or note, and the run's
// record and trace carry neither.
//
// Mutation: keep what the person said where the write answered false, and
// their note is told.
func TestAHandBackWhoseEndAnotherWroteDeliversNoNote(t *testing.T) {
	t.Parallel()
	for _, by := range []coord.BrowserControlEnd{coord.ControlHandedBack, coord.ControlReleased} {
		t.Run(string(by), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStore()
				c, b := controlsBooked(t, s)
				launch := uuid.New()
				j := open(t, c, launch)
				synctest.Wait()
				owner, epoch := take(t, s, launch, "jane")
				synctest.Wait()
				s.deafen()
				end(t, s, launch, owner, epoch, by)
				synctest.Wait()
				if hold := holdOf(t, j); hold == nil {
					t.Fatal("the job read an end its watch never heard")
				}
				said := HandBack{Result: browser.HandBackCouldnt, Note: handedNote}
				if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputControlNotHeld {
					t.Errorf("a hand-back whose tenure had ended %s was answered %s (%s), want %s", by, result,
						why, InputControlNotHeld)
				}
				synctest.Wait()
				ended := tenureOf(t, s, launch, epoch)
				want := []browser.Command{endedOf(1, epoch, endWords(j.boundary, ended))}
				if p := pollOf(t, j); p.Hold != nil || !sameCommands(p.Commands, want) {
					t.Errorf("the job stated %+v with %+v queued, want no hold and %+v", p.Hold, p.Commands, want)
				}
				time.Sleep(HoldReportWait)
				synctest.Wait()
				if traced := b.traced(); len(traced) != 1 || traced[0].Result != "" || traced[0].Note != "" {
					t.Errorf("the hold was traced %+v, want one trace with no result and no note", traced)
				}
				for _, e := range b.recorded() {
					if e.held.Result != "" || e.held.Note != "" {
						t.Errorf("the run's record was written %+v, want no result and no note", e)
					}
				}
			})
		})
	}
}

// A HAND-BACK WHOSE WRITE IS NOT ANSWERED KEEPS NOTHING AND IS UNSETTLED: an
// answer the store lost may come from a write that landed, so the job answers
// unsettled, for the asking node to settle the tenure, and keeps nothing the
// person said: the end its write made is told, traced and recorded as a read
// finds it, a hand-back with neither result nor note.
//
// Mutations, each red: answer such a write unavailable, which the asking node
// reads as ending nothing; keep what the person said on a write not answered.
func TestAHandBackWhoseWriteIsNotAnsweredKeepsNothingAndIsUnsettled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.loseEnds(true)
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}
		if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputUnsettled {
			t.Errorf("a hand-back whose write landed, its answer lost, was answered %s (%s), want %s", result, why,
				InputUnsettled)
		}
		synctest.Wait()
		ended := tenureOf(t, s, launch, epoch)
		want := []browser.Command{endedOf(1, epoch, endWords(j.boundary, ended))}
		if p := pollOf(t, j); ended.EndedBy != coord.ControlHandedBack || p.Hold != nil ||
			!sameCommands(p.Commands, want) {
			t.Errorf("the store holds the tenure ended %q and the job states %+v with %+v queued, want it handed "+
				"back, no hold and %+v", ended.EndedBy, p.Hold, p.Commands, want)
		}
		time.Sleep(HoldReportWait)
		synctest.Wait()
		if traced := b.traced(); len(traced) != 1 || traced[0].Result != "" || traced[0].Note != "" {
			t.Errorf("the hold was traced %+v, want one trace with no result and no note", traced)
		}
		for _, e := range b.recorded() {
			if e.held.Result != "" {
				t.Errorf("the run's record was written %+v, want no result", e)
			}
		}
	})
}

// A READ LANDING WHILE A HAND-BACK IS WRITTEN IS LEFT TO THE WRITE: the store
// has written the end and not yet answered, and a read meanwhile finds it
// ended; the job states the hold and queues nothing until the write answers,
// then tells the end once, with the person's note.
//
// Mutation: apply a read that lands while the write is out, and the end is
// told without the note, then again.
func TestAReadLandingWhileAHandBackIsWrittenIsLeftToTheWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		reads := s.readsOf(launch)
		s.holdAnswers()
		var result InputResult
		var handing sync.WaitGroup
		handing.Go(func() {
			result, _ = j.HandBack(t.Context(), owner, epoch, HandBack{Result: browser.HandBackDone, Note: handedNote})
		})
		synctest.Wait()
		if p := pollOf(t, j); s.readsOf(launch) == reads || p.Hold == nil || len(p.Commands) != 0 {
			t.Errorf("a read landed %v while the write was out, and the job states %+v with %+v queued; want "+
				"its hold and nothing queued", s.readsOf(launch) != reads, p.Hold, p.Commands)
		}
		s.releaseAnswers()
		handing.Wait()
		synctest.Wait()
		ended := tenureOf(t, s, launch, epoch)
		want := []browser.Command{endedOf(1, epoch, handedWords(j.boundary, "dev", ended, browser.HandBackDone,
			handedNote))}
		if p := pollOf(t, j); result != InputDelivered || p.Hold != nil || !sameCommands(p.Commands, want) {
			t.Errorf("the hand-back was answered %s, and the job states %+v with %+v queued; want %s, no hold "+
				"and %+v", result, p.Hold, p.Commands, InputDelivered, want)
		}
	})
}

// A READ OLDER THAN THE JOB'S OWN HAND-BACK IS NOT BELIEVED: a read asked
// before the hand-back's write, finding the tenure live, that lands once the
// write answered is asked again rather than stating the hold again, so the
// end is told once and the hold opened on the run's record once.
//
// Mutation: believe a read finding live an epoch the job handed back, and the
// hold is stated and its end told again.
func TestAReadOlderThanTheJobsOwnHandBackIsNotBelieved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.hold()
		renew(t, s, launch, owner, epoch)
		synctest.Wait()
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}
		if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputDelivered {
			t.Fatalf("the hand-back was answered %s (%s), want %s", result, why, InputDelivered)
		}
		s.release()
		synctest.Wait()
		ended := tenureOf(t, s, launch, epoch)
		want := []browser.Command{endedOf(1, epoch, handedWords(j.boundary, "dev", ended, browser.HandBackDone,
			handedNote))}
		if p := pollOf(t, j); p.Hold != nil || !sameCommands(p.Commands, want) {
			t.Errorf("once the read asked before the write landed, the job states %+v with %+v queued, want no "+
				"hold and %+v", p.Hold, p.Commands, want)
		}
		opened := 0
		for _, e := range b.recorded() {
			if !e.ended && e.held.Tenure.Epoch == epoch {
				opened++
			}
		}
		if opened != 1 {
			t.Errorf("the hold was opened on the run's record %d times, want once", opened)
		}
	})
}

// A HAND-BACK IS CARRIED OUT ONLY ON THE JOB'S OWN WORD ON THE TENURE: one of
// an epoch newer than the job has read, as just after a take its watch has
// not yet told it of, is answered unavailable, writing nothing, and has the
// job read the lease, after which it is carried out; and one while the job's
// last read is past its word is answered unavailable and writes nothing.
//
// Mutations, each red: answer a newer epoch control_not_held; carry a
// hand-back out on a read past its word.
func TestAHandBackIsCarriedOutOnlyOnTheJobsOwnWordOnTheTenure(t *testing.T) {
	t.Parallel()
	said := HandBack{Result: browser.HandBackDone, Note: handedNote}
	t.Run("a tenure newer than its reads", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStore()
			c := controlsOn(t, s)
			launch := uuid.New()
			j := open(t, c, launch)
			synctest.Wait()
			s.deafen()
			owner, epoch := take(t, s, launch, "jane")
			if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputUnavailable {
				t.Errorf("a hand-back of a tenure the job had not read was answered %s (%s), want %s", result, why,
					InputUnavailable)
			}
			heldUntouched(t, "a hand-back of a tenure the job had not read", s, j, launch, epoch)
			if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputDelivered {
				t.Errorf("the hand-back asked again once the job read the tenure was answered %s (%s), want %s",
					result, why, InputDelivered)
			}
		})
	})
	t.Run("a read past its word", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStore()
			c := controlsOn(t, s)
			launch := uuid.New()
			j := open(t, c, launch)
			synctest.Wait()
			owner, epoch := take(t, s, launch, "jane")
			synctest.Wait()
			s.fail(true)
			renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL)
			synctest.Wait()
			if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputUnavailable ||
				tenureOf(t, s, launch, epoch).Ended() {
				t.Errorf("a hand-back on a read past its word was answered %s (%s) and ended the tenure %v, want "+
					"%s and the tenure live", result, why, tenureOf(t, s, launch, epoch).Ended(), InputUnavailable)
			}
		})
	})
}

// ONE HAND-BACK OF A JOB IS WRITTEN AT A TIME: a second hand-back of the
// tenure while the first's write is out is answered unavailable at once,
// writing nothing, so the end is told once, with the first's note.
//
// Mutation: write a second hand-back while one is out, and it waits on the
// store rather than being answered unavailable.
func TestOneHandBackOfAJobIsWrittenAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		s.holdEnds()
		var first InputResult
		second := make(chan InputResult, 1)
		var handing sync.WaitGroup
		handing.Go(func() {
			first, _ = j.HandBack(t.Context(), owner, epoch, HandBack{Result: browser.HandBackDone, Note: handedNote})
		})
		synctest.Wait()
		handing.Go(func() {
			result, _ := j.HandBack(t.Context(), owner, epoch, HandBack{Result: browser.HandBackCouldnt,
				Note: "A second note."})
			second <- result
		})
		synctest.Wait()
		select {
		case result := <-second:
			if result != InputUnavailable {
				t.Errorf("a second hand-back while the first's write was out was answered %s, want %s", result,
					InputUnavailable)
			}
		default:
			t.Errorf("a second hand-back while the first's write was out waited on the store, want it answered %s",
				InputUnavailable)
		}
		s.releaseEnds()
		handing.Wait()
		synctest.Wait()
		ended := tenureOf(t, s, launch, epoch)
		want := []browser.Command{endedOf(1, epoch, handedWords(j.boundary, "dev", ended, browser.HandBackDone,
			handedNote))}
		if p := pollOf(t, j); first != InputDelivered || !sameCommands(p.Commands, want) {
			t.Errorf("the first hand-back was answered %s and the job queued %+v, want %s and %+v", first,
				p.Commands, InputDelivered, want)
		}
	})
}
