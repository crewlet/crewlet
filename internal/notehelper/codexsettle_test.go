package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A RUN'S SUB-AGENT IS A THREAD WHOSE PARENT CHAIN REACHES THE RUN'S: a
// sub-agent's own sub-agent is one, a thread of another root, one whose chain
// leaves the threads held or loops, never.
//
// Mutation: take the parent alone, or follow a loop, and a row goes red or the
// case never ends.
func TestARunsSubAgentIsAThreadWhoseParentChainReachesTheRuns(t *testing.T) {
	t.Parallel()
	threads := map[string]loadedThread{
		"run": {}, "child": {Parent: "run"}, "grandchild": {Parent: "child"},
		"other": {}, "stranger": {Parent: "other"}, "orphan": {Parent: "gone"},
		"loop-a": {Parent: "loop-b"}, "loop-b": {Parent: "loop-a"},
	}
	for id, want := range map[string]bool{"child": true, "grandchild": true, "run": false, "stranger": false,
		"orphan": false, "loop-a": false} {
		if got := descends(id, "run", threads); got != want {
			t.Errorf("%s descends from the run's thread: %v, want %v", id, got, want)
		}
	}
}

// A SUB-AGENT'S RESULT IS DELIVERED ONCE A RESPONSE FOLLOWS IT IN THE RUN'S
// ROLLOUT: Codex writes the result into the rollout as it puts it in front of
// the model, so one with no response after it reached no request; one never
// written, none either. An earlier run's lines and a torn last line count for
// nothing, and every response is counted.
//
// Mutation: take any result written as delivered, read an earlier run's lines,
// or fail on a torn last line, and a row goes red.
func TestASubAgentsResultIsDeliveredOnceAResponseFollowsIt(t *testing.T) {
	t.Parallel()
	response := `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"usage":{"input_tokens":1}}}`
	notified := func(thread string) string {
		return `{"timestamp":"t","ordinal":2,"type":"response_item","payload":{"type":"message","role":"user",` +
			`"content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"` + thread +
			`\",\"status\":{\"completed\":\"done\"}}\n</subagent_notification>"}]}}`
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := []string{notified("early"), response, notified("taken"), response, notified("late")}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"+response[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := readRollout(path, 1)
	if err != nil {
		t.Fatalf("readRollout: %v", err)
	}
	whole, err := readRollout(path, 0)
	if err != nil {
		t.Fatalf("readRollout: %v", err)
	}
	if read.steps != 2 {
		t.Errorf("read %d steps past the earlier run's line, want 2", read.steps)
	}
	for child, want := range map[string][2]bool{"early": {false, true}, "taken": {true, true}, "late": {false, false},
		"silent": {false, false}} {
		if got := [2]bool{read.delivered(child, rolloutRead{}), whole.delivered(child, rolloutRead{})}; got != want {
			t.Errorf("%s delivered (past the earlier run's line, whole): %v, want %v", child, got, want)
		}
	}
}

// settleFixture is a measured run's sub-agent threads (testdata/codex/<release>/
// settle/<name>): each rollout but the run's, idle, its parent and the path it goes
// by the ones its session_meta names, as the app-server lists them; and the run's,
// the one no other started, whose thread is "run" here.
func settleFixture(t *testing.T, release, name string) (run string, spawned map[string]loadedThread) {
	t.Helper()
	dir := t.TempDir()
	paths, err := filepath.Glob(filepath.Join("testdata", "codex", release, "settle", name, "rollout-*.jsonl.gz"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("the %s fixture: %v", name, err)
	}
	spawned = map[string]loadedThread{}
	var thread string
	for _, gz := range paths {
		raw, err := os.ReadFile(gz) //nolint:gosec // the case's own fixture
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		whole, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, strings.TrimSuffix(filepath.Base(gz), ".gz"))
		if err := os.WriteFile(path, whole, 0o600); err != nil {
			t.Fatal(err)
		}
		var meta struct {
			Payload struct {
				ID     string `json:"id"`
				Parent string `json:"parent_thread_id"`
				Agent  string `json:"agent_path"`
			} `json:"payload"`
		}
		first, _, _ := bytes.Cut(whole, []byte("\n"))
		if err := json.Unmarshal(first, &meta); err != nil {
			t.Fatalf("%s's session_meta: %v", gz, err)
		}
		if meta.Payload.Parent == "" {
			run, thread = path, meta.Payload.ID
			continue
		}
		sub := loadedThread{Parent: meta.Payload.Parent, Path: path, agent: meta.Payload.Agent}
		sub.Status.Type = "idle"
		spawned[meta.Payload.ID] = sub
	}
	for id, sub := range spawned {
		if sub.Parent == thread {
			sub.Parent = "run"
			spawned[id] = sub
		}
	}
	return run, spawned
}

// A MEASURED RUN'S SUB-AGENTS ARE JUDGED AS CODEX DELIVERS THEM (0.171.0): one
// an earlier run gave no work owes nothing; a grandchild's result is
// delivered where its parent or the run read it; with no usage stated none
// is; a re-tasked child's newest result (resend, resendrace) is matched by
// its text; a failed task (subfail, resendfail) only by an error
// (resendfailwait), an empty one (lateempty, waitokempty) only by a null, and
// an interrupted one by its completed retry (interrupt).
//
// Mutation: judge every result in the run's rollout alone or the parent's
// alone, count one idle since before the run, take any delivery for the
// newest result or a null one, or take no wait_agent output, and a row goes red.
func TestAMeasuredRunsSubAgentsAreJudgedAsCodexDeliversThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		after, want int
	}{
		{"reopen", 26, 0},
		{"depth", 0, 0},
		{"nousage", 0, 1},
		{"resend", 0, 1},
		{"resendfollow", 0, 0},
		{"resendrace", 0, 1},
		{"resendrace2", 0, 1},
		{"depthfollow", 0, 0},
		{"subfail", 0, 0},
		{"interrupt", 0, 0},
		{"resendfail", 0, 1},
		{"resendfailwait", 0, 0},
		{"lateempty", 0, 0},
		{"waitokempty", 0, 0},
	} {
		run, spawned := settleFixture(t, "0.171.0", tc.name)
		s, err := readSettled("run", run, tc.after, spawned, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := len(s.undelivered()); got != tc.want {
			t.Errorf("%s: %d of %d sub-agents undelivered, want %d", tc.name, got, len(spawned), tc.want)
		}
	}
}

