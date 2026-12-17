//go:build unix

package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// recallLog is a debug log Qwen Code 0.28.4 wrote, its lines on its requests and
// its recall kept, its paths made neutral.
func recallLog(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "recall."+name+".debug.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// broke is the log's words for a connection that broke and the wait to send its
// request again, code what broke it.
func broke(code string) string {
	return "2026-12-17T09:52:01.355Z [WARN] [RETRY] Attempt 1 failed. Retrying with backoff in 2s... {\n  kind: 'transport',\n" +
		"  transportCode: '" + code + "'\n} Error: Connection error.\n"
}

// recallEnded is the log's line for a recall that ended for why.
func recallEnded(why string) string {
	return "2026-12-17T09:52:02.494Z [WARN] [AUTO_MEMORY_RECALL] Model-driven auto-memory recall failed; using heuristic fallback. " + why + "\n"
}

// A RECALL QWEN CODE GAVE UP OR LOST IS SAID, off what its debug log says of it,
// and none answered or refused is: seven logs are recorded, the others written by
// hand from their lines. What the main agent lost is its chat file's to say, and
// a log that should be there and is not is said only where there is a memory to
// recall. None of the log's words reach the stream.
//
// Mutation: read either end of a recall given up short, take a refused one for
// one, count the main agent's retries, read the log from its first line, or say
// nothing where it is gone, and a row goes red.
func TestAQwenRecallGivenUpIsSaid(t *testing.T) {
	t.Parallel()
	const measured = "0.28.4"
	mainLost := qwenFailed("s###1", `"error_message":"terminated"`) + "\n" + qwenStarted("s###1") + "\n"
	for name, c := range map[string]struct {
		release, before, log, chat, on string
		memory, idle                   bool
		want                           []string
	}{
		"given up":                            {release: measured, log: recallLog(t, "given-up"), want: []string{executor.SideMark}},
		"given up inside its reply":           {release: measured, log: recallLog(t, "given-up-in-its-reply"), want: []string{executor.SideMark}},
		"refused, then given up":              {release: measured, log: recallLog(t, "refused-then-given-up")},
		"refused, then answered":              {release: measured, log: recallLog(t, "refused-then-answered")},
		"lost, then answered":                 {release: measured, log: recallLog(t, "lost-then-answered"), want: []string{executor.LostRequestMark}},
		"answered":                            {release: measured, log: recallLog(t, "answered"), memory: true},
		"answered with nothing it can use":    {release: measured, log: recallLog(t, "answered-unusably")},
		"lost, then given up":                 {release: measured, log: broke("ECONNRESET") + recallEnded("Error: Retry aborted by signal"), want: []string{executor.SideMark}},
		"its port refused":                    {release: measured, log: broke("ECONNREFUSED") + recallEnded("Error: Retry aborted by signal")},
		"given up in a trace":                 {release: measured, log: strings.ReplaceAll(recallEnded("Error: Request was aborted."), "RECALL] ", "RECALL] [trace_id=a span_id=b] "), want: []string{executor.SideMark}},
		"the main agent's lost":               {release: measured, log: broke("ECONNRESET"), chat: mainLost, want: []string{executor.LostRequestMark}},
		"the main agent's, never sent again":  {release: measured, log: broke("ECONNRESET"), chat: qwenFailed("s###1", `"error_message":"terminated"`) + "\n"},
		"a log the box keeps, an earlier run": {release: measured, on: "1", before: recallLog(t, "given-up"), log: recallLog(t, "answered")},
		"a log the box keeps, this run":       {release: measured, on: "true", before: recallLog(t, "answered"), log: recallLog(t, "given-up"), want: []string{executor.SideMark}},
		"a log the box has off":               {release: measured, on: "0", log: recallLog(t, "given-up"), want: []string{executor.SideMark}},
		"a killed run's log":                  {release: measured, before: recallLog(t, "given-up"), log: recallLog(t, "answered")},
		"no log, a memory to recall":          {release: measured, memory: true, want: []string{executor.LostUnreadMark}},
		"no log, none to recall":              {release: measured},
		"another release, a memory to recall": {release: "0.28.5", memory: true, want: []string{executor.SideUnreadMark}},
		"never started, a memory to recall":   {release: measured, memory: true, idle: true},
		"another release, none to recall":     {release: "0.28.5"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := executor.Paths{Home: t.TempDir()}
			log, kept := p.QwenDebugDir()+"/"+fixtureSession+".txt", p.QwenDebugDir()+"/a-person's.txt"
			chat := p.QwenDir() + "/projects/-work/chats/" + fixtureSession + ".jsonl"
			put := func(file, content string) string {
				return "{ " + appendTo(file) + "; } <<'LINES'\n" + content + "LINES\n"
			}
			start, read := executor.QwenRecallParts(p)
			script := "s=" + fixtureSession + " n=1 v=" + c.release + "\n" + put(kept, "kept\n") + put(chat, `{"type":"user","of":"an earlier run"}`+"\n")
			if c.before != "" {
				script += put(log, c.before)
			}
			if c.memory {
				script += put(p.QwenMemoryDir()+"/memories/steps.md", "a memory\n")
			}
			script += start + "echo \"on=${QWEN_DEBUG_LOG_FILE-}\" >&2\n"
			if !c.idle {
				script += put(chat, `{"type":"user"}`+"\n"+c.chat)
			}
			if c.log != "" {
				script += put(log, c.log) + put(p.QwenDebugDir()+"/its-launcher.txt", "more\n")
			}
			cmd := exec.CommandContext(t.Context(), "sh", "-c", script+read) //nolint:gosec // the script under test
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			if c.on != "" {
				cmd.Env = append(cmd.Env, "QWEN_DEBUG_LOG_FILE="+c.on)
			}
			var said strings.Builder
			cmd.Stderr = &said
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("the script's parts failed: %v\n%s", err, said.String())
			}
			if got := strings.Fields(string(out)); !slices.Equal(got, c.want) {
				t.Errorf("the script says %q, want %q", got, c.want)
			}
			if on := !strings.Contains(said.String(), "on=\n"); on != (c.release == measured) {
				t.Errorf("the log is on: %v, on %s", on, c.release)
			}
			left, _ := filepath.Glob(p.QwenDebugDir() + "/*")
			want := []string{kept}
			if c.on != "" && c.on != "0" {
				want = []string{log, kept, p.QwenDebugDir() + "/its-launcher.txt"}
			}
			slices.Sort(left)
			slices.Sort(want)
			if !slices.Equal(left, want) {
				t.Errorf("the box is left %q, want %q", left, want)
			}
		})
	}
}

