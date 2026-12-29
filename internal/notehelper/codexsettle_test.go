package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// settleFixture is a measured run's sub-agent threads (testdata/codex/
// 0.171.0/settle/<name>): each rollout but the run's, idle, its parent the
// one its session_meta names, as the app-server lists them; and the run's.
func settleFixture(t *testing.T, name, thread string) (run string, spawned map[string]loadedThread) {
	t.Helper()
	dir := t.TempDir()
	paths, err := filepath.Glob(filepath.Join("testdata", "codex", "0.171.0", "settle", name, "rollout-*.jsonl.gz"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("the %s fixture: %v", name, err)
	}
	spawned = map[string]loadedThread{}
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
			} `json:"payload"`
		}
		first, _, _ := bytes.Cut(whole, []byte("\n"))
		if err := json.Unmarshal(first, &meta); err != nil {
			t.Fatalf("%s's session_meta: %v", gz, err)
		}
		if meta.Payload.ID == thread {
			run = path
			continue
		}
		sub := loadedThread{Parent: meta.Payload.Parent, Path: path}
		sub.Status.Type = "idle"
		spawned[meta.Payload.ID] = sub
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
		name, thread string
		after, want  int
	}{
		{"reopen", "01a2815b-a9ea-7bb3-bc8e-05dbaf786e51", 26, 0},
		{"depth", "01a2815b-c49a-72e2-badf-499f2584c498", 0, 0},
		{"nousage", "01a2815b-e969-79a3-bc36-842453234392", 0, 1},
		{"resend", "01a28187-d1fa-72c0-b150-e26fcf345543", 0, 1},
		{"resendfollow", "01a28187-ac7e-70b2-9137-68c827e212e2", 0, 0},
		{"resendrace", "01a281b7-b447-75f3-b85e-d0548d52eb55", 0, 1},
		{"resendrace2", "01a281bb-a94c-7bf3-a0bd-66a7a7b1e52d", 0, 1},
		{"depthfollow", "01a281bb-84bb-78f3-a56f-aa526d472307", 0, 0},
		{"subfail", "01a281b9-2fb9-79f1-a55b-930fc9f845b8", 0, 0},
		{"interrupt", "01a281b9-41d7-7fb0-af33-dcf328e5a860", 0, 0},
		{"resendfail", "01a281e1-8030-7da3-8ece-0be757135d0d", 0, 1},
		{"resendfailwait", "01a281e5-0789-72c3-91b6-448ddb622516", 0, 0},
		{"lateempty", "01a281e6-093e-7ee0-83c3-441a574bc79e", 0, 0},
		{"waitokempty", "01a281e6-1fff-7820-a047-c04c23f5e5ec", 0, 0},
	} {
		run, spawned := settleFixture(t, tc.name, tc.thread)
		s, err := readSettled(tc.thread, run, tc.after, spawned)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := len(s.undelivered()); got != tc.want {
			t.Errorf("%s: %d of %d sub-agents undelivered, want %d", tc.name, got, len(spawned), tc.want)
		}
	}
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
	s, err := readSettled("run", run, 0, spawned)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(s.undelivered()); got != 1 {
		t.Errorf("a sub-agent with no start read and no result: %d undelivered, want 1", got)
	}
}

// A FURTHER TURN'S DELIVERIES ARE THE THREADS IT TOOK OFF THE UNDELIVERED: the
// file holds the threads last found undelivered, so those no longer among
// them were delivered since, however many the turn added; the file then
// holds the threads undelivered now. None held, none delivered.
//
// Mutation: count the threads undelivered now against the file's, or keep the
// file's threads, and it reads a turn that delivered one as none, or one
// again.
func TestAFurtherTurnsDeliveriesAreTheThreadsItTookOff(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "undelivered")
	for _, step := range []struct {
		owed []string
		want int
	}{{[]string{"a", "b"}, 0}, {[]string{"b", "c"}, 1}, {[]string{"b", "c"}, 0}, {nil, 2}} {
		got, err := lastOwed(path, step.owed)
		if err != nil || got != step.want {
			t.Errorf("with %q undelivered: %d delivered (%v), want %d", step.owed, got, err, step.want)
		}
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
	conn, err := dialSocket(context.Background(), app.path, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := settle(ctx, conn, "run", false, quickPacing)
		done <- err
	}()
	app.reads.await(func(r []string) bool { return len(r) == 2 })
	cancel()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "ended with 1 of them still working") {
		t.Errorf("settle ended mid-read answered %v; want it to say one still worked", err)
	}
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
	const thread = "01a281b8-f647-78f1-97de-c6d662776848"
	run, spawned := settleFixture(t, "capresume", thread)
	s, err := readSettled(thread, run, 26, spawned)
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
	s, err := readSettled("run", run, 0, spawned)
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
		s, err := readSettled("run", run, 0, spawned)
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
		s, err := readSettled("run", run, 0, spawned)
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
	s, err := readSettled("run", run, 0, spawned)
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
		s, err := readSettled("run", run, 0, spawned)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(s.undelivered()); got != tc.want {
			t.Errorf("%s: %d undelivered, want %d", tc.name, got, tc.want)
		}
	}
}
