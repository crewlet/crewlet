package executor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

const (
	askedRoot   = "01a29ca5-faac-75d3-bf6c-1040af96c113"
	askedMemory = "01a29ca5-fc3e-7961-b107-0fd21a8ea7f7"
	askedSub    = "01a29ca5-0000-7961-b107-0fd21a8ea7f7"
)

// codexTelemetry is a line of the app-server's log as Codex 0.171.0 writes one
// of its telemetry's: an event of thread's on model, its own keys fields.
func codexTelemetry(target, event, fields, thread, model string) string {
	return `{"timestamp":"2026-12-22T07:27:33.257035Z","level":"INFO","fields":{"event.name":"codex.` + event + `",` + fields +
		`,"event.timestamp":"2026-12-22T07:27:33.257Z","conversation.id":"` + thread + `","app.version":"0.171.0",` +
		`"originator":"codex_exec","terminal.type":"unknown","model":"` + model + `","slug":"` + model + `"},"target":"` + target + `"}`
}

// codexAnsweredAt is a reply's line, its tokens the input and output given,
// and a tenth of the input cached.
func codexAnsweredAt(target, thread, model string, in, out int) string {
	return codexTelemetry(target, "sse_event", fmt.Sprintf(`"event.kind":"response.completed","input_token_count":"%d",`+
		`"output_token_count":"%d","cached_token_count":%d,"cache_write_token_count":0,"reasoning_token_count":1,`+
		`"tool_token_count":"%d","ttft_ms":0,"model_reasoning_effort":"low"`, in, out, in/10, in+out), thread, model)
}

// codexAcceptedAt is a request's line, its answer's status given.
func codexAcceptedAt(thread, model string, status int) string {
	return codexTelemetry("codex_otel.trace_safe", "api_request", fmt.Sprintf(`"duration_ms":"12",`+
		`"http.response.status_code":%d,"attempt":0,"auth.header_attached":true,"endpoint":"/responses",`+
		`"auth.env_openai_api_key_present":false,"auth.request_id":"req-private"`, status), thread, model)
}

// recordedReply is the rollout line of the reply [codexAnsweredAt] logs.
func recordedReply(n int, thread, turn, root string, in, out int) string {
	return fmt.Sprintf(`{"type":"`+codexRolloutEvent+`","line":{"timestamp":"t","ordinal":%d,"type":"token_usage_record",`+
		`"payload":{"thread_id":%q,"turn_id":%q,"root_turn_id":%q,"response_id":"r%d","usage":{"input_tokens":%[6]d,`+
		`"cached_input_tokens":%[7]d,"cache_write_input_tokens":0,"output_tokens":%[8]d,"reasoning_output_tokens":1,`+
		`"total_tokens":%[9]d},"turn_token_usage":{"input_tokens":%[6]d,"cached_input_tokens":%[7]d,"output_tokens":%[8]d}}}}`,
		n, thread, turn, root, n, in, in/10, out, in+out)
}

// codexIncompleteAt is the line of a reply that ended incomplete.
func codexIncompleteAt(thread, model string) string {
	return codexTelemetry("codex_otel.trace_safe", "sse_event", `"event.kind":"response.completed","error.message":`+
		`"Incomplete response returned, reason: max_output_tokens"`, thread, model)
}

