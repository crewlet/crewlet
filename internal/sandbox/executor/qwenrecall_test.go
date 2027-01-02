//go:build unix

package executor_test

import (
	"errors"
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
	return recallFile(t, name+".debug.txt")
}

// recallFile is the recorded file of a recall, name its case and kind.
func recallFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "recall."+name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// broke is the log's words for a connection that broke and the wait to send its
// request again, code what broke it.
func broke(code string) string {
	return failed(code) + "2026-12-17T09:52:01.355Z [WARN] [RETRY] Attempt 1 failed. Retrying with backoff in 2s... {\n  kind: 'transport',\n" +
		"  transportCode: '" + code + "'\n} Error: Connection error.\n"
}

// failed is the log's words for a request that failed, sent again or not, code what
// broke its connection.
func failed(code string) string {
	return "2026-12-17T09:52:01.343Z [ERROR] [OPENAI_ERROR] OpenAI API Error: Connection error. (cause: read " + code + ") {\n" +
		"  model: 'm',\n  durationMs: 719,\n  errorType: 'APIConnectionError'\n}\n"
}

// recallEnded is the log's line for a recall that ended for why.
func recallEnded(why string) string {
	return "2026-12-17T09:52:02.494Z [WARN] [AUTO_MEMORY_RECALL] Model-driven auto-memory recall failed; using heuristic fallback. " + why + "\n"
}

// A RECALL QWEN CODE GAVE UP OR LOST IS SAID, off what its debug log says of it,
// and none answered or refused is: nine logs are recorded, the others written by
// hand from their lines. What the main agent lost is its chat file's to say,
// retried or not, and a log that should be there and is not is said only where the
// run started with a memory to recall. None of the log's words reach the stream,
// and no log is left in a box that has it off, an earlier session's included.
//
// Mutation: read either end of a recall given up short, take a refused one for
// one, count the main agent's failures or its retries alone, read the log from
// its first line, look for a memory once the run is over, keep an earlier
// session's log, or say nothing where this one is gone, and a row goes red.
func TestAQwenRecallGivenUpIsSaid(t *testing.T) {
	t.Parallel()
	const measured = "0.28.4"
	mainLost := qwenFailed("s###1", `"error_message":"terminated"`) + "\n" + qwenStarted("s###1") + "\n"
	for name, c := range map[string]struct {
		release, before, log, chat, on string
		memory, linked, wrote, idle    bool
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
		// The main agent's reply broke four times, the last for good, and its recall's connection once.
		"lost beside the main agent's failure": {release: measured, log: recallLog(t, "lost-beside-a-failure"),
			chat: recallFile(t, "lost-beside-a-failure.chat.jsonl"), want: []string{executor.LostRequestMark, executor.LostRequestMark}},
		// The run was stopped inside the main agent's reply: that request failed in neither file.
		"lost beside a stopped request": {release: measured, log: recallLog(t, "lost-beside-a-stop"),
			chat: recallFile(t, "lost-beside-a-stop.chat.jsonl"), want: []string{executor.UnansweredMark, executor.LostRequestMark}},
		"lost beside an expired sign-in": {release: measured, log: failed("ECONNRESET"),
			chat: qwenFailed("s###1", `"error_message":"Your login credentials are no longer valid. Run /auth to sign in again."`) + "\n", want: []string{executor.LostRequestMark}},
		"the main agent's failed for good, and a lost recall": {release: measured, log: failed("ECONNRESET") + broke("ECONNRESET"),
			chat: qwenFailed("s###1", `"error_message":"terminated"`) + "\n", want: []string{executor.LostRequestMark}},
		"the main agent's lost, and a refused recall given up": {release: measured, log: broke("ECONNRESET") + recallLog(t, "refused-then-given-up"),
			chat: mainLost, want: []string{executor.LostRequestMark}},
		"no log, its first memory written by the run": {release: measured, wrote: true},
		"a killed run's log":                          {release: measured, before: recallLog(t, "given-up"), log: recallLog(t, "answered")},
		"no log, a memory to recall":                  {release: measured, memory: true, want: []string{executor.RecallLogMissingMark}},
		"no log, a memory behind a link to recall":    {release: measured, memory: true, linked: true, want: []string{executor.RecallLogMissingMark}},
		"no log, none to recall":                      {release: measured},
		"another release, a memory to recall":         {release: "0.28.5", memory: true, want: []string{executor.SideUnreadMark}},
		"never started, a memory to recall":           {release: measured, memory: true, idle: true},
		"another release, none to recall":             {release: "0.28.5"},
	} {
		// WHICHEVER OF ITS TWO FILES the session's requests are recorded in.
		for _, in := range []string{".jsonl", ".telemetry.json"} {
			if in != ".jsonl" && c.chat == "" {
				continue
			}
			t.Run(name+"/"+in, func(t *testing.T) {
				t.Parallel()
				p := executor.Paths{Home: t.TempDir()}
				log, earlier := p.QwenDebugDir()+"/"+fixtureSession+".txt", p.QwenDebugDir()+"/an-earlier-session's.txt"
				chat := p.QwenDir() + "/projects/-work/chats/" + fixtureSession
				put := func(file, content string) string {
					return "{ " + appendTo(file) + "; } <<'LINES'\n" + content + "LINES\n"
				}
				start, read := executor.QwenRecallParts(p)
				script := "s=" + fixtureSession + " n=1 v=" + c.release + "\n" + put(earlier, "another session's\n") + put(chat+".jsonl", `{"type":"user","of":"an earlier run"}`+"\n")
				if c.before != "" {
					script += put(log, c.before)
				}
				if c.linked {
					script += "mkdir -p " + p.QwenMemoryDir() + " " + p.Home + "/theirs && ln -s " + p.Home + "/theirs " + p.QwenMemoryDir() + "/memories\n"
				}
				if c.memory {
					script += put(p.QwenMemoryDir()+"/memories/steps.md", "a memory\n")
				}
				script += start + "echo \"on=${QWEN_DEBUG_LOG_FILE-}\" >&2\n"
				if c.wrote {
					script += put(p.QwenMemoryDir()+"/memories/steps.md", "a memory\n")
				}
				if !c.idle {
					script += put(chat+".jsonl", `{"type":"user"}`+"\n") + put(chat+in, c.chat)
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
				var want []string // an earlier session's goes too, on any release
				if c.on != "" && c.on != "0" {
					want = []string{log, earlier, p.QwenDebugDir() + "/its-launcher.txt"}
				}
				slices.Sort(left)
				slices.Sort(want)
				if !slices.Equal(left, want) {
					t.Errorf("the box is left %q, want %q", left, want)
				}
			})
		}
	}
}

// A LOG DIRECTORY THAT IS A LINK GOES AS ONE: what it names is the box's own work.
//
// Mutation: remove the files through it, and it goes red.
func TestAQwenDebugDirThatIsALinkKeepsWhatItNames(t *testing.T) {
	t.Parallel()
	p := executor.Paths{Home: t.TempDir()}
	note := p.Home + "/work/notes.txt"
	start, _ := executor.QwenRecallParts(p)
	script := "s=" + fixtureSession + " v=0.28.4\n{ " + appendTo(note) + "; } <<'LINES'\nkept\nLINES\nmkdir -p " + shellword.Quote(p.QwenDir()) +
		"; ln -s ../work " + shellword.Quote(p.QwenDebugDir()) + "\n" + start
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script) //nolint:gosec // the script under test
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the script's part failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(note); err != nil {
		t.Errorf("a file the link named is gone: %v", err)
	}
	if _, err := os.Lstat(p.QwenDebugDir()); !os.IsNotExist(err) {
		t.Errorf("the link is left (%v)", err)
	}
}

