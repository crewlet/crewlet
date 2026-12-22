package executordomain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// These cases apply ends through the shipped applier and read back the row, the
// conversation's head and what the end absorbed.

// AN END WHOSE TURN WENT ON PAST ITS SESSION KEEPS IT: a session the turn went
// past (a capture taken while it still worked, its final capture refused after;
// a launch's capture a later launch continued or started fresh beside) holds
// more than the conversation's previous head or a fresh session would. The end
// still absorbs what the turn's read handed out, as any turn that landed a
// capture does, so the next turn is handed this session as its head, unless it
// ran out of context in the turn, which retires it whatever the end says.
//
// Mutation: take the session off for an unkept attempt, and the cases beside a
// newer one lose it; absorb nothing on went_on, and the old head stays; let
// went_on shield a session that ran out of context, and the last case keeps a
// session no launch may continue.
func TestAnEndWhoseTurnWentOnPastItsSessionKeepsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		unkept  *executorkeep.Unkept
		spent   []executorkeep.SpentSession
		retired bool
	}{
		{name: "a refused final after a save of the same launch",
			unkept: &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 1, CaptureSeq: 2, Reason: "the object store's reservation is spent"}},
		{name: "a later launch that continued the row's capture and kept nothing"},
		{name: "a later launch whose capture was refused",
			unkept: &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 2, CaptureSeq: 1, Reason: "the seat's budget is spent"}},
		{name: "a later launch that started a session of its own and ran out of context in it",
			unkept: &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 2, CaptureSeq: 1, Reason: "the job ran out"},
			spent:  exhausted("s-fresh").SpentSessions},
		{name: "a later launch that ran out of context in the row's own session",
			unkept: &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 2, CaptureSeq: 1, Reason: "the job ran out"},
			spent:  exhausted("s-kept").SpentSessions, retired: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			head, current := newTurn(), newTurn()
			e.capture(capturing("ana", "chat:room", head, 1, 1, 100, budget))
			e.end(ending("ana", "chat:room", head, "", completed))
			// THE TURN READ THE HEAD, and kept one capture of its first launch.
			e.capture(launching(e.head("ana", "chat:room"), capturingSession("ana", "chat:room", current,
				"s-kept", 1)))
			e.end(ending("ana", "chat:room", current, "", executorkeep.Ending{Outcome: executorkeep.OutcomeStopped,
				StoppedBy: "ana.diaz", WentOn: true, Unkept: c.unkept, SpentSessions: c.spent}))

			s, found := e.session("ana", current)
			if !found || !s.Ended() || s.Ending == nil || !s.Ending.WentOn {
				t.Fatalf("the turn's row is (%+v, %v), want it ended saying the turn went on", s, found)
			}
			if c.retired {
				if s.HasObject() || s.RetiredBy != current {
					t.Errorf("the row is %+v, want the session that ran out retired by its own turn", s)
				}
				if _, stays := e.session("ana", head); !stays {
					t.Error("the end absorbed the head with no session of its own to stand in for it")
				}
				return
			}
			if !s.HasObject() || s.LaunchSeq != 1 || s.CaptureSeq != 1 || s.SessionID != "s-kept" {
				t.Errorf("the row is %+v, want it still naming the session the turn went on past", s)
			}
			if !s.WentOn() {
				t.Error("the row does not read as one its turn went on past")
			}
			if u := s.Unkept(); (u == nil) != (c.unkept == nil) ||
				(u != nil && (u.LaunchSeq != c.unkept.LaunchSeq || u.CaptureSeq != c.unkept.CaptureSeq)) {
				t.Errorf("the row stands %+v unkept, want %+v beside the session it keeps", u, c.unkept)
			}
			if _, stays := e.session("ana", head); stays {
				t.Error("the end left the head the turn was handed, as a turn that kept no session would")
			}
			if h := e.head("ana", "chat:room"); h.Session == nil || h.Session.Turn != current {
				t.Errorf("the conversation's next turn is handed %+v, want the session the turn went on past",
					h.Session)
			}
		})
	}
}

