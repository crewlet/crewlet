package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenAsked is one request of a stream and its words, and qwenKept one record
// of the chat file, each shaped as 0.32.0 writes it.
type qwenAsked struct{ prompt, says string }

// qwenAskedStream is a run's stream of asked, its session SID.
func qwenAskedStream(asked ...qwenAsked) string {
	var b strings.Builder
	update := func(text string, meta string) {
		said, _ := json.Marshal(text)
		b.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"SID","update":{` +
			`"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":` + string(said) + `}` + meta + "}}}\n")
	}
	phase := func(i int, a qwenAsked, more string) string {
		return `,"_meta":{"executionLifecycle":{"v":1,"kind":"request","executionId":"e` + string(rune('a'+i)) +
			`","promptId":"` + a.prompt + `",` + more + `}}`
	}
	b.WriteString(`{"type":"crewlet_qwen_session","session_id":"SID"}` + "\n")
	for i, a := range asked {
		update("", phase(i, a, `"phase":"started"`))
		update(a.says[:4], "")
		// A SUBAGENT'S REQUEST BESIDE IT is no reply of the main agent's.
		update("", phase(i+10, a, `"subagentId":"general-purpose-call_1","phase":"started"`))
		update(a.says[4:], "")
		update("", phase(i+10, a, `"subagentId":"general-purpose-call_1","phase":"ended","outcome":"success"`))
		update("", phase(i, a, `"phase":"ended","outcome":"success"`))
	}
	b.WriteString(`{"type":"crewlet_qwen_end","stop_reason":"end_turn","brief_reason":"end_turn"}` + "\n")
	return b.String()
}

// qwenReplied is the record of a reply whose request's prompt was of size.
func qwenReplied(says, size string) string {
	said, _ := json.Marshal(says)
	return `{"type":"assistant","message":{"role":"model","parts":[{"text":"to itself","thought":true},{"text":` +
		string(said) + `}]}` + size + "}\n"
}

func qwenSized(tokens string) string { return `,"usageMetadata":{"promptTokenCount":` + tokens + `}` }

// A REPLY QWEN CODE STARTED OVER IS IN THE ANSWER ONCE, AND ONE IT CONTINUED IS
// WHOLE. Its stream shows both alike, each request's words after the last's; the
// chat file's prompt sizes tell them apart. Whatever the file does not show
// leaves every word in. The transcript shows each reply as it came, and says
// where the answer leaves one out.
//
// Mutations, each red: drop on any two records, or on none; take a size of 0 or
// none for an equal one; allow sizes one apart; drop a record that makes a call;
// read past a record that does not read, or past a compaction within the reply;
// match without the last reply; go by a record only part of whose words were
// streamed; hold an earlier prompt's words to the rule; join the replies in one
// transcript entry; end one at a subagent's request; leave the note out.
func TestAQwenReplyStartedOverIsInTheAnswerOnceAndOneContinuedIsWhole(t *testing.T) {
	t.Parallel()
	const half, more, whole, end = "All checks ", "All checks but two ", "All checks passed.", "passed."
	const before = `{"type":"user","message":{"parts":[{"text":"an earlier run"}]}}` + "\n"
	const brief = `{"type":"user","message":{"parts":[{"text":"the brief"}]}}` + "\n"
	const compacted = `{"type":"system","subtype":"chat_compression","systemPayload":{}}` + "\n"
	const telemetry = `{"type":"system","subtype":"ui_telemetry","systemPayload":{}}` + "\n"
	opened := before + qwenReplied("Old.", qwenSized("5790")) + brief
	one := func(says ...string) (asked []qwenAsked) {
		for _, s := range says {
			asked = append(asked, qwenAsked{"p1", s})
		}
		return asked
	}
	for name, tc := range map[string]struct {
		asked []qwenAsked
		chat  string
		want  string
		again bool
	}{
		"started over": {one(half, whole), opened + qwenReplied(half, qwenSized("5790")) + telemetry +
			qwenReplied(whole, qwenSized("5790")), whole, true},
		"continued": {one(half, end), opened + qwenReplied(half, qwenSized("5790")) +
			qwenReplied(end, qwenSized("5938")), half + end, false},
		"started over, then continued": {one(half, more, end), opened + qwenReplied(half, qwenSized("5790")) +
			qwenReplied(more, qwenSized("5790")) + qwenReplied(end, qwenSized("5938")), more + end, true},
		"sizes one apart": {one(half, whole), opened + qwenReplied(half, qwenSized("5790")) +
			qwenReplied(whole, qwenSized("5791")), half + whole, false},
		"no size": {one(half, whole), opened + qwenReplied(half, "") + qwenReplied(whole, ""), half + whole, false},
		"a size of 0": {one(half, whole), opened + qwenReplied(half, qwenSized("0")) +
			qwenReplied(whole, qwenSized("0")), half + whole, false},
		"a file cut off within a record": {one(half, whole), opened + qwenReplied(half, qwenSized("5790")) +
			strings.TrimSpace(qwenReplied(whole, qwenSized("5790")))[:60], half + whole, false},
		"a record that does not read, before the last": {one(half, whole), opened + "{\"type\":\n" +
			qwenReplied(whole, qwenSized("5790")), half + whole, false},
		"a reply with a call": {one(half, whole), opened + strings.Replace(qwenReplied(half, qwenSized("5790")), `]}`,
			`,{"functionCall":{"id":"c1","name":"glob"}}]}`, 1) + qwenReplied(whole, qwenSized("5790")), half + whole, false},
		"a compaction between the two": {one(half, whole), opened + qwenReplied(half, qwenSized("5790")) + compacted +
			qwenReplied(whole, qwenSized("5790")), half + whole, false},
		"a compaction before them": {one(half, whole), opened + compacted + qwenReplied(half, qwenSized("5790")) +
			qwenReplied(whole, qwenSized("5790")), whole, true},
		"a stream that ended with no word of why": {one(half, whole), opened + qwenReplied(whole, qwenSized("5790")),
			whole, true},
		"a connection lost, the reply continued": {one(half, end), opened + qwenReplied(half+end, qwenSized("5938")),
			half + end, false},
		"the last reply not recorded": {one(half, whole), opened + qwenReplied(half, qwenSized("5790")), half + whole,
			false},
		"a record of words not streamed": {one(half, whole), opened + qwenReplied("Before. ", qwenSized("5700")) +
			qwenReplied(whole, qwenSized("5790")), half + whole, false},
		"no chat file": {one(half, whole), "", half + whole, false},
		"an earlier prompt's reply": {[]qwenAsked{{"p1", "First. "}, {"p2", half}, {"p2", whole}},
			opened + qwenReplied("First. ", qwenSized("5790")) + brief + qwenReplied(half, qwenSized("6000")) +
				qwenReplied(whole, qwenSized("6000")), "First. " + whole, true},
		"an earlier prompt's reply alone": {[]qwenAsked{{"p1", "First. "}, {"p2", whole}},
			opened + qwenReplied("First. ", qwenSized("5790")) + brief + qwenReplied(whole, qwenSized("6000")),
			"First. " + whole, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for file, holds := range map[string]string{"stream": qwenAskedStream(tc.asked...), "chat": tc.chat} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(holds), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// The helper's stand-in is `node <helper> run <config> <session id>`.
			chats := `"$HOME/.qwen/projects/-w/chats"`
			run := "cat > /dev/null; cd " + shellword.Quote(dir) + "\n" +
				"[ -s chat ] && mkdir -p " + chats + ` && cat chat > ` + chats + `/"$4.jsonl"` + "\n" +
				`sed "s/SID/$4/g" stream` + "\n"
			runner, b := qwenBoxAt(t, "0.32.0", run)
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "x"})
			if !res.Success || res.Text != tc.want {
				t.Errorf("the run (success %v, %q) answers %q, want %q", res.Success, res.Error, res.Text, tc.want)
			}
			const note = "asked for again"
			if got := strings.Count(res.Transcript, note); got != map[bool]int{true: 1}[tc.again] {
				t.Errorf("the transcript says %d times that a reply was asked for again, want it said: %v\n%s", got,
					tc.again, res.Transcript)
			}
			shown := strings.Split(res.Transcript, "\n")
			for i, a := range tc.asked {
				if i >= len(shown) || shown[i] != strings.TrimSpace(a.says) {
					t.Errorf("reply %d is not entry %d of the transcript:\n%s", i+1, i+1, res.Transcript)
				}
			}
		})
	}
}

