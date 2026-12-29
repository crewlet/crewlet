package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agyMain is the recorded Stop's conversation, whose three background commands
// (testdata/agy/1.5.30/hold-transcript.jsonl) are its tasks 2, 3 and 4.
const agyMain = "d44c3fee-e20f-4880-95a7-df51d2f7a3e6"

// agyCommandNo is the id of the recorded conversation's command n.
func agyCommandNo(n string) string { return agyMain + "/task-" + n }

// agyBox is the box of a run whose main agent is the recorded conversation, laid out as
// Antigravity CLI lays one out, its state as its launch leaves it.
type agyBox struct {
	f     flags
	state agyState
	stop  string
	kept  agyKeptDir
}

func newAgyBox(t *testing.T) agyBox {
	t.Helper()
	dir := t.TempDir()
	b := agyBox{f: hookFlags(t, dir), state: agyState(filepath.Join(dir, "state"))}
	b.f.state, b.f.dir = string(b.state), filepath.Join(dir, "brain")
	b.kept = agyKept(b.f.dir, agyMain)
	b.stop = strings.ReplaceAll(readFixture(t, "agy/1.5.30/hold-stop.json"), "@TRANSCRIPT@", b.kept.transcript())
	write(t, b.f.config, "{}")
	b.launches(t)
	b.steps(t, 7)
	return b
}

// launches begins the run on what its box holds.
func (b agyBox) launches(t *testing.T) {
	t.Helper()
	if err := b.state.begin(b.f.dir); err != nil {
		t.Fatal(err)
	}
}

// steps has the transcript hold the recorded one's first n lines: 7 as its agent
// first rested, 8 once it was handed task 3's end.
func (b agyBox) steps(t *testing.T, n int) {
	t.Helper()
	write(t, b.kept.transcript(),
		strings.Join(strings.SplitAfter(readFixture(t, "agy/1.5.30/hold-transcript.jsonl"), "\n")[:n], ""))
}

// message is the recorded message kind (testdata/agy/1.5.30/message-*.json) of the
// command sender.
func (b agyBox) message(t *testing.T, kind, sender string) string {
	t.Helper()
	return strings.NewReplacer("@TASK@", sender, "@CONVERSATION@", agyMain).
		Replace(readFixture(t, "agy/1.5.30/message-"+kind+".json"))
}

// waits has text wait for the conversation's agent as the message id.
func (k agyKeptDir) waits(t *testing.T, id, text string) {
	t.Helper()
	write(t, filepath.Join(k.messages(), id+".json"), text)
	write(t, filepath.Join(k.messages(), "undelivered", id), "")
}

// handed has agy hand the conversation's agent the message id.
func (k agyKeptDir) handed(t *testing.T, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(k.messages(), "undelivered", id)); err != nil {
		t.Fatal(err)
	}
}

// fire runs one firing of b's hook on input, asking through ask, and is its stdout.
func (b agyBox) fire(ctx context.Context, ask stopAsk, input string) string {
	var out bytes.Buffer
	agyHook(ctx, b.f, strings.NewReader(input), &out, io.Discard, hookEnv, ask)
	return out.String()
}

// watch is the watch of b's recorded Stop.
func (b agyBox) watch(t *testing.T) *agyWatch {
	t.Helper()
	var in agyHookInput
	if err := json.Unmarshal([]byte(b.stop), &in); err != nil {
		t.Fatal(err)
	}
	return newAgyWatch(in, b.f)
}

// capped has b's run held to limit requests with made of them sent.
func (b *agyBox) capped(t *testing.T, limit, made int) {
	t.Helper()
	b.f.stepCap = limit
	write(t, b.state.fired(), strings.Repeat("\n", made))
}

// starts has the conversation parent start the sub-agent id at step, named role, its file
// written age ago.
func (b agyBox) starts(t *testing.T, parent agyKeptDir, id, role string, step int, age time.Duration) {
	t.Helper()
	file := filepath.Join(string(parent), "subagents", id+".json")
	raw, _ := json.Marshal(map[string]any{"conversationId": id, "state": "SUBAGENT_STATE_ALIVE", "spawnStepIndex": step,
		"subagentDescriptor": map[string]string{"typeName": "self", "role": role}})
	write(t, file, string(raw))
	aged(t, file, age)
}

// kills has the conversation parent have killed its sub-agent id.
func (b agyBox) kills(t *testing.T, parent agyKeptDir, id string) {
	t.Helper()
	file := filepath.Join(string(parent), "subagents", id+".json")
	raw, err := os.ReadFile(file) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, strings.Replace(string(raw), "STATE_ALIVE", "STATE_KILLED", 1))
}

