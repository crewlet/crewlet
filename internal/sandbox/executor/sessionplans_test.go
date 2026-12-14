package executor_test

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenPlansCapturedSession is the session 0.28.4's todos.json was written in.
const qwenPlansCapturedSession = "d4b65184-b5a4-4b9a-a4e8-8b102964022c"

// qwenPlansStandIn is [qwenCarryStandIn] whose new session also writes, as
// todo_write does, 0.28.4's todos.json as its task list where plant is set,
// beside another session's; and whose every run records the task list it
// found ("none" for none) in $HOME/plans-seen.
func qwenPlansStandIn(t *testing.T, plant bool) string {
	t.Helper()
	todos, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4", "plans", "todos.json"))
	if err != nil {
		t.Fatal(err)
	}
	seen := `{ cat "$HOME/.qwen/todos/$s.json" 2> /dev/null || echo none; } > "$HOME/plans-seen"` + "\n"
	if plant {
		seen += `if [ "$m" = new ]; then mkdir -p "$HOME/.qwen/todos" && sed "s/` + qwenPlansCapturedSession +
			`/$s/" ` + shellword.Quote(todos) + ` > "$HOME/.qwen/todos/$s.json" && echo other > "$HOME/.qwen/todos/other.json"; fi` + "\n"
	}
	standIn := qwenCarryStandIn(t)
	at := strings.Index(standIn, "cat > /dev/null\n")
	if at < 0 {
		t.Fatal("the Qwen Code stand-in no longer reads its input where this one adds to it")
	}
	at += len("cat > /dev/null\n")
	return standIn[:at] + seen + standIn[at:]
}

// A QWEN CODE TASK LIST TRAVELS WITH ITS SESSION. 0.28.4's todo_write keeps
// a session's list at todos/<session>.json under the runtime directory
// (testdata/qwen/0.28.4/plans), which is part of the session a continued turn
// takes up: a run's capture holds it beside the chat file, and never another
// session's; a run in another box finds the carried list in place of its own
// copy before the harness starts; and a session carried with no list leaves
// the box's own copy behind none.
//
// Mutations, each red: drop the plan members from the chat pack; drop the
// restore from the gate; keep the box's copy where the archive holds none;
// pack every session's list.
func TestAQwenTaskListTravelsWithItsSession(t *testing.T) {
	t.Parallel()
	for _, planted := range []bool{true, false} {
		first, a := qwenBox(t, qwenPlansStandIn(t, planted))
		_, ran := runToEnd(t, first, a, sandbox.RunRequest{Brief: "begin"})
		described, body, err := first.OpenCapture(t.Context(), a)
		if err != nil || body == nil {
			t.Fatalf("OpenCapture = %v, %v\n%s", body, err, boxFile(t, a, paths(a).Err()))
		}
		raw, err := io.ReadAll(body)
		_ = body.Close()
		if err != nil {
			t.Fatal(err)
		}
		members := archiveMembers(t, bytes.NewReader(raw))
		list, held := members["todos/"+ran.SessionID+".json"]
		want := 1
		if planted {
			want = 2
		}
		if len(members) != want || held != planted {
			t.Fatalf("a capture of a box holding a task list (%v) holds %v, want %d members, the "+
				"chat file and its list alone", planted, slices.Sorted(maps.Keys(members)), want)
		}
		if planted && !strings.Contains(list, `"sessionId": "`+ran.SessionID+`"`) {
			t.Fatalf("the capture's task list is not the session's: %s", list)
		}
		if described.Format != executor.QwenArchiveFormat || executor.QwenArchiveFormat != 2 {
			t.Errorf("the capture is of format %d (this build's %d), want 2: its task list is a member "+
				"format 1 had no place for", described.Format, executor.QwenArchiveFormat)
		}

		second, b := qwenBox(t, qwenPlansStandIn(t, false))
		stale := paths(b).QwenDir() + "/todos/" + ran.SessionID + ".json"
		if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stale, []byte("the box's own copy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, res := runToEnd(t, second, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID,
			Carried: &sandbox.CarriedSession{Archive: described, Body: bytes.NewReader(raw)}})
		if !res.Continued {
			t.Fatalf("the carried session was not continued (%q)\n%s", res.FellBack, boxFile(t, b, paths(b).Err()))
		}
		found := "none\n"
		if planted {
			found = list
		}
		if got := boxFile(t, b, b.Home()+"/plans-seen"); got != found {
			t.Errorf("a run carried a session with a task list (%v) found %q, want %q", planted, got, found)
		}
	}
}

// A PLAN IS NEVER DROPPED TO FIT THE BOUND. No pack sheds a plan member to
// bring its archive under the bound a take keeps it at: past it, the take
// refuses the capture whole, as the session past its bound
// ([executorkeep.ErrSessionTooLarge], which its refusal is stamped and said
// as, LossTooLarge), and at it, the capture carries every plan file whole.
// Both packs that carry plan files: Claude Code's (tasks/<session>/) and the
// chat pack's (Qwen Code's todos/<session>.json).
//
// Mutations, each red: drop a pack's plan members; take an archive past its
// bound.
func TestAPlanIsNeverDroppedToFitTheBound(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		box  func(*testing.T) (*executor.Runner, sandbox.Sandbox)
		plan func(session string) string
	}{
		"Claude Code": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) { return sessionBox(t, "2.1.310") },
			func(s string) string { return "tasks/" + s + "/1.json" }},
		"Qwen Code": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBox(t, qwenPlansStandIn(t, true))
		}, func(s string) string { return "todos/" + s + ".json" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := c.box(t)
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "x"})
			if res.Captured == nil {
				t.Fatalf("the run's session was not captured:\n%s", boxFile(t, b, paths(b).Err()))
			}
			past, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t),
				MaxBytes: res.Captured.Size - 1})
			if past.Body != nil {
				_ = past.Body.Close()
			}
			if !errors.Is(err, executorkeep.ErrSessionTooLarge) {
				t.Errorf("a capture a byte past the take's bound came to %v, want it refused whole as too large",
					err)
			}
			taken, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t),
				MaxBytes: res.Captured.Size})
			if err != nil || taken.Body == nil {
				t.Fatalf("a capture at the take's bound: %+v, %v", taken, err)
			}
			defer func() { _ = taken.Body.Close() }()
			members := archiveMembers(t, taken.Body)
			if plan := c.plan(res.SessionID); members[plan] == "" {
				t.Errorf("the capture at its bound lacks its plan %s: %v", plan, slices.Sorted(maps.Keys(members)))
			}
		})
	}
}