// A CODEX RUN IS CHARGED WHAT ITS MEMORY SPENT, which no rollout records: each
// reply its server logged and no rollout does, once, though the first of the
// memory's two passes asks under the run's own thread, and may ask the run's own
// model. The run's own replies and its sub-agents' are charged once, by their
// rollouts. A request of the memory's left unanswered marks the figure cut; a
// refused one, and the warm-up Codex sends on the run's thread, do not.
//
// Mutations, each red: charge every logged reply, or the ones logged for a
// second telemetry target; tell the memory's by its thread alone; mark a
// refused request, or the run's own warm-up; or mark none.
func TestACodexRunIsChargedWhatItsMemorySpent(t *testing.T) {
	t.Parallel()
	const safe, private = "codex_otel.trace_safe", "codex_otel.log_only"
	warmUp := codexTelemetry(safe, "websocket_request", `"duration_ms":"3","success":"true"`, askedRoot, "gpt-run")
	run := []string{codexAcceptedAt(askedRoot, "gpt-run", 200), codexAnsweredAt(safe, askedRoot, "gpt-run", 100, 10),
		codexAcceptedAt(askedSub, "gpt-run", 200), codexAnsweredAt(safe, askedSub, "gpt-run", 200, 20)}
	records := `{"type":"thread.started","thread_id":"` + askedRoot + `"}` + "\n" +
		`{"type":"` + codexRolloutEvent + `","line":{"timestamp":"t","ordinal":1,"type":"turn_context","payload":{"model":"gpt-run"}}}` + "\n" +
		recordedReply(2, askedRoot, "t1", "t1", 100, 10) + "\n" + recordedReply(3, askedSub, "s1", "t1", 200, 20) + "\n" +
		`{"type":"turn.completed"}` + "\n"
	for name, c := range map[string]struct {
		log     []string
		in, out int
		gap     types.SpendGap
	}{
		"no memory": {in: 300, out: 30},
		"both passes": {log: []string{
			codexAcceptedAt(askedRoot, "gpt-small", 200), codexAnsweredAt(safe, askedRoot, "gpt-small", 1000, 100),
			codexAcceptedAt(askedMemory, "gpt-large", 200), codexAnsweredAt(safe, askedMemory, "gpt-large", 2000, 200)},
			in: 3300, out: 330},
		"the run's own model": {log: []string{codexAcceptedAt(askedRoot, "gpt-run", 200),
			codexAnsweredAt(safe, askedRoot, "gpt-run", 1000, 100)}, in: 1300, out: 130},
		"two replies alike": {log: []string{codexAnsweredAt(safe, askedRoot, "gpt-run", 100, 10)}, in: 400, out: 40},
		"logged twice":      {log: []string{codexAnsweredAt(private, askedMemory, "gpt-large", 2000, 200)}, in: 300, out: 30},
		"refused":           {log: []string{codexAcceptedAt(askedMemory, "gpt-large", 429)}, in: 300, out: 30},
		"the warm-up":       {log: []string{warmUp}, in: 300, out: 30},
		"the memory's ended incomplete": {log: []string{codexAcceptedAt(askedMemory, "gpt-large", 200),
			codexIncompleteAt(askedMemory, "gpt-large")}, in: 300, out: 30, gap: types.SpendCut},
		"left unanswered": {log: []string{codexAcceptedAt(askedMemory, "gpt-large", 200)}, in: 300, out: 30,
			gap: types.SpendCut},
		"left unanswered under the run's thread": {log: []string{codexAcceptedAt(askedRoot, "gpt-small", 200)}, in: 300,
			out: 30, gap: types.SpendCut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()),
				"plain words\n"+strings.Join(append(run[:len(run):len(run)], c.log...), "\n")+"\n")
			out, said, code := codexShell(t, paths.Home, unreadRecordShell+codexAskedRead(paths))
			if code != 0 || said != "" || strings.Contains(out, "private") {
				t.Fatalf("the read ended %d, saying %q, and wrote %q", code, said, out)
			}
			for order, stream := range map[string]string{"after": records + out, "before": out + records} {
				d := &codexEvents{memory: true}
				if err := eachLine(strings.NewReader(stream), d, maxLineBytes); err != nil {
					t.Fatal(err)
				}
				res := d.Result()
				if spent, ok := d.runSpend(); ok {
					res = spent.on(res)
				}
				gap, why := d.spendGap()
				if res.InputTokens != c.in || res.OutputTokens != c.out || gap != c.gap ||
					(gap != "") != (why == types.SpendWhyMemoryUncounted) {
					t.Errorf("its log read %s the rollouts: %d in, %d out, gap %q (%s); want %d, %d, %q", order,
						res.InputTokens, res.OutputTokens, gap, why, c.in, c.out, c.gap)
				}
			}
		})
	}
}