// standsAt cuts the rollout at path to its first n lines, as it stood when they were
// the last written.
func standsAt(t *testing.T, path string, n int) {
	t.Helper()
	lines := strings.SplitAfter(contents(t, path), "\n")
	if len(lines) < n {
		t.Fatalf("%s has %d lines, not %d", path, len(lines), n)
	}
	write(t, path, strings.Join(lines[:n], ""))
}

// agentsNamed is ids of spawned by the path each goes by.
func agentsNamed(spawned map[string]loadedThread, ids []string) []string {
	var names []string
	for _, id := range ids {
		names = append(names, spawned[id].name(id))
	}
	slices.Sort(names)
	return names
}

// A MEASURED RUN'S V2 SUB-AGENTS ARE JUDGED AS CODEX DELIVERS THEM (0.171.0 and
// 0.180.0), as the run stood when its rollout had its first lines, and alike whether
// the app-server still lists them or has unloaded every one and the rollouts alone
// name them: a result reached the run once a response followed its agent_message or
// a list_agents that said it, one past the last response has not; and one its agent
// interrupted owes nothing, unless it had finished first or was given more since.
//
// Mutations, each red: count only those listed; read no agent_message, or no
// list_agents; take a message past the last response for heard; or take an interrupted
// task for one that ended unread.
func TestAMeasuredRunsV2SubAgentsAreJudgedAsCodexDeliversThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		release, name string
		stood, steps  int
		owed          []string
	}{
		{"0.180.0", "v2-atend", 25, 4, []string{"/root/kid"}},
		{"0.180.0", "v2-atend", 36, 5, []string{"/root/kid"}},
		{"0.180.0", "v2-during", 32, 5, nil},
		{"0.180.0", "v2-failed", 24, 2, []string{"/root/kid"}},
		{"0.180.0", "v2-failed", 40, 4, nil},
		{"0.180.0", "v2-empty", 25, 4, []string{"/root/kid"}},
		{"0.180.0", "v2-empty", 41, 6, nil},
		{"0.180.0", "v2-again", 47, 9, []string{"/root/kid"}},
		{"0.180.0", "v2-interrupt", 34, 5, nil},
		{"0.180.0", "v2-interrupt-again", 44, 8, []string{"/root/kid"}},
		{"0.180.0", "v2-listed", 25, 6, []string{"/root/kid", "/root/kid/deep"}},
		{"0.180.0", "v2-listed", 40, 8, nil},
		{"0.180.0", "v2-unloaded", 97, 23, nil},
		{"0.171.0", "v2-atend", 27, 4, []string{"/root/kid"}},
		{"0.171.0", "v2-atend", 39, 5, []string{"/root/kid"}},
		{"0.171.0", "v2-listed", 41, 8, nil},
		{"0.171.0", "v2-interrupt-done", 37, 6, nil},
	} {
		run, spawned := settleFixture(t, tc.release, tc.name)
		standsAt(t, run, tc.stood)
		find := func(id string) (loadedThread, error) {
			if got, ok := spawned[id]; ok {
				got.Status.Type = "notLoaded"
				return got, nil
			}
			return loadedThread{}, &rpcError{Code: -32600, Message: "thread not found"}
		}
		for how, listed := range map[string]map[string]loadedThread{"listed": spawned, "unloaded": nil} {
			s, err := readSettled("run", run, 0, listed, find)
			if err != nil {
				t.Fatalf("%s %s, %s: %v", tc.release, tc.name, how, err)
			}
			if got := agentsNamed(spawned, s.undelivered()); !slices.Equal(got, tc.owed) {
				t.Errorf("%s %s at %d lines, %s: undelivered %q, want %q", tc.release, tc.name, tc.stood, how, got, tc.owed)
			}
			if got := s.steps(); got != tc.steps || len(s.spawned) != len(spawned) || s.unended() {
				t.Errorf("%s %s at %d lines, %s: %d steps by %d sub-agents, unended %v, want %d by %d, all ended", tc.release,
					tc.name, tc.stood, how, got, len(s.spawned), s.unended(), tc.steps, len(spawned))
			}
		}
	}
}

