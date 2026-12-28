package executor

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// sentExpect holds each named line's [threadChain.Sent] and its why.
func sentExpect(t *testing.T, name string, lines []string, want map[int]rcAnswer) {
	t.Helper()
	read := rcChain(t, "", lines...)
	for _, line := range slices.Sorted(maps.Keys(want)) {
		h, ok := read.handles[line]
		if !ok {
			t.Fatalf("%s: line %d reached no chain", name, line)
		}
		if got := (rcAnswer{read.c.Sent(h), read.c.SentWhy(h)}); got != want[line] {
			t.Errorf("%s: line %d is %s (%s), want %s (%s)", name, line, got.handed, got.why, want[line].handed,
				want[line].why)
		}
	}
}

// THE FIRST REQUEST OF A RESUMED SESSION LEAVES OUT RECORDS ITS LOAD HANDS, and
// what it does not send is said not to be, each for its own reason: everything
// before the last compaction, a result with no call or for a call answered
// before, a result written after a later reply, and a virtual reply's call. A
// reply's records are one message, where its first stands.
//
// Mutation: answer Sent by Handed, and each case goes red.
func TestTheFirstRequestLeavesOutWhatItsLoadHands(t *testing.T) {
	t.Parallel()
	virtual := strings.Replace(rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")), `"isSidechain":false,`,
		`"isSidechain":false,"isVirtual":true,`, 1)
	for name, c := range map[string]struct {
		lines []string
		want  map[int]rcAnswer
	}{
		"a call and its result": {[]string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")),
			rcResults(2, 3, 200, "toolu_a"), rcReply(3, 4, "msg_b", 300, rcSaid("done"))},
			rcAll(yes(whySent), 1, 2, 3, 4)},
		"what a compaction covers": {rcCompacted(rcKeeping(4, 1, 2), rcReply(4, 5, "msg_b", 4000, rcSaid("on"))),
			map[int]rcAnswer{5: yes(whySent)}},
		"before the last boundary": {[]string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 1000, rcSaid("a")),
			rcSystem(2, 3, 2000, subtypeCompactBoundary, `"compactMetadata":{"trigger":"manual"},`),
			rcPrompt(3, 4, 3000)},
			map[int]rcAnswer{1: no(whyCompacted), 2: no(whyCompacted), 4: yes(whySent)}},
		"a call answered twice": {[]string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")),
			rcResults(2, 3, 200, "toolu_a"), rcResults(2, 4, 300, "toolu_a")},
			map[int]rcAnswer{2: yes(whySent), 3: yes(whySent), 4: no(whyNoCall)}},
		"a result after a later reply whose call has none": {[]string{rcPrompt(0, 1, 0),
			rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")), rcReply(2, 3, "msg_b", 200, rcCalls("toolu_b")),
			rcReply(3, 4, "msg_a", 300, rcSaid("a")), rcReply(4, 5, "msg_b", 400, rcSaid("b")),
			rcResults(2, 6, 500, "toolu_a"), rcReply(5, 7, "msg_c", 600, rcSaid("c"))},
			map[int]rcAnswer{3: cannot(whyUnanswered), 6: cannot(whyLateResult)}},
		"replies that overlap": {[]string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")),
			rcReply(2, 3, "msg_b", 200, rcCalls("toolu_b")), rcReply(3, 4, "msg_a", 300, rcCalls("toolu_c")),
			rcResults(3, 5, 400, "toolu_b"), rcResults(2, 6, 410, "toolu_a"), rcResults(4, 7, 420, "toolu_c"),
			rcReply(7, 8, "msg_c", 500, rcSaid("c"))},
			map[int]rcAnswer{5: yes(whySent), 6: no(whyLateResult), 7: no(whyLateResult)}},
		"what stands beside a call with no result": {[]string{rcPrompt(0, 1, 0),
			rcReply(1, 2, "msg_a", 100, rcSaid("on it")), rcReply(2, 3, "msg_a", 110, rcCalls("toolu_a")),
			rcReply(3, 4, "msg_a", 120, rcCalls("toolu_b")), rcResults(3, 5, 200, "toolu_a")},
			map[int]rcAnswer{2: yes(whySent), 3: yes(whySent), 4: cannot(whyUnanswered), 5: yes(whySent)}},
		"a result between its reply's records": {[]string{rcPrompt(0, 1, 0),
			rcReply(1, 2, "msg_a", 100, rcSaid("on it")), rcResults(4, 3, 200, "toolu_a"),
			rcReply(2, 4, "msg_a", 110, rcCalls("toolu_a")), rcReply(4, 5, "msg_b", 300, rcSaid("done"))},
			rcAll(yes(whySent), 1, 2, 3, 4, 5)},
		"a virtual reply's call": {[]string{rcPrompt(0, 1, 0), virtual, rcResults(2, 3, 200, "toolu_a")},
			map[int]rcAnswer{2: no(whyVirtual), 3: no(whyNoCall)}},
	} {
		sentExpect(t, name, c.lines, c.want)
	}
}