// WHERE THE LOG AND THE ROLLOUTS DO NOT STATE REPLIES ALIKE THE RUN IS CHARGED
// ITS ROLLOUTS ALONE, never a reply twice, and its figure is marked cut: a
// reply both hold in two forms, whether or not the run keeps a memory; and,
// where it does, one the log has none of, or a log nothing reads.
//
// Mutations, each red: charge a logged reply beside a recorded one it does not
// match, or mark none.
func TestALogThatStatesRepliesInAnotherFormChargesNoneTwice(t *testing.T) {
	t.Parallel()
	const safe = "codex_otel.trace_safe"
	memory := codexAnsweredAt(safe, askedMemory, "gpt-large", 2000, 200)
	for name, c := range map[string]struct {
		log    string
		memory bool
		gap    types.SpendGap
	}{
		"another figure": {log: codexAnsweredAt(safe, askedRoot, "gpt-run", 101, 10), gap: types.SpendCut},
		"another figure, a memory": {log: codexAnsweredAt(safe, askedRoot, "gpt-run", 101, 10) + "\n" + memory, memory: true,
			gap: types.SpendCut},
		"no line reads, a memory":      {log: "words", memory: true, gap: types.SpendCut},
		"no line reads":                {log: "words"},
		"the memory's alone, a memory": {log: memory, memory: true, gap: types.SpendCut},
		"another reply's end incomplete, a memory": {log: codexIncompleteAt(askedSub, "gpt-run"), memory: true,
			gap: types.SpendCut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()), c.log+"\n")
			out, said, code := codexShell(t, paths.Home, unreadRecordShell+codexAskedRead(paths))
			if code != 0 || said != "" {
				t.Fatalf("the read ended %d, saying %q", code, said)
			}
			d := &codexEvents{memory: c.memory}
			if err := eachLine(strings.NewReader(`{"type":"thread.started","thread_id":"`+askedRoot+`"}`+"\n"+
				`{"type":"`+codexRolloutEvent+`","line":{"timestamp":"t","ordinal":1,"type":"turn_context","payload":{"model":"gpt-run"}}}`+"\n"+
				recordedReply(2, askedRoot, "t1", "t1", 100, 10)+"\n"+`{"type":"turn.completed"}`+"\n"+out), d,
				maxLineBytes); err != nil {
				t.Fatal(err)
			}
			res := d.Result()
			if spent, ok := d.runSpend(); ok {
				res = spent.on(res)
			}
			if gap, why := d.spendGap(); res.InputTokens != 100 || res.OutputTokens != 10 || gap != c.gap ||
				(gap != "") != (why == types.SpendWhyMemoryUncounted) {
				t.Errorf("the run is charged %d in, %d out, gap %q (%s); want its one reply's 100 and 10, %q",
					res.InputTokens, res.OutputTokens, gap, why, c.gap)
			}
		})
	}
}

// A REPLY OF THE RUN'S THAT ENDED INCOMPLETE CASTS NO DOUBT ON THE REST: the log
// says it ended so and no figure, its rollout has the figure, and the memory's
// replies are charged as logged, unmarked. One such line settles one reply.
//
// Mutations, each red: read no such line; or let one settle every reply.
func TestAReplyThatEndedIncompleteIsChargedByItsRollout(t *testing.T) {
	t.Parallel()
	const safe = "codex_otel.trace_safe"
	for replies, c := range map[int]struct {
		in, out int
		gap     types.SpendGap
	}{1: {in: 2100, out: 210}, 2: {in: 200, out: 20, gap: types.SpendCut}} {
		_, box, _ := memoryBox(t)
		paths := PathsFor(box)
		put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()), strings.Join([]string{
			codexAcceptedAt(askedRoot, "gpt-run", 200), codexIncompleteAt(askedRoot, "gpt-run"),
			codexAcceptedAt(askedMemory, "gpt-large", 200), codexAnsweredAt(safe, askedMemory, "gpt-large", 2000, 200)}, "\n")+"\n")
		out, said, code := codexShell(t, paths.Home, unreadRecordShell+codexAskedRead(paths))
		if code != 0 || said != "" || strings.Contains(out, "max_output") {
			t.Fatalf("the read ended %d, saying %q, and wrote %q", code, said, out)
		}
		stream := `{"type":"thread.started","thread_id":"` + askedRoot + `"}` + "\n" +
			`{"type":"` + codexRolloutEvent + `","line":{"timestamp":"t","ordinal":1,"type":"turn_context","payload":{"model":"gpt-run"}}}` + "\n"
		for n := range replies {
			stream += recordedReply(2+n, askedRoot, fmt.Sprintf("t%d", n), fmt.Sprintf("t%d", n), 100, 10) + "\n"
		}
		d := &codexEvents{memory: true}
		if err := eachLine(strings.NewReader(stream+`{"type":"turn.completed"}`+"\n"+out), d, maxLineBytes); err != nil {
			t.Fatal(err)
		}
		res := d.Result()
		if spent, ok := d.runSpend(); ok {
			res = spent.on(res)
		}
		if gap, _ := d.spendGap(); res.InputTokens != c.in || res.OutputTokens != c.out || gap != c.gap {
			t.Errorf("%d replies beside one said to end incomplete: %d in, %d out, gap %q; want %d, %d, %q", replies,
				res.InputTokens, res.OutputTokens, gap, c.in, c.out, c.gap)
		}
	}
}

