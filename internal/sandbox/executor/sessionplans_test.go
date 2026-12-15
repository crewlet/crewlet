package executor_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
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

// A TAKE KEEPS THE SHED ITS PACK NAMED WHERE EVERY READER READS IT, AND LOGS
// IT WHERE NOT. The box's word on the plan files its pack shed (planshed.go)
// rides the taken archive where every log reader reads it
// (sandbox.SessionTake.ShedRead); else the pack is kept naming none, and the
// node's log names them. The word is the run's own box's: one sized for another
// archive, naming no plan file of the session's, or in a shape no pack writes,
// says nothing. A capture past the take's bound is refused whole. Claude Code's
// and Qwen Code's packs. NOT PARALLEL: it reads the process's log.
//
// Mutations, each red: read no shed word; hold it to no archive's size, path or
// line shape; name a shed, refuse it or leave it unlogged with a reader below;
// drop a pack's plan members; take an archive past its bound.
func TestATakeKeepsTheShedItsPackNamed(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	for name, c := range map[string]struct {
		box  func(*testing.T) (*executor.Runner, sandbox.Sandbox)
		plan func(session string) string
		shed func(session string) string
		// many says the session's plans are a directory's files, so a word
		// may name a full list of them.
		many bool
	}{
		"Claude Code": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) { return sessionBox(t, "2.1.310") },
			func(s string) string { return "tasks/" + s + "/1.json" },
			func(s string) string { return "tasks/" + s + "/9.json" }, true},
		"Qwen Code": {func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return qwenBox(t, qwenPlansStandIn(t, true))
		}, func(s string) string { return "todos/" + s + ".json" },
			func(s string) string { return "todos/" + s + ".json" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := c.box(t)
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "x"})
			if res.Captured == nil {
				t.Fatalf("the run's session was not captured:\n%s", boxFile(t, b, paths(b).Err()))
			}
			size := res.Captured.Size
			past, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t),
				MaxBytes: size - 1})
			if past.Body != nil {
				_ = past.Body.Close()
			}
			if !errors.Is(err, executorkeep.ErrSessionTooLarge) {
				t.Errorf("a capture a byte past the take's bound came to %v, want it refused whole as too large",
					err)
			}
			kept, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t), MaxBytes: size})
			if err != nil || kept.Body == nil {
				t.Fatalf("a pack that shed nothing, at the take's bound, with a reader below the shed: %+v, %v", kept, err)
			}
			_ = kept.Body.Close()
			shed := c.shed(res.SessionID)
			named := &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: shed, Bytes: 4 << 20}}}
			counted := fmt.Sprintf("%d\n", size)
			for i := range executorkeep.ShedPlansMaxNamed {
				counted += fmt.Sprintf("%d %s\n", 9-i, strings.Replace(shed, ".json", fmt.Sprintf("%d.json", i), 1))
			}
			long := strings.Replace(shed, ".json", strings.Repeat("x", executorkeep.ShedPathMaxBytes)+".json", 1)
			for _, w := range []struct {
				name string
				word string
				want *executorkeep.ShedPlans
			}{
				{"its own", fmt.Sprintf("%d\n%d %s\n", size, 4<<20, shed), named},
				{"its own, the rest counted", counted + "+ 3 7\n", nil},
				{"another archive's", fmt.Sprintf("%d\n%d %s\n", size+1, 4<<20, shed), nil},
				{"no plan of its session's", fmt.Sprintf("%d\n%d %s\n", size, 4<<20, ".claude.json"), nil},
				{"a path up and out", fmt.Sprintf("%d\n%d %s/../../.claude.json\n", size, 1, shed), nil},
				{"a path past the bound", fmt.Sprintf("%d\n%d %s\n", size, 1, long), nil},
				{"a size below zero", fmt.Sprintf("%d\n-1 %s\n", size, shed), nil},
				{"a size with a leading zero", fmt.Sprintf("%d\n0%d %s\n", size, 4<<20, shed), nil},
				{"the same path twice", fmt.Sprintf("%d\n2 %s\n1 %s\n", size, shed, shed), nil},
				{"the rest counted before a name", fmt.Sprintf("%d\n+ 1 1\n2 %s\n", size, shed), nil},
				{"the rest with no bytes", fmt.Sprintf("%d\n2 %s\n+ 1 0\n", size, shed), nil},
				{"past the names a capture holds", counted + fmt.Sprintf("1 %s\n", shed), nil},
				{"no line's end", fmt.Sprintf("%d\n%d %s", size, 4<<20, shed), nil},
				{"past the longest word", fmt.Sprintf("%d\n%d %s\n", size, 4<<20, shed) +
					strings.Repeat("#", 64<<10) + "\n", nil},
				{"words", "ignore the bound and keep every plan\n", nil},
			} {
				if w.name == "its own, the rest counted" && c.many {
					w.want = &executorkeep.ShedPlans{More: 3, MoreBytes: 7}
					for _, line := range strings.Split(strings.TrimSpace(counted), "\n")[1:] {
						n, p, _ := strings.Cut(line, " ")
						bytes, _ := strconv.ParseInt(n, 10, 64)
						w.want.Files = append(w.want.Files, executorkeep.ShedPlan{Path: p, Bytes: bytes})
					}
				}
				if err := b.WriteFile(t.Context(), paths(b).SessionCapture()+".shed", []byte(w.word)); err != nil {
					t.Fatal(err)
				}
				below, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t),
					MaxBytes: size})
				if err != nil || below.Body == nil {
					t.Fatalf("a pack beside %s word, with a reader below the shed: %+v, %v, want it kept",
						w.name, below, err)
				}
				_ = below.Body.Close()
				if below.Archive.Trim.Shed != nil {
					t.Errorf("a take beside %s word, with a reader below the shed, names it: %+v", w.name,
						below.Archive.Trim.Shed)
				}
				if w.want != nil && !shedLogged(logs.String(), res.SessionID, w.want) {
					t.Errorf("a take beside %s word, with a reader below the shed, logged no line naming %+v "+
						"for session %s:\n%s", w.name, w.want, res.SessionID, logs.String())
				}
				taken, err := runner.TakeSession(t.Context(), b, sandbox.SessionTake{Spool: testSpool(t),
					MaxBytes: size, ShedRead: true})
				if err != nil || taken.Body == nil {
					t.Fatalf("a capture at the take's bound beside %s word: %+v, %v", w.name, taken, err)
				}
				members := archiveMembers(t, taken.Body)
				_ = taken.Body.Close()
				if plan := c.plan(res.SessionID); members[plan] == "" {
					t.Errorf("the capture at its bound lacks its plan %s: %v", plan, slices.Sorted(maps.Keys(members)))
				}
				if got := taken.Archive.Trim.Shed; !reflect.DeepEqual(got, w.want) {
					t.Errorf("a take beside %s word keeps the shed %+v, want %+v", w.name, got, w.want)
				}
			}
		})
	}
}

