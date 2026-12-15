package browserapi_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// endsAt has the node holding the seat end launch's live tenure at epoch as
// by, as the job's control ends one (`idle`, `job_ended`): a compare-and-set
// for the tenure's owner.
func (s *surface) endsAt(t *testing.T, launch uuid.UUID, epoch int64, by coord.BrowserControlEnd) {
	t.Helper()
	owner := s.owner(t, launch)
	if _, ended, err := s.controls.Backend.EndBrowserControl(t.Context(), launch, owner, epoch, by); err != nil ||
		!ended {
		t.Fatalf("the holder's end of epoch %d as %s answered (%v, %v)", epoch, by, ended, err)
	}
}

// rows is each gesture record of launch, as phase@epoch.
func (s *surface) rows(launch uuid.UUID) []string {
	var rows []string
	for _, g := range s.audit.gestured() {
		if g.LaunchID == launch.String() {
			rows = append(rows, fmt.Sprintf("%s@%d", g.Phase, g.Epoch))
		}
	}
	return rows
}

// over fails the case unless r is 409 control_not_held naming by.
func over(t *testing.T, what string, r reply, by coord.BrowserControlEnd) {
	t.Helper()
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.status != http.StatusConflict || r.body["error"] != "control_not_held" || r.body["ended_by"] != string(by) {
		t.Errorf("%s answered %d %v, want 409 control_not_held naming %s", what, r.status, r.body, by)
	}
}

// endedAt fails the case unless launch's newest tenure is the one at epoch,
// ended as by: nothing taken after it.
func (s *surface) endedAt(t *testing.T, what string, launch uuid.UUID, epoch int64, by coord.BrowserControlEnd) {
	t.Helper()
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.Epoch != epoch || c.Current.EndedBy != by {
		t.Errorf("%s left %+v, want the hold at epoch %d ended %s and nothing taken since", what, c.Current, epoch,
			by)
	}
}

// A TAKE ASKED AGAIN ONCE THE HOLD IT WAS ANSWERED FOR HAS ENDED TAKES
// NOTHING. A take is one gesture, so once its answered hold has ended, however
// it ended, the same take asked again (a request its client gave up on that a
// proxy still delivers or sends again) is 409 control_not_held naming how, as
// a renewal is, through any node and whoever holds the browser by then. It
// takes nothing at a new epoch, holding the agent off for a hold nobody took,
// records no take and tells the views nothing.
//
// Mutations, each red: the store taking a new tenure over the take's answered
// end (every case takes the browser again at epoch 2); a take whose gesture is
// over answered browser_held while another person holds it.
func TestATakeAskedAgainOnceItsAnsweredHoldEndedTakesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		by   coord.BrowserControlEnd
		end  func(t *testing.T, s *surface, turn, launch, take uuid.UUID, epoch int64)
	}{
		{"let go by the person", coord.ControlReleased, func(t *testing.T, s *surface, turn, launch,
			take uuid.UUID, epoch int64) {
			if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusNoContent {
				t.Fatalf("the release answered %d", status)
			}
		}},
		{"handed back", coord.ControlHandedBack, func(t *testing.T, s *surface, turn, launch, take uuid.UUID,
			epoch int64) {
			if status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone,
				""); status != http.StatusOK {
				t.Fatalf("the hand-back answered %d %v", status, body)
			}
		}},
		{"revoked at a renewal", coord.ControlRevoked, func(t *testing.T, s *surface, turn, launch,
			take uuid.UUID, epoch int64) {
			s.chart.lead("ana", "ops")
			if status, body := s.renew(t, ana, turn, launch, take, epoch); status != http.StatusForbidden {
				t.Fatalf("the refused renewal answered %d %v", status, body)
			}
			s.chart.lead("ana", "swe")
		}},
		{"lapsed", coord.ControlLapsed, func(t *testing.T, s *surface, _, _, _ uuid.UUID, _ int64) {
			s.controls.Advance(coord.BrowserControlTTL)
		}},
		{"idle", coord.ControlIdle, func(t *testing.T, s *surface, _, launch, _ uuid.UUID, epoch int64) {
			s.endsAt(t, launch, epoch, coord.ControlIdle)
		}},
		{"ended with its job", coord.ControlJobEnded, func(t *testing.T, s *surface, _, launch, _ uuid.UUID,
			epoch int64) {
			s.endsAt(t, launch, epoch, coord.ControlJobEnded)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t, &watches{})
			turn, launch, take, epoch := s.taken(t)
			c.end(t, s, turn, launch, take, epoch)
			ended, _ := s.tenure(t, launch)
			if end, _ := ended.Of(epoch); end.EndedBy != c.by || !end.Answered {
				t.Fatalf("the hold reads %+v, want it answered and ended %s", end, c.by)
			}
			recorded, told := s.rows(launch), len(s.views.toldSince(0))
			peer := s.peer(t)
			for _, on := range []struct {
				what string
				node *surface
			}{{"the take asked again", s}, {"the take asked again of another node", peer}} {
				over(t, on.what, on.node.ask(t.Context(), ana, turn, launch, take), c.by)
				s.endedAt(t, on.what, launch, epoch, c.by)
				if got := s.rows(launch); !slices.Equal(got, recorded) {
					t.Errorf("%s recorded %q, want %q: no take", on.what, got, recorded)
				}
				if again := on.node.views.toldSince(told); len(again) != 0 {
					t.Errorf("%s told the views %+v, want nothing: it changed nothing", on.what, again)
				}
				told = 0
			}
			if status, body := s.take(t, root, turn, launch, uuid.New()); status != http.StatusAccepted {
				t.Fatalf("root's take answered %d %v", status, body)
			}
			over(t, "the take asked again while root holds the browser", s.ask(t.Context(), ana, turn, launch,
				take), c.by)
		})
	}
}

