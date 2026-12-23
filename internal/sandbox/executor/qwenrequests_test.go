package executor_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// watcherLooks is a `kill` that notes each probe a script's loop makes before it
// looks ([executor]'s watcher), and `looked`, which waits for two more of them:
// the second ends a look that began after it was called.
const watcherLooks = `kill() { case "$1" in -0) echo look >> "$FAKE_DIR/looks" ;; esac; command kill "$@"; }
looks() { cat "$FAKE_DIR/looks" 2> /dev/null | wc -l; }
looked() { since=$(looks); until [ "$(looks)" -ge "$((since + 2))" ]; do sleep 0.01; done; }
`

// THE FILE A QWEN CODE RUN'S REQUESTS ARE RECORDED IN IS THE ONE NAMED, under
// every sh a box may have: its session's chat file (0.28.4's) or the telemetry
// file beside it (0.31.0's), whichever gains a request's record, with the lines
// it held as the run began, and while the run still works. Nothing else its
// harness writes in the chat file names it, and a run that made no request is
// counted off its chat file once it is over.
//
// Mutation: name the chat file once it grows, take one file's lines for the
// other's, or an earlier run's records for the run's, and a row goes red.
func TestTheFileAQwenRunsRequestsAreRecordedInIsNamed(t *testing.T) {
	t.Parallel()
	const (
		chat, beside = ".jsonl", ".telemetry.json"
		prompt       = `{"type":"user","message":{"role":"user","parts":[{"text":"go on"}]}}`
	)
	asked := qwenStarted("s###1")
	earlier := map[string][]string{chat: {prompt, asked, prompt}, beside: {asked, asked}}
	for name, tc := range map[string]struct {
		earlier map[string][]string
		// into is the file the run's request is recorded in, "" for a run that
		// made none; named the one its requests are counted off.
		into, named string
	}{
		"in the chat file":                     {nil, chat, chat},
		"beside it":                            {nil, beside, beside},
		"in the chat file, a session's second": {earlier, chat, chat},
		"beside it, a session's second":        {earlier, beside, beside},
		"beside it for the first time":         {map[string][]string{chat: earlier[chat]}, beside, beside},
		"no request made":                      {nil, "", chat},
		"no request made, a session's second":  {earlier, "", chat},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p := executor.Paths{Home: t.TempDir()}
				plantFile(t, p.JobScript(), "")
				at := p.QwenDir() + "/projects/-w/chats/" + fixtureSession
				continued := "no"
				for file, lines := range tc.earlier {
					plantFile(t, at+file, strings.Join(lines, "\n")+"\n")
					continued = "yes"
				}
				before, after := executor.QwenNamed(p, fixtureSession, continued)
				q := shellword.Quote
				harness := "mkdir -p " + q(p.QwenDir()+"/projects/-w/chats") + "\necho " + q(prompt) + " >> " + q(at+chat) + "\nlooked\n"
				if tc.into != "" {
					harness += "echo " + q(asked) + " >> " + q(at+tc.into) + "\nuntil [ -s " + q(p.CountRecord()) + " ]; do sleep 0.01; done\n"
				}
				run := startPieces(t, sh, watcherLooks+executor.GoneFunction+executor.EndFunction(300*time.Millisecond)+
					"cd "+q(p.Home)+"\n"+before+harness+after).wait()
				want := fmt.Sprintf("%s\n%d\n", at+tc.named, len(tc.earlier[tc.named]))
				if got := readIn(t, "", p.CountRecord()); run.code != 0 || got != want {
					t.Errorf("exit %d, the run's requests are read off\n%s\nwant\n%s\nthe script said:\n%s", run.code, got, want, run.stderr)
				}
			})
		})
	}
}

// A RUN OF QWEN CODE 0.31.0 IS READ OFF THE FILE BESIDE ITS CHAT, in which it
// records no request: one real run (its home's path and its session's id
// rewritten, the stream's listing of commands left out) whose second request's
// connection dropped. That request is marked lost once and none unanswered, the
// four answered are counted live and held to the cap, and the run is charged its
// usage line, which says it is the run's alone.
//
// Mutation: read either the lost request or the count off the chat file alone, or
// charge the run what its stream shows, without its memory's request, and it goes
// red.
func TestAQwenRunIsReadOffTheFileBesideItsChat(t *testing.T) {
	t.Parallel()
	fixture := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.31.0", "lost", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	chat, beside := fixture("chat.jsonl"), fixture("telemetry.json")
	const answered, in, out = 4, 28000, 280
	if strings.Contains(chat, `"subtype":"ui_telemetry"`) || strings.Count(beside, `"event.name":"qwen-code.api_response"`) != answered {
		t.Fatal("the fixture's chat file records a request, or the file beside it not four answered")
	}
	files := func(p executor.Paths) map[string]string {
		at := p.QwenDir() + "/projects/-home-user-workspace/chats/" + fixtureSession
		return map[string]string{at + ".jsonl": chat, at + ".telemetry.json": beside}
	}
	added := recordsAdded(t, executor.QwenCode{}, nil, files)
	if lost, open := strings.Count(added, executor.LostRequestMark), strings.Contains(added, executor.UnansweredMark); lost != 1 || open {
		t.Fatalf("the script marks %d requests lost, one unanswered: %v; want one lost:\n%s", lost, open, added)
	}

	runner := executor.New(executor.QwenCode{})
	b := qwenChargeBox(t, runner, nil, 0, fixture("stream.jsonl")+added, "0")
	p := executor.PathsFor(b)
	for at, content := range files(p) {
		b.Put(at, content)
		if strings.HasSuffix(at, ".telemetry.json") {
			b.Put(p.CountRecord(), at+"\n0\n")
		}
	}
	b.Put(p.QwenRunStart(), fixtureSession+" 0\n")
	b.Put(p.QwenUsageBefore(), "0\n")
	b.Put(p.QwenUsageRecord(), fixture("usage.jsonl"))
	if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != answered {
		t.Errorf("the run counts %+v live (%v), want %d requests", got, err, answered)
	}
	res := qwenCharged(t, runner, b)
	if res.InputTokens != in || res.OutputTokens != out || res.SpendGapWhy != types.SpendWhyRequestLost {
		t.Errorf("charged %d in, %d out, marked %q (%q); want %d, %d and the request lost", res.InputTokens, res.OutputTokens,
			res.SpendGap, res.SpendGapWhy, in, out)
	}
	for turnCap, over := range map[int]bool{answered: false, answered - 1: true} {
		got, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got.Error, "was exceeded") != over {
			t.Errorf("a run of %d requests under a cap of %d says %q; want it over its cap = %v", answered, turnCap, got.Error, over)
		}
	}
}
