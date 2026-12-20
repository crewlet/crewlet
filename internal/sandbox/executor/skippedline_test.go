package executor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// skipBound is the line bound the oversized cases run at, and skipPayload a
// payload past it: the cases measure where each marker sits, not the figure.
const (
	skipBound   = 64 << 10
	skipPayload = 200 << 10
)

// oversized is, for the runners whose request marker follows a large payload
// (Pi's stopReason, Qwen Code's usage) and one whose
// marker leads it (Claude Code's message id), the stream of a run whose one
// request sits in a line past the bound, beside the lines that end the run.
var oversized = map[string]string{
	executor.PiName: streamOf(`{"type":"session","version":3,"id":"33333333-3333-4333-8333-333333333333","cwd":"/w"}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"`+
			strings.Repeat("x", skipPayload)+`"}],"stopReason":"stop","timestamp":1}}`,
		`{"type":"agent_settled","aborted":false}`),
	executor.QwenCodeName: streamOf(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":`+
		`"agent_message_chunk","content":{"type":"text","text":"`+strings.Repeat("x", skipPayload)+`"},"_meta":`+
		`{"usage":{"inputTokens":10,"outputTokens":2},"durationMs":3}}}}`,
		`{"type":"crewlet_qwen_end","stop_reason":"end_turn"}`),
	executor.ClaudeCodeName: streamOf(`{"type":"system","subtype":"init","session_id":"0b5e0000-0000-4000-8000-000000000001"}`,
		`{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"`+
			strings.Repeat("x", skipPayload)+`"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"done"}`),
}

// A REQUEST IN A LINE PAST THE BOUND IS COUNTED: the line reaches its decoder
// as its head and tail, and the decoder reads its request marker at whichever
// end its runner writes it, a marker after a large payload as much as one
// before it.
//
// Mutation: hand the decoder no tail, or no head, and a row counts none.
func TestARequestInALinePastTheBoundIsCounted(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		stream, ok := oversized[h.Name()]
		if !ok {
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			dec := h.Events()
			if err := executor.EachLine(strings.NewReader(stream), dec, skipBound); err != nil {
				t.Fatal(err)
			}
			if dec.Requests() != 1 || dec.Undecided() != 0 {
				t.Fatalf("a request past the bound counts %d, %d undecided; want 1 and none", dec.Requests(),
					dec.Undecided())
			}
		})
	}
}

// A CAPPED RUN WHOSE SKIPPED LINE MAY HIDE A REQUEST PAST ITS CAP IS NEVER A
// SUCCESS: an assistant message past the bound whose stop is in neither end
// of its line is undecided, one request at most. With it the run's one
// counted request could pass a cap of 1, which cannot be judged, whatever its
// report said; within a cap of 2 even counted it is judged within, and
// uncapped it is the success it reported.
//
// Mutation: treat an undecided line as no request, or ignore the sum and fail
// any capped run with one, and a row differs.
func TestACappedRunWhoseSkippedLineMayHideARequestIsNeverASuccess(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("x", skipPayload)
	stream := streamOf(`{"type":"session","version":3,"id":"33333333-3333-4333-8333-333333333333","cwd":"/w"}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"`+pad+
			`"}],"stopReason":"stop","note":"`+pad+`"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop"}}`,
		`{"type":"agent_settled","aborted":false}`)
	collect := func(turnCap int) sandbox.Result {
		runner := executor.Bounded(executor.New(executor.Pi{}), sandbox.MaxFailureBytes, skipBound)
		b := box(t, runner)
		p := paths(b)
		b.Put(executor.Pi{}.Output(p).Stdout, stream)
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		return res
	}
	const said = "could not be judged: 1 line(s) of what it was counted off"
	if res := collect(1); res.Success || !strings.Contains(res.Error, said) ||
		!strings.Contains(res.Error, "may hold an agent's step whose marker neither end of the line showed") {
		t.Fatalf("an undecided line that could pass the cap: success %v, error %q", res.Success, res.Error)
	}
	for _, turnCap := range []int{2, 0} {
		if res := collect(turnCap); !res.Success {
			t.Fatalf("under a cap of %d, which the undecided line cannot pass: %q", turnCap, res.Error)
		}
	}
}

// A COUNTER'S DOUBT THAT COULD PASS THE CAP FAILS THE RUN, SAID AS ITS OWN:
// an OpenCode run whose count plugin counted 2 agent steps and was sent 2 more
// it could not count could have passed a cap of 3, which cannot be judged,
// whatever its report said; the failure names the steps and the doubt.
//
// Mutation: drop the doubt from the judgment, or say it as another's, and the
// run collects otherwise.
func TestACountersDoubtThatCouldPassTheCapFailsTheRun(t *testing.T) {
	t.Parallel()
	runner, b := reportedRun(t, executor.OpenCode{}, requestStreams[executor.OpenCodeName](2))
	b.Put(paths(b).OpenCodeCount(), keptDoubt("2", "2"))
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
	const want = "the run's turn cap of 3 could not be judged: its count of 2 agent step(s) leaves out up to 2 " +
		"more its counter was sent but could not count"
	if err != nil || res.Success || !strings.Contains(res.Error, want) {
		t.Errorf("collected success %v, %q (%v); want a failure saying %q", res.Success, res.Error, err, want)
	}
}