// A TAKE WHOSE HOLD ENDED BEFORE ANY ASK OF IT WAS ANSWERED IS TAKEN AFRESH.
// Nobody was answered for that hold, so the gesture is still owed its answer:
// a hold left unmarked (its store answer lost and its read back unanswered)
// that lapses, or that its job ends, is no end of the take, which asked again
// is answered 202 at a new epoch, as the reference promises.
//
// Mutation: read any end of the take's own as the gesture's, and the take
// asked again is 409.
func TestATakeWhoseHoldEndedBeforeAnyAskWasAnsweredIsTakenAfresh(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		by   coord.BrowserControlEnd
	}{{"lapsed", coord.ControlLapsed}, {"ended with its job", coord.ControlJobEnded}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t, &watches{})
			turn, launch := s.run("swe")
			take := uuid.New()
			s.controls.failing("take", lost)
			s.controls.failing("read", down)
			if r := s.ask(t.Context(), ana, turn, launch, take); r.status != http.StatusServiceUnavailable {
				t.Fatalf("the take whose answer and read back were lost answered %d %v, want 503", r.status, r.body)
			}
			s.controls.failing("take", answered)
			s.controls.failing("read", answered)
			left, _ := s.tenure(t, launch)
			if held, live := left.Held(); !live || held.Answered {
				t.Fatalf("the lost take left %+v, want its hold live and unanswered", left.Current)
			}
			if c.by == coord.ControlLapsed {
				s.controls.Advance(coord.BrowserControlTTL)
			} else {
				s.endsAt(t, launch, left.Current.Epoch, c.by)
			}
			r := s.ask(t.Context(), ana, turn, launch, take)
			if r.status != http.StatusAccepted || epochOf(r) <= left.Current.Epoch {
				t.Errorf("the take asked again once its unanswered hold ended %s answered %d %v, want 202 afresh "+
					"past epoch %d", c.by, r.status, r.body, left.Current.Epoch)
			}
		})
	}
}

