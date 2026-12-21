package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/meet"
)

// closedMeet is a stored meet lead called with eng and ops joined and qa
// declined, closed by closer, and the store holding it.
func closedMeet(t *testing.T, closer string) (*meet.Store, meet.Meet) {
	t.Helper()
	now := time.Now().UTC()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1",
		LaunchID: "launch-1"}, Summary: "settle the release"}, []meet.Participant{
		{Seat: "eng", State: meet.StateCalled}, {Seat: "ops", State: meet.StateCalled},
		{Seat: "qa", State: meet.StateCalled}}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, seat := range []string{"eng", "ops"} {
		if m, _, err = m.Join(seat, meet.HowStarted, "", "turn-"+seat, now); err != nil {
			t.Fatal(err)
		}
	}
	if m, _, err = m.Decline("qa", meet.ReasonAtCapacity, now); err != nil {
		t.Fatal(err)
	}
	if m, _, err = m.Close(closer, meet.CloseOutcome, now); err != nil {
		t.Fatal(err)
	}
	s := meet.NewStore(coordmem.NewFleet())
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	return s, m
}

// answerOutcome records seat's verdict on m's outcome.
func answerOutcome(t *testing.T, s *meet.Store, id uuid.UUID, seat string) {
	t.Helper()
	if _, err := s.Update(t.Context(), id, func(m meet.Meet) (meet.Meet, error) {
		m, _, err := m.Answer(seat, meet.VerdictConfirm, time.Now())
		return m, err
	}); err != nil {
		t.Fatalf("%s answers: %v", seat, err)
	}
}

// A CLOSE'S WAIT ENDS WITH THE LAST ANSWER, OR AT ITS BOUND NAMING WHO HAS NOT
// ANSWERED: every seat joined in the meet but the closer owes its word, a seat
// that declined owes nothing, the record's revisions end the wait as they land
// rather than a poll, and a zero bound reads once.
//
// Mutation: owe the closer or a declined seat, return at the first revision,
// or wait the bound out after the last answer, and this goes red.
func TestACloseWaitsForEveryJoinedSeatsAnswerUntilItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, m := closedMeet(t, "lead")
		if _, owed, err := awaitOutcome(t.Context(), s, m.ID, "lead", 0); err != nil ||
			!slices.Equal(owed, []string{"eng", "ops"}) {
			t.Fatalf("a zero bound = %v, %v; want eng and ops owed at once", owed, err)
		}

		type ended struct {
			last meet.Meet
			owed []string
			err  error
			at   time.Time
		}
		start := time.Now()
		done := make(chan ended, 1)
		go func() {
			last, owed, err := awaitOutcome(t.Context(), s, m.ID, "lead", 4*time.Minute)
			done <- ended{last, owed, err, time.Now()}
		}()
		synctest.Wait()
		answerOutcome(t, s, m.ID, "eng")
		synctest.Wait()
		select {
		case got := <-done:
			t.Fatalf("the wait ended with ops yet to answer: %+v", got)
		default:
		}
		time.Sleep(time.Minute)
		answerOutcome(t, s, m.ID, "ops")
		got := <-done
		if got.err != nil || len(got.owed) != 0 || len(got.last.Confirmations) != 2 {
			t.Fatalf("after the last answer = %+v; want both answers and none owed", got)
		}
		if waited := got.at.Sub(start); waited != time.Minute {
			t.Errorf("the wait ended after %v; want at the last answer, a minute in", waited)
		}
	})
}

// A CLOSE'S WAIT AT ITS BOUND ANSWERS WHAT IT READ, AND ONE CUT ANSWERS
// NOTHING: the closer's call is told who has not answered (the caller too,
// where another seat closed it), and a call whose context ended is nobody's
// to tell.
func TestACloseWaitAtItsBoundNamesWhoHasNotAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, m := closedMeet(t, "eng")
		answerOutcome(t, s, m.ID, "ops")
		last, owed, err := awaitOutcome(t.Context(), s, m.ID, "eng", 4*time.Minute)
		if err != nil || !slices.Equal(owed, []string{"lead"}) || len(last.Confirmations) != 1 {
			t.Fatalf("at the bound = %v, %v (%d answers); want lead owed beside ops's answer", owed, err,
				len(last.Confirmations))
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := awaitOutcome(ctx, s, m.ID, "eng", 4*time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("a cut wait = %v; want its context's end", err)
		}
	})
}