// AN END THAT REACHES THE RUN AS IT READS ITS RECORDS CHARGES NOTHING TWICE, nor
// marks a figure all of which was read: the reading made again takes the first's
// place, whether that had read the rollouts alone or all there is, or for a run
// held for its memory, whose rollouts were read before, the log alone. A request
// the first found open and the second answered is answered; and a log gone by the
// second stands as the first read it.
//
// Mutations, each red: count the second reading beside the first; or the log's; or
// the requests the first found open; or forget the first for a log not read again.
func TestAnEndWhileARunReadsItsRecordsChargesNothingTwice(t *testing.T) {
	t.Parallel()
	const safe = "codex_otel.trace_safe"
	for name, end := range map[string]string{
		"between the rollouts and the log": "crplain() { [ -n \"$again\" ] || { again=1; kill -TERM $$; }; [ -f \"$1\" ]; }\nfinish\n",
		"after both":                       "finish\nkill -TERM $$\n",
		"none":                             "finish\n",
		"after the log, of a run held":     "answered; echo > \"$finishing\"; finish\nkill -TERM $$\n",
		"before the log's last answer, of a run held": "answered; echo > \"$finishing\"; whole=$(cat \"$log\")\n" +
			"printf '%s\\n' \"$whole\" | sed '$d' > \"$log\"; finish\nprintf '%s\\n' \"$whole\" > \"$log\"; kill -TERM $$\n",
		"as the log goes, of a run held": "answered; echo > \"$finishing\"; finish\nrm \"$log\"; kill -TERM $$\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()), strings.Join([]string{
				codexAcceptedAt(askedRoot, "gpt-run", 200), codexAnsweredAt(safe, askedRoot, "gpt-run", 100, 10),
				codexAcceptedAt(askedMemory, "gpt-large", 200), codexAnsweredAt(safe, askedMemory, "gpt-large", 2000, 200)}, "\n")+"\n")
			var record struct {
				Line json.RawMessage `json:"line"`
			}
			if err := json.Unmarshal([]byte(recordedReply(1, askedRoot, "t1", "t1", 100, 10)), &record); err != nil {
				t.Fatal(err)
			}
			put(t, paths.CodexSessions(), "2026/12/22/rollout-2026-12-22T07-27-33-"+askedRoot+".jsonl",
				`{"timestamp":"t","ordinal":0,"type":"turn_context","payload":{"model":"gpt-run"}}`+"\n"+string(record.Line)+"\n")
			out, said, code := codexShell(t, paths.Home, "sid="+askedRoot+" tid= before=0 packed= again= finishing='"+paths.Finishing()+
				"' log='"+paths.CodexServerLog()+"'\n"+codexFinish(paths)+"trap 'trap - TERM; finish; exit 0' TERM\n"+end)
			if code != 0 {
				t.Fatalf("the script ended %d: %s", code, said)
			}
			d := &codexEvents{memory: true}
			stream := `{"type":"thread.started","thread_id":"` + askedRoot + `"}` + "\n" + `{"type":"turn.completed"}` + "\n" + out
			if err := eachLine(strings.NewReader(stream), d, maxLineBytes); err != nil {
				t.Fatal(err)
			}
			res := d.Result()
			if spent, ok := d.runSpend(); ok {
				res = spent.on(res)
			}
			if gap, why := d.spendGap(); res.InputTokens != 2100 || res.OutputTokens != 210 || gap != "" {
				t.Errorf("the run is charged %d in, %d out, gap %q (%s); want 2100, 210 and none\n%s", res.InputTokens,
					res.OutputTokens, gap, why, out)
			}
		})
	}
}