// A SUB-AGENT CODEX FAILS TO READ ENDS THE READ, and one it does not have is passed
// over: the rollouts may name a thread of another store.
//
// Mutation: pass over every refusal, and the run's count is short of a sub-agent unsaid.
func TestASubAgentCodexCannotReadEndsTheRead(t *testing.T) {
	t.Parallel()
	run, spawned := settleFixture(t, "0.180.0", "v2-atend")
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"it does not have":     {fmt.Errorf("reading: %w", &rpcError{Code: codeInvalidRequest, Message: "thread not loaded"}), true},
		"it fails to read":     {fmt.Errorf("reading: %w", &rpcError{Code: -32603, Message: "failed to read thread"}), false},
		"its server left with": {errGone, false},
	} {
		s, err := readSettled("run", run, 0, nil, func(string) (loadedThread, error) { return loadedThread{}, c.err })
		if (err == nil) != c.want || len(s.spawned) != 0 {
			t.Errorf("a sub-agent %s: it read %d of %d (%v), want an error %v", name, len(s.spawned), len(spawned), err, !c.want)
		}
	}
}

// A RUN'S SUB-AGENTS ARE FOUND THROUGH ONES THE SERVER UNLOADED (0.171.0 and
// 0.180.0): the parent that let its own go on working is listed no more, so its child
// is found by asking for it, and the run waits for the one at work, known to people
// and to its agent by its path. One unloaded is asked for no command it left running.
//
// Mutations, each red: read only the threads listed; ask an unloaded one for its
// commands; name the one at work by its thread.
func TestARunsSubAgentsAreFoundThroughOnesTheServerUnloaded(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"0.171.0", "0.180.0"} {
		for _, works := range []bool{true, false} {
			run, spawned := settleFixture(t, release, "v2-orphan")
			standsAt(t, run, 79)
			app := newFakeAppServer(t, "", 0)
			app.held = map[string]heldThread{"run": {path: run}, "other": {}}
			for id, sub := range spawned {
				held := heldThread{parent: "run", path: sub.Path, agent: sub.agent}
				switch held.agent {
				case "/root/kid":
					held.unloaded = true
				case "/root/kid/deep":
					held.parent, held.active = sub.Parent, works
				}
				app.held[id] = held
			}
			count, left, ended := "spawned 5 active 1 undelivered 1 steps 19",
				[]heldWork{{ID: "/root/kid/deep", Kind: "subagent", Name: "kid/deep"}}, workActive
			if !works {
				count, left, ended = "spawned 5 active 0 undelivered 1 steps 19", []heldWork{}, workOver
			}
			f := settleFlags(t, app, run)
			f.once, f.followUp = true, ""
			if got, err := settleRun(t.Context(), f, quickPacing); err != nil || got != count {
				t.Errorf("%s, at work %v: the run counts %q (%v), want %q", release, works, got, err, count)
			}
			if got, err := codexWork(t.Context(), openSettleSession(t, app), "run"); err != nil || !slices.Equal(got, left) {
				t.Errorf("%s, at work %v: what still runs is %+v (%v), want %+v", release, works, got, err, left)
			}
			if got, err := endWork(t.Context(), openSettleSession(t, app), "run", quickPacing); err != nil || got != ended {
				t.Errorf("%s, at work %v: ending its work says %q (%v), want %q", release, works, got, err, ended)
			}
		}
	}
}

