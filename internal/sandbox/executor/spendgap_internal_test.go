package executor

import (
	"bytes"
	"encoding/json"
	"slices"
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
// cut, since it is charged its result's main-thread usage alone. One whose
// script marked its memory selector ([claudeMemoryEvent]) is short of that
// request, which neither its result nor its saved totals count, after its
// result or stopped before it. A whole run, old release or new, has none.
//
// Mutation: drop a case of claudeEvents.spendGap, count a line with no parent
// key as a sub-agent's, or read the selector's mark only where a result was
// read, and a row here goes red.
func TestEveryClaudeCodeSpendGapIsMarked(t *testing.T) {
	t.Parallel()
	selected := `{"type":"` + claudeMemoryEvent + `"}`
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
		{"the selector ran", []string{claudeAssistant("msg_1", "null"), result + perRun + `}`, selected},
			types.SpendCut},
		{"the selector ran in a run stopped before its result", []string{claudeAssistant("msg_1", "null"),
			`{"type":"` + claudeTotalsEvent + `","before":null,"after":{"modelUsage":{"claude-test":` +
				`{"inputTokens":10,"outputTokens":2}},"totalCostUSD":0.1}}`, selected}, types.SpendCut},
		{"the selector ran in a run that spent nothing", []string{
			result + `,"model_usage_since_last_result":{}}`, selected}, types.SpendUnknown},
	} {
		got, why := gapOf(&claudeEvents{}, strings.Join(c.lines, "\n"))
		if got != c.want || (got != "") != why.Valid() {
			t.Errorf("%s: the gap is %q (%q), want %q with a reason of the set where there is one", c.name, got,
				why, c.want)
		}
		if strings.HasPrefix(c.name, "the selector") && why != types.SpendWhyMemoryUncounted {
			t.Errorf("%s: the gap says %q, want %q", c.name, why, types.SpendWhyMemoryUncounted)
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
// with none appended, and response lines past what the read keeps or a usage
// line torn mid-write (a sub-agent's thread's as its parent's), cut where a turn
// was still read and unknown where none was. A rollout read whole, or one whose
// torn line holds no usage, has none.
//
// Mutation: drop a case of codexEvents.spendGap, stop counting a response the
// bound drops, or count a torn line of another kind as usage, and a row here
// goes red.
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
	// A TORN LINE: half of one, as grep hands on a thread's last line.
	torn := func(kind string) string {
		for _, line := range raw {
			if strings.Contains(line, `"type":"`+kind+`"`) {
				return `{"type":"` + codexRolloutEvent + `","line":` + line[:len(line)/2]
			}
		}
		t.Fatalf("the fixture holds no %s line", kind)
		return ""
	}
	usage, context, count := torn("token_usage_record"), torn("turn_context"), torn("token_count")
	for _, c := range []struct {
		name  string
		lines []string
		want  types.SpendGap
	}{
		{"a usage line after the turns read", append(append([]string{}, rollout...), usage, completed), types.SpendCut},
		{"a usage line alone", []string{usage}, types.SpendUnknown},
		{"a turn's context", append(append([]string{}, rollout...), context, completed), ""},
		{"a token count", append(append([]string{}, rollout...), count, completed), ""},
	} {
		got, why := gapOf(&codexEvents{}, strings.Join(c.lines, "\n"))
		if got != c.want || (c.want != "") != (why == types.SpendWhyRolloutLineTorn) {
			t.Errorf("%s, torn: gap %q (%q), want %q", c.name, got, why, c.want)
		}
	}
}

// AN OPENCODE RUN WITHOUT ITS SESSION'S REPORTS IS UNKNOWN: one that made a
// request and has no report after it, and one that continued a session whose
// report before it did not read, which is charged nothing rather than the
// session's lifetime. A run with its reports, or none to read, has no gap. What
// worked beside the run is charged in each, its own then cut, and in one that never began;
// AND WHAT THAT WROTE IS SAID APART, as no answer of the run's model.
//
// Mutation: charge the report after when the one before is unread, drop a
// case of openCodeEvents.spendGap, charge what worked beside a run with its
// report alone, or say none of it apart, or the run's own with it, and a check here goes red.
func TestAnOpenCodeRunWithoutItsSessionsReportsIsUnknown(t *testing.T) {
	t.Parallel()
	step := `{"type":"step_start","part":{"messageID":"msg_1"}}`
	text := `{"type":"text","part":{"text":"done"}}`
	report := `{"type":"crewlet.usage","session":"ses_abc","sessions":{"data":[{"id":"ses_abc","cost":0.70,` +
		`"tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":300,"write":7}}}]}}`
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
	const beside = `{"type":"crewlet.spent","spent":{"id":"ses_own","cost":0.25,"tokens":{"input":3,"output":2},"beside":true}}`
	for name, c := range map[string]struct {
		lines []string
		gap   types.SpendGap
	}{
		"no report after it":     {[]string{step, text, beside}, types.SpendCut},
		"none before it":         {[]string{before, step, text, report, beside}, types.SpendCut},
		"neither":                {[]string{beside, before, step}, types.SpendCut},
		"its session not listed": {[]string{step, strings.Replace(report, `"session":"ses_abc"`, `"session":"ses_gone"`, 1), beside}, types.SpendCut},
		"one that never began":   {[]string{beside}, ""},
		"one that printed text":  {[]string{"done", beside}, ""},
	} {
		res := decodeAll(&openCodeEvents{}, []byte(strings.Join(c.lines, "\n")))
		if res.InputTokens != 3 || res.OutputTokens != 2 || res.CostUSD != 0.25 || res.SpendGap != c.gap {
			t.Errorf("%s: charged %d+%d ($%v), gap %q; want the 3+2 ($0.25) of what worked beside it, gap %q", name,
				res.InputTokens, res.OutputTokens, res.CostUSD, res.SpendGap, c.gap)
		}
		if never := len(c.lines) == 1; never != (res.Error == "the harness produced no output") {
			t.Errorf("%s: its error is %q", name, res.Error)
		}
		if res.OutputBeside != 2 {
			t.Errorf("%s: %d tokens of its output are said to be another's, want the 2", name, res.OutputBeside)
		}
	}
	own := strings.NewReplacer(`,"beside":true`, "", "ses_own", "ses_abc").Replace(beside)
	if res := decodeAll(&openCodeEvents{}, []byte(strings.Join([]string{step, own, beside}, "\n"))); res.OutputTokens != 4 || res.OutputBeside != 2 {
		t.Errorf("a run that wrote 2 tokens beside another's 2 is charged %d, %d of them another's", res.OutputTokens, res.OutputBeside)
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
// (Qwen Code's chat file), each case under its own reason: one changed while
// read, none found or one behind the stream leaves the stream's figure, cut,
// or unknown where that is nothing; a record with a line or tokens it could
// not read is cut; one charged whole clears the stream's own gap, but a cut
// sub-agent's, whose request in flight no record holds.
//
// Mutation: drop a case of mark, swap two cases' reasons, or keep the
// stream's gap under a whole record, and a row here goes red.
func TestARecordChargedRunIsMarkedWhereItsRecordFallsShort(t *testing.T) {
	t.Parallel()
	some := &runSpend{input: 100, output: 10}
	for _, c := range []struct {
		name      string
		streamed  *runSpend
		requests  int
		record    *recordSpend
		unread    sandbox.WithheldReason
		streamGap types.SpendGap
		want      types.SpendGap
		why       types.SpendGapWhy
	}{
		{"no record, the stream stated some", some, 3, &recordSpend{}, "", "", types.SpendCut,
			types.SpendWhyRecordMissing},
		{"no record, the stream stated nothing", nil, 3, &recordSpend{}, "", "", types.SpendUnknown,
			types.SpendWhyRecordMissing},
		{"a record changed while read", some, 3, &recordSpend{}, sandbox.WithheldChanged, "", types.SpendCut,
			types.SpendWhyRecordChanged},
		{"a record changed under a stream that stated nothing", nil, 3, &recordSpend{}, sandbox.WithheldChanged, "",
			types.SpendUnknown, types.SpendWhyRecordChanged},
		{"a record its box refused", some, 3, &recordSpend{}, sandbox.WithheldNotRegular, "", types.SpendCut,
			types.SpendWhyRecordRefused},
		{"a record its box refused under a stream that showed nothing", nil, 0, &recordSpend{},
			sandbox.WithheldUnreachable, "", types.SpendUnknown, types.SpendWhyRecordRefused},
		{"a record behind its stream", some, 3, &recordSpend{spend: *some, requests: 2}, "", "",
			types.SpendCut, types.SpendWhyRecordBehind},
		{"a record behind a stream that stated nothing", nil, 3, &recordSpend{spend: *some, requests: 2}, "",
			"", types.SpendUnknown, types.SpendWhyRecordBehind},
		{"a record with a line unread", nil, 2, &recordSpend{spend: *some, requests: 3, unread: 1}, "", "",
			types.SpendCut, types.SpendWhyRecordLineUnread},
		{"a record with tokens unread", nil, 2, &recordSpend{spend: *some, requests: 3, uncharged: 1}, "",
			"", types.SpendCut, types.SpendWhyRecordTokensUnread},
		{"a record whose read tokens are none", nil, 2, &recordSpend{requests: 3, uncharged: 3}, "", "",
			types.SpendUnknown, types.SpendWhyRecordTokensUnread},
		{"a whole record over an unended stream", some, 2, &recordSpend{spend: *some, requests: 3}, "",
			types.SpendCut, "", ""},
		{"no record behind an unknown stream", nil, 3, &recordSpend{}, "", types.SpendUnknown,
			types.SpendUnknown, types.SpendWhyStreamUnended},
	} {
		spent, charge := chargedSpend(c.streamed, c.requests, c.record)
		streamWhy := types.SpendGapWhy("")
		if c.streamGap != "" {
			streamWhy = types.SpendWhyStreamUnended
		}
		got, why := charge.mark(spent, c.unread, c.streamGap, streamWhy)
		if got != c.want || why != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, got, why, c.want, c.why)
		}
	}
}

// spendGapRow is what a runner's spend read can miss: the reasons its own
// decoder or request record names ([spendGapper], [spendGap.mark]), or None,
// why it can miss nothing the shared marks do not ([sharedSpendGaps]).
type spendGapRow struct {
	Cases  []types.SpendGapWhy
	Record bool
	None   string
}

// sharedSpendGaps are the reasons every runner's collection names, whatever
// its harness: a stream changed or still being written, requests made with no
// spend stated, a box lost or stopped before it was read, a script ended before
// it read its run's records, a request its harness lost and sent again, left
// unanswered (a sub-agent cut as it asked), or dropped the reply of, or a side one
// it gave up, a harness's release whose lost requests this build does not read,
// and a job killed before its script closed its records.
var sharedSpendGaps = []types.SpendGapWhy{types.SpendWhyStreamChanged, types.SpendWhyStreamRefused,
	types.SpendWhyStreamUnended, types.SpendWhyNothingStated, types.SpendWhyBoxLost, types.SpendWhyStopUnread,
	types.SpendWhyRecordUnreached, types.SpendWhyRequestLost, types.SpendWhyInterrupted, types.SpendWhySubagentCut,
	types.SpendWhyReplyDropped, types.SpendWhySideUnanswered, types.SpendWhyLostUnread, types.SpendWhyJobKilled}

var usageLines = []types.SpendGapWhy{types.SpendWhyUsageLineUnread}

// compactions are the reasons of a runner charging its compactions' usage
// beside its usage lines, whose read can miss either.
var compactions = []types.SpendGapWhy{types.SpendWhyUsageLineUnread, types.SpendWhyCompactionUnread}

// spendGapRows is every registered runner's row.
var spendGapRows = map[string]spendGapRow{
	ClaudeCodeName: {Cases: []types.SpendGapWhy{types.SpendWhyNoResult, types.SpendWhyModelUsageUnread,
		types.SpendWhySubagentsUnsaid, types.SpendWhyMemoryUncounted}},
	CodexName: {Cases: []types.SpendGapWhy{types.SpendWhyRolloutUnread, types.SpendWhyRolloutLineTorn,
		types.SpendWhyNoResponse, types.SpendWhyResponsesUnread, types.SpendWhyDeliveryFailed,
		types.SpendWhyNoteTurnFailed, types.SpendWhyMemoryUncounted}},
	QwenCodeName: {Record: true, Cases: []types.SpendGapWhy{types.SpendWhyRecordMissing,
		types.SpendWhyRecordBehind, types.SpendWhyRecordChanged, types.SpendWhyRecordRefused,
		types.SpendWhyRecordLineUnread, types.SpendWhyRecordTokensUnread, types.SpendWhyUsageTotalUnread,
		types.SpendWhyUsageLineMissing, types.SpendWhyRecallLogMissing}},
	OpenCodeName: {Cases: []types.SpendGapWhy{types.SpendWhyReportBefore, types.SpendWhyReportsMissing,
		types.SpendWhyReportAfter, types.SpendWhySessionUnlisted, types.SpendWhySessionsPastList}},
	CopilotName: {Cases: compactions},
	GrokName: {Cases: []types.SpendGapWhy{types.SpendWhyUsageLineUnread, types.SpendWhyMemoryUncounted,
		types.SpendWhyRequestLogsUnread, types.SpendWhyRequestLogPartial}},
	MuseName: {Cases: append(slices.Clone(compactions), types.SpendWhySubagentCut)},
	KimiName: {Cases: usageLines},
	// Hermes's plugin records each auxiliary call that states usage: one that
	// states none is neither charged nor counted, and the run is not marked.
	HermesName: {Cases: append(slices.Clone(usageLines), types.SpendWhySummaryUnstated)},
	PiName:     {Cases: usageLines},
	AntigravityCLIName: {Cases: []types.SpendGapWhy{types.SpendWhyStreamMissing, types.SpendWhyUsageLineUnread,
		types.SpendWhyEndedUnsaid, types.SpendWhySearchUncounted}},
}

// EVERY REGISTERED RUNNER DECLARES WHAT ITS SPEND READ CAN MISS: the reasons
// its decoder names, which it then states ([spendGapper]), or its request
// record's, which its collection charges off ([countedBeside]), or none and
// why. Every reason a build writes is a runner's or one every runner shares,
// so a new runner cannot land with its gaps unmarked, nor a reason unused.
//
// Mutation: register a runner with no row, drop a decoder's spendGap, or add
// a reason no row names, and this goes red.
func TestEveryRegisteredRunnerDeclaresWhatItsSpendReadCanMiss(t *testing.T) {
	t.Parallel()
	named := map[types.SpendGapWhy]bool{}
	for _, why := range sharedSpendGaps {
		named[why] = true
	}
	seen := map[string]bool{}
	for _, h := range Registered() {
		name := h.Name()
		seen[name] = true
		row, ok := spendGapRows[name]
		_, gapper := h.Events().(spendGapper)
		switch {
		case !ok:
			t.Errorf("%s declares nothing of what its spend read can miss: add its row to spendGapRows, "+
				"its cases or none and why", name)
			continue
		case (len(row.Cases) == 0) == (row.None == ""):
			t.Errorf("%s's row names %d cases and none %q: want cases or none, one of them", name,
				len(row.Cases), row.None)
		case row.None != "" && !strings.Contains(row.None, "because"):
			t.Errorf("%s's row says none without saying why: %q", name, row.None)
		case row.None != "" && (gapper || countedBeside(h)):
			t.Errorf("%s's row says none, and its decoder or request record states gaps", name)
		case row.Record && !countedBeside(h):
			t.Errorf("%s's row names its request record's cases, and its runner charges off no record", name)
		case len(row.Cases) > 0 && !row.Record && !gapper:
			t.Errorf("%s's row names %v, and its decoder states no gap ([spendGapper])", name, row.Cases)
		}
		for _, why := range row.Cases {
			if !why.Valid() {
				t.Errorf("%s's row names %q, no reason of types.SpendGapWhys", name, why)
			}
			named[why] = true
		}
	}
	for name := range spendGapRows {
		if !seen[name] {
			t.Errorf("spendGapRows has a row for %s, no registered runner", name)
		}
	}
	for _, why := range types.SpendGapWhys {
		if !named[why] {
			t.Errorf("no runner's row and no shared mark names %q: a reason no build writes", why)
		}
	}
}

// A USAGE LINE PAST THE READ BOUND LEAVES ITS TOKENS UNREAD, so each runner
// that reads its spend off usage lines of its own stream marks the run: unknown
// where nothing else stated spend, while a skipped line that holds no usage
// marks nothing.
//
// Mutation: drop any runner's skip of its usage line, or mark one of the other
// lines, and a row here goes red.
func TestASkippedUsageLineMarksItsRun(t *testing.T) {
	t.Parallel()
	long := func(head, tail string) LongLine {
		return LongLine{Size: 1 << 22, Bound: 1 << 20, Head: []byte(head), Tail: []byte(tail)}
	}
	for _, c := range []struct {
		name string
		dec  interface {
			Decoder
			spendGapper
		}
		usage LongLine
		other LongLine
	}{
		{"Copilot", &copilotEvents{marked: true}, long(`{"type":"session.usage_record","data":{`, `}}`),
			long(`{"type":"assistant.message","data":{`, `}}`)},
		{"Kimi", &kimiEvents{marked: true}, long(`{"type":"usage.record","usage":{`, `}}`),
			long(`{"type":"content","text":"`, `"}`)},
		{"Hermes", &hermesEvents{}, long(`{"type":"`+hermesRequestEvent+`","usage":{`, `}}`),
			long(`{"type":"message","text":"`, `"}`)},
		{"Muse", &museEvents{}, long(`{"payload_type":"run.usage","payload":{`, `}}`),
			long(`{"payload_type":"tool.result","payload":{`, `}}`)},
		{"Muse's subagent", &museEvents{marked: true},
			long(`{"payload_type":"runtime.session","payload":{"event":{"kind":"model_completed"`, `}}}`),
			long(`{"payload_type":"runtime.session","payload":{"event":{"kind":"tool"`, `}}}`)},
		{"Pi", &piEvents{}, long(`{"type":"message_end","message":{"role":"assistant"`, `"stopReason":"stop"}}`),
			long(`{"type":"message_end","message":{"role":"user"`, `}}`)},
		{"Pi's compaction", &piEvents{}, long(`{"type":"compaction_end","result":{`, `}}`),
			long(`{"type":"tool_execution_end","result":{`, `}}`)},
		{"Pi's tool result", &piEvents{}, long(`{"type":"message_end","message":{"role":"toolResult"`,
			`"}],"usage":{"input":9,"output":1},"isError":false}}`),
			long(`{"type":"message_end","message":{"role":"toolResult"`,
				`\"usage\":{\"input\":9}"}],"isError":false}}`)},
		{"Antigravity CLI", &agyEvents{sawEvent: true, results: 1},
			long(`{"event":"step_update","step_update":{"step_type":"checkpoint"`, `"state":"DONE"}}`),
			long(`{"event":"step_update","step_update":{"step_type":"tool"`, `"state":"DONE"}}`)},
	} {
		c.dec.Skipped(c.other)
		if got, why := c.dec.spendGap(); got != "" {
			t.Errorf("%s: a skipped line holding no usage marks %q (%q)", c.name, got, why)
		}
		c.dec.Skipped(c.usage)
		if got, why := c.dec.spendGap(); got != types.SpendUnknown || why != types.SpendWhyUsageLineUnread {
			t.Errorf("%s: a skipped usage line marks %q (%q), want unknown (%q)", c.name, got, why,
				types.SpendWhyUsageLineUnread)
		}
	}
	if got, _ := (usageSkips{skipped: true}).gap(runSpend{input: 1}); got != types.SpendCut {
		t.Errorf("a skipped usage line beside stated spend marks %q, want cut", got)
	}
}

// AN ANTIGRAVITY CLI RUN'S SPEND IS MARKED WHERE ITS STREAM FALLS SHORT: unknown with
// no event at all; cut, or unknown where nothing was stated, with no result, as a run
// killed inside a response or a checkpoint; and cut by a web search's own request, unless a
// hook or the API refused it or the agent has no such tool (each error as 1.5.30 and 1.6.4
// write it), where nothing else falls short. One interrupted states all its stream shows,
// its records saying whether a request was out. A skipped checkpoint whose tail shows its
// usage is charged, never a step.
//
// Mutation: drop a case of agyEvents.spendGap, stop charging a skipped checkpoint, count
// one as a step, mark a run whose search was refused or one interrupted at rest, or take
// another tool for a search, and a row here goes red.
func TestEveryAntigravitySpendGapIsMarked(t *testing.T) {
	t.Parallel()
	response := `{"event":"step_update","step_update":{"step_index":1,"state":"DONE",` +
		`"step_type":"agent_response","text_delta":"hi","usage":{"input_tokens":10,"output_tokens":2}}}`
	result := `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"hi"}}`
	interrupted := `{"event":"result","result":{"status":"ERROR","error":"interrupted","finished_reason":"interrupted"}}`
	search := func(state, words string) string {
		failed, _ := json.Marshal(map[string]string{"type": "TOOL_ERROR", "message": words})
		if words == "" {
			failed = []byte("null")
		}
		return `{"event":"step_update","step_update":{"step_index":2,"state":"` + state + `","step_type":"tool",` +
			`"tool_name":"search_web","tool_info":{"name":"search_web","parameters":{"query":"q"},"error":` +
			string(failed) + `}}}`
	}
	for _, c := range []struct {
		name  string
		lines []string
		want  types.SpendGap
		why   types.SpendGapWhy
	}{
		{"a whole run", []string{response, result}, "", ""},
		{"no event", nil, types.SpendUnknown, types.SpendWhyStreamMissing},
		{"no event, a line that is none", []string{"agy: starting"}, types.SpendUnknown,
			types.SpendWhyStreamMissing},
		{"killed after a response", []string{response}, types.SpendCut, types.SpendWhyEndedUnsaid},
		{"killed before any", []string{`{"event":"init","conversation_id":"c1"}`}, types.SpendUnknown,
			types.SpendWhyEndedUnsaid},
		{"interrupted", []string{response, interrupted}, "", ""},
		{"a web search", []string{response, search("ACTIVE", ""), search("DONE", ""), result}, types.SpendCut,
			types.SpendWhySearchUncounted},
		{"a search that lost its connection", []string{response, search("ERROR",
			`GenerateContent failed: Post "https://example.com": EOF`), result}, types.SpendCut, types.SpendWhySearchUncounted},
		{"a search the API refused", []string{response, search("ERROR",
			"GenerateContent failed: Error 429, Message: slow down, Status: INTERNAL, Details: []"), result}, "", ""},
		{"a search a hook refused", []string{response, search("ERROR",
			"tool call denied by pre-tool hook: no"), result}, "", ""},
		{"a search the agent has no tool for", []string{response, search("ERROR",
			`unknown tool: "search_web" — check spelling`), result}, "", ""},
		{"a web search, then interrupted", []string{response, search("DONE", ""), interrupted}, types.SpendCut,
			types.SpendWhySearchUncounted},
		{"a command", []string{response, strings.ReplaceAll(search("DONE", ""), agyWebSearch, agyRunCommand), result}, "", ""},
	} {
		got, why := gapOf(&agyEvents{}, strings.Join(c.lines, "\n"))
		if got != c.want || why != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, got, why, c.want, c.why)
		}
	}
	d := &agyEvents{}
	decodeAll(d, []byte(response))
	d.Skipped(LongLine{Size: 1 << 22, Bound: 1 << 20,
		Head: []byte(`{"event":"step_update","step_update":{"step_type":"checkpoint"`),
		Tail: []byte(`"usage":{"input_tokens":30,"output_tokens":4}}}`)})
	decodeAll(d, []byte(result))
	if got, why := d.spendGap(); got != "" || d.Requests() != 1 || d.spent.InputTokens != 40 {
		t.Errorf("a skipped checkpoint showing its usage marks %q (%q), counts %d steps and charges %d "+
			"input, want none, the response's 1 and 40", got, why, d.Requests(), d.spent.InputTokens)
	}
}

