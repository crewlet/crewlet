package browserapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// reply is a gesture's answer as [surface.ask] hands it back.
type reply struct {
	status int
	retry  string
	body   map[string]any
	err    error
}

// ask is a take of launch on turn under take as `as`, answered failing
// nothing, so a case may send it from any goroutine.
func (s *surface) ask(ctx context.Context, as iam.Principal, turn, launch, take uuid.UUID) reply {
	status, header, body, err := s.send(ctx, as, http.MethodPut, turn.String(), "control",
		map[string]any{"launch_id": launch, "take": take})
	return reply{status: status, retry: header.Get("Retry-After"), body: body, err: err}
}

// refusing has the audit refuse every record from now on, or none where err is
// nil.
func (a *audit) refusing(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refuse = err
}

// refusingTaken has the audit refuse every record of a take, `taken`, while
// err is set, keeping each other record: an event store that refuses some
// publishes and takes others.
func (a *audit) refusingTaken(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refuseTaken = err
}

// losing has the audit keep the next gesture's record and answer err, as a
// publish that landed but whose answer was lost.
func (a *audit) losing(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lose = err
}

// takes is one take of a run asked of two nodes of one fleet, a the node it is
// first asked of and b another, each ask a request of its own.
type takes struct {
	t                  *testing.T
	a, b               *surface
	turn, launch, take uuid.UUID
}

// newTakes is a run's take, asked of two nodes of one fleet.
func newTakes(t *testing.T) *takes {
	a := newSurface(t, &watches{})
	turn, launch := a.run("swe")
	return &takes{t: t, a: a, b: a.peer(t), turn: turn, launch: launch, take: uuid.New()}
}

// ask is the take asked of a node, as ana.
func (k *takes) ask(on *surface) reply {
	return on.ask(context.WithoutCancel(k.t.Context()), ana, k.turn, k.launch, k.take)
}

// recorded is each gesture record of the run, as phase@epoch.
func (k *takes) recorded() []string {
	var rows []string
	for _, g := range k.a.audit.gestured() {
		if g.LaunchID == k.launch.String() {
			rows = append(rows, fmt.Sprintf("%s@%d", g.Phase, g.Epoch))
		}
	}
	return rows
}

// epochOf is the epoch a take's 202 names.
func epochOf(r reply) int64 {
	epoch, _ := r.body["epoch"].(float64)
	return int64(epoch)
}

