package executor

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// qwenUsageFixture is two runs' usage lines a box's home kept, measured on
// 0.28.4 against a stand-in answering each request 10 tokens in and 5 out:
// the first run made 5 requests, its chat file 5 api_response lines; the
// second, with memories to recall, 3 (recall, the turn, extraction), its
// chat file 2, no line for the recall selector.
func qwenUsageFixture(t *testing.T) (first, second string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/qwen/0.28.4/usage/usage_record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	if len(lines) != 3 || lines[2] != "" {
		t.Fatalf("the fixture holds %d lines, want 2", len(lines)-1)
	}
	return lines[0], lines[1]
}

// qwenUsageBox is a box whose home kept earlier lines of the usage file, the
// launch having recorded before as its size, and holds lines past it.
func qwenUsageBox(t *testing.T, before string, file string) *sandbox.FakeSandbox {
	t.Helper()
	box := sandbox.NewFakeSandbox("qwen-usage")
	paths := PathsFor(box)
	box.Put(paths.QwenUsageBefore(), before+"\n")
	box.Put(paths.QwenUsageRecord(), file)
	return box
}

// The second run's chat file charged 2 requests, 20 tokens in and 10 out.
var qwenSecondRunChat = runSpend{input: 20, output: 10}

func TestARunWithRecallIsChargedItsUsageLineAndNoEarlierRunsInAKeptHome(t *testing.T) {
	first, second := qwenUsageFixture(t)
	box := qwenUsageBox(t, strconv.Itoa(len(first)), first+second)
	total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &recordSpend{})
	if err != nil {
		t.Fatal(err)
	}
	chat := qwenSecondRunChat
	spent, requests, why := chargedTotal(&chat, 2, total)
	if why != "" {
		t.Fatalf("the run's usage line was refused: %s", why)
	}
	// Its own line's 3 requests and 30/15 tokens: the recall the chat file
	// has no line for charged, the first run's 5 requests and 50/25 never.
	if requests != 3 || spent.input != 30 || spent.output != 15 || spent.cacheRead != 0 {
		t.Fatalf("charged %d requests, %+v; want 3 requests, 30 in, 15 out", requests, *spent)
	}
}

// A FRESH QWEN SESSION'S USAGE LINE IS CHARGED WHATEVER NOTES ITS RUN KEPT:
// the record of the run's start lists, past its first line, each note a hook
// kept ([qwenRunFrom]), so only that line says whether the session was the
// run's own, and one an earlier run left is charged no line.
//
// Mutation: read the record past its first line: red.
func TestAFreshQwenSessionsUsageLineIsChargedWhateverNotesItsRunKept(t *testing.T) {
	_, second := qwenUsageFixture(t)
	for _, c := range []struct {
		name, start string
		fresh       bool
	}{
		{"no note kept", "s 0\n", true},
		{"a note kept", "s 0\nkept qwen_1\n", true},
		{"an earlier run's lines", "s 3\nkept qwen_1\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			box := qwenUsageBox(t, "0", second)
			box.Put(PathsFor(box).QwenRunStart(), c.start)
			total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), nil)
			if err != nil {
				t.Fatal(err)
			}
			if (total.why == "") != c.fresh {
				t.Errorf("the usage line is refused for %q; want it charged %v", total.why, c.fresh)
			}
		})
	}
}