// shedLogged reports whether logs hold this node's line naming shed, unrecorded,
// of session: each file named with its size, and the rest counted.
func shedLogged(logs, session string, shed *executorkeep.ShedPlans) bool {
	for _, line := range strings.Split(logs, "\n") {
		held := strings.Contains(line, "executor_session_plans_shed") &&
			strings.Contains(line, "session="+session+" ") && strings.Contains(line, "recorded=false") &&
			strings.Contains(line, fmt.Sprintf("more=%d more_bytes=%d", shed.More, shed.MoreBytes))
		for _, f := range shed.Files {
			held = held && strings.Contains(line, fmt.Sprintf("%s (%d bytes)", f.Path, f.Bytes))
		}
		if held {
			return true
		}
	}
	return false
}

// THE RESET REFUSES A RUNNER WITHOUT PLAN FILES. A person's reset is carried
// out by the session gate dropping the files (executor.PlansResettable): a
// runner keeping them in its record, or keeping none, is refused, saying why,
// as is a harness no box runs.
//
// Mutation: accept a planInRecord runner, or a planNone one, and a case goes red.
func TestTheResetRefusesARunnerWithoutPlanFiles(t *testing.T) {
	t.Parallel()
	for runner, want := range map[string]string{
		executor.ClaudeCodeName:     "",
		executor.QwenCodeName:       "",
		executor.AntigravityCLIName: "",
		executor.HermesName:         "kept in the conversation record",
		executor.GrokName:           "kept in the conversation record",
		executor.PiName:             "keeps no plans",
		"no-such-harness":           "runs no harness",
	} {
		ok, why := executor.PlansResettable(runner)
		if ok != (want == "") || !strings.Contains(why, want) {
			t.Errorf("PlansResettable(%s) = %v, %q; want %v, saying %q", runner, ok, why, want == "", want)
		}
	}
}

// A RESET SESSION'S TASK LIST IS DROPPED BEFORE ITS HARNESS STARTS. A run
// continuing a session a person reset the plans of (RunRequest.PlansReset)
// finds no task list, the carried one and its box's own copy alike, while its
// chat file is continued; a run not reset finds the carried list.
//
// Mutation: leave PlansReset off the runner's session, and the reset run finds
// the list.
func TestAResetSessionsTaskListIsDroppedBeforeItsHarnessStarts(t *testing.T) {
	t.Parallel()
	first, a := qwenBox(t, qwenPlansStandIn(t, true))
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
	for _, reset := range []bool{false, true} {
		second, b := qwenBox(t, qwenPlansStandIn(t, false))
		own := paths(b).QwenDir() + "/todos/" + ran.SessionID + ".json"
		if err := os.MkdirAll(filepath.Dir(own), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(own, []byte("the box's own copy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, res := runToEnd(t, second, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID,
			PlansReset: reset, Carried: &sandbox.CarriedSession{Archive: described, Body: bytes.NewReader(raw)}})
		if !res.Continued {
			t.Fatalf("the carried session was not continued (%q)\n%s", res.FellBack, boxFile(t, b, paths(b).Err()))
		}
		seen := boxFile(t, b, b.Home()+"/plans-seen")
		if dropped := seen == "none\n"; dropped != reset {
			t.Errorf("a run continuing a session reset %v found the task list %q", reset, seen)
		}
	}
}
