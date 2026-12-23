package executor

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The lines the count's cases are built of, as Copilot 1.0.129 writes each, cut
// to what the count reads.
const (
	copilotStartLine    = `{"type":"session.start","data":{"selectedModel":"m","contextTier":null},"id":"s0"}`
	copilotResumeLine   = `{"type":"session.resume","data":{"selectedModel":"m","contextTier":null},"id":"r0"}`
	copilotSystemLine   = `{"type":"system.message","data":{"role":"system","content":"You are the agent."},"id":"y0"}`
	copilotPromptLine   = `{"type":"user.message","data":{"content":"go on"},"id":"p0"}`
	copilotUsageLine    = `{"type":"session.usage_record","data":{"usage":{"interactionType":"conversation-agent","toolTokenCount":7594}},"id":"u0"}`
	copilotShutdownLine = `{"type":"session.shutdown","data":{"systemTokens":4807,"conversationTokens":130},"id":"e0"}`
	copilotCompactLine  = `{"type":"session.compaction_complete","data":{"success":true,"compactionAttemptId":"c0","systemTokens":4807,"conversationTokens":900},"id":"k0"}`
	copilotImageLine    = `{"type":"session.binary_asset","data":{"assetId":"sha256:0a","data":"AAAA"},"id":"i0"}`
)

// copilotCounted is what the take's meter reads an archive holding journal at.
func copilotCounted(t *testing.T, journal string) meterReading {
	t.Helper()
	read, err := Copilot{}.meter(t.Context(), bytes.NewReader(tarGzOf(t, copilotSessionState+"/"+copilotCountSession+
		"/events.jsonl", []byte(journal))), copilotCountSession, "1.0.129", new(passBudget))
	if err != nil {
		t.Fatalf("the meter: %v", err)
	}
	return read
}

