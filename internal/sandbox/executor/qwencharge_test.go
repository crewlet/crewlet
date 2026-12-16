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
// is the chat file's api_response lines, the record its cap is counted off,
// in place of the stream's, never beside it. The compacted run made 19
// requests the stream showed 9 of; the killed run (kill -9 of the process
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