// A USAGE LINE THAT SAYS IT IS THE RUN'S ALONE IS CHARGED WHOLE, nothing of the
// session's earlier runs taken off it (0.31.0's), and a run of several lines is
// its own only where every one says so. A line that does not say may count them
// (0.28.4's), so theirs are taken off, or it is charged nothing where they are not
// known.
//
// Mutation: take the earlier runs' off a line that is the run's, take them off
// none, or read one line of two as the word of both, and a row goes red.
func TestAUsageLineOfTheRunsOwnIsChargedWhole(t *testing.T) {
	t.Parallel()
	_, line := qwenUsageFixture(t) // 3 requests, 30 in, 15 out
	own := strings.Replace(line, `{"version":1,`, `{"version":1,"runScoped":true,`, 1)
	if own == line {
		t.Fatal("the fixture's line does not start as one of Qwen Code's")
	}
	earlier := recordSpend{spend: runSpend{input: 10, output: 5}, requests: 1}
	for name, c := range map[string]struct {
		lines             string
		earlier           *recordSpend
		requests, in, out int
	}{
		"its own":                          {own, &earlier, 3, 30, 15},
		"its own, the session's unread":    {own, nil, 3, 30, 15},
		"two of its own":                   {own + own, &earlier, 6, 60, 30},
		"one that does not say":            {line, &earlier, 2, 20, 10},
		"one of its own, one not saying":   {own + line, &earlier, 5, 50, 25},
		"not saying, the session's unread": {line, nil, 0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := qwenUsageBox(t, "0", c.lines)
			box.Put(PathsFor(box).QwenRunStart(), "s 7\n")
			total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), c.earlier)
			if err != nil {
				t.Fatal(err)
			}
			if got := total.spend; total.requests != c.requests || got.input != c.in || got.output != c.out || (total.why == "") != (c.requests > 0) {
				t.Errorf("the run's total is %d requests, %d in, %d out (%q); want %d, %d, %d", total.requests, got.input, got.output,
					total.why, c.requests, c.in, c.out)
			}
		})
	}
}

// A REQUEST THAT WAS REFUSED OR LOST IS NO STEP OF ITS RUN'S, though the usage
// line counts it beside the answered ones: 0.31.0's says how many it was, 0.28.4's
// does not, and the run's own record does. Where both do, the line's word holds: it
// counts its memory's own requests too, which the record may not hold. A session's
// earlier runs' come off with their requests, never twice, and a line that says more
// failed than were made does not read.
//
// Mutation: take none off, take the record's off beside the line's own or in its
// place, or leave the earlier runs' among the run's, and a row goes red.
func TestARequestThatFailedIsNoStepOfItsRuns(t *testing.T) {
	t.Parallel()
	line := func(requests, errors string) string {
		return `{"models":{"m":{"requests":` + requests + `,"inputTokens":30,"outputTokens":15,"cachedTokens":0` + errors + `}}}` + "\n"
	}
	for name, c := range map[string]struct {
		line            string
		earlier, record recordSpend
		want            int
	}{
		"the line says":                  {line("5", `,"errors":1`), recordSpend{}, recordSpend{requests: 4, failed: 1}, 4},
		"the line says one more":         {line("5", `,"errors":2`), recordSpend{}, recordSpend{requests: 3, failed: 1}, 3},
		"the record says":                {line("5", ``), recordSpend{}, recordSpend{requests: 4, failed: 1}, 4},
		"none failed":                    {line("5", ``), recordSpend{}, recordSpend{requests: 4}, 5},
		"an earlier run's, the line's":   {line("9", `,"errors":2`), recordSpend{requests: 3, failed: 1}, recordSpend{requests: 4, failed: 1}, 4},
		"an earlier run's, the record's": {line("9", ``), recordSpend{requests: 3, failed: 1}, recordSpend{requests: 4, failed: 1}, 4},
		"more failed than were made":     {line("5", `,"errors":6`), recordSpend{}, recordSpend{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := qwenUsageBox(t, "0", c.line)
			total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &c.earlier)
			if err != nil {
				t.Fatal(err)
			}
			if got := total.answered(&c.record).requests; got != c.want || (total.why == "") != (c.want > 0) {
				t.Errorf("the run took %d steps by its usage line (%q), want %d", got, total.why, c.want)
			}
		})
	}
}