// A REQUEST LOST IS MARKED ONCE, whichever of a run's two readings of the log finds
// it: the answer's, or the one made again once a run held for its memory is over,
// which alone sees what the memory lost. The first is made in the shell the
// harness runs in, whose variables end with it.
//
// Mutations, each red: write what the second reading finds whatever the first
// did, or keep what the first found in a variable; or write nothing it finds.
func TestARequestLostIsMarkedOnceOfARunHeld(t *testing.T) {
	t.Parallel()
	const lost = `{"level":"WARN","fields":{"message":"stream disconnected - retrying sampling request","sampling_error":"cut"},` +
		`"target":"codex_core::responses_retry"}` + "\n"
	held := "(answered; echo > \"$finishing\") & wait \"$!\"; "
	for name, c := range map[string]struct {
		before, script string
		marks          int
	}{
		"by the run, then held":     {before: lost, script: held + "finish\n", marks: 1},
		"by its memory":             {script: held + "cat lost >> \"$log\"; finish\n", marks: 1},
		"by both":                   {before: lost, script: held + "cat lost >> \"$log\"; finish\n", marks: 1},
		"by neither":                {script: held + "finish\n"},
		"by a run that is not held": {before: lost, script: "finish\n", marks: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			paths := PathsFor(box)
			put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()),
				codexAcceptedAt(askedRoot, "gpt-run", 200)+"\n"+c.before)
			put(t, paths.Home, "lost", lost)
			put(t, filepath.Dir(paths.Result()), filepath.Base(paths.Result()), "")
			_, said, code := codexShell(t, paths.Home, "exec > '"+paths.Result()+"'\nsid="+askedRoot+" tid= before=0 packed= again= finishing='"+paths.Finishing()+
				"' log='"+paths.CodexServerLog()+"'\n"+codexFinish(paths)+c.script)
			stream, err := os.ReadFile(paths.Result())
			if err != nil {
				t.Fatal(err)
			}
			out := string(stream)
			if got := strings.Count(out, lostRequestMark); code != 0 || got != c.marks || strings.Contains(out, lostUnreadMark) {
				t.Errorf("the script ended %d (%s) and marked a request lost %d times, want %d:\n%s", code, said, got, c.marks, out)
			}
		})
	}
}

// CODEX'S OWN LOG IS READ: every request of a run whose memory summarised two
// earlier threads and wrote the memory in two rounds, as 0.171.0 logged them
// beside a stub model (testdata/codex/0.171.0/memory), the run's own reply
// recorded in its rollout. All five are charged, that one once.
//
// Mutation: read the line's keys in another order than Codex writes them.
func TestCodexsOwnLogOfItsMemorysRequestsIsRead(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.171.0", "memory", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	put(t, filepath.Dir(paths.CodexServerLog()), filepath.Base(paths.CodexServerLog()), read("server.log.jsonl"))
	out, said, code := codexShell(t, paths.Home, unreadRecordShell+codexAskedRead(paths))
	if code != 0 || said != "" || strings.Count(out, "\n") != 12 {
		t.Fatalf("the read ended %d, saying %q, and wrote %q, want its opening and a line for each request and each reply", code, said, out)
	}
	stream := `{"type":"thread.started","thread_id":"01a29d77-a5c4-7fb1-a141-172d37204993"}` + "\n" + `{"type":"` +
		codexRolloutEvent + `","line":` + strings.TrimSpace(read("rollout.jsonl")) + "}\n" + `{"type":"turn.completed"}` + "\n"
	d := &codexEvents{memory: true}
	if err := eachLine(strings.NewReader(stream+out), d, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	res := d.Result()
	if spent, ok := d.runSpend(); ok {
		res = spent.on(res)
	}
	if gap, _ := d.spendGap(); res.InputTokens != 1100750 || res.OutputTokens != 11075 || gap != "" {
		t.Errorf("the run is charged %d in, %d out, gap %q; Codex's log has 1100750 in, 11075 out, none unanswered",
			res.InputTokens, res.OutputTokens, gap)
	}
}