// A TAKE ASKED AGAIN AS ITS HOLD ENDS IS KEPT OR OVER, NEVER TAKEN AFRESH.
// The store decides each ask on the record its claim writes over or is
// refused by, so an ask racing the person's release, hand-back or renewal, or
// another ask of the take, is 202 at that hold's epoch where the store kept it
// live, as of that claim or the ask's mark, else 409 control_not_held naming
// how it ended, an ask whose mark, record or store answer failed included. No
// ask takes the browser at a new epoch, and the hold is recorded taken once.
//
// Mutations, each red: the store taking a new tenure over the answered end;
// an ask whose mark or cleanup finds the hold ended after another ask's 202
// answering 503; an ask whose store answer was lost answering 503 where the
// read back carries the answered end.
func TestATakeAskedAgainAsItsHoldEndsIsKeptOrOverNeverTakenAfresh(t *testing.T) {
	t.Parallel()
	refused := errors.New("the event store is unreachable")
	for _, c := range []struct {
		name   string
		by     coord.BrowserControlEnd
		status int
		asks   func(k *takes) reply
	}{
		{"the person's release landing as the take asked again reaches the store", coord.ControlReleased,
			http.StatusConflict, func(k *takes) reply {
				k.answered()
				k.a.controls.meanwhile("take", false, func() { k.release(k.b) })
				return k.ask(k.a)
			}},
		{"the person's release landing once the store kept the hold for the take asked again",
			coord.ControlReleased, http.StatusAccepted, func(k *takes) reply {
				k.answered()
				k.a.controls.meanwhile("take", true, func() { k.release(k.b) })
				return k.ask(k.a)
			}},
		{"the person's hand-back landing as the take asked again reaches the store", coord.ControlHandedBack,
			http.StatusConflict, func(k *takes) reply {
				k.answered()
				k.a.controls.meanwhile("take", false, func() {
					if status, _, body := k.b.handBack(k.t, ana, k.turn, k.launch, k.take, 1, browser.HandBackDone,
						""); status != http.StatusOK {
						k.t.Errorf("the hand-back answered %d %v", status, body)
					}
				})
				return k.ask(k.a)
			}},
		{"the person's renewal landing once the store kept the hold for the take asked again", "",
			http.StatusAccepted, func(k *takes) reply {
				k.answered()
				k.a.controls.meanwhile("take", true, func() {
					if status, body := k.b.renew(k.t, ana, k.turn, k.launch, k.take, 1); status != http.StatusOK {
						k.t.Errorf("the renewal answered %d %v", status, body)
					}
				})
				return k.ask(k.a)
			}},
		{"an ask whose mark finds the hold another ask was answered for let go since", coord.ControlReleased,
			http.StatusConflict, func(k *takes) reply {
				first := make(chan reply, 1)
				marking, mark := k.a.controls.pause("answer", false)
				k.t.Cleanup(mark)
				go func() { first <- k.ask(k.a) }()
				<-marking
				k.answered()
				k.release(k.b)
				mark()
				return <-first
			}},
		{"an ask whose record is refused once another ask was answered and the hold let go",
			coord.ControlReleased, http.StatusConflict, func(k *takes) reply {
				k.a.audit.whileRecording(func() {
					k.answered()
					k.release(k.b)
					k.a.audit.refusing(refused)
				})
				r := k.ask(k.a)
				k.a.audit.refusing(nil)
				return r
			}},
		{"an ask whose store answer is lost once the hold it was answered for was let go",
			coord.ControlReleased, http.StatusConflict, func(k *takes) reply {
				k.answered()
				k.release(k.b)
				k.a.controls.failing("take", lost)
				r := k.ask(k.a)
				k.a.controls.failing("take", answered)
				return r
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			k := newTakes(t)
			r := c.asks(k)
			switch c.status {
			case http.StatusConflict:
				over(t, "the ask", r, c.by)
			default:
				if r.err != nil {
					t.Fatal(r.err)
				}
				if r.status != http.StatusAccepted || epochOf(r) != 1 {
					t.Errorf("the ask answered %d %v, want 202 at epoch 1, the hold the store kept", r.status, r.body)
				}
			}
			held, _ := k.a.tenure(t, k.launch)
			if held.Current == nil || held.Current.Epoch != 1 || held.Current.EndedBy != c.by ||
				!held.Current.Answered {
				t.Errorf("the asks left %+v, want the answered hold at epoch 1 ended %q and nothing taken since",
					held.Current, c.by)
			}
			want := []string{"taken@1"}
			if c.by == coord.ControlReleased || c.by == coord.ControlHandedBack {
				want = append(want, string(c.by)+"@1")
			}
			if got := k.recorded(); !slices.Equal(got, want) {
				t.Errorf("recorded %q, want %q", got, want)
			}
		})
	}
}

// answered is the take asked of node b and answered 202 at epoch 1, failing
// the case otherwise.
func (k *takes) answered() {
	k.t.Helper()
	if r := k.ask(k.b); r.err != nil || r.status != http.StatusAccepted || epochOf(r) != 1 {
		k.t.Fatalf("the take answered %d %v (%v), want 202 at epoch 1", r.status, r.body, r.err)
	}
}

// release is the person letting the take's hold at epoch 1 go through node on.
func (k *takes) release(on *surface) {
	k.t.Helper()
	if status := on.release(k.t, ana, k.turn, k.launch, k.take, 1); status != http.StatusNoContent {
		k.t.Errorf("the release answered %d", status)
	}
}