// A RUN WHOSE RECALL WAS GIVEN UP IS SHORT BY IT, through its whole script: the
// run is marked for the side request, nothing of the debug log's is on its stream
// or left in its box, and a teardown's signal leaves none either.
//
// Mutation: leave either part out of the script, or the removal out of a
// signal's, and it goes red.
func TestAQwenRunIsShortByARecallGivenUp(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"finished", "torn down"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b, _ := shellRows[executor.QwenCodeName].box(t)
			p := executor.PathsFor(b)
			then := ""
			if name == "torn down" {
				then = "\nread -r _ script < " + shellword.Quote(p.JobScript()) + "; kill -TERM \"$script\"; exec sleep 30"
			}
			scenario := ofSession(p) + "mkdir -p " + shellword.Quote(p.QwenDebugDir()) + " " + shellword.Quote(p.QwenDir()+"/projects/-work/chats") +
				"\necho '{\"type\":\"user\"}' >> " + shellword.Quote(p.QwenDir()+"/projects/-work/chats") + "/\"$s\".jsonl\n" +
				"[ -z \"$QWEN_DEBUG_LOG_FILE\" ] || cat > " + shellword.Quote(p.QwenDebugDir()) + "/\"$s\".txt <<'LINES'\n" + recallLog(t, "given-up") + "LINES" + then + "\n"
			if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(scenario)); err != nil {
				t.Fatal(err)
			}
			seat := seatEnv()
			seat[shellRows[executor.QwenCodeName].signIn] = "sign-in-placeholder"
			handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, executor.QwenCodeName, runner, b, seat)})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, b, handle, time.Minute, "a stand-in writing one log takes seconds")
			if _, err := os.Stat(p.QwenDebugDir()); !os.IsNotExist(err) {
				t.Errorf("the debug log is left in the box (%v)", err)
			}
			stream := boxFile(t, b, p.Result())
			if then != "" {
				if code := strings.TrimSpace(boxFile(t, b, p.ExitCode())); code != "143" || strings.Contains(stream, executor.SideMark) {
					t.Errorf("the script ended %q, its stream:\n%s\nwant it torn down before it read the log", code, stream)
				}
				return
			}
			if n := strings.Count(stream, executor.SideMark); n != 1 || strings.Contains(stream, "heuristic") {
				t.Errorf("the stream holds the mark %d times, want once and none of the log's words:\n%s", n, stream)
			}
			// What the run spent, so that the recall is all it is short by.
			if err := b.WriteFile(t.Context(), p.QwenUsageRecord(), []byte(recallUsage(t))); err != nil {
				t.Fatal(err)
			}
			res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhySideUnanswered || res.InputTokens != 5001 {
				t.Errorf("the run is charged %d in, marked %q (%q); want 5001, cut for its side request",
					res.InputTokens, res.SpendGap, res.SpendGapWhy)
			}
		})
	}
}

// recallUsage is the usage line Qwen Code wrote of a run whose one answered
// request was its recall.
func recallUsage(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "first-request.recall-usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