// A COPILOT COUNT IS COPILOT'S OWN FIGURE AND ALL THAT CAME AFTER IT: a token a
// byte for every line since, the most any request stated its tools at, and the
// line a resume writes for each call left without a result. NO COUNT where the
// next request may hold what no line states: an image since the figure, a
// compaction that stated none, tools or a system prompt never stated; nor past a
// request cut to fit its provider, until a later run states a figure, since a
// resume brings back what the cut took.
//
// Mutation: leave out a line's bytes, the tools or a call's result; take the
// newest tools, not the most; count a subagent's line; take the figure of a run
// that cut its request; drop a mark, or keep one past the figure that settles it.
func TestACopilotCountIsItsOwnFigureAndAllWrittenSince(t *testing.T) {
	t.Parallel()
	const (
		reply    = `{"type":"assistant.message","data":{"content":"on it","toolRequests":[{"toolCallId":"1"},{"toolCallId":"2"}]},"id":"a0"}`
		result   = `{"type":"tool.execution_complete","data":{"toolCallId":"1","success":true,"result":{"content":"ok"}},"id":"t0"}`
		showing  = `{"type":"tool.execution_complete","data":{"toolCallId":"1","result":{"content":"ok","binaryResultsForLlm":[{"assetId":"sha256:0a"}]}},"id":"t1"}`
		fewer    = `{"type":"session.usage_record","data":{"usage":{"interactionType":"conversation-agent","toolTokenCount":100}},"id":"u1"}`
		aside    = `{"type":"session.usage_record","data":{"usage":{"interactionType":"conversation-subagent","toolTokenCount":9999}},"id":"u2"}`
		figless  = `{"type":"session.compaction_complete","data":{"success":true,"compactionAttemptId":"c1"},"id":"k1"}`
		failed   = `{"type":"session.compaction_complete","data":{"success":false,"compactionAttemptId":"c2"},"id":"k2"}`
		cleared  = `{"type":"session.context_cleared","data":{"messagesCleared":7},"id":"x0"}`
		cut      = `{"type":"session.truncation","data":{"tokenLimit":9000,"tokensRemovedDuringTruncation":100},"id":"n0"}`
		left     = `{"type":"session.shutdown","data":{"systemTokens":4807,"conversationTokens":30},"id":"e1"}`
		switched = `{"type":"session.model_change","data":{"newModel":"vendor/n","contextTier":"long_context"},"id":"w0"}`
		theirs   = `{"type":"assistant.message","agentId":"sub","data":{"content":"mine","toolRequests":[{},{}]},"id":"b0"}`
	)
	const figure, tools = 4807 + 130, 7594
	written := func(lines ...string) int64 { return int64(len(strings.Join(lines, "\n")) + 1) }
	ended := []string{copilotStartLine, copilotSystemLine, copilotPromptLine, copilotUsageLine, copilotShutdownLine}
	after := func(lines ...string) []string { return append(append([]string(nil), ended...), lines...) }
	for _, tc := range []struct {
		name    string
		lines   []string
		tokens  int64
		restart string
		mark    sandbox.CountMark
		anchor  string
	}{
		{name: "a run that ended", lines: ended, tokens: figure + tools},
		{name: "one cut off before it stated any", lines: ended[:4], tokens: written(copilotSystemLine, copilotPromptLine) + tools},
		{name: "a run after it, a call left open", lines: after(copilotPromptLine, reply, result),
			tokens: figure + written(copilotPromptLine, reply, result) + tools + copilotInterruptedBytes},
		{name: "fewer tools in the newest request", lines: after(fewer), tokens: figure + tools},
		{name: "a subagent's own", lines: after(theirs, aside), tokens: figure + tools},
		{name: "a compaction", lines: after(copilotPromptLine, copilotCompactLine), tokens: 4807 + 900 + tools, restart: "c0"},
		{name: "one that failed", lines: after(failed), tokens: figure + written(failed) + tools},
		{name: "a context cleared", lines: after(cleared), tokens: figure + written(cleared) + tools, restart: "x0"},
		{name: "a figure after a compaction of none", lines: after(figless, copilotShutdownLine), tokens: figure + tools, restart: "c1"},
		{name: "an image the figure holds", lines: append([]string{copilotImageLine, showing}, ended...), tokens: figure + tools},
		{name: "another model since", lines: after(switched), tokens: figure + written(switched) + tools,
			anchor: "long_context/vendor/n"},
		{name: "a figure of the run after a cut one", lines: after(cut, left, copilotResumeLine, copilotShutdownLine),
			tokens: figure + tools, restart: "n0"},
		{name: "a compaction of the run after a cut one", lines: after(cut, left, copilotResumeLine, copilotCompactLine),
			tokens: 4807 + 900 + tools, restart: "c0"},

		{name: "a request cut to fit its provider", lines: after(cut), mark: sandbox.CountCleared, restart: "n0"},
		{name: "the figure of the run that cut it", lines: after(cut, left), mark: sandbox.CountCleared, restart: "n0"},
		{name: "a run after it that stated none", lines: after(cut, left, copilotResumeLine, copilotPromptLine),
			mark: sandbox.CountCleared, restart: "n0"},
		{name: "a compaction in the run that cut it", lines: after(cut, copilotCompactLine), mark: sandbox.CountCompacted,
			restart: "c0"},
		{name: "a compaction of no figure", lines: after(figless, copilotPromptLine), mark: sandbox.CountCompacted, restart: "c1"},
		{name: "an image since", lines: after(copilotImageLine), mark: sandbox.CountMedia},
		{name: "a result showing one since", lines: after(showing), mark: sandbox.CountMedia},
		{name: "no request stating its tools", lines: append(ended[:3:3], copilotShutdownLine), mark: sandbox.CountUsage},
		{name: "no figure and no system prompt", lines: []string{copilotStartLine, copilotPromptLine, copilotUsageLine},
			mark: sandbox.CountUsage},
		{name: "a restart no record carries", lines: after(strings.Replace(copilotCompactLine, `"c0"`,
			`"`+strings.Repeat("c", sandbox.RestartIDMaxBytes+1)+`"`, 1)), mark: sandbox.CountUnread},
		{name: "a line that does not read", lines: after(`{"type":"user.message"`, copilotPromptLine), mark: sandbox.CountUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := copilotCounted(t, strings.Join(tc.lines, "\n")+"\n")
			want := &sandbox.ResumedCount{Tokens: tc.tokens, Mark: tc.mark, Restart: &tc.restart}
			if tc.mark == sandbox.CountUnread {
				want.Restart = nil
			}
			if !sameCount(read.count, want) {
				t.Errorf("counts %s, want %s", countString(read.count), countString(want))
			}
			if tc.anchor == "" {
				tc.anchor = "/m"
			}
			if read.anchor != tc.anchor {
				t.Errorf("made under %q, want %q", read.anchor, tc.anchor)
			}
		})
	}
}