// AN END NAMING A CAPTURE NOT KEPT NEVER RELEASES THE OLDER SESSION ITS ROW
// NAMES: the row keeps it, reads as one the turn went on past, in the row's
// words and in the next turn's view of it, whether or not the end sets went_on,
// and stands in for what the turn's read handed out. An unkept capture at the
// row's own place landed after all, so that row holds all the turn did.
//
// Mutation: release the session for a newer unkept capture, or absorb nothing
// beside one, and the row or the head it stands in for is wrong; read went_on
// alone, and an end that does not set it tells an older session as the turn's
// last word; read any unkept capture as newer, and the landed one is gone past;
// refuse an end naming no loss, and its turn stays open; read its row's loss as
// written, and the next turn is told nothing was lost.
func TestAnEndNamingACaptureNotKeptKeepsTheOlderSessionAsOneGonePast(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		launch, capture int64
		said, past      bool
		unstated        bool
	}{
		{name: "a later capture of the row's launch", launch: 1, capture: 2, past: true},
		{name: "a later launch's capture, the end naming no loss", launch: 2, capture: 1, said: true, past: true,
			unstated: true},
		{name: "a later capture of the row's launch, the end saying so", launch: 1, capture: 2, said: true, past: true},
		{name: "a later launch's capture", launch: 2, capture: 1, past: true},
		{name: "a later launch's capture, the end saying so", launch: 2, capture: 1, said: true, past: true},
		{name: "the row's own capture", launch: 1, capture: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			head, current := newTurn(), newTurn()
			e.capture(capturing("ana", "chat:room", head, 1, 1, 100, budget))
			e.end(ending("ana", "chat:room", head, "", completed))
			e.capture(launching(e.head("ana", "chat:room"), capturing("ana", "chat:room", current, 1, 1, 100,
				budget)))
			unkept := executorkeep.Unkept{LaunchSeq: c.launch, CaptureSeq: c.capture,
				Loss: executorkeep.LossStoreRefused, Reason: "the object store's reservation is spent"}
			read := unkept.Loss
			if c.unstated {
				unkept.Loss, read = "", executorkeep.LossUnstated
			}
			e.end(ending("ana", "chat:room", current, "", executorkeep.Ending{
				Outcome: executorkeep.OutcomeCompleted, WentOn: c.said, Unkept: &unkept}))

			s, found := e.session("ana", current)
			if !found || !s.Ended() || !s.HasObject() || s.LaunchSeq != 1 || s.CaptureSeq != 1 {
				t.Fatalf("the turn's row is (%+v, %v), want it ended, still naming its older session", s, found)
			}
			if why := s.NotKept(); why != "" {
				t.Errorf("the row that keeps its session says %q", why)
			}
			if u := s.Unkept(); (u != nil) != c.past || (u != nil && u.Loss != read) {
				t.Errorf("the row stands %+v unkept, want one %v, lost for %s", u, c.past, read)
			}
			if s.WentOn() != c.past || s.Kept().WentOn != c.past || s.Redacted().Ending.WentOn != c.past {
				t.Errorf("the row reads gone on past %v, to the next turn %v and as shown %v, want %v",
					s.WentOn(), s.Kept().WentOn, s.Redacted().Ending.WentOn, c.past)
			}
			note := s.WentOnNote()
			refused := fmt.Sprintf("(launch %d, capture %d) was not kept: %s", c.launch, c.capture, unkept.Reason)
			switch {
			case !c.past && note != "":
				t.Errorf("the row holding all its turn did says %q", note)
			case c.past && (!strings.Contains(note, "the turn went on past it") || !strings.Contains(note, refused)):
				t.Errorf("the row says %q, want that the turn went on past it and %q", note, refused)
			}
			if _, stays := e.session("ana", head); stays {
				t.Error("the end left the head the turn was handed, as a turn that kept no session would")
			}
			if h := e.head("ana", "chat:room"); h.Session == nil || h.Session.Turn != current {
				t.Errorf("the conversation's next turn is handed %+v, want the session the row keeps", h.Session)
			}
		})
	}
}
