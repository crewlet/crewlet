package executor

import (
	"bytes"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// gapOf decodes text through dec and answers the gap it found.
func gapOf(dec interface {
	Decoder
	spendGapper
}, text string) (types.SpendGap, types.SpendGapWhy) {
	decodeAll(dec, []byte(text))
	return dec.spendGap()
}

// claudeAssistant is a Claude Code assistant line of message id, its parent
// tool call parent ("null" for the main thread, "" for none at all).
func claudeAssistant(id, parent string) string {
	line := `{"type":"assistant",`
	if parent != "" {
		line += `"parent_tool_use_id":` + parent + `,`
	}
	return line + `"message":{"id":"` + id + `","type":"message","role":"assistant","model":"claude-test",` +
		`"content":[{"type":"text","text":"working"}],"usage":{"input_tokens":10,"output_tokens":2,` +
		`"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`
}

// EVERY CLAUDE CODE GAP IS MARKED, and only a gap: a run that made requests and
// left no result line is unknown; one whose result's per-model figures did not
// read, or whose release states none while its sub-agents made requests, is
// cut, since it is charged its result's main-thread usage alone. A whole run,
// old release or new, has none.
//
// Mutation: drop a case of claudeEvents.spendGap, or count a line with no
// parent key as a sub-agent's, and a row here goes red.
func TestEveryClaudeCodeSpendGapIsMarked(t *testing.T) {
	t.Parallel()
	result := `{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":1,` +
		`"usage":{"input_tokens":10,"output_tokens":2}`
	perRun := `,"model_usage_since_last_result":{"claude-test":{"inputTokens":10,"outputTokens":2}}`
	for _, c := range []struct {
		name  string
		lines []string
		want  types.SpendGap
	}{
		{"no result line", []string{claudeAssistant("msg_1", "null")}, types.SpendUnknown},
		{"per-model figures unread", []string{claudeAssistant("msg_1", "null"),
			result + `,"model_usage_since_last_result":"unreadable"}`}, types.SpendCut},
		{"an older release with sub-agents", []string{claudeAssistant("msg_1", "null"),
			claudeAssistant("msg_2", `"toolu_1"`), result + `}`}, types.SpendCut},
		{"an older release on the main thread alone", []string{claudeAssistant("msg_1", "null"),
			result + `}`}, ""},
		{"an older release naming no parent", []string{claudeAssistant("msg_1", ""), result + `}`}, ""},
		{"per-run figures with sub-agents", []string{claudeAssistant("msg_1", "null"),
			claudeAssistant("msg_2", `"toolu_1"`), result + perRun + `}`}, ""},
		{"no request", nil, ""},
	} {
		got, why := gapOf(&claudeEvents{}, strings.Join(c.lines, "\n"))
		if got != c.want || (got != "") != why.Valid() {
			t.Errorf("%s: the gap is %q (%q), want %q with a reason of the set where there is one", c.name, got,
				why, c.want)
		}
	}
}

// codexRolloutLines is the 0.171.0 rollout fixture's lines, and each as its
// run's script appends it to the stream, wrapped as a [codexRolloutEvent].
func codexRolloutLines(t *testing.T) (raw, wrapped []string) {
	t.Helper()
	for line := range bytes.Lines(codexRolloutFixture(t)) {
		if line = bytes.TrimSpace(line); len(line) > 0 {
			raw = append(raw, string(line))
			wrapped = append(wrapped, `{"type":"`+codexRolloutEvent+`","line":`+string(line)+`}`)
		}
	}
	return raw, wrapped
}

// EVERY CODEX GAP IS MARKED: rollout lines that do not read, a completed turn
// with none appended, and response lines past what the read keeps, cut where a
// turn was still read and unknown where none was. A rollout read whole has none.
//
// Mutation: drop a case of codexEvents.spendGap, or stop counting a response
// the bound drops, and a row here goes red.
func TestEveryCodexSpendGapIsMarked(t *testing.T) {
	t.Parallel()
	raw, rollout := codexRolloutLines(t)
	completed := `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`
	whole := strings.Join(append(append([]string{}, rollout...), completed), "\n")
	if got, why := gapOf(&codexEvents{}, whole); got != "" {
		t.Fatalf("a rollout read whole has a gap %q (%q)", got, why)
	}
	if got, _ := gapOf(&codexEvents{}, completed); got != types.SpendUnknown {
		t.Errorf("a completed turn with no rollout line has gap %q, want unknown", got)
	}
	// PAST THE BOUND: every response line dropped, or the last one alone.
	if got, _ := gapOf(&codexEvents{readBound: 64}, whole); got != types.SpendUnknown {
		t.Errorf("a rollout whose every response the bound dropped has gap %q, want unknown", got)
	}
	last, responses := -1, 0
	for i, line := range raw {
		if codexResponseLine([]byte(line)) {
			last, responses = i, responses+1
		}
	}
	if responses < 2 {
		t.Fatal("the fixture holds fewer than two response lines")
	}
	kept := 0 // the bound counts each kept line and its newline
	for _, line := range raw[:last] {
		kept += len(line) + 1
	}
	cut := &codexEvents{readBound: kept}
	if got, _ := gapOf(cut, whole); got != types.SpendCut {
		t.Errorf("a rollout whose last response the bound dropped has gap %q, want cut", got)
	}
	// A LINE THAT DOES NOT READ fails the rollout's read.
	long := `{"type":"` + codexRolloutEvent + `","line":{"type":"event_msg","pad":"` +
		strings.Repeat("a", codexRolloutLineMaxBytes) + `"}}`
	unread := &codexEvents{readBound: 2 * codexRolloutLineMaxBytes}
	if got, _ := gapOf(unread, strings.Join(append(append([]string{}, rollout...), long, completed), "\n")); got !=
		types.SpendUnknown {
		t.Errorf("a rollout with a line past the line bound has gap %q, want unknown", got)
	}
}

// AN OPENCODE RUN WITHOUT ITS SESSION'S REPORTS IS UNKNOWN: one that made a
// request and has no report after it, and one that continued a session whose
// report before it did not read, which is charged nothing rather than the
// session's lifetime. A run with its reports, or none to read, has no gap.
//
// Mutation: charge the report after when the one before is unread, or drop a
// case of openCodeEvents.spendGap, and a check here goes red.
func TestAnOpenCodeRunWithoutItsSessionsReportsIsUnknown(t *testing.T) {
	t.Parallel()
	step := `{"type":"step_start","part":{"messageID":"msg_1"}}`
	text := `{"type":"text","part":{"text":"done"}}`
	report := `{"type":"crewlet.usage","report":{"data":{"id":"ses_abc","cost":0.70,` +
		`"tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":300,"write":7}}}}}`
	before := `{"type":"` + openCodeUsageBeforeUnread + `"}`
	res := decodeAll(&openCodeEvents{}, []byte(strings.Join([]string{step, text}, "\n")))
	if res.SpendGap != types.SpendUnknown || res.SpendGapWhy == "" {
		t.Errorf("a run with no report after it has gap %q (%q), want unknown", res.SpendGap, res.SpendGapWhy)
	}
	res = decodeAll(&openCodeEvents{}, []byte(strings.Join([]string{before, step, text, report}, "\n")))
	if res.SpendGap != types.SpendUnknown || res.InputTokens+res.OutputTokens != 0 || res.CostUSD != 0 {
		t.Errorf("a continued run with no report before it is charged %d+%d ($%v), gap %q; want nothing, unknown",
			res.InputTokens, res.OutputTokens, res.CostUSD, res.SpendGap)
	}
	if res.SessionID != "ses_abc" {
		t.Errorf("the run's session is %q, want the report's ses_abc", res.SessionID)
	}
	for _, whole := range [][]string{{step, text, report}, {text}} {
		if res := decodeAll(&openCodeEvents{}, []byte(strings.Join(whole, "\n"))); res.SpendGap != "" {
			t.Errorf("a run read whole has gap %q (%q)", res.SpendGap, res.SpendGapWhy)
		}
	}
}

// A GEMINI CLI RUN CHARGED ITS CHAT FILE'S SUMS IS CUT: with no result totals
// read, the sums leave out Gemini CLI's own requests the result would have
// counted. A run charged its result has no gap.
//
// Mutation: answer no gap where the result's totals are missing, and this goes red.
func TestAGeminiRunChargedItsChatSumsIsCut(t *testing.T) {
	t.Parallel()
	sums := &geminiEvents{usage: &geminiTokens{Input: 100, Output: 20}}
	if got, why := sums.spendGap(); got != types.SpendCut || why == "" {
		t.Errorf("a run charged its chat sums has gap %q (%q), want cut", got, why)
	}
	whole := &geminiEvents{usage: &geminiTokens{Input: 100, Output: 20},
		stats: &geminiStats{Input: 100, Output: 20, Total: 130}}
	if got, _ := whole.spendGap(); got != "" {
		t.Errorf("a run charged its result totals has gap %q", got)
	}
}

// A STREAM THAT HAD NOT ENDED, AND A SILENT ZERO, ARE NEVER WHOLE: a stream
// still being written is cut where it stated some spend and unknown where it
// stated none, unless its decoder found a gap of its own; a run of a harness
// that stated no spend, whose stream shows requests, charged nothing, is
// unknown. A run that stated its spend, or made no request, is left as it is.
//
// Mutation: drop decodedStream.unended's cut, or silentZero's request check,
// and a check here goes red.
func TestAnUnendedStreamAndASilentZeroAreNeverWhole(t *testing.T) {
	t.Parallel()
	if got := (decodedStream{}).unended(); got.gap != types.SpendUnknown || got.gapWhy == "" {
		t.Errorf("an unended stream that stated nothing has gap %q (%q), want unknown", got.gap, got.gapWhy)
	}
	if got := (decodedStream{spent: &runSpend{input: 10}}).unended(); got.gap != types.SpendCut {
		t.Errorf("an unended stream that stated some spend has gap %q, want cut", got.gap)
	}
	if got := (decodedStream{gap: types.SpendUnknown, gapWhy: "own"}).unended(); got.gapWhy != "own" {
		t.Errorf("an unended stream replaced its decoder's gap with %q", got.gapWhy)
	}
	if got := silentZero(sandbox.Result{}, nil, 3); got.SpendGap != types.SpendUnknown || got.SpendGapWhy == "" {
		t.Errorf("a silent zero has gap %q (%q), want unknown", got.SpendGap, got.SpendGapWhy)
	}
	for _, c := range []struct {
		name     string
		result   sandbox.Result
		spent    *runSpend
		requests int
	}{
		{"stated nothing spent", sandbox.Result{}, &runSpend{}, 3},
		{"no request", sandbox.Result{}, nil, 0},
		{"charged its result", sandbox.Result{InputTokens: 10}, nil, 3},
	} {
		if got := silentZero(c.result, c.spent, c.requests); got.SpendGap != "" {
			t.Errorf("%s: gap %q, want none", c.name, got.SpendGap)
		}
	}
}

// A RUN CHARGED OFF ITS REQUEST RECORD IS MARKED WHERE THE RECORD FALLS SHORT
// (Qwen Code's chat file): none found or one behind the stream leaves the
// stream's figure, cut, or unknown where that is nothing; a record with a line
// or tokens it could not read is cut; one charged whole clears the stream's
// own gap, its figure replacing the stream's.
//
// Mutation: drop a case of mark, or keep the stream's gap under a whole
// record, and a row here goes red.
func TestARecordChargedRunIsMarkedWhereItsRecordFallsShort(t *testing.T) {
	t.Parallel()
	some := &runSpend{input: 100, output: 10}
	for _, c := range []struct {
		name      string
		streamed  *runSpend
		requests  int
		record    *recordSpend
		streamGap types.SpendGap
		want      types.SpendGap
		why       types.SpendGapWhy
	}{
		{"no record, the stream stated some", some, 3, &recordSpend{}, "", types.SpendCut,
			types.SpendWhyRecordMissing},
		{"no record, the stream stated nothing", nil, 3, &recordSpend{}, "", types.SpendUnknown,
			types.SpendWhyRecordMissing},
		{"a record behind its stream", some, 3, &recordSpend{spend: *some, requests: 2}, "", types.SpendCut,
			types.SpendWhyRecordBehind},
		{"a record behind a stream that stated nothing", nil, 3, &recordSpend{spend: *some, requests: 2}, "",
			types.SpendUnknown, types.SpendWhyRecordBehind},
		{"a record with a line unread", nil, 2, &recordSpend{spend: *some, requests: 3, unread: 1}, "",
			types.SpendCut, types.SpendWhyRecordUnread},
		{"a record with tokens unread", nil, 2, &recordSpend{spend: *some, requests: 3, uncharged: 1}, "",
			types.SpendCut, types.SpendWhyRecordUnread},
		{"a whole record over an unended stream", some, 2, &recordSpend{spend: *some, requests: 3},
			types.SpendCut, "", ""},
		{"no record behind an unknown stream", nil, 3, &recordSpend{}, types.SpendUnknown, types.SpendUnknown,
			types.SpendWhyStreamUnended},
	} {
		spent, charge := chargedSpend(c.streamed, c.requests, c.record)
		streamWhy := types.SpendGapWhy("")
		if c.streamGap != "" {
			streamWhy = types.SpendWhyStreamUnended
		}
		got, why := charge.mark(spent, c.streamGap, streamWhy)
		if got != c.want || why != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, got, why, c.want, c.why)
		}
	}
}