// EVERY JOURNAL RECORDED FOR ANOTHER CASE COUNTS AS WORKED OUT BY HAND from its
// own lines (the rules of [TestACopilotCountIsItsOwnFigureAndAllWrittenSince],
// in another language), so a change to what the count reads shows on what
// 1.0.129 wrote, not only on lines cut to the count's own fields.
//
// Mutation: change any rule of the count, and the recordings it touches go red.
func TestEveryRecordedCopilotJournalCountsAsWorkedOut(t *testing.T) {
	t.Parallel()
	const stub, listed = "/stub-model", "/gpt-4.1"
	for name, want := range map[string]struct {
		tokens          int64
		restart, anchor string
	}{
		"budget-refused.events":           {51877, "", stub},
		"capped.events":                   {12586, "", stub},
		"compacted-after-tools.events":    {13918, "0b68c3d9-c603-486f-85f5-9afc464efdd7", stub},
		"compacted-each-request.events":   {13490, "d241dbbb-bb2f-40ae-a2cd-191df5a5092b", listed},
		"compacted-queued-steered.events": {21976, "4120bce8-4ce8-4f61-a62f-b2a0fc453100", stub},
		"compacted-queued.events":         {23002, "46c3e828-4a4f-45d4-b54d-cb7b84333b20", stub},
		"compacted-resume-rotated.events": {14965, "faeff8fb-5446-4c7f-b1b0-aae442ea9654", stub},
		"compacted-twice.events":          {14578, "adaccb19-bae0-4daa-b452-a3c48f4758e5", listed},
		"compaction-cancelled.events":     {15371, "", listed},
		"inflight-final.events":           {12898, "", stub},
		"inflight-note.events":            {12912, "", stub},
		"killed-in-gap.events":            {12721, "", stub},
		"launched.events":                 {12862, "", stub},
		"queued-note.events":              {12904, "", stub},
		"refused-note.events":             {12884, "", stub},
		"resumed-rotated.events":          {25097, "", stub},
		"resumed.events":                  {12578, "", stub},
		"rotated-mid.events":              {18735, "", stub},
		"rotated-mid.resumed.events":      {25089, "", stub},
		"rotated-twice.events":            {31524, "", stub},
		"steered.events":                  {12877, "", stub},
		"subagent-note.events":            {13232, "", stub},
		"tool.events":                     {12531, "", stub},
		"wfcut.events":                    {15165, "", listed},
		"wfended.events":                  {15310, "", listed},
		"wftwo.events":                    {16390, "", listed},
	} {
		read := copilotCounted(t, string(copilotFixture(t, name+".jsonl")))
		if got := (&sandbox.ResumedCount{Tokens: want.tokens, Restart: &want.restart}); !sameCount(read.count, got) ||
			read.anchor != want.anchor {
			t.Errorf("%s: counts %s under %q, want %s under %q", name, countString(read.count), read.anchor, countString(got),
				want.anchor)
		}
	}
}

// NO COPILOT COUNT IS BELOW WHAT COPILOT COUNTED NEXT. Copilot 1.0.129 took up
// each of these sessions again on the brief "go", and next is what it stated
// that first request at: with what a launch charges for the brief and for what
// the box adds to it, the session's count is no less, whether its last run
// ended itself, was killed at a command, in a subagent, with calls in flight,
// after a compaction or past a split of its journal. Where it holds no bound,
// its mark says why. The truncated ones had a request refused for its size: one
// ended at 21,357 by its own figure, and the resume brought back 32,020.
//
// Mutation: take the figure of a run that cut its request, leave out the lines
// since a figure, or an image's mark, and a recording goes red.
func TestNoCopilotCountIsBelowWhatCopilotCountedNext(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tokens, next int64
		mark         sandbox.CountMark
	}{
		"todo-ended":         {tokens: 14271, next: 14345},
		"ended-in-command":   {tokens: 18373, next: 17827},
		"killed-first":       {tokens: 45553, next: 17862},
		"killed-compacted":   {tokens: 17637, next: 14526},
		"killed-in-subagent": {tokens: 42076, next: 16161},
		"calls-in-flight":    {tokens: 19190, next: 14783},
		"rotated-killed":     {tokens: 58796, next: 18861},
		"image-killed":       {mark: sandbox.CountMedia, next: 15442},
		"refused-first":      {mark: sandbox.CountUsage, next: 14236},
		"truncated-ended":    {mark: sandbox.CountCleared, next: 32020},
		"truncated-killed":   {mark: sandbox.CountCleared, next: 33915},
	} {
		count := copilotCounted(t, string(copilotFixture(t, name+".events.jsonl"))).count
		if count.Mark != tc.mark || count.Tokens != tc.tokens {
			t.Errorf("%s: counts %s, want %d tokens, mark %q", name, countString(count), tc.tokens, tc.mark)
		}
		if brief := copilotChargeBytes.Tokens(int64(len("go\n"))); count.Mark == "" && count.Tokens+brief+copilotBoxBytes < tc.next {
			t.Errorf("%s: counts %s, and Copilot counted its next first request at %d", name, countString(count), tc.next)
		}
	}
}

