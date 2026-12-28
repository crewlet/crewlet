package executor_test

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenChargeFixture is fixture name of testdata/qwen/0.28.4/charge: the chat
// file and the stream a run against a stand-in left, each request's usage its
// own (measured; s0-qwen14 in the change that recorded them).
func qwenChargeFixture(t *testing.T, name string) (chat []byte, stream string) {
	t.Helper()
	return qwenRunFixture(t, "charge", name)
}

// qwenRunFixture is the chat file and the stream of run name in directory dir of
// testdata/qwen/0.28.4.
func qwenRunFixture(t *testing.T, dir, name string) (chat []byte, stream string) {
	t.Helper()
	dir = filepath.Join("testdata", "qwen", "0.28.4", dir)
	f, err := os.Open(filepath.Join(dir, name+".chat.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if chat, err = io.ReadAll(zr); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name+".stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return chat, string(raw)
}

// qwenLineSums is what every api_response line of chat states, read apart
// from the runner: requests, whole prompt, its cached share and reply.
func qwenLineSums(t *testing.T, chat []byte) (requests, input, cached, output int) {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(string(chat)), "\n") {
		var e struct {
			SystemPayload struct {
				UIEvent map[string]any `json:"uiEvent"`
			} `json:"systemPayload"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("a fixture line does not decode: %v", err)
		}
		ev := e.SystemPayload.UIEvent
		if ev["event.name"] != "qwen-code.api_response" {
			continue
		}
		requests++
		input += int(ev["input_token_count"].(float64))
		cached += int(ev["cached_content_token_count"].(float64))
		output += int(ev["output_token_count"].(float64))
	}
	return requests, input, cached, output
}

// qwenStreamSums is what the stream's usage states: requests, whole prompt,
// cached share and reply.
func qwenStreamSums(t *testing.T, stream string) (requests, input, cached, output int) {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(stream), "\n") {
		var m struct {
			Params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Meta          struct {
						Usage *struct {
							InputTokens, OutputTokens, CachedReadTokens int
						} `json:"usage"`
					} `json:"_meta"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(l), &m) != nil || m.Params.Update.Meta.Usage == nil {
			continue
		}
		u := m.Params.Update.Meta.Usage
		requests, input, cached, output = requests+1, input+u.InputTokens, cached+u.CachedReadTokens,
			output+u.OutputTokens
	}
	return requests, input, cached, output
}

// qwenChargeBox is a box whose Qwen Code run left chat as its chat file,
// skip of its lines an earlier run's, and stream as its stream, with exit
// as its exit status ("" for a run killed before it wrote one).
func qwenChargeBox(t *testing.T, runner *executor.Runner, chat []byte, skip int, stream, exit string) *sandbox.FakeSandbox {
	t.Helper()
	b := box(t, runner)
	p := executor.PathsFor(b)
	if chat != nil {
		path := p.QwenDir() + "/projects/-home-user-workspace/chats/" + fixtureSession + ".jsonl"
		b.Put(path, string(chat))
		b.Put(p.CountRecord(), fmt.Sprintf("%s\n%d\n", path, skip))
	} else {
		b.Put(p.CountRecord(), "")
	}
	b.Put(executor.QwenCode{}.Output(p).Stdout, stream)
	b.Put(p.Findings(), "Outcome: succeeded")
	if exit != "" {
		b.Put(p.ExitCode(), exit)
	}
	return b
}

// qwenCharged collects the run b holds and returns what it charged.
func qwenCharged(t *testing.T, runner *executor.Runner, b *sandbox.FakeSandbox) sandbox.Result {
	t.Helper()
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res
}

// A QWEN CODE RUN IS CHARGED EVERY REQUEST ITS CHAT FILE RECORDS, ONCE: the
// stream's usage shows none of a compression's requests, so the run's spend
// is the chat file's api_response lines, its steps and its side calls alike,
// in place of the stream's, never beside it. The compacted run made 19
// requests, 9 of them the steps its stream shows; the killed run (kill -9 of the process
// group mid-request, which leaves no usage record) its 5 answered requests.
//
// Mutations, each red: charge the stream alone (the old code); add the
// stream's figure to the chat file's; charge only the lines an assistant
// entry follows, which skips the compression's.
func TestAQwenRunIsChargedEveryRequestItsChatFileRecords(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	for _, c := range []struct {
		name, exit string
		requests   int
		streamed   int
	}{
		{"compacted", "0", 19, 9},
		{"killed", "", 5, 5},
	} {
		chat, stream := qwenChargeFixture(t, c.name)
		requests, input, cached, output := qwenLineSums(t, chat)
		sRequests, sInput, _, _ := qwenStreamSums(t, stream)
		if requests != c.requests || sRequests != c.streamed {
			t.Fatalf("%s: the fixture records %d requests and streams %d, want %d and %d", c.name, requests,
				sRequests, c.requests, c.streamed)
		}
		if c.requests > c.streamed && sInput >= input {
			t.Fatalf("%s: the stream states %d prompt tokens, the chat file %d: the fixture tells nothing apart",
				c.name, sInput, input)
		}
		res := qwenCharged(t, runner, qwenChargeBox(t, runner, chat, 0, stream, c.exit))
		if res.InputTokens != input || res.CacheReadTokens != cached || res.OutputTokens != output {
			t.Errorf("%s: charged %d in (%d cached), %d out; want every api_response line once: %d in "+
				"(%d cached), %d out", c.name, res.InputTokens, res.CacheReadTokens, res.OutputTokens, input,
				cached, output)
		}
	}
}

// A QWEN CODE RUN WITH NO CHAT FILE TO READ IS CHARGED ITS STREAM'S SPEND, a
// lower bound, as before the chat file was read: one not yet named, and one
// whose chat file shows fewer requests than its stream, whose figure would
// charge less than the stream saw.
//
// Mutation: charge nothing, or the record's figure, where the record shows
// fewer requests, and a row goes red.
func TestAQwenRunWithoutAChatFileFigureIsChargedItsStream(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	_, stream := qwenChargeFixture(t, "killed")
	_, input, cached, output := qwenStreamSums(t, stream)
	behind := qwenChatLine(1, "response") + "\n" + qwenChatLine(1, "assistant") + "\n"
	for name, chat := range map[string][]byte{"no chat file named": nil, "a chat file behind its stream": []byte(behind)} {
		res := qwenCharged(t, runner, qwenChargeBox(t, runner, chat, 0, stream, ""))
		if res.InputTokens != input || res.CacheReadTokens != cached || res.OutputTokens != output {
			t.Errorf("%s: charged %d in (%d cached), %d out; want the stream's %d in (%d cached), %d out", name,
				res.InputTokens, res.CacheReadTokens, res.OutputTokens, input, cached, output)
		}
	}
}

// qwenResponse is an api_response line of a Qwen Code chat file naming model,
// with its counts, and pad bytes of padding in a field of its own.
func qwenResponse(model string, input, cached, output, pad int) string {
	return fmt.Sprintf(`{"uuid":"r%d","type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":`+
		`{"event.name":"qwen-code.api_response","model":%q,"input_token_count":%d,"output_token_count":%d,`+
		`"cached_content_token_count":%d,"thoughts_token_count":3,"pad":%q}}}`, input, model, input, output, cached,
		strings.Repeat("x", pad))
}

// A QWEN CODE CHAT LINE THE COUNT CANNOT READ IS NEVER CHARGED, and nothing
// an earlier run wrote is: an api_response line past the line bound is
// counted, its tokens unread; a torn one holding the event's head counts as
// a line that may be a request; and the lines before the run's pointer are
// another run's. Only the whole lines of the run's own are charged.
//
// Mutation: charge an earlier run's lines, or read a torn line's tokens, and
// the charge goes red.
func TestAQwenChatLineTheCountCannotReadIsNeverCharged(t *testing.T) {
	t.Parallel()
	runner := executor.Bounded(executor.New(executor.QwenCode{}), sandbox.MaxFailureBytes, countLineBound)
	torn := qwenResponse("stub-model", 7000, 0, 70, 0)
	chat := strings.Join([]string{
		qwenResponse("stub-model", 9000, 900, 90, 0), // an earlier run's
		qwenResponse("stub-model", 1000, 100, 10, 0),
		qwenResponse("stub-model", 8000, 800, 80, 3*countLineBound),
		torn[:len(torn)/2],
		qwenResponse("stub-model", 2000, 200, 20, 0),
	}, "\n") + "\n"
	res := qwenCharged(t, runner, qwenChargeBox(t, runner, []byte(chat), 1, requestStreams[executor.QwenCodeName](2), "0"))
	if res.InputTokens != 3000 || res.CacheReadTokens != 300 || res.OutputTokens != 30 {
		t.Errorf("charged %d in (%d cached), %d out; want the run's two whole lines alone: 3000 in (300 cached), "+
			"30 out", res.InputTokens, res.CacheReadTokens, res.OutputTokens)
	}
}

// A QWEN CODE RUN IS CHARGED EACH LINE'S TOKENS WHATEVER MODEL IT NAMES: the
// engine charges a seat's executor in tokens, which no model prices, and
// Qwen Code states no price, so a line naming a configured compaction model
// is charged as one naming the run's model.
//
// Mutation: charge only the lines naming the run's model, and it goes red.
func TestAQwenRunIsChargedEachLineWhateverModelItNames(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	chat := qwenResponse("stub-model", 1000, 100, 10, 0) + "\n" + qwenResponse("stub-compact", 4000, 0, 40, 0) + "\n"
	res := qwenCharged(t, runner, qwenChargeBox(t, runner, []byte(chat), 0, requestStreams[executor.QwenCodeName](1), "0"))
	if res.InputTokens != 5000 || res.CacheReadTokens != 100 || res.OutputTokens != 50 || res.CostUSD != 0 {
		t.Errorf("charged %d in (%d cached), %d out, $%v; want both lines' tokens and no price: 5000 in "+
			"(100 cached), 50 out", res.InputTokens, res.CacheReadTokens, res.OutputTokens, res.CostUSD)
	}
}

// qwenContinued is the runs of testdata/qwen/0.28.4/continued: each a session's
// second run, a real launch against a stand-in (the home's path rewritten and
// the stream's listing of commands left out), with the lines its chat file held
// as it began. in and out are what the stand-in charged the second run, whose
// agent took steps of the requests it answered.
var qwenContinued = []struct {
	name                  string
	began, in, out, steps int
}{
	{name: "finished", began: 23, in: 10009, out: 200, steps: 1},
	{name: "stopped-in-a-tool", began: 14, in: 5002, out: 100, steps: 1},
	{name: "unanswered", began: 18, in: 10007, out: 200, steps: 1},
	{name: "failed-request", began: 26, in: 10011, out: 200, steps: 1},
	// Its earlier run was compacted and recalled a memory, as it was and did.
	{name: "compacted", began: 31, in: 1366084, out: 315, steps: 2},
}

// qwenContinuedBox is a box as continued run c left it, and its usage file's
// line of each run.
func qwenContinuedBox(t *testing.T, runner *executor.Runner, name string, began int) (*sandbox.FakeSandbox, []string) {
	t.Helper()
	chat, stream := qwenRunFixture(t, "continued", name)
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "continued", name+".usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	usage := strings.SplitAfter(string(raw), "\n")
	if len(usage) != 3 {
		t.Fatalf("the fixture's usage file holds %d lines, want one a run", len(usage)-1)
	}
	b := qwenChargeBox(t, runner, chat, began, stream, "0")
	p := executor.PathsFor(b)
	b.Put(p.QwenRunStart(), fmt.Sprintf("%s %d\n", fixtureSession, began))
	b.Put(p.QwenUsageBefore(), fmt.Sprintf("%d\n", len(usage[0])))
	b.Put(p.QwenUsageRecord(), string(raw))
	return b, usage
}

// A CONTINUED RUN IS CHARGED ONLY THE REQUESTS IT MADE, AND HELD TO ITS CAP BY
// ITS OWN STEPS: as it resumes a session Qwen Code replays the chat file's requests,
// answered and failed, into the counters its usage line states, so the line
// holds the session's earlier runs' beside the run's own.
//
// Mutation: charge the usage line whole, take off the earlier requests without
// the failed ones, or their tokens without their count, and a row goes red.
func TestAContinuedQwenCodeRunIsChargedOnlyItsOwnRequests(t *testing.T) {
	t.Parallel()
	for _, c := range qwenContinued {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := executor.New(executor.QwenCode{})
			b, _ := qwenContinuedBox(t, runner, c.name, c.began)
			res := qwenCharged(t, runner, b)
			if res.InputTokens != c.in || res.OutputTokens != c.out || res.SpendGap != "" {
				t.Errorf("charged %d in, %d out, marked %q (%q); want its own %d and %d, unmarked", res.InputTokens,
					res.OutputTokens, res.SpendGap, res.SpendGapWhy, c.in, c.out)
			}
			for turnCap, over := range map[int]bool{c.steps: false, c.steps - 1: true} {
				if turnCap == 0 {
					continue
				}
				got, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(got.Error, "was exceeded") != over {
					t.Errorf("a run of %d steps under a cap of %d says %q; want it over its cap = %v", c.steps, turnCap,
						got.Error, over)
				}
			}
		})
	}
}