// said has the conversation id say turn, age ago.
func (b agyBox) said(t *testing.T, id string, turn agyTurn, age time.Duration) {
	t.Helper()
	if err := b.state.says(id, turn); err != nil {
		t.Fatal(err)
	}
	aged(t, b.state.turn(id), age)
}

// aged has file be last written age ago.
func aged(t *testing.T, file string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
}

// workIDs is each piece of work a report lists.
func workIDs(work []heldWork) (out []string) {
	for _, w := range work {
		out = append(out, w.ID)
	}
	return out
}

// agyReleases is the releases of Antigravity CLI whose runs are recorded.
var agyReleases = []string{"1.5.30", "1.6.4"}

// agyRun is a recorded run of a release (testdata/agy/<release>/run-<name>), in a box of
// its own: its conversations as they stood once agy was gone, its stream, and what its
// hooks were given, in order.
//
//   - forms: a call of each form a step ends in, a sub-agent's end read, the run's own end;
//   - rest: a command, a timer and a cron left at rest, then an interrupt;
//   - restsubs: the same of a command and two sub-agents whose requests were out;
//   - turn: an interrupt as a hook held the main agent's third request, two sub-agents' out;
//   - daemon: a command its agent said was one, and the run's own end;
//   - jobs: a timer, a cron and a command ended in each way one ends, agy's list after each.
type agyRun struct {
	agyBox
	main  string
	fires []agyHookInput
}

func newAgyRun(t *testing.T, release, name string) agyRun {
	t.Helper()
	dir := t.TempDir()
	r := agyRun{agyBox: agyBox{f: hookFlags(t, dir), state: agyState(filepath.Join(dir, "state"))}}
	r.f.state, r.f.dir, r.f.stream = string(r.state), filepath.Join(dir, "brain"), filepath.Join(dir, "stream.jsonl")
	write(t, r.f.config, "{}")
	r.launches(t)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "agy", release, "run-"+name))); err != nil {
		t.Fatal(err)
	}
	hooks, err := os.ReadFile(filepath.Join(dir, "hooks.jsonl")) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(strings.ReplaceAll(string(hooks), "/box/.gemini/antigravity-cli", dir)) {
		var in agyHookInput
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			t.Fatal(err)
		}
		r.fires = append(r.fires, in)
	}
	r.main = r.fires[0].Root
	r.kept = agyKept(r.f.dir, r.main)
	return r
}

// eachAgyRun runs test on the recorded run name of each release.
func eachAgyRun(t *testing.T, name string, test func(t *testing.T, r agyRun)) {
	t.Helper()
	for _, release := range agyReleases {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			test(t, newAgyRun(t, release, name))
		})
	}
}

// replays has the run's hooks do again what they did, in turn, with no engine to ask: each
// says what its conversation was doing, and each request sent is counted.
func (r agyRun) replays(t *testing.T) {
	t.Helper()
	f := r.f
	f.holdFile = ""
	for _, in := range r.fires {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		out, errs := fireOn(t.Context(), agyHook, f, (&stopRig{}).ask(&bubbleEngine{}), string(raw), hookEnv)
		if out != "" || errs != "" {
			t.Fatalf("the firing %s answered %q and said %q, want neither", raw, out, errs)
		}
	}
}

// role is what the main agent called the sub-agent id, off the file agy keeps of it.
func (r agyRun) role(t *testing.T, id string) string {
	t.Helper()
	var kept struct {
		Descriptor struct {
			Role string `json:"role"`
		} `json:"subagentDescriptor"`
	}
	raw, err := os.ReadFile(filepath.Join(string(r.kept), "subagents", id+".json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || kept.Descriptor.Role == "" {
		t.Fatalf("the record of the sub-agent %s names no role (%v): %s", id, err, raw)
	}
	return kept.Descriptor.Role
}

// before takes back what agy wrote as it was interrupted: 1.6.4 cancels what still runs,
// and hands its agent none of it.
func (r agyRun) before(t *testing.T) {
	t.Helper()
	marks, err := os.ReadDir(filepath.Join(r.kept.messages(), "undelivered"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, mark := range marks {
		path := filepath.Join(r.kept.messages(), mark.Name()+".json")
		m, ok := readAgyMessage(path)
		if !ok || !strings.Contains(agyEnded.FindString(m.Content), "was canceled") {
			continue
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		r.kept.handed(t, mark.Name())
	}
}