func TestAKilledRunIsChargedItsChatFileAndTheGapIsNamed(t *testing.T) {
	first, _ := qwenUsageFixture(t)
	// A kill -9 writes no line: the file stands at its launch size.
	box := qwenUsageBox(t, strconv.Itoa(len(first)), first)
	total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &recordSpend{})
	if err != nil {
		t.Fatal(err)
	}
	chat := qwenSecondRunChat
	spent, requests, why := chargedTotal(&chat, 2, total)
	// The gap says the harness wrote no line, which an operator reads as a
	// run that did not exit cleanly, not as a file that does not read.
	if !strings.Contains(why, "wrote no usage line") {
		t.Fatalf("a run with no usage line was charged with gap %q; want it named as no line written", why)
	}
	if requests != 2 || *spent != qwenSecondRunChat {
		t.Fatalf("charged %d requests, %+v; want the chat file's 2, %+v", requests, *spent, qwenSecondRunChat)
	}
	// And the run's figure is a lower bound, marked as one, by the line that is
	// missing: it says nothing of the memory's requests.
	chat = qwenSecondRunChat
	if _, _, gap, gapWhy := markTotal(&chat, 2, total, "", ""); gap != types.SpendCut ||
		gapWhy != types.SpendWhyUsageLineMissing {
		t.Fatalf("a run with no usage line was marked %q (%q); want cut, %q", gap, gapWhy,
			types.SpendWhyUsageLineMissing)
	}
}

// AN UNREAD TOTAL MARKS ITS RUN, BUT NEVER OVER AN EARLIER READ'S MARK, AND A
// WHOLE ONE CLEARS NONE: charged off the record alone, the run is cut, or
// unknown where the record charged nothing, for the total unread, a read's
// fault that raises `spend_unread`, never the memory pass a counted row counts;
// a run its chat file already marked keeps that reason; a total read whole
// leaves the mark it found, since the model's shell may have written it.
//
// Mutation: mark a whole total, overwrite an earlier mark, clear a mark on a
// whole total, mark cut over a charge of nothing, call a line never written
// one that does not read, or name it memory uncounted: a row goes red.
func TestAnUnreadTotalMarksItsRunUnlessAnEarlierReadDid(t *testing.T) {
	t.Parallel()
	first, second := qwenUsageFixture(t)
	read := func(file string) usageTotal {
		box := qwenUsageBox(t, strconv.Itoa(len(first)), file)
		total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &recordSpend{})
		if err != nil {
			t.Fatal(err)
		}
		return total
	}
	unwritten, unread, whole := read(first), read(first+"{}\n"), read(first+second)
	for _, c := range []struct {
		name    string
		spent   *runSpend
		total   usageTotal
		gap     types.SpendGap
		why     types.SpendGapWhy
		wantGap types.SpendGap
		wantWhy types.SpendGapWhy
	}{
		{"unread, the record charged some", &runSpend{input: 20, output: 10}, unread, "", "", types.SpendCut,
			types.SpendWhyUsageTotalUnread},
		{"unread, the record charged nothing", nil, unread, "", "", types.SpendUnknown,
			types.SpendWhyUsageTotalUnread},
		{"never written, the record charged some", &runSpend{input: 20, output: 10}, unwritten, "", "",
			types.SpendCut, types.SpendWhyUsageLineMissing},
		{"never written, the record charged nothing", nil, unwritten, "", "", types.SpendUnknown,
			types.SpendWhyUsageLineMissing},
		{"unread over the record's own mark", &runSpend{input: 20}, unread, types.SpendCut,
			types.SpendWhyRecordLineUnread, types.SpendCut, types.SpendWhyRecordLineUnread},
		{"whole", &runSpend{input: 20, output: 10}, whole, "", "", "", ""},
		{"whole over the record's own mark", &runSpend{input: 20}, whole, types.SpendCut,
			types.SpendWhyRecordLineUnread, types.SpendCut, types.SpendWhyRecordLineUnread},
	} {
		if _, _, gap, why := markTotal(c.spent, 2, c.total, c.gap, c.why); gap != c.wantGap || why != c.wantWhy {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, gap, why, c.wantGap, c.wantWhy)
		}
	}
}

func TestAUsageLineTheShellRewroteNeverChargesLessThanTheChatFile(t *testing.T) {
	line := `{"models":{"stub-model":{"requests":3,"inputTokens":1,"outputTokens":1,"cachedTokens":0}}}` + "\n"
	box := qwenUsageBox(t, "0", line)
	total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &recordSpend{})
	if err != nil {
		t.Fatal(err)
	}
	chat := qwenSecondRunChat
	spent, _, why := chargedTotal(&chat, 2, total)
	if why != "" || spent.input != 20 || spent.output != 10 {
		t.Fatalf("charged %+v (%q); want the chat file's 20 in and 10 out at least", *spent, why)
	}
}