// A CONTINUED RUN WHOSE EARLIER REQUESTS DO NOT READ IS NEVER CHARGED THE
// SESSION'S TOTAL: the usage line cannot be told apart from the earlier runs'
// spend, so the run keeps its record's charge, marked short, or reads unknown.
//
// Mutation: charge the line whole where the chat file is gone, where an earlier
// answer's tokens do not read, or where the line shows less than the chat file
// held, and a row goes red.
func TestAContinuedQwenCodeRunOfAnUnreadSessionIsNeverChargedTheSession(t *testing.T) {
	t.Parallel()
	c := qwenContinued[0]
	for _, u := range []struct {
		name    string
		leave   func(b *sandbox.FakeSandbox, p executor.Paths, usage []string)
		in, out int
		gap     types.SpendGap
	}{
		{"no chat file", func(b *sandbox.FakeSandbox, p executor.Paths, _ []string) { b.Put(p.CountRecord(), "") },
			0, 0, types.SpendUnknown},
		{"nor where it began", func(b *sandbox.FakeSandbox, p executor.Paths, _ []string) {
			b.Put(p.CountRecord(), "")
			b.Put(p.QwenRunStart(), "")
		}, 0, 0, types.SpendUnknown},
		{"an earlier answer too long to read", func(b *sandbox.FakeSandbox, p executor.Paths, _ []string) {
			qwenPadEarlier(t, b, p)
		}, c.in, c.out, types.SpendCut},
		{"a line of fewer tokens than the chat file held", func(b *sandbox.FakeSandbox, p executor.Paths, usage []string) {
			b.Put(p.QwenUsageRecord(), usage[0]+`{"models":{"stub-model":{"requests":5,"inputTokens":10009,`+
				`"outputTokens":200,"cachedTokens":0}}}`+"\n")
		}, c.in, c.out, types.SpendCut},
	} {
		t.Run(u.name, func(t *testing.T) {
			t.Parallel()
			runner := executor.Bounded(executor.New(executor.QwenCode{}), sandbox.MaxFailureBytes, qwenLineBytes)
			b, usage := qwenContinuedBox(t, runner, c.name, c.began)
			p := executor.PathsFor(b)
			// THE STREAM STATES NOTHING HERE, so that only the line could charge.
			if u.in == 0 {
				b.Put(executor.QwenCode{}.Output(p).Stdout, "")
			}
			u.leave(b, p, usage)
			res := qwenCharged(t, runner, b)
			if res.InputTokens != u.in || res.OutputTokens != u.out || res.SpendGap != u.gap {
				t.Errorf("charged %d in, %d out, marked %q (%q); want %d, %d, %q", res.InputTokens, res.OutputTokens,
					res.SpendGap, res.SpendGapWhy, u.in, u.out, u.gap)
			}
		})
	}
}

// qwenLineBytes is the line bound those runs are collected under.
const qwenLineBytes = 64 << 10

// qwenPadEarlier makes the first answered request of b's chat file a line past
// the bound a record's line is read whole within.
func qwenPadEarlier(t *testing.T, b *sandbox.FakeSandbox, p executor.Paths) {
	t.Helper()
	named, err := b.ReadFile(t.Context(), p.CountRecord())
	if err != nil {
		t.Fatal(err)
	}
	path, _, _ := strings.Cut(string(named), "\n")
	chat, err := b.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	const head = `"event.name":"qwen-code.api_response",`
	if !strings.Contains(string(chat), head) {
		t.Fatal("the fixture's chat file holds no answered request")
	}
	b.Put(path, strings.Replace(string(chat), head, head+`"pad":"`+strings.Repeat("x", qwenLineBytes)+`",`, 1))
}
