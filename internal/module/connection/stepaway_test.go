package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// asksOnce has the program come to nothing whenever it is asked to do that, with what one
// request to the app came to, as a module's program gives it up.
func (w *works) asksOnce(do string) {
	w.program[do] = func(ctx context.Context, q asktest.Question) (any, error) {
		got, err := q.Post(ctx, "https://api.robots.example.com/v1/robots", "company", map[string]any{}, nil)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("Acme answered with the status %d (down)", got.Status)
	}
}

// everyStep takes each step of each change of Ada's by itself, as [seataccess.Sync] would, and is
// what became of those that failed or told her of something, by the change and the step's place.
func (w *works) everyStep(in seataccess.SyncInput) (failed map[string]error, told []string) {
	w.t.Helper()
	ada := seataccess.SeatRef{Handle: "ada", Name: "Ada"}
	rec, _ := w.ledger.Record("desk", "ada")
	if !rec.Held() {
		w.t.Fatal("the premise: nobody has read who Ada is there")
	}
	want := seataccess.Desired{Enabled: true, Level: "build", Scope: []string{"p1"}}
	sess, err := in.Vendor.Open(w.t.Context(), in.Open)
	if err != nil {
		w.t.Fatal(err)
	}
	failed = map[string]error{}
	for _, op := range seataccess.Ops() {
		var prior []seataccess.StepResult
		for i, step := range in.Vendor.Steps(ada, "desk", op, want, seataccess.Observed{Exists: true}) {
			step.Index = i
			res, err := sess.Apply(w.t.Context(), seataccess.ApplyInput{Seat: ada, Lane: "desk", Step: step, Want: want,
				Record: &rec, Credential: rec.Credential, Prior: slices.Clone(prior)})
			if err != nil {
				failed[fmt.Sprintf("%s %d", op, i+1)] = err
			}
			if res.Leftover != nil && res.Leftover.Said != "" {
				told = append(told, res.Leftover.Said)
			}
			prior = append(prior, res)
		}
	}
	return failed, told
}

// WHICHEVER STEP IT IS that the app doesn't answer, or fails at of itself, an agent's row says
// so in a person's words, and never which request it was: that is the log's.
//
// Mutation: tell only what the program's changes come to, and a token that can't be ended names
// its request. Tell only that one, and every change does.
func TestEveryStepSaysThatTheAppIsAway(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		breaks          func(*works)
		says            string
		silent, failing bool
	}{
		"no answer":           {func(w *works) { w.away = errors.New("connection refused") }, "Acme Robots could not be reached", true, false},
		"an error of its own": {func(w *works) { w.bad = http.StatusServiceUnavailable }, "Acme Robots answered with an error of its own (503).", false, true},
	} {
		for how, of := range map[string]struct {
			start  func(*testing.T) (*works, seataccess.SyncInput)
			failed []string // the steps that ask the app for something
			told   int      // those that hold nothing up, and tell of it
		}{
			"accounts that the program makes": {func(t *testing.T) (*works, seataccess.SyncInput) {
				w := newWorks(t)
				w.sync(robotAda)
				w.asksOnce("change")
				return w, w.input(w.company(robotAda))
			}, []string{"create 1", "create 2", "disable 1", "enable 1", "grants 1", "level 1", "mint 1", "remove 1", "retire 1",
				"revoke 1", "rotate 1", "scope 1"}, 0},
			"accounts that a person makes": {func(t *testing.T) (*works, seataccess.SyncInput) {
				w := newAtWork(t, (*works).ends)
				if err := w.sealed.Record(t.Context(), "MODULE_DESK__RETIRED__ADA", `[{"token":"secret-of-tok-1"}]`); err != nil {
					t.Fatal(err)
				}
				w.asksOnce("webhook")
				return w, w.at(public, handAda)
			}, []string{"disable 3", "remove 3", "retire 1"}, 2},
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				w, in := of.start(t)
				c.breaks(w)
				failed, told := w.everyStep(in)
				var steps []string
				for step, err := range failed {
					steps = append(steps, step)
					plain, ok := errors.AsType[*integration.Plain](err)
					if !ok || !strings.HasPrefix(plain.Says, c.says) || strings.Contains(plain.Says, "://") ||
						plain.Unreached != c.silent || plain.Failing != c.failing {
						t.Errorf("%s says %q", step, err)
					}
				}
				if slices.Sort(steps); !slices.Equal(steps, of.failed) {
					t.Errorf("%q failed, want %q", steps, of.failed)
				}
				for _, said := range told {
					if !strings.Contains(said, strings.TrimRight(c.says, ".")) || strings.Contains(said, "://") {
						t.Errorf("Ada is told %q", said)
					}
				}
				if len(told) != of.told {
					t.Errorf("%d steps tell of something, want %d: %q", len(told), of.told, told)
				}
			})
		}
	}
}