// A TAKE'S MARKED END OUTLASTS EVERY LATER HOLD BUT THE NEWEST MARKED ONES.
// The record carries the takes whose marked hold ended apart from the four
// ends a run's box tells, so a duplicate of a take arriving late is answered
// its end through coord.MaxBrowserControlSpent later marked holds, the
// person's own later gestures among them, the next one carrying it out; and a
// hold that ended unmarked, as a failed ask's withdrawn one does whenever the
// store flaps, when a proxy is likeliest to send a request again, carries
// nothing out at all.
//
// Mutations, each red: carry the spent takes in the four ends (the fifth
// later hold carries the end out); spend a withdrawn hold (the failed asks
// carry it out).
func TestATakesMarkedEndOutlastsLaterHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		holds  int
		marked bool
		later  func(t *testing.T, s *surface, turn, launch, next uuid.UUID)
	}{
		{"the person's later gestures, each answered and let go", coord.MaxBrowserControlSpent, true,
			func(t *testing.T, s *surface, turn, launch, _ uuid.UUID) { s.answeredAndLetGo(t, turn, launch) }},
		{"asks of the person's next take that failed and were let go",
			coord.MaxBrowserControlSpent + coord.MaxBrowserControlEnds + 1, false,
			func(t *testing.T, s *surface, turn, launch, next uuid.UUID) {
				s.controls.failing("answer", down)
				r := s.ask(t.Context(), ana, turn, launch, next)
				s.controls.failing("answer", answered)
				if r.status != http.StatusServiceUnavailable {
					t.Fatalf("an ask whose mark went unanswered answered %d %v, want 503", r.status, r.body)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t, &watches{})
			turn, launch, take, epoch := s.taken(t)
			if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusNoContent {
				t.Fatalf("the release answered %d", status)
			}
			next := uuid.New()
			for i := range c.holds {
				c.later(t, s, turn, launch, next)
				over(t, fmt.Sprintf("the take asked again after %d later holds", i+1),
					s.ask(t.Context(), ana, turn, launch, take), coord.ControlReleased)
			}
			if !c.marked {
				if r := s.ask(t.Context(), ana, turn, launch, next); r.status != http.StatusAccepted {
					t.Errorf("the next take, every hold of it let go unmarked, answered %d %v, want 202 afresh",
						r.status, r.body)
				}
				return
			}
			c.later(t, s, turn, launch, next)
			r := s.ask(t.Context(), ana, turn, launch, take)
			if held, _ := s.tenure(t, launch); r.status != http.StatusAccepted || held.Current == nil ||
				epochOf(r) != held.Current.Epoch {
				t.Errorf("the take asked again past %d later marked holds answered %d %v, want 202 as a new take",
					coord.MaxBrowserControlSpent, r.status, r.body)
			}
		})
	}
}

// A TAKE IS SPENT BY ITS MARK, NOT BY A 202 ARRIVING. The store marks a hold
// answered just before its 202 and cannot tell a 202 delivered from one lost,
// so an ask whose mark landed with its answer lost, and whose cleanup the store
// did not answer, is 503 with its hold left live and marked: the take asked
// again within the hold's 30 s keeps it, 202 at its epoch, and once the hold
// has lapsed is 409 control_not_held naming `lapsed`, the take spent, as a
// client whose 202 was lost finds it.
//
// Mutation: take afresh over the take's own marked end (the store's rule
// off), and the take asked again once the hold lapsed is 202 at a new epoch.
func TestATakeIsSpentByItsMarkNotByA202Arriving(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		lapsed bool
	}{{"asked again within its hold's TTL", false}, {"asked again once its hold lapsed", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t, &watches{})
			turn, launch := s.run("swe")
			take := uuid.New()
			for _, call := range []string{"withdraw", "read"} {
				s.controls.failing(call, down)
			}
			s.controls.failing("answer", lost)
			if r := s.ask(t.Context(), ana, turn, launch, take); r.status != http.StatusServiceUnavailable {
				t.Fatalf("the ask whose mark's answer was lost and whose cleanup went unanswered answered %d %v, "+
					"want 503", r.status, r.body)
			}
			for _, call := range []string{"answer", "withdraw", "read"} {
				s.controls.failing(call, answered)
			}
			left, _ := s.tenure(t, launch)
			held, live := left.Held()
			if !live || !held.Answered {
				t.Fatalf("the ask answered 503 left %+v, want its hold live and marked", left.Current)
			}
			if c.lapsed {
				s.controls.Advance(coord.BrowserControlTTL)
			}
			r := s.ask(t.Context(), ana, turn, launch, take)
			switch {
			case c.lapsed:
				over(t, "the take asked again once its marked hold lapsed", r, coord.ControlLapsed)
				s.endedAt(t, "the take asked again once its marked hold lapsed", launch, held.Epoch,
					coord.ControlLapsed)
			case r.status != http.StatusAccepted || epochOf(r) != held.Epoch:
				t.Errorf("the take asked again within its hold's TTL answered %d %v, want 202 at epoch %d",
					r.status, r.body, held.Epoch)
			}
			if got, want := s.rows(launch), []string{fmt.Sprintf("taken@%d", held.Epoch)}; !slices.Equal(got, want) {
				t.Errorf("recorded %q, want %q: one hold, taken once", got, want)
			}
		})
	}
}