// A TURN'S END IS WAITED FOR WHERE ITS ROLLOUT LAGS THE SERVER: Codex says a turn is
// over just before it writes so, and a sub-agent's thread rests before its first
// starts, so a run read at once would hand over a result its own rollout is about to
// hold, or say one could not be read. One that never comes is waited for no longer
// than the pacing's bound. What stands in a sub-agent's before its own is a copy of its
// caller's, a turn begun and stopped in it, which its first line tells apart, past the
// instructions it holds, however long.
//
// Mutations, each red: read once; wait for no end of the run's own turn, of its
// sub-agent's, or for no start of one; wait for ever; take the copy for its own, or read
// no more of the first line than of the rest.
func TestATurnsEndIsWaitedForWhereItsRolloutLags(t *testing.T) {
	t.Parallel()
	const above, answered = "The result of /root/kid is above.", "Sub-agent /root/kid answered:"
	for name, c := range map[string]struct {
		own        bool // the run's own rollout lags, not its sub-agent's
		stood, has int  // the run's lines, and those the late one has at first, -1 for no file
		comes      bool
		brief      string
	}{
		"the run's own":        {own: true, stood: 36, has: 34, comes: true, brief: above},
		"its sub-agent's":      {stood: 25, has: 33, comes: true, brief: answered},
		"its first, unstarted": {stood: 25, has: 17, comes: true, brief: answered},
		"its first, unwritten": {stood: 25, has: -1, comes: true, brief: answered},
		"one that never comes": {stood: 25, has: 33, brief: "Sub-agent /root/kid ended, and what it answered could not be read."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, spawned := settleFixture(t, "0.180.0", "v2-atend")
			standsAt(t, run, c.stood)
			app := newFakeAppServer(t, "", 0)
			app.held = map[string]heldThread{"run": {path: run}}
			late := run
			for id, sub := range spawned {
				app.held[id] = heldThread{parent: "run", path: sub.Path, agent: sub.agent}
				if !c.own {
					late = sub.Path
				}
			}
			write(t, late, strings.Replace(contents(t, late), `"payload":{`,
				`"payload":{"base_instructions":"`+strings.Repeat("i", rolloutHead)+`",`, 1))
			whole := late + ".whole"
			write(t, whole, contents(t, late))
			if c.has < 0 {
				if err := os.Remove(late); err != nil {
					t.Fatal(err)
				}
			} else {
				standsAt(t, late, c.has)
			}
			f := settleFlags(t, app, run)
			p := quickPacing
			if c.comes {
				p.restMost = time.Hour
				go func() {
					// READ A FEW TIMES as it lags, so the wait finds it and not the first look.
					app.reads.await(func(r []string) bool { return len(r) >= 4 })
					_ = os.Rename(whole, late)
				}()
			}
			got, err := settleRun(t.Context(), f, p)
			if err != nil || !strings.HasPrefix(got, "spawned 1 active 0 undelivered 1 ") {
				t.Fatalf("the run counts %q (%v)", got, err)
			}
			if brief := contents(t, f.followUp); !strings.Contains(brief, c.brief) {
				t.Errorf("its next turn is told %q, want %q", brief, c.brief)
			}
		})
	}
}