func TestAUsageFileThatDoesNotReadWholeLeavesTheChatFilesChargeAndAGap(t *testing.T) {
	first, second := qwenUsageFixture(t)
	n := strconv.Itoa(len(first))
	for name, tc := range map[string]struct{ before, file string }{
		"the run's line cut short":         {n, first + second[:len(second)-10]},
		"a line that is not JSON":          {n, first + "not json\n"},
		"a negative counter":               {n, first + `{"models":{"m":{"requests":-3,"inputTokens":1,"outputTokens":1,"cachedTokens":0}}}` + "\n"},
		"more cached than input":           {n, first + `{"models":{"m":{"requests":3,"inputTokens":1,"outputTokens":1,"cachedTokens":2}}}` + "\n"},
		"no models":                        {n, first + `{"sessionId":"x"}` + "\n"},
		"fewer requests than counted":      {n, first + `{"models":{"m":{"requests":1,"inputTokens":99,"outputTokens":99,"cachedTokens":0}}}` + "\n"},
		"more lines than a run writes":     {"0", strings.Repeat(second, qwenUsageMaxLines+1)},
		"past the bound":                   {"0", second + strings.Repeat(" ", qwenUsageMaxBytes) + "\n"},
		"a file that shrank":               {strconv.Itoa(len(first) + len(second) + 1), first + second},
		"a size the launch refused (link)": {"refused", first + second},
		"no size recorded":                 {"", first + second},
	} {
		t.Run(name, func(t *testing.T) {
			box := qwenUsageBox(t, tc.before, tc.file)
			total, err := QwenCode{}.usageTotal(t.Context(), box, PathsFor(box), &recordSpend{})
			if err != nil {
				t.Fatal(err)
			}
			chat := qwenSecondRunChat
			spent, requests, why := chargedTotal(&chat, 2, total)
			if why == "" || requests != 2 || *spent != qwenSecondRunChat {
				t.Fatalf("charged %d requests, %+v, gap %q; want the chat file's charge and a gap", requests, *spent, why)
			}
		})
	}
}

func TestTheLaunchRecordsTheUsageFilesSizeBeforeQwenCodeStarts(t *testing.T) {
	paths := PathsFor(sandbox.NewFakeSandbox("qwen-usage-launch"))
	script := qwenUsageBefore(paths)
	for _, want := range []string{paths.QwenUsageRecord(), paths.QwenUsageBefore(), "wc -c", "refused", "-L"} {
		if !strings.Contains(script, want) {
			t.Fatalf("the launch's size record does not name %q:\n%s", want, script)
		}
	}
}

// THE EARLIER RUNS' SHARE COMES OFF EVERY FIGURE, the cache's own and a failed
// request whose line is too long to read among them: what is left is the run's.
//
// Mutation: leave the cached tokens on, or count no failed request off a line
// past the bound, and it goes red.
func TestASessionsEarlierRunsComeOffEveryFigureOfItsUsageLine(t *testing.T) {
	t.Parallel()
	chat := &qwenChatCount{}
	chat.Line([]byte(`{"type":"system",` + qwenResponseHead + `,"input_token_count":100,` +
		`"cached_content_token_count":60,"output_token_count":7}}}`))
	chat.Skipped(LongLine{Head: []byte(`{"type":"system",` + qwenErrorHead + `,"error_message":"`)})
	whole := qwenUsageLines([]byte(`{"models":{"m":{"requests":4,"inputTokens":350,"outputTokens":27,`+
		`"cachedTokens":210}}}`+"\n"), recordHomes{inside: true})
	got := whole.past(chat.recordSpend())
	want := usageTotal{requests: 2, spend: runSpend{input: 100, cacheRead: 150, output: 20}}
	if got != want {
		t.Fatalf("the run's own share reads %+v, want %+v", got, want)
	}
}