// THE COUNT IS OF THE SESSION'S OWN JOURNAL: not of another session's beside it
// in the archive, nor of a head Copilot split off its own, whose words the
// journal's own first lines carry on; and an archive with none counts nothing.
//
// Mutation: count the first journal the archive holds, or every one, and this
// goes red.
func TestACopilotCountIsOfItsSessionsOwnJournal(t *testing.T) {
	t.Parallel()
	own := strings.Join([]string{copilotStartLine, copilotUsageLine, copilotShutdownLine}, "\n") + "\n"
	member := func(name, body string) tarMember {
		return tarMember{h: tar.Header{Name: copilotSessionState + "/" + name, Mode: 0o600, Typeflag: tar.TypeReg}, body: body}
	}
	others := []tarMember{member("66666666-6666-4666-8666-666666666666/events.jsonl", copilotImageLine+"\n"),
		member(copilotCountSession+"/events.1.jsonl", copilotImageLine+"\n")}
	for name, tc := range map[string]struct {
		members []tarMember
		mark    sandbox.CountMark
	}{
		"among others": {members: append(others, member(copilotCountSession+"/events.jsonl", own))},
		"missing":      {members: others, mark: sandbox.CountUnread},
	} {
		read, err := Copilot{}.meter(t.Context(), bytes.NewReader(tarOfMembers(t, tc.members)), copilotCountSession, "1.0.129",
			new(passBudget))
		if (err != nil) != (tc.mark != "") || read.count.Mark != tc.mark || tc.mark == "" && read.count.Tokens != 4807+130+7594 {
			t.Errorf("%s: counts %s (%v), want mark %q", name, countString(read.count), err, tc.mark)
		}
	}
}

// A COPILOT COLLECTION COUNTS ITS BOX'S COPY AS ITS TAKE WOULD, under the same
// model, so a relaunch in the same box is judged by the count a capture carries:
// a last line whole but for its break counted, one cut off within dropped, as
// Copilot takes up each; and no count where the record is missing, does not
// read, is of no session, or changed as it was read, which is told apart.
//
// Mutation: count nothing at a collection, drop what the count was made under,
// or count a journal still being written, and this goes red.
func TestACopilotCollectionCountsItsBoxsCopyAsItsTakeWould(t *testing.T) {
	t.Parallel()
	journal := string(copilotFixture(t, "resumed.events.jsonl"))
	taken := copilotCounted(t, journal)
	for name, tc := range map[string]struct {
		session, journal string
		absent           bool
		more             int64
		mark             sandbox.CountMark
	}{
		"as it ended":            {journal: journal},
		"a last line unbroken":   {journal: journal + copilotPromptLine, more: int64(len(copilotPromptLine)) + 1},
		"a last line cut off":    {journal: journal + copilotPromptLine[:20]},
		"no journal":             {absent: true, mark: sandbox.CountUsage},
		"no session":             {session: "../elsewhere", journal: journal, mark: sandbox.CountUnread},
		"a line that is no line": {journal: journal + "{\"type\":\n" + copilotPromptLine + "\n", mark: sandbox.CountUnread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := sandbox.NewFakeSandbox("b")
			paths := PathsFor(box)
			if !tc.absent {
				box.Put(paths.CopilotSessionDir(copilotCountSession)+"/events.jsonl", tc.journal)
			}
			ask := sandbox.MainThreadAsk{Session: copilotCountSession, Release: "1.0.129", Count: true, Ended: true}
			if tc.session != "" {
				ask.Session = tc.session
			}
			got := Copilot{}.readMainThread(t.Context(), box, paths, ask)
			if tc.mark != "" {
				if got.Count == nil || got.Count.Mark != tc.mark {
					t.Fatalf("the copy counts %s, want %q", countString(got.Count), tc.mark)
				}
				return
			}
			want := *taken.count
			want.Tokens += tc.more
			if !sameCount(got.Count, &want) || got.Anchor != taken.anchor || got.Anchor == "" {
				t.Fatalf("the copy counts %s under %q, want the take's %s under %q", countString(got.Count), got.Anchor,
					countString(&want), taken.anchor)
			}
		})
	}
	if got := (Copilot{}).readMainThread(t.Context(), sandbox.NewFakeSandbox("b"), Paths{},
		sandbox.MainThreadAsk{Session: copilotCountSession, Release: "1.0.129"}); got.Count != nil {
		t.Errorf("a read asking no count counted %s", countString(got.Count))
	}
}