// A TAKE'S CLEANUP NEVER LETS GO OF A HOLD AN ASK OF THE TAKE WAS ANSWERED FOR.
// The same take asked again keeps its tenure, so an ask whose store answer was
// lost, whose record was refused or whose mark went unanswered ends it only
// where no ask of the take marked it, as one does before it is answered 202:
// the store refuses to withdraw a marked tenure, whichever node each ask is
// served by. Every ask is then answered the same 202, the person's renewals
// hold, and the tenure is recorded taken once.
//
// Mutations, each red: the fix removed (the store withdrawing a marked tenure,
// the route reading no mark, 503 whatever its cleanup found); answer 202
// without marking; answer 503 where the cleanup found the tenure answered.
func TestATakesCleanupNeverLetsGoOfAHoldAnAskOfTheTakeWasAnsweredFor(t *testing.T) {
	t.Parallel()
	refused := errors.New("the event store is unreachable")
	for _, c := range []struct {
		name string
		asks func(k *takes) []reply
	}{
		{"asked again of another node while the first ask's answer is lost", func(k *takes) []reply {
			var again reply
			k.a.controls.failing("take", lost)
			k.a.controls.meanwhile("take", true, func() {
				k.a.controls.failing("take", answered)
				again = k.ask(k.b)
			})
			first := k.ask(k.a)
			return []reply{again, first}
		}},
		{"the first ask's write landing after the take asked again was answered, its answer lost",
			func(k *takes) []reply {
				again := k.ask(k.b)
				k.a.controls.failing("take", lost)
				return []reply{again, k.ask(k.a)}
			}},
		{"asked again between the first ask's read back and its withdrawal", func(k *takes) []reply {
			var again reply
			k.a.controls.failing("take", lost)
			k.a.controls.meanwhile("read", true, func() {
				k.a.controls.failing("take", answered)
				again = k.ask(k.b)
			})
			first := k.ask(k.a)
			return []reply{again, first}
		}},
		{"the first ask's record refused after the take asked again recorded it", func(k *takes) []reply {
			var again reply
			k.a.audit.whileRecording(func() {
				again = k.ask(k.b)
				k.a.audit.refusing(refused)
			})
			first := k.ask(k.a)
			k.a.audit.refusing(nil)
			return []reply{again, first}
		}},
		{"the first ask's record refused before the take asked again recorded it", func(k *takes) []reply {
			var again reply
			k.a.audit.refusing(refused)
			k.a.controls.meanwhile("withdraw", false, func() {
				k.a.audit.refusing(nil)
				again = k.ask(k.b)
			})
			first := k.ask(k.a)
			return []reply{again, first}
		}},
		{"asked again with its record refused after the first ask was answered", func(k *takes) []reply {
			first := k.ask(k.a)
			k.a.audit.refusing(refused)
			again := k.ask(k.b)
			k.a.audit.refusing(nil)
			return []reply{first, again}
		}},
		{"an ask whose mark's answer is lost, then asked again", func(k *takes) []reply {
			k.a.controls.failing("answer", lost)
			first := k.ask(k.a)
			k.a.controls.failing("answer", answered)
			return []reply{first, k.ask(k.b)}
		}},
		{"asked again between the first ask's unanswered withdrawal and its read back", func(k *takes) []reply {
			var again reply
			k.a.audit.refusing(refused)
			k.a.controls.failing("withdraw", down)
			k.a.controls.meanwhile("withdraw", true, func() {
				k.a.audit.refusing(nil)
				again = k.ask(k.b)
			})
			first := k.ask(k.a)
			k.a.controls.failing("withdraw", answered)
			return []reply{again, first}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			k := newTakes(t)
			for i, r := range c.asks(k) {
				if r.err != nil {
					t.Fatal(r.err)
				}
				if r.status != http.StatusAccepted || epochOf(r) != 1 {
					t.Errorf("ask %d answered %d %v, want 202 at epoch 1", i+1, r.status, r.body)
				}
			}
			if held, _ := k.a.tenure(t, k.launch); held.Current == nil || held.Current.Epoch != 1 ||
				held.Current.Ended() || !held.Current.Answered {
				t.Fatalf("the asks left %+v, want the tenure at epoch 1 held and marked answered", held.Current)
			}
			for _, on := range []*surface{k.a, k.b} {
				if status, body := on.renew(t, ana, k.turn, k.launch, k.take, 1); status != http.StatusOK {
					t.Errorf("the person's renewal answered %d %v, want 200", status, body)
				}
			}
			if got := k.recorded(); !slices.Equal(got, []string{"taken@1"}) {
				t.Errorf("recorded %q, want the take once", got)
			}
		})
	}
}