// A WEB SEARCH IS READ OFF THE STREAM BOTH RELEASES WRITE: its run is cut by the request nothing states,
// is charged its own two alone, and is seen to have read the web. Recorded from 1.5.30 and 1.6.4.
//
// Mutations, each red: name the tool otherwise, or leave the web mark out.
func TestARecordedAntigravityWebSearchIsCutAndSeen(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"1.5.30", "1.6.4"} {
		raw := fixtureAt(t, "testdata/agy/"+release+"/search.stream.jsonl")
		res := AntigravityCLI{}.Parse([]byte(raw))
		if !res.Success || res.Text != "W1" || res.Turns != 2 || res.InputTokens != 142022 {
			t.Errorf("%s: success %v, answer %q, %d requests, %d input tokens (%s); want W1 of 2 and 142022", release,
				res.Success, res.Text, res.Turns, res.InputTokens, res.Error)
		}
		if gap, why := gapOf(&agyEvents{}, raw); gap != types.SpendCut || why != types.SpendWhySearchUncounted {
			t.Errorf("%s: the spend is marked %q (%q), want cut by the search", release, gap, why)
		}
		if !slices.ContainsFunc(harnessMemory[AntigravityCLIName].WebMarks, func(mark string) bool {
			return strings.Contains(raw, mark)
		}) {
			t.Errorf("%s: nothing in the stream marks a run that searched the web", release)
		}
	}
}