// AN ANSWER TAKEN WHILE QWEN CODE STILL WORKS ON ITS MEMORY IS SAID ONCE TOO: Qwen
// Code records a reply before its turn ends (recorded on 0.32.0), so the file shows
// it by the time the marker lets the engine collect.
//
// Mutation, red: correct the answer only of a run whose script is over.
func TestAQwenAnswerCollectedEarlyHoldsAReplyStartedOverOnce(t *testing.T) {
	t.Parallel()
	const half, whole = "All checks ", "All checks passed."
	// A box with a shell, which finds the chat file, and no report, which would
	// stand in the answer's place.
	runner, b := qwenBoxAt(t, "0.32.0", "exit 2\n")
	p := executor.PathsFor(b)
	for file, holds := range map[string]string{
		executor.QwenCode{}.Output(p).Stdout: strings.ReplaceAll(qwenAskedStream(qwenAsked{"p1", half},
			qwenAsked{"p1", whole}), "SID", fixtureSession),
		p.QwenDir() + "/projects/-w/chats/" + fixtureSession + ".jsonl": qwenReplied(half, qwenSized("5790")) +
			qwenReplied(whole, qwenSized("5790")),
		p.Finishing(): `{"v":1,"code":0,"passes":["memory"],"bound_s":300}`,
	} {
		if err := b.WriteFile(t.Context(), file, []byte(holds)); err != nil {
			t.Fatal(err)
		}
	}
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{SessionID: fixtureSession, InPasses: true,
		Finishing: true}, queue.NewAnswerBudget(nil))
	if err != nil || !res.Success || res.Text != whole {
		t.Errorf("the answer collected early (success %v, %q, %v) is %q, want %q", res.Success, res.Error, err,
			res.Text, whole)
	}
}