// A TAKE NOBODY WAS ANSWERED FOR IS LET GO AT ONCE. An ask that leaves a
// tenure no ask of the take marked (its store answer lost and its hold read
// back unmarked, its mark never applied, or its record refused or its answer
// lost) withdraws it, `released`, and is 503, the end recorded only after
// `taken`, published again where a publish of it failed. Another ask of the
// take that kept that tenure finds it let go when it would mark it, records
// how it ended and is 503 naming a 1-second wait; asked again, the take is
// taken afresh.
//
// Mutations, each red: answer 202 without marking; answer the mark's refusal
// 202; record no end where the mark finds the tenure let go or where a publish
// of `taken` lost its answer; record an end whose `taken` failed; name no wait.
func TestATakeNobodyWasAnsweredForIsLetGoAtOnce(t *testing.T) {
	t.Parallel()
	refused := errors.New("the event store is unreachable")
	unanswered := errors.New("the event store's answer was lost")
	recordedAndLetGo := []string{"taken@1", "released@1"}
	for _, c := range []struct {
		name     string
		retry    []string // each ask's Retry-After, "" for any
		recorded []string // the first tenure's records
		asks     func(k *takes) []reply
	}{
		{"an ask whose answer is lost, its hold read back unanswered", []string{""}, recordedAndLetGo,
			func(k *takes) []reply {
				k.a.controls.failing("take", lost)
				first := k.ask(k.a)
				k.a.controls.failing("take", answered)
				return []reply{first}
			}},
		{"an ask whose mark the store never applied", []string{""}, recordedAndLetGo, func(k *takes) []reply {
			k.a.controls.failing("answer", down)
			first := k.ask(k.a)
			k.a.controls.failing("answer", answered)
			return []reply{first}
		}},
		{"an ask whose record landed with its answer lost", []string{""}, recordedAndLetGo, func(k *takes) []reply {
			k.a.audit.losing(unanswered)
			return []reply{k.ask(k.a)}
		}},
		{"an ask whose answer is lost, its record of the hold read back landing with its answer lost", []string{""},
			recordedAndLetGo, func(k *takes) []reply {
				k.a.controls.failing("take", lost)
				k.a.audit.losing(unanswered)
				first := k.ask(k.a)
				k.a.controls.failing("take", answered)
				return []reply{first}
			}},
		{"an ask whose every record of the take is refused, its end not", []string{""}, nil, func(k *takes) []reply {
			k.a.audit.refusingTaken(refused)
			first := k.ask(k.a)
			k.a.audit.refusingTaken(nil)
			return []reply{first}
		}},
		{"an ask whose answer is lost, its every record of the hold read back refused, its end not", []string{""},
			nil, func(k *takes) []reply {
				k.a.controls.failing("take", lost)
				k.a.audit.refusingTaken(refused)
				first := k.ask(k.a)
				k.a.audit.refusingTaken(nil)
				k.a.controls.failing("take", answered)
				return []reply{first}
			}},
		{"the first ask letting go of the hold the take asked again kept, before its mark", []string{"", "1"},
			recordedAndLetGo, func(k *takes) []reply {
				// THE FIRST ASK'S RECORDS ARE REFUSED, so the end is recorded by
				// the ask that kept the hold, or by nobody.
				again := make(chan reply, 1)
				marking, mark := k.a.controls.pause("answer", false)
				k.t.Cleanup(mark)
				k.a.controls.failing("take", lost)
				k.a.controls.meanwhile("take", true, func() {
					k.a.controls.failing("take", answered)
					go func() { again <- k.ask(k.b) }()
					select {
					case <-marking:
					case r := <-again:
						k.t.Fatalf("the take asked again answered %d %v before it marked anything", r.status, r.body)
					}
					k.a.audit.refusing(refused)
				})
				first := k.ask(k.a)
				k.a.audit.refusing(nil)
				mark()
				return []reply{first, <-again}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			k := newTakes(t)
			for i, r := range c.asks(k) {
				if r.err != nil {
					t.Fatal(r.err)
				}
				if r.status != http.StatusServiceUnavailable || r.body["error"] != "unavailable" || r.retry == "" ||
					c.retry[i] != "" && r.retry != c.retry[i] {
					t.Errorf("ask %d answered %d %v naming %q, want 503 unavailable naming %q", i+1, r.status, r.body,
						r.retry, c.retry[i])
				}
			}
			if held, _ := k.a.tenure(t, k.launch); held.Current == nil || held.Current.Epoch != 1 ||
				held.Current.EndedBy != coord.ControlReleased {
				t.Fatalf("the asks left %+v, want the tenure at epoch 1 released", held.Current)
			}
			if got := k.recorded(); !slices.Equal(got, c.recorded) {
				t.Errorf("recorded %q, want %q: an end only after its take", got, c.recorded)
			}
			if again := k.ask(k.b); again.status != http.StatusAccepted || epochOf(again) != 2 {
				t.Errorf("the take asked again answered %d %v, want 202 afresh at epoch 2", again.status, again.body)
			}
		})
	}
}