// settleFlags is codex-settle's command line on app and the run's rollout, its thread
// "run", in files of the case's own.
func settleFlags(t *testing.T, app *fakeAppServer, rollout string) flags {
	t.Helper()
	dir := t.TempDir()
	f := flags{socket: app.path, threadFile: filepath.Join(dir, "thread"), rollout: rollout,
		handed: filepath.Join(dir, "handed"), followUp: filepath.Join(dir, "follow-up")}
	writeThread(t, f.threadFile, "run")
	return f
}

// contents is what the file at path holds, "" where there is none.
func contents(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(raw)
}

// A SUB-AGENT WHOSE START IS UNREAD STILL OWES ITS RESULT: only a sub-agent
// whose newest task is known to have started before the run's first line is
// one an earlier run left; one whose rollout records no start (a release
// that writes none, a line past the head) is counted, never skipped unseen.
//
// Mutation: skip a sub-agent with no start read, and it reads as owing none.
func TestASubAgentWhoseStartIsUnreadStillOwesItsResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run, child := filepath.Join(dir, "run.jsonl"), filepath.Join(dir, "child.jsonl")
	if err := os.WriteFile(run, []byte(`{"timestamp":"2026-12-17T00:00:10.000Z","ordinal":0,"type":"other"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(child, []byte(`{"timestamp":"2026-12-17T00:00:01.000Z","ordinal":0,"type":"other"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spawned := map[string]loadedThread{"child": {Parent: "run", Path: child}}
	s, err := readSettled("run", run, 0, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(s.undelivered()); got != 1 {
		t.Errorf("a sub-agent with no start read and no result: %d undelivered, want 1", got)
	}
}

// AN END MID-READ IS SAID AS ONE BETWEEN READS: the run's end cancels the
// wait wherever it is, and a read it cut short says, as a pause would, how
// many sub-agents the last read found still working.
//
// Mutation: return the read's own error, and the end says nothing of them.
func TestAnEndMidReadSaysHowManySubAgentsStillWorked(t *testing.T) {
	t.Parallel()
	app := newFakeAppServer(t, "", 0)
	app.child, app.childOf, app.readsAnswered = "child", "run", 1
	a := openSettleSession(t, app)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- settle(ctx, a, "run", quickPacing) }()
	app.reads.await(func(r []string) bool { return len(r) == 2 })
	cancel()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "ended with 1 of them still working") {
		t.Errorf("settle ended mid-read answered %v; want it to say one still worked", err)
	}
}

// openSettleSession joins app as codex-settle does, until the case ends.
func openSettleSession(t *testing.T, app *fakeAppServer) *appServer {
	t.Helper()
	conn, err := dialSocket(t.Context(), app.path, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	a, err := openAppSession(t.Context(), conn, "", quickPacing, events{}, skillSet{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return a
}

// A RESULT IS MATCHED BY ITS TEXT AS A LINE HOLDS IT: a JSON string decoded,
// escapes and surrogate pairs undone, to its closing quote (whole) or to the
// line's cut, an escape the cut split dropped; two results are one where both
// are whole and equal, or one is cut and a prefix of the other.
//
// Mutation: leave escapes undone, keep a split one, or take a whole text's
// prefix for it, and a row goes red.
func TestAResultIsMatchedByItsTextAsALineHoldsIt(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]carried{
		`a\"b\\c\n\u00e9\ud83d\ude00"tail`: {"a\"b\\c\n\u00e9\U0001F600", true},
		`cut \u00`:                         {"cut ", false},
		`cut \`:                            {"cut ", false},
		`open`:                             {"open", false},
	} {
		if got := unquoted([]byte(in)); got != want {
			t.Errorf("unquoted(%q) = %+v, want %+v", in, got, want)
		}
	}
	for _, tc := range []struct {
		a, b carried
		want bool
	}{
		{carried{"OK-1", true}, carried{"OK-1", true}, true},
		{carried{"OK-1", true}, carried{"OK-2", true}, false},
		{carried{"done", true}, carried{"done more", true}, false},
		{carried{"long resu", false}, carried{"long result", true}, true},
		{carried{"long result", true}, carried{"long resu", false}, true},
		{carried{"other", false}, carried{"long result", true}, false},
		{carried{"long result and more", false}, carried{"long result", true}, false},
	} {
		if got := tc.a.same(tc.b); got != tc.want {
			t.Errorf("%+v same %+v: %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// A SUB-AGENT'S RESPONSES COUNT ONLY UNDER THE RUN'S OWN TURNS: a sub-agent an
// earlier run spawned keeps that run's responses in its rollout, under that
// run's turns (measured on 0.171.0: a continued run resumed and re-tasked
// it), so the run's count, which its cap reads, takes only those under one of
// its own turns, as the live count does; and the re-tasked result, notified
// after the run's last response, is undelivered.
//
// Mutation: count a sub-agent's rollout whole, and the earlier run's
// responses put the continued run at its cap.
func TestASubAgentsResponsesCountOnlyUnderTheRunsOwnTurns(t *testing.T) {
	t.Parallel()
	run, spawned := settleFixture(t, "0.171.0", "capresume")
	s, err := readSettled("run", run, 26, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, owed := s.steps(), len(s.undelivered()); got != 4 || owed != 1 {
		t.Errorf("the continued run counts %d steps and %d undelivered; want its own 3 and its sub-agent's 1 "+
			"under its turn, and the re-tasked result undelivered", got, owed)
	}
}

// settleRollouts writes each rollout's lines to a file of its own in a
// temporary directory, the first the run's, and gives each but the run's the
// parent its thread names: thread -> lines, parent.
func settleRollouts(t *testing.T, rollouts []settleRollout) (string, map[string]loadedThread) {
	t.Helper()
	dir, run, spawned := t.TempDir(), "", map[string]loadedThread{}
	for i, r := range rollouts {
		path := filepath.Join(dir, r.thread+".jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(r.lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			run = path
			continue
		}
		sub := loadedThread{Parent: r.parent, Path: path}
		sub.Status.Type = "idle"
		spawned[r.thread] = sub
	}
	return run, spawned
}

// settleRollout is one thread's rollout lines and its parent.
type settleRollout struct {
	thread, parent string
	lines          []string
}

// Lines a rollout holds, Codex 0.171.0's shapes: a response, a task's end on
// text, a notification of a child's text, and a wait_agent's output of it.
func settleResponse() string {
	return `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"turn_id":"t1","root_turn_id":"t1"}}`
}

// settleSubResponse is a sub-agent's, in a turn of its own under [settleResponse]'s.
func settleSubResponse() string {
	return `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"turn_id":"c1","root_turn_id":"t1"}}`
}

func settleDone(t *testing.T, text string) string {
	return `{"timestamp":"t","ordinal":2,"type":"event_msg","payload":{"type":"task_complete","turn_id":"c1",` +
		`"last_agent_message":` + settleJSON(t, text) + `}}`
}

func settleNotified(t *testing.T, child, text string) string {
	inner := settleJSON(t, map[string]any{"agent_path": child, "status": map[string]string{"completed": text}})
	return `{"timestamp":"t","ordinal":3,"type":"response_item","payload":{"type":"message","role":"user",` +
		`"content":[{"type":"input_text","text":` + settleJSON(t, "<subagent_notification>\n"+inner+"\n</subagent_notification>") +
		`}]}}`
}

func settleWaited(t *testing.T, child, text string) string {
	inner := settleJSON(t, map[string]any{"status": map[string]any{child: map[string]string{"completed": text}},
		"timed_out": false})
	return `{"timestamp":"t","ordinal":4,"type":"response_item","payload":{"type":"function_call_output",` +
		`"call_id":"c","output":` + settleJSON(t, inner) + `}}`
}

// settleJSON is v as Codex writes JSON: `<` and `>` as they are, never
// escaped for HTML as json.Marshal escapes them.
func settleJSON(t *testing.T, v any) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// A COMPACTION'S SUMMARY IS NO STEP OF THE RUN'S, its own or a sub-agent's, so a
// run that compacted keeps the turn its steps leave it: each `compacted` line
// takes back the response before it, once, whatever the history in it quotes.
//
// Mutation: count every response, take one back twice, or read the history a
// compaction holds, and the count is not 3.
func TestACompactionsSummaryIsNoStepOfTheRuns(t *testing.T) {
	t.Parallel()
	const tokens = `{"timestamp":"t","ordinal":5,"type":"event_msg","payload":{"type":"token_count","info":null}}`
	const compacted = `{"timestamp":"t","ordinal":6,"type":"compacted","payload":{"message":"","replacement_history":[` +
		`{"type":"function_call_output"},{"type":"token_usage_record"}],"compaction_response_id":"r"}}`
	sub := settleSubResponse()
	run, spawned := settleRollouts(t, []settleRollout{
		{thread: "run", lines: []string{settleResponse(), settleResponse(), tokens, compacted, compacted, settleResponse()}},
		{thread: "child", parent: "run", lines: []string{sub, sub, tokens, compacted}},
	})
	s, err := readSettled("run", run, 0, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.steps(); got != 3 {
		t.Errorf("a run of 5 responses, 2 of them a compaction's, took %d steps, want 3", got)
	}
}

// A LONG RESULT IS MATCHED ON WHAT THE HEAD KEEPS OF IT: a result past a line's
// 64 KiB head is cut in both the child's end and the delivery, and matches as
// the same prefix; another long result, differing within the head, does not.
//
// Mutation: compare a cut text whole, or match any delivery, and a row goes red.
func TestALongResultIsMatchedOnWhatTheHeadKeeps(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a long result line, \"quoted\" and escaped\n", 3000)
	other := "a different one " + long
	for _, tc := range []struct {
		name, carried string
		want          int
	}{{"the same", long, 0}, {"another", other, 1}} {
		run, spawned := settleRollouts(t, []settleRollout{
			{thread: "run", lines: []string{settleNotified(t, "child", tc.carried), settleResponse()}},
			{thread: "child", parent: "run", lines: []string{settleDone(t, long)}},
		})
		s, err := readSettled("run", run, 0, spawned, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(s.undelivered()); got != tc.want || len(s.run.deliveries["child"]) != 1 {
			t.Errorf("%s long result: %d undelivered of %d deliveries read, want %d of 1", tc.name, got,
				len(s.run.deliveries["child"]), tc.want)
		}
	}
}

// A RESULT A SUB-AGENT READ IS DELIVERED IN ITS ROLLOUT, AND THE READER OWES ITS
// OWN: a sub-agent that read its own sub-agent's result (wait_agent) took it
// up there, with a response after it; the reader's result is then judged as
// any child's, delivered where the run's rollout holds it.
//
// Mutation: judge a sub-agent's sub-agent in the run's rollout alone, and the
// read result reads undelivered.
func TestAResultASubAgentReadIsDeliveredAndTheReaderOwesItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  []string
		want []string
	}{
		{"the reader's result reached the run", []string{settleNotified(t, "child", "C"), settleResponse()}, nil},
		{"the reader's result did not", []string{settleResponse()}, []string{"child"}},
	} {
		run, spawned := settleRollouts(t, []settleRollout{
			{thread: "run", lines: tc.run},
			{thread: "child", parent: "run", lines: []string{settleWaited(t, "grandchild", "G"), settleResponse(),
				settleDone(t, "C")}},
			{thread: "grandchild", parent: "child", lines: []string{settleDone(t, "G")}},
		})
		s, err := readSettled("run", run, 0, spawned, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.undelivered(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: undelivered %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A RESULT ANY ANCESTOR READ IS DELIVERED: under `[agents] max_depth = 3` a
// sub-agent two levels above a result's own parent may wait_agent on it, and
// the result is delivered in that reader's rollout, as Codex writes it at
// depth 2 (depthfollow's shapes); each reader still owes its own upward.
//
// Mutation: count only the parent's rollout and the run's, and the result
// read two levels up reads undelivered.
func TestAResultAnyAncestorReadIsDelivered(t *testing.T) {
	t.Parallel()
	run, spawned := settleRollouts(t, []settleRollout{
		{thread: "run", lines: []string{settleNotified(t, "a", "A"), settleResponse()}},
		{thread: "a", parent: "run", lines: []string{settleNotified(t, "b", "B"), settleWaited(t, "c", "C"),
			settleResponse(), settleDone(t, "A")}},
		{thread: "b", parent: "a", lines: []string{settleDone(t, "B")}},
		{thread: "c", parent: "b", lines: []string{settleDone(t, "C")}},
	})
	s, err := readSettled("run", run, 0, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.undelivered(); len(got) != 0 {
		t.Errorf("undelivered %q; want none, the great-grandchild's result read by its grandparent", got)
	}
}

// AN END IS DELIVERED ONLY BY A DELIVERY OF ITS KIND: a task that failed
// (null beside an error) only by an errored notification or wait_agent
// output, one that ended empty (null alone) only by a completed with no text
// (null), never one by the other nor by a completed result's text; and two
// equal outcomes are one delivery, an earlier failure's error delivering a
// newer failure (measured shapes, 0.171.0).
//
// Mutation: take any delivery for a null end, a completed with text for one,
// or an error for an empty one, or read a null delivery as none, and a row
// goes red.
func TestAnEndIsDeliveredOnlyByADeliveryOfItsKind(t *testing.T) {
	t.Parallel()
	notified := func(status any) string {
		inner := settleJSON(t, map[string]any{"agent_path": "child", "status": map[string]any{"completed": status}})
		if status == "error" {
			inner = settleJSON(t, map[string]any{"agent_path": "child", "status": map[string]string{"errored": "refused"}})
		}
		return `{"timestamp":"t","ordinal":3,"type":"response_item","payload":{"type":"message","role":"user",` +
			`"content":[{"type":"input_text","text":` + settleJSON(t, "<subagent_notification>\n"+inner+"\n</subagent_notification>") + `}]}}`
	}
	waitedNull := `{"timestamp":"t","ordinal":4,"type":"response_item","payload":{"type":"function_call_output",` +
		`"call_id":"c","output":` + settleJSON(t, `{"status":{"child":{"completed":null}},"timed_out":false}`) + `}}`
	failed := `{"timestamp":"t","ordinal":2,"type":"event_msg","payload":{"type":"task_complete","turn_id":"c2",` +
		`"last_agent_message":null,"error":{"message":"refused"}}}`
	empty := `{"timestamp":"t","ordinal":2,"type":"event_msg","payload":{"type":"task_complete","turn_id":"c1",` +
		`"last_agent_message":null}}`
	for _, tc := range []struct {
		name      string
		ends, run []string
		want      int
	}{
		{"a failure, an error", []string{failed}, []string{notified("error")}, 0},
		{"a failure, a null", []string{failed}, []string{notified(nil)}, 1},
		{"a failure, a text", []string{failed}, []string{notified("done")}, 1},
		{"a failure after an earlier one's error", []string{failed, failed}, []string{notified("error")}, 0},
		{"empty, a null", []string{empty}, []string{notified(nil)}, 0},
		{"empty, a waited null", []string{empty}, []string{waitedNull}, 0},
		{"empty, an error", []string{empty}, []string{notified("error")}, 1},
		{"empty, a text", []string{empty}, []string{notified("done")}, 1},
		{"empty then failed, the empty delivered", []string{empty, failed}, []string{notified(nil)}, 1},
	} {
		run, spawned := settleRollouts(t, []settleRollout{
			{thread: "run", lines: append(tc.run, settleResponse())},
			{thread: "child", parent: "run", lines: tc.ends},
		})
		s, err := readSettled("run", run, 0, spawned, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(s.undelivered()); got != tc.want {
			t.Errorf("%s: %d undelivered, want %d", tc.name, got, tc.want)
		}
	}
}