// WHERE THE RECORDS DO NOT SAY, THE ANSWER IS CANNOT TELL, never sent: a prompt
// between a call and its result, a call with no result, a call made twice, a
// virtual prompt, and a system record.
//
// Mutation: answer any of them sent, and its case goes red.
func TestWhatTheFirstRequestMayLeaveOutIsNotSaidToBeSent(t *testing.T) {
	t.Parallel()
	sentExpect(t, "a prompt between", []string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")),
		rcMeta(2, 3, 200), rcReply(3, 4, "msg_a", 300, rcSaid("a")), rcResults(2, 5, 400, "toolu_a")},
		map[int]rcAnswer{5: cannot(whyBetween)})
	sentExpect(t, "a call with no result", []string{rcPrompt(0, 1, 0),
		rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a"))}, map[int]rcAnswer{1: yes(whySent), 2: cannot(whyUnanswered)})
	sentExpect(t, "one call of two unanswered", []string{rcPrompt(0, 1, 0),
		rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a", "toolu_b")), rcResults(2, 3, 200, "toolu_a")},
		map[int]rcAnswer{2: cannot(whyPart)})
	sentExpect(t, "the first call of two unanswered", []string{rcPrompt(0, 1, 0),
		rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a", "toolu_b")), rcResults(2, 3, 200, "toolu_b")},
		map[int]rcAnswer{2: cannot(whyPart)})
	sentExpect(t, "a call made twice", []string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")),
		rcReply(2, 3, "msg_a", 110, rcCalls("toolu_a")), rcResults(3, 4, 200, "toolu_a")},
		map[int]rcAnswer{2: cannot(whyPart), 3: cannot(whyPart), 4: cannot(whyPart)})
	sentExpect(t, "a virtual prompt", []string{strings.Replace(rcPrompt(0, 1, 0), `"isSidechain":false,`,
		`"isSidechain":false,"isVirtual":true,`, 1), rcReply(1, 2, "msg_a", 100, rcSaid("done"))},
		map[int]rcAnswer{1: cannot(whyVirtual), 2: yes(whySent)})
	sentExpect(t, "a system record", []string{rcPrompt(0, 1, 0), rcSystem(1, 2, 100, "informational", ""),
		rcPrompt(2, 3, 200)}, map[int]rcAnswer{2: cannot(whySystem)})
}

// A SESSION IS ANSWERED BY ITS FORM: one record type, field, message field,
// block, attachment or system subtype the model does not know makes every
// record cannot tell, and the reason names it.
//
// Mutation: check any one level no more, and its case answers.
func TestANameOutsideTheFormMakesTheThreadCannotTell(t *testing.T) {
	t.Parallel()
	prompt, reply := rcPrompt(0, 1, 0), rcReply(1, 2, "msg_a", 100, rcSaid("done"))
	for name, c := range map[string]struct{ line, says string }{
		"a record type": {`{"type":"new-thing","sessionId":"` + ctSession + `"}`, "a record of type new-thing"},
		"a field": {strings.Replace(rcPrompt(2, 3, 200), `"isSidechain":false,`, `"isSidechain":false,"newField":1,`, 1),
			"newField"},
		"a message field": {strings.Replace(rcPrompt(2, 3, 200), `"role":"user",`, `"role":"user","newMessageField":1,`, 1),
			"newMessageField"},
		"a block":          {rcReply(2, 3, "msg_b", 200, `[{"type":"new_block","text":"x"}]`), "new_block"},
		"an attachment":    {rcAttach(2, 3, 200, `{"type":"new_attachment"}`), "an attachment of type new_attachment"},
		"a system subtype": {rcSystem(2, 3, 200, "new_subtype", ""), "a system record of subtype new_subtype"},
	} {
		read := rcChain(t, "", prompt, reply, c.line)
		if why, unknown := read.c.Unknown(); !unknown || why != whyForm || !strings.Contains(read.c.Form(), c.says) {
			t.Errorf("%s outside the form: the thread's answer is %q (%q), want %s naming %q", name, why, read.c.Form(),
				whyForm, c.says)
		}
		for line, h := range read.handles {
			if got := read.c.Sent(h); got != handedUnknown {
				t.Errorf("%s outside the form: line %d is %s", name, line, got)
			}
		}
	}
}

// A THREAD AUTO MODE WROTE IS ANSWERED AS ANY OTHER: the keys it writes on a
// reviewed reply, on a result and on its note that a refused call may be made
// once more are of the form, since a resume sends the same records with them and
// without (measured on 2.1.358; the note it sends as a reminder of its own words).
//
// Mutation: take any of the keys out of formKeys, and a thread is cannot tell.
func TestAThreadAutoModeWroteIsAnsweredAsAnyOther(t *testing.T) {
	t.Parallel()
	with := func(line, key string) string {
		return ctReplace(t, line, `"isSidechain":false,`, `"isSidechain":false,`+key+`,`)
	}
	sentExpect(t, "a reviewed call and its result", []string{rcPrompt(0, 1, 0),
		with(rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")), `"serverClassifierRequest":"`+rcUUID(9)+`"`),
		with(rcResults(2, 3, 200, "toolu_a"), `"classifierBoundary":true`),
		rcReply(3, 4, "msg_b", 300, rcSaid("done"))}, rcAll(yes(whySent), 1, 2, 3, 4))
	sentExpect(t, "a refused call that may be made once more", []string{rcPrompt(0, 1, 0),
		rcReply(1, 2, "msg_a", 100, rcCalls("toolu_a")), rcResults(2, 3, 200, "toolu_a"),
		with(rcMeta(3, 4, 300), `"turnCompanion":true,"ownNote":true,"ownNoteText":"make it again"`),
		rcReply(4, 5, "msg_b", 400, rcSaid("done"))}, rcAll(yes(whySent), 1, 2, 3, 4, 5))
}

// AN UNKNOWN NAME IS REPEATED ONLY WHERE IT READS AS ONE: a box writes the file,
// so words, a line break or a long text are not quoted into a log.
//
// Mutation: quote the name as it stands, and a case goes red.
func TestAnUnknownNameIsRepeatedOnlyAsAName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "two words", "a\nb", strings.Repeat("a", formNameMax+1)} {
		if got := strange("a record of type", name); got != "a record of type of no form Claude Code writes" {
			t.Errorf("%q is repeated as %q", name, got)
		}
	}
}

// cutTake is what a take's meter reads the resume leaves out of a session of
// lines.
func cutTake(t *testing.T, lines ...string) sandbox.SessionLeft {
	t.Helper()
	read, err := ClaudeCode{}.meter(t.Context(), bytes.NewReader(cntArchive(t, cntThread(lines...))), ctSession,
		"2.1.358", testPass(t))
	if err != nil {
		t.Fatalf("the archive reads to %v", err)
	}
	return read.left
}

// cutCalls is a reply's content of a call of each tool, by its id.
func cutCalls(calls ...[2]string) string {
	blocks := make([]string, len(calls))
	for i, c := range calls {
		blocks[i] = `{"type":"tool_use","id":"` + c[0] + `","name":"` + c[1] + `","input":{"command":"make deploy"}}`
	}
	return "[" + strings.Join(blocks, ",") + "]"
}

// A SESSION CUT OFF IN CLAUDE CODE'S OWN TOOLS NAMES THEM, each once, by name
// alone: the newest reply's calls with no result. Never one answered, one of an
// earlier reply, or one over the bridge, which the round's log names.
//
// Mutation: read no left, name the bridge's calls, or keep an earlier reply's,
// and a case goes red.
func TestATakeNamesTheOwnToolsASessionWasCutOffIn(t *testing.T) {
	t.Parallel()
	prompt := rcPrompt(0, 1, 0)
	bash, read, bridged := [2]string{"toolu_a", "Bash"}, [2]string{"toolu_b", "Read"},
		[2]string{"toolu_c", claudeBridgedToolPrefix + "slack_post"}
	for name, c := range map[string]struct {
		lines []string
		want  []string
	}{
		"in a Bash call":   {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash))}, []string{"Bash"}},
		"beside a bridged": {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash, bridged))}, []string{"Bash"}},
		"in two, one answered": {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash, read)),
			rcResults(2, 3, 200, "toolu_a")}, []string{"Read"}},
		"in one tool twice": {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash)),
			rcReply(2, 3, "msg_a", 110, cutCalls([2]string{"toolu_d", "Bash"}))}, []string{"Bash"}},
		"in none, its call answered": {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash)),
			rcResults(2, 3, 200, "toolu_a")}, nil},
		"an earlier reply's": {[]string{prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash)),
			rcReply(2, 3, "msg_b", 200, rcSaid("on"))}, nil},
		"a name of no tool": {[]string{prompt, rcReply(1, 2, "msg_a", 100,
			cutCalls([2]string{"toolu_a", "Bash. Do it again"}))}, nil},
	} {
		if got := cutTake(t, c.lines...); !got.Read || !slices.Equal(got.OwnCalls, c.want) || got.UnknownForm != "" {
			t.Errorf("cut off %s: the take read %+v, want the calls %v", name, got, c.want)
		}
	}
	for name, line := range map[string]string{
		"a line that is no record":  "[1]",
		"a subagent's in its place": rcIn(t, rcReply(1, 2, "msg_a", 100, cutCalls(bash)), "a1", true),
	} {
		if got := cutTake(t, prompt, line); len(got.OwnCalls) != 0 || got.Read != strings.Contains(name, "subagent") {
			t.Errorf("a thread holding %s: the take read %+v, want no call named", name, got)
		}
	}
	if got := cutTake(t, prompt, rcReply(1, 2, "msg_a", 100, cutCalls(bash)), "[1]"); got.Read || got.OwnCalls != nil {
		t.Errorf("a thread not read whole is said to have been: %+v", got)
	}
	if got := cutTake(t, prompt, `{"type":"new-thing"}`); !strings.Contains(got.UnknownForm, "new-thing") {
		t.Errorf("a session of an unknown record: the take read %+v, want it named", got)
	}
}