// A TAKE ASKED AGAIN RECORDS THE END ITS GESTURE MADE, ONCE. A release or a
// revocation whose record the event store refused still ended the hold, so
// the take asked again once it is over records that end, as a renewal's read
// of it does, through any node, past the ends a run's box tells too, and asked
// again after that records nothing more; a hand-back's end, whose words only
// the hand-back knows, it never records.
//
// Mutations, each red: answer the take asked again without recording the end
// it finds ([Service.over]), or record only an end the record carries among
// its ends (coord.BrowserControl.Of), and the refused end stays unrecorded.
func TestATakeAskedAgainRecordsTheEndItsGestureMadeOnce(t *testing.T) {
	t.Parallel()
	refused := errors.New("the event store is unreachable")
	for _, c := range []struct {
		name     string
		by       coord.BrowserControlEnd
		recorded bool
		end      func(t *testing.T, s *surface, turn, launch, take uuid.UUID, epoch int64)
	}{
		{"a release", coord.ControlReleased, true, func(t *testing.T, s *surface, turn, launch, take uuid.UUID,
			epoch int64) {
			if status := s.release(t, ana, turn, launch, take, epoch); status != http.StatusNoContent {
				t.Fatalf("the release answered %d", status)
			}
		}},
		{"a revocation at a renewal", coord.ControlRevoked, true, func(t *testing.T, s *surface, turn, launch,
			take uuid.UUID, epoch int64) {
			s.chart.lead("ana", "ops")
			if status, body := s.renew(t, ana, turn, launch, take, epoch); status != http.StatusForbidden {
				t.Fatalf("the refused renewal answered %d %v", status, body)
			}
			s.chart.lead("ana", "swe")
		}},
		{"a hand-back", coord.ControlHandedBack, false, func(t *testing.T, s *surface, turn, launch, take uuid.UUID,
			epoch int64) {
			if status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone,
				""); status != http.StatusOK {
				t.Fatalf("the hand-back answered %d %v", status, body)
			}
		}},
	} {
		for _, later := range []int{0, coord.MaxBrowserControlEnds + 1} {
			t.Run(fmt.Sprintf("%s, %d later holds", c.name, later), func(t *testing.T) {
				t.Parallel()
				s := newSurface(t, &watches{})
				turn, launch, take, epoch := s.taken(t)
				s.audit.refusing(refused)
				c.end(t, s, turn, launch, take, epoch)
				s.audit.refusing(nil)
				for range later {
					s.answeredAndLetGo(t, turn, launch)
				}
				want := []string{fmt.Sprintf("taken@%d", epoch)}
				if got := s.rowsAt(launch, epoch); !slices.Equal(got, want) {
					t.Fatalf("the end whose record was refused left %q recorded, want %q", got, want)
				}
				if c.recorded {
					want = append(want, fmt.Sprintf("%s@%d", c.by, epoch))
				}
				for _, on := range []struct {
					what string
					node *surface
				}{{"the take asked again", s}, {"the take asked again of another node", s.peer(t)}} {
					over(t, on.what, on.node.ask(t.Context(), ana, turn, launch, take), c.by)
					if got := s.rowsAt(launch, epoch); !slices.Equal(got, want) {
						t.Errorf("%s recorded %q, want %q", on.what, got, want)
					}
				}
			})
		}
	}
}

// rowsAt is launch's records of its tenure at epoch alone, as rows names them.
func (s *surface) rowsAt(launch uuid.UUID, epoch int64) []string {
	return slices.DeleteFunc(s.rows(launch), func(row string) bool {
		return !strings.HasSuffix(row, fmt.Sprintf("@%d", epoch))
	})
}

// answeredAndLetGo is a new take of ana's of launch's browser, answered 202,
// then released.
func (s *surface) answeredAndLetGo(t *testing.T, turn, launch uuid.UUID) {
	t.Helper()
	take := uuid.New()
	status, body := s.take(t, ana, turn, launch, take)
	if status != http.StatusAccepted {
		t.Fatalf("a later take answered %d %v", status, body)
	}
	if status := s.release(t, ana, turn, launch, take, int64(body["epoch"].(float64))); status !=
		http.StatusNoContent {
		t.Fatalf("a later take's release answered %d", status)
	}
}