// outOfReach makes theirs, a directory the box's home links to, one a clear cannot
// remove a file of sub in, how it says, and answers what brings it back: the link
// leads nowhere, or to the empty directory a disk is mounted on, or sub is closed to
// writes.
func outOfReach(t *testing.T, how, theirs, sub string) (back func()) {
	t.Helper()
	away, closed := theirs+".away", filepath.Join(theirs, sub)
	do := func(errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	switch how {
	case "nowhere":
		do(os.Rename(theirs, away))
		return func() { do(os.Rename(away, theirs)) }
	case "unmounted":
		do(os.Rename(theirs, away), os.Mkdir(theirs, 0o700))
		return func() { do(os.Remove(theirs), os.Rename(away, theirs)) }
	case "closed":
		if os.Geteuid() == 0 {
			t.Skip("no mode keeps root from removing a file")
		}
		do(os.Chmod(closed, 0o500))                               //nolint:gosec // a directory nothing can be removed from
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })         //nolint:gosec // the test's own directory, to be removed
		return func() { t.Helper(); do(os.Chmod(closed, 0o700)) } //nolint:gosec // the same
	}
	t.Fatalf("no such way out of reach: %q", how)
	return nil
}

// IN A DIRECTORY OUTSIDE THE HOME A RUN REMOVES ITS OWN SESSION'S LOG ALONE: a
// person's Qwen Code, or another box's, may log there too. Its log goes as the
// run starts, one an earlier run of the session left, and as it ends; killed
// with its script, as the next clear runs, whichever harness that is for, by the
// session the run recorded before Qwen Code started. `latest` goes only where it
// names that log. A record naming no session removes nothing. While the log cannot be
// removed ([outOfReach]) the record stands, and the first clear that can removes it.
//
// Mutations, each red: remove every `*.txt` there; remove `latest` whatever it
// names; write the record after the log is on; leave it out of the clear; take
// a record as it reads; drop it with the link leading nowhere, or to a directory
// without the log's, or with the log still there.
func TestAQwenRunRemovesOnlyItsOwnLogOutsideTheHome(t *testing.T) {
	t.Parallel()
	const other = "another-session"
	for name, c := range map[string]struct {
		latest string // what `latest` names as the run is over
		record string // what the box's record holds as the clear runs, "" for the run's
		killed bool
		away   string // how the directory is [outOfReach] as a first clear runs
		left   []string
	}{
		"ended, its log the latest":           {latest: fixtureSession, left: []string{other + ".txt"}},
		"ended, another's the latest":         {latest: other, left: []string{other + ".txt", "latest"}},
		"killed, its log the latest":          {latest: fixtureSession, killed: true, left: []string{other + ".txt"}},
		"killed, its link leading nowhere":    {latest: other, killed: true, away: "nowhere", left: []string{other + ".txt", "latest"}},
		"killed, its disk unmounted":          {latest: other, killed: true, away: "unmounted", left: []string{other + ".txt", "latest"}},
		"killed, its log kept from removal":   {latest: other, killed: true, away: "closed", left: []string{other + ".txt", "latest"}},
		"killed, another's the latest":        {latest: other, killed: true, left: []string{other + ".txt", "latest"}},
		"killed, its record another file":     {latest: other, killed: true, record: "../kept", left: []string{other + ".txt", fixtureSession + ".txt", "latest"}},
		"killed, its record every log's name": {latest: other, killed: true, record: "*", left: []string{other + ".txt", fixtureSession + ".txt", "latest"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b, _ := shellRows[executor.QwenCodeName].box(t)
			p, theirs := executor.PathsFor(b), t.TempDir()
			if err := os.MkdirAll(p.WorkDir(), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(theirs, p.QwenDir()); err != nil {
				t.Fatal(err)
			}
			put := func(file, content string) string {
				return "{ " + appendTo(file) + "; } <<'LINES'\n" + content + "\nLINES\n"
			}
			own, latest := p.QwenDebugDir()+"/"+fixtureSession+".txt", p.QwenDebugDir()+"/latest"
			start, read := executor.QwenRecallParts(p)
			script := "s=" + fixtureSession + " n=0 v=" + qwenCapturedRelease + "\n" + put(p.QwenDebugDir()+"/"+other+".txt", "another's") +
				put(p.QwenDir()+"/kept.txt", "a person's") + put(own, "an earlier run's") + start +
				"[ ! -e " + shellword.Quote(own) + " ] || echo stale\n[ -z \"$QWEN_DEBUG_LOG_FILE\" ] || cat " + shellword.Quote(p.QwenDebugged()) + "\n" +
				put(own, "this run's") + "ln -s " + c.latest + ".txt " + shellword.Quote(latest) + "\n"
			if !c.killed {
				script += read
			}
			cmd := exec.CommandContext(t.Context(), "sh", "-c", script) //nolint:gosec // the script under test
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != fixtureSession+"\n" {
				t.Fatalf("the script's parts said %q (%v), want the session recorded, its stale log gone, before the log is on", out, err)
			}
			if c.record != "" {
				if err := os.WriteFile(p.QwenDebugged(), []byte(c.record+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.away != "" {
				back := outOfReach(t, c.away, theirs, "debug")
				if _, err := runner.ClearArtifacts(t.Context(), b); err != nil {
					t.Fatal(err)
				}
				if got := boxFile(t, b, p.QwenDebugged()); got != fixtureSession+"\n" {
					t.Errorf("with the log out of reach the clear left the record %q, want the run's session", got)
				}
				back()
			}
			if c.killed {
				if _, err := runner.ClearArtifacts(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			var left []string
			entries, err := os.ReadDir(filepath.Join(theirs, "debug"))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				left = append(left, e.Name())
			}
			slices.Sort(c.left)
			if !slices.Equal(left, c.left) {
				t.Errorf("the directory is left %q, want %q", left, c.left)
			}
			if raw, err := os.ReadFile(filepath.Join(theirs, "kept.txt")); string(raw) != "a person's\n" {
				t.Errorf("a file beside the logs reads %q (%v)", raw, err)
			}
			if _, err := os.Lstat(p.QwenDebugged()); !os.IsNotExist(err) {
				t.Errorf("the record is left (%v)", err)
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
