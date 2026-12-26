package executor

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The takes and firings of the hand-built threads: synthetic ids alone.
var (
	rhBatchTake  = rcUUID(201)
	rhStopTake   = rcUUID(202)
	rhUntaken    = rcUUID(203)
	rhLaterTake  = rcUUID(204)
	rhBatchFire  = "hook-" + rcUUID(101)
	rhStopFire   = rcUUID(102)
	rhLaterFire  = "hook-" + rcUUID(103)
	rhOtherFire  = "hook-" + rcUUID(104)
	rhBatch      = claudeEventToolBatch
	rhStop       = claudeEventFinish
	rhAskBatch   = sandbox.AskedTake{Take: rhBatchTake, Boundary: types.SteerBoundaryToolBatch}
	rhAskStop    = sandbox.AskedTake{Take: rhStopTake, Boundary: types.SteerBoundaryFinish}
	rhAskUntaken = sandbox.AskedTake{Take: rhUntaken, Boundary: types.SteerBoundaryFinish}
)

// rhSuccess is a hook's success at event, of firing, whose stdout, the hook's
// whole answer, names each of takes' tokens.
func rhSuccess(event, firing string, takes ...string) string {
	said := ""
	for _, take := range takes {
		said += " " + claudeTakeToken(take)
	}
	return `{"type":"hook_success","hookName":"` + event + `","toolUseID":"` + firing + `","hookEvent":"` + event +
		`","content":"","stdout":"{\"systemMessage\":\"crewlet: a note reached the run` + said +
		`\"}","stderr":"","exitCode":0}`
}

// rhSystem is a hook's system message at event, of firing, naming takes.
func rhSystem(event, firing string, takes ...string) string {
	said := ""
	for _, take := range takes {
		said += " " + claudeTakeToken(take)
	}
	return `{"type":"hook_system_message","content":"crewlet: a note reached the run` + said + `","hookName":"` +
		event + `","toolUseID":"` + firing + `","hookEvent":"` + event + `"}`
}

// rhCancelled is a firing at event past its hook's timeout.
func rhCancelled(event, firing string) string {
	return `{"type":"hook_cancelled","hookName":"` + event + `","toolUseID":"` + firing + `","hookEvent":"` + event +
		`","timedOut":true,"timeoutMs":10000}`
}

// rhRecord is one record of a hand-built thread, made of its parent's number,
// its own and its time, as the rc helpers make one.
type rhRecord func(parent, n, ms int) string

func rhAttach(attachment string) rhRecord {
	return func(parent, n, ms int) string { return rcAttach(parent, n, ms, attachment) }
}

func rhReply(content string) rhRecord {
	return func(parent, n, ms int) string { return rcReply(parent, n, fmt.Sprintf("msg_%d", n), ms, content) }
}

func rhResults(ids ...string) rhRecord {
	return func(parent, n, ms int) string { return rcResults(parent, n, ms, ids...) }
}

// rhPair is a firing's three records at event, its success and its system
// message naming takes, then its additional context.
func rhPair(event, firing string, takes ...string) []rhRecord {
	return []rhRecord{rhAttach(rhSuccess(event, firing, takes...)), rhAttach(rhSystem(event, firing, takes...)),
		rhAttach(rcContextOf(event, firing))}
}

// rhChained is records chained in order, each the next's parent, the first
// rooting the thread under a prompt.
func rhChained(records ...[]rhRecord) []string { return rhOn([]string{rcPrompt(0, 1, 0)}, records...) }

// rhOn is lines, then records chained in order after its last.
func rhOn(lines []string, records ...[]rhRecord) []string {
	lines = slices.Clone(lines)
	for _, group := range records {
		for _, record := range group {
			n := len(lines) + 1
			lines = append(lines, record(n-1, n, n*100))
		}
	}
	return lines
}

// rhCall is a reply calling id and its result.
func rhCall(id string) []rhRecord { return []rhRecord{rhReply(rcCalls(id)), rhResults(id)} }

// rhBase is a thread whose batch hook took rhBatchTake and whose Stop hook
// took rhStopTake, each its whole pair.
func rhBase() []string {
	return rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), []rhRecord{rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake))
}

// rhProbe is the lines of a probe's kept main thread before its /compact: a
// batch's and a Stop's pairs as the release wrote them, on a thread every size
// path reads alike, which the whole thread is not ([rhProbeWhole]).
func rhProbe(t *testing.T, thread string) []string {
	t.Helper()
	lines := rhProbeWhole(t, thread)
	cut := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"subtype":"compact_boundary"`) })
	if cut < 0 {
		t.Fatalf("%s holds no compaction to cut before", thread)
	}
	return lines[:cut]
}

// rhProbeWhole is the lines of a probe's whole kept main thread, its /compact
// included.
func rhProbeWhole(t *testing.T, thread string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude", thread))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// rhRead is what readMainThread answers of lines, the box's main thread, asked
// takes alone as a stop's or a loss's read asks them, at release.
func rhRead(t *testing.T, release string, ended bool, lines []string, takes ...sandbox.AskedTake) sandbox.TakeReceipts {
	t.Helper()
	box, paths := cntBox(cntThread(lines...), nil)
	return ClaudeCode{}.readMainThread(t.Context(), box, paths, sandbox.MainThreadAsk{Session: ctSession,
		Release: release, Takes: takes, Ended: ended}).Receipts
}

// rhWant holds got to the takes held, restarted and absent.
func rhWant(t *testing.T, at string, got sandbox.TakeReceipts, held, restarted, absent []string) {
	t.Helper()
	norm := func(s []string) []string { return slices.Sorted(slices.Values(s)) }
	if !slices.Equal(norm(got.Held), norm(held)) || !slices.Equal(norm(got.Restarted), norm(restarted)) ||
		!slices.Equal(norm(got.Absent), norm(absent)) {
		t.Errorf("%s: held %v, restarted %v, absent %v (%s); want held %v, restarted %v, absent %v", at, got.Held,
			got.Restarted, got.Absent, got.Why, held, restarted, absent)
	}
}

// A TAKE IS HELD ONLY WHERE ITS TOKEN AND A CONTEXT SHARE A FIRING: a system
// message naming it, then that firing's additional context at its event. Its
// token in a success's stdout alone, a context of another firing or before
// the message, or a firing of the other event holds nothing.
//
// Mutation: open a pair on any hook record whose words name the token (a
// byte search), and the stdout case goes red.
func TestATakeIsHeldOnlyWhereItsTokenAndAContextShareAFiring(t *testing.T) {
	t.Parallel()
	for _, thread := range ctProbeThreads {
		release := strings.Split(thread, "/")[0]
		got := rhRead(t, release, true, rhProbe(t, thread),
			sandbox.AskedTake{Take: ctProbeBatchTake, Boundary: types.SteerBoundaryToolBatch}, sandbox.AskedTake{Take: ctProbeStopTake,
				Boundary: types.SteerBoundaryFinish})
		rhWant(t, thread, got, []string{ctProbeBatchTake, ctProbeStopTake}, nil, nil)
	}
	rhWant(t, "the whole pairs", rhRead(t, "2.1.322", true, rhBase(), rhAskBatch, rhAskStop),
		[]string{rhBatchTake, rhStopTake}, nil, nil)
	for name, batch := range map[string][]rhRecord{
		"a context of another firing": {rhAttach(rhSuccess(rhBatch, rhBatchFire, rhBatchTake)),
			rhAttach(rhSystem(rhBatch, rhBatchFire, rhBatchTake)), rhAttach(rcContextOf(rhBatch, rhOtherFire))},
		"a context before its system message": {rhAttach(rhSuccess(rhBatch, rhBatchFire, rhBatchTake)),
			rhAttach(rcContextOf(rhBatch, rhBatchFire)), rhAttach(rhSystem(rhBatch, rhBatchFire, rhBatchTake))},
		"the token in its success's stdout alone": {rhAttach(rhSuccess(rhBatch, rhBatchFire, rhBatchTake)),
			rhAttach(rhSystem(rhBatch, rhBatchFire)), rhAttach(rcContextOf(rhBatch, rhBatchFire))},
		"a firing of the other event": rhPair(rhStop, rhBatchFire, rhBatchTake),
	} {
		lines := rhChained(rhCall("x1"), batch, []rhRecord{rhReply(rcSaid("done"))},
			rhPair(rhStop, rhStopFire, rhStopTake))
		rhWant(t, name, rhRead(t, "2.1.322", true, lines, rhAskBatch, rhAskStop), []string{rhStopTake}, nil, nil)
	}
}

// A PAIR BEFORE THE LAST RESTART IS RESTARTED, one after it held: a restart
// that lies after a pair's system message may have dropped it from what a
// resume hands.
//
// Mutation: drop the restart check, and the pairs before it read as held.
func TestAPairBeforeTheLastRestartIsRestarted(t *testing.T) {
	t.Parallel()
	restart := []rhRecord{func(parent, n, ms int) string { return rcSystem(parent, n, ms, "microcompact_boundary", "") }}
	after := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), []rhRecord{rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake), restart)
	rhWant(t, "a restart after both", rhRead(t, "2.1.322", true, after, rhAskBatch, rhAskStop), nil,
		[]string{rhBatchTake, rhStopTake}, nil)
	between := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), restart,
		[]rhRecord{rhReply(rcSaid("done"))}, rhPair(rhStop, rhStopFire, rhStopTake))
	rhWant(t, "a restart between them", rhRead(t, "2.1.322", true, between, rhAskBatch, rhAskStop),
		[]string{rhStopTake}, []string{rhBatchTake}, nil)
}

// rhCleared is a reply whose request's context edit is report, as written.
func rhCleared(report string) rhRecord {
	return func(parent, n, ms int) string {
		reply := rcReply(parent, n, fmt.Sprintf("msg_%d", n), ms, rcSaid("answered"))
		return strings.Replace(reply, `"stop_reason":"end_turn"}`, `"stop_reason":"end_turn","context_management":`+
			report+`}`, 1)
	}
}

// A BATCH PAIR BEFORE A CLEARED REPLY IS RESTARTED, AND A STOP PAIR IS NOT: a
// reply whose request cleared tool results, or whose report does not
// read, may have cleared a batch's note with its result, never a Stop's.
//
// Mutation: read no reply's clearing, or read it for a Stop's pair too, and a
// case goes red.
func TestABatchPairBeforeAClearedReplyIsRestartedAndAStopPairIsNot(t *testing.T) {
	t.Parallel()
	for name, report := range map[string]string{
		"a reply that cleared results":    `{"applied_edits":[{"type":"clear_tool_uses_20250919","cleared_tool_uses":3}]}`,
		"a reply whose report is no edit": `7`,
	} {
		lines := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake),
			[]rhRecord{rhReply(rcSaid("done"))}, rhPair(rhStop, rhStopFire, rhStopTake), []rhRecord{rhCleared(report)})
		rhWant(t, name, rhRead(t, "2.1.322", true, lines, rhAskBatch, rhAskStop), []string{rhStopTake},
			[]string{rhBatchTake}, nil)
		// In a session no pair is held in, the Stop's is read by that reply.
		torn := append(slices.Clone(rcPlain), rcReply(2, 3, "msg_torn", 1500, rcSaid("half"))[:180])
		lines = rhOn(rhJob(torn, 2, true), rhPair(rhStop, rhStopFire, rhStopTake), []rhRecord{rhCleared(report)})
		rhWant(t, name+", in a session with a torn line", rhRead(t, "2.1.322", true, lines, rhAskBatch, rhAskStop), nil,
			[]string{rhBatchTake, rhStopTake}, nil)
	}
	kept := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), []rhRecord{rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake), []rhRecord{rhCleared(`{"applied_edits":[]}`)})
	rhWant(t, "a reply that cleared nothing", rhRead(t, "2.1.322", true, kept, rhAskBatch, rhAskStop),
		[]string{rhBatchTake, rhStopTake}, nil, nil)
}

// A PAIR THE RESUME DOES NOT HAND IS NOT HELD, and is evidence its take
// arrived, so never absent: a pair a retraction withdrew either record of, read
// by the reply that stands under it, and one off the chain the leaf walks, under
// a parent naming no record, whose reply hangs elsewhere and proves nothing.
//
// Mutation: hold a pair without asking the chain whether it is handed, read a
// take whose pair is not handed as absent, or feed the reading a line before
// the chain (each record read by the line before's handle), and a case goes
// red.
func TestAPairTheResumeDoesNotHandIsNotHeld(t *testing.T) {
	t.Parallel()
	later := sandbox.AskedTake{Take: rhLaterTake, Boundary: types.SteerBoundaryToolBatch}
	// The batch's system message is record 5; the fallback after the Stop's
	// pair takes it back.
	withdrawn := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), rhCall("x2"),
		rhPair(rhBatch, rhLaterFire, rhLaterTake), []rhRecord{rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake), []rhRecord{func(parent, n, ms int) string {
			return rcFallback(parent, n, ms, rcQuoted(5))
		}})
	rhWant(t, "a withdrawn system message", rhRead(t, "2.1.322", true, withdrawn, rhAskBatch, later, rhAskStop),
		[]string{rhLaterTake, rhStopTake}, []string{rhBatchTake}, nil)
	// Its context, record 6, taken back instead: its system message, handed,
	// holds nothing alone.
	withdrawn[len(withdrawn)-1] = rcFallback(15, 16, 1600, rcQuoted(6))
	rhWant(t, "a withdrawn additional context", rhRead(t, "2.1.322", true, withdrawn, rhAskBatch, later,
		rhAskStop), []string{rhLaterTake, rhStopTake}, []string{rhBatchTake}, nil)
	// Records 4 to 6 hang under a parent naming no record, and the reply after
	// them names the batch's result, record 3, as its parent: a thread no size
	// path reads alike either, so nothing in it is held.
	off := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), []rhRecord{rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake))
	off[3] = rcAttach(rcNowhere, 4, 400, rhSuccess(rhBatch, rhBatchFire, rhBatchTake))
	off[6] = rcReply(3, 7, "msg_7", 700, rcSaid("done"))
	rhWant(t, "a pair off the chain", rhRead(t, "2.1.322", true, off, rhAskBatch, rhAskStop), nil, nil, nil)
}

// A PAIR IS HELD ONLY WHERE EVERY SIZE PATH READS IT ALIKE: a thread a
// large-file reader of the resume may read otherwise holds no pair, since the
// copy resumed may differ in size from the one read, and only a reply proves
// one read; a record keyed otherwise or a later root makes every thread such a
// one. A compaction's boundary binds
// only what lies before it (#1532): a pair after the last boundary is held, a
// pair before it restarted where a reply of the model followed it there, else
// undecided, its note only in the summary.
//
// Mutation: hold a pair without asking Alike, restart one before the boundary
// that no reply followed, or bind a thread to the small path at a boundary
// again, and a case goes red.
func TestAPairIsHeldOnlyWhereEverySizePathReadsItAlike(t *testing.T) {
	t.Parallel()
	keyed := rhBase()
	keyed[0] = ctReplace(t, keyed[0], `{"parentUuid":null,"isSidechain":false,`, `{"isSidechain":false,"parentUuid":null,`)
	compaction := []rhRecord{func(_, n, ms int) string { return rcBoundary(n, ms, `{"trigger":"manual"}`) },
		func(parent, n, ms int) string { return rcSummary(parent, n, ms) }, rhReply(rcSaid("after"))}
	root := []rhRecord{func(_, n, ms int) string { return rcPrompt(0, n, ms) }, rhReply(rcSaid("after"))}
	compacted := []string{rcPrompt(0, 1, 0), rcReply(1, 2, "msg_kept", 100, rcSaid("kept")),
		rcBoundary(3, 300, `{"trigger":"manual"}`), rcSummary(3, 4, 400)}
	for name, tc := range map[string]struct {
		lines           []string
		held, restarted []string
		undecidedBySize bool
	}{
		"a record keyed otherwise, a reply after the batch's alone": {lines: keyed,
			restarted: []string{rhBatchTake}, undecidedBySize: true},
		"a later root after both pairs, a reply after the batch's alone": {lines: rhOn(rhBase(), root),
			restarted: []string{rhBatchTake}, undecidedBySize: true},
		"a compaction after both pairs, a reply after the batch's alone": {lines: rhOn(rhBase(), compaction),
			restarted: []string{rhBatchTake}},
		"both pairs after a compaction": {lines: rhOn(compacted, rhCall("x1"), rhPair(rhBatch, rhBatchFire,
			rhBatchTake), []rhRecord{rhReply(rcSaid("done"))}, rhPair(rhStop, rhStopFire, rhStopTake)),
			held: []string{rhBatchTake, rhStopTake}},
	} {
		got := rhRead(t, "2.1.330", true, tc.lines, rhAskBatch, rhAskStop)
		rhWant(t, name, got, tc.held, tc.restarted, nil)
		if bySize := strings.Contains(got.Why, "every size path"); bySize != tc.undecidedBySize {
			t.Errorf("%s: why %q; want the size paths named %t", name, got.Why, tc.undecidedBySize)
		}
	}
	for _, thread := range ctProbeThreads {
		got := rhRead(t, strings.Split(thread, "/")[0], true, rhProbeWhole(t, thread),
			sandbox.AskedTake{Take: ctProbeBatchTake, Boundary: types.SteerBoundaryToolBatch}, sandbox.AskedTake{Take: ctProbeStopTake,
				Boundary: types.SteerBoundaryFinish})
		rhWant(t, thread+" whole", got, nil, []string{ctProbeBatchTake, ctProbeStopTake}, nil)
	}
}

// rhJob is a job's records after lines, the job before's, the first a prompt
// under record under: a call, a batch's pair, and a reply where replied.
func rhJob(lines []string, under int, replied bool) []string {
	n := len(lines) + 1
	lines = append(slices.Clone(lines), rcPrompt(under, n, n*100))
	reply := []rhRecord{rhReply(rcSaid("done"))}
	if !replied {
		reply = nil
	}
	return rhOn(lines, rhCall("j1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), reply)
}

// A MESSAGE A REPLY FOLLOWED IS READ WHATEVER THE SESSION BEFORE IT HOLDS
// (#3500): a job continues a session some record of which no model of the
// resume can place, or a size path may read otherwise; its pair is never held,
// and it is read where a reply of the model hangs under it, undecided where
// none does. What the resume can't be known to hold is told again; what the
// model answered starts no turn of its own.
//
// Mutation: ask the chain, its reason or [threadChain.Alike] before a reply
// proves a take read, and a case goes red; restart a pair no reply followed, and
// its other half does.
func TestAMessageAReplyFollowedIsReadWhateverTheSessionBeforeItHolds(t *testing.T) {
	t.Parallel()
	cases := map[string]rcUnplaced{
		"a line a stopped job tore": {append(slices.Clone(rcPlain),
			rcReply(2, 3, "msg_torn", 1500, rcSaid("half"))[:180]), whyLine},
		"a record keyed otherwise": {[]string{ctReplace(t, rcPlain[0], `{"parentUuid":null,"isSidechain":false,`,
			`{"isSidechain":false,"parentUuid":null,`), rcPlain[1]}, ""},
		"a reply left behind on another branch": {append(slices.Clone(rcPlain),
			rcReply(1, 3, "msg_other", 1500, rcSaid("left behind"))), ""},
		"parents broken by what kept the session": {[]string{rcPlain[0], ctReplace(t, rcPlain[1],
			`{"parentUuid":"`+rcUUID(1)+`"`, `{"parentUuid":"[redacted]"`)}, ""},
	}
	for name, tc := range rcUnplacedThreads(t) {
		cases[name] = tc
	}
	for name, tc := range cases {
		// THE LAST RECORD OF THE SESSION BEFORE is what the job's prompt hangs
		// under: record 2 in each, or the shape's own where it takes its place.
		for _, replied := range []bool{true, false} {
			lines := rhJob(tc.lines, 2, replied)
			read := rcChain(t, "", lines...)
			if why, _ := read.c.Unknown(); why != tc.why {
				t.Errorf("%s: the chain says %q; want %q", name, why, tc.why)
			}
			if read.c.AnySize() {
				t.Errorf("%s: read alike at every size, so it proves nothing here", name)
			}
			var restarted []string
			if replied {
				restarted = []string{rhBatchTake}
			}
			got := rhRead(t, "2.1.330", true, lines, rhAskBatch)
			rhWant(t, fmt.Sprintf("%s, replied %t", name, replied), got, nil, restarted, nil)
			if replied == (got.Why != "") {
				t.Errorf("%s, replied %t: why %q", name, replied, got.Why)
			}
		}
	}
}

// A MESSAGE IN A SESSION PAST THE CHAIN'S BOUND IS READ WHERE A REPLY FOLLOWED
// IT: the chain files nothing past its bound, so the job's own records are the
// ones it lacks, and the pair is followed without it.
//
// Mutation: follow a pair through the chain's records, and this goes red.
func TestAMessageInASessionPastTheChainsBoundIsReadWhereAReplyFollowedIt(t *testing.T) {
	t.Parallel()
	past := append(slices.Clone(rcPlain), strings.Replace(rcRetry(2, 3, 2000, ""), `"retractedMessageUuids":[]`,
		`"retractedMessageUuids":[`+strings.Repeat(rcQuoted(9999)+",", threadChainMaxRecords)+rcQuoted(9999)+`]`, 1))
	for _, replied := range []bool{true, false} {
		lines := rhJob(past, 3, replied)
		if why, _ := rcChain(t, "", lines...).c.Unknown(); why != whyBound {
			t.Fatalf("the chain says %q; want %q", why, whyBound)
		}
		var restarted []string
		if replied {
			restarted = []string{rhBatchTake}
		}
		rhWant(t, fmt.Sprintf("replied %t", replied), rhRead(t, "2.1.330", true, lines, rhAskBatch), nil, restarted, nil)
	}
}

// NO REPLY BUT ONE THE MESSAGE'S OWN REQUEST BROUGHT PROVES IT READ, in a
// session no pair is held in: not one on another branch, one the harness wrote
// or marks an API's error, one a mod wrote, a later piece of the reply the hook
// ran after, one a restart or a clearing of tool results lies before, one
// withdrawn, nor one after the message itself was.
//
// Mutation: drop any one check of [hookReading.answer], [hookReading.follow] or
// [hookReading.withdraw], and its case goes red.
func TestNoReplyButOneTheMessagesOwnRequestBroughtProvesItRead(t *testing.T) {
	t.Parallel()
	torn := append(slices.Clone(rcPlain), rcReply(2, 3, "msg_torn", 1500, rcSaid("half"))[:180])
	// The pair's context is record 9, the job's call record 5, its result 6.
	job := rhJob(torn, 2, false)
	const pair, call = 9, 5
	n := len(job) + 1
	if n != pair+1 {
		t.Fatalf("the job is %d records; want its pair's context last, record %d", n-1, pair)
	}
	done := func(parent, n int) string { return rcReply(parent, n, fmt.Sprintf("msg_%d", n), n*100, rcSaid("done")) }
	piece := rcReply(pair, n, fmt.Sprintf("msg_%d", call), n*100, rcSaid("more of the call's reply"))
	restart := rcSystem(pair, n, n*100, "microcompact_boundary", "")
	const clearing = `{"applied_edits":[{"type":"clear_tool_uses_20250919","cleared_tool_uses":3}]}`
	cleared := rhCleared(clearing)(pair, n, n*100)
	marked := func(marks string) string {
		return ctReplace(t, done(pair, n), `"type":"assistant"`, `"type":"assistant",`+marks)
	}
	for name, tc := range map[string]struct {
		after []string
		read  bool
	}{
		"a reply a mod wrote, no request sent": {[]string{marked(`"answeredWithoutRequest":true`)}, false},
		"a mod's text ahead of a request":      {[]string{marked(`"isUnmetered":true`)}, false},
		"a mod's mark that does not read":      {[]string{marked(`"isUnmetered":"no"`)}, false},
		"a mod's text, then the model's reply": {[]string{marked(`"isUnmetered":true`), done(n, n+1)}, true},
		"a reply marked no mod's":              {[]string{marked(`"answeredWithoutRequest":false,"isUnmetered":false`)}, true},
		"the message withdrawn, then a reply":  {[]string{rcFallback(pair, n, n*100, rcQuoted(pair)), done(n, n+1)}, false},
		"a reply, then the message withdrawn":  {[]string{done(pair, n), rcFallback(n, n+1, (n+1)*100, rcQuoted(pair))}, true},
		"a reply, a clearing, that reply withdrawn, then another": {[]string{done(pair, n),
			rhCleared(clearing)(n, n+1, (n+1)*100), rcFallback(n+1, n+2, (n+2)*100, rcQuoted(n)), done(n+2, n+3)}, false},
		"a reply under the pair": {[]string{done(pair, n)}, true},
		"a reply under a record the harness hung under the pair": {[]string{rcAttach(pair, n, n*100, rcNote),
			done(n, n+1)}, true},
		"a reply on another branch":               {[]string{done(call+1, n)}, false},
		"a reply under a parent naming no record": {[]string{done(rcNowhere, n)}, false},
		"a reply the harness wrote": {[]string{ctReplace(t, done(pair, n), `"model":"claude-sonnet-4-5"`,
			`"model":"<synthetic>"`)}, false},
		"an API's error": {[]string{ctReplace(t, done(pair, n), `"type":"assistant"`,
			`"type":"assistant","isApiErrorMessage":true`)}, false},
		"an API's error, then a reply under it": {[]string{ctReplace(t, done(pair, n), `"type":"assistant"`,
			`"type":"assistant","isApiErrorMessage":true`), done(n, n+1)}, true},
		"a later piece of the reply before":        {[]string{piece}, false},
		"that piece, then a reply under it":        {[]string{piece, done(n, n+1)}, true},
		"a restart before the reply":               {[]string{restart, done(n, n+1)}, false},
		"a reply that cleared tool results":        {[]string{cleared, done(n, n+1)}, false},
		"a sidechain's reply":                      {[]string{ctReplace(t, done(pair, n), `"isSidechain":false`, `"isSidechain":true`)}, false},
		"a reply withdrawn":                        {[]string{done(pair, n), rcFallback(pair, n+1, (n+1)*100, rcQuoted(n))}, false},
		"a reply withdrawn, then another":          {[]string{done(pair, n), rcFallback(pair, n+1, (n+1)*100, rcQuoted(n)), done(n+1, n+2)}, true},
		"a reply kept where a later one withdrawn": {[]string{done(pair, n), done(n, n+1), rcFallback(n, n+2, (n+2)*100, rcQuoted(n+1))}, true},
		"a reply under a uuid given again elsewhere": {[]string{rcAttach(pair, n, n*100, rcNote),
			strings.Replace(rcAttach(call, n+1, (n+1)*100, rcNote), rcUUID(n+1), rcUUID(n), 1), done(n, n+2)}, false},
	} {
		var restarted []string
		if tc.read {
			restarted = []string{rhBatchTake}
		}
		rhWant(t, name, rhRead(t, "2.1.330", true, append(slices.Clone(job), tc.after...), rhAskBatch), nil, restarted, nil)
	}
}

// A MESSAGE A COMPACTION KEPT WHOLE IS READ BY A REPLY AFTER IT, AND NO OTHER
// (#3526): one whose words the boundary names, a batch's with the tool result it
// rides, since every request after that boundary carries them (measured on
// 2.1.330 and 2.1.358, compacted by count, for a refused prompt and by hand).
// Where the boundary names it in part or in a form not known, or a later restart
// or clearing may have dropped it, it stays undecided and is told again.
//
// Mutation: drop any one condition of [hookReading.keep], or follow the boundary
// for a pair it does not name, and a case goes red.
func TestAMessageACompactionKeptWholeIsReadByAReplyAfterIt(t *testing.T) {
	t.Parallel()
	for _, event := range []struct {
		name, hook, firing, take string
		ask                      sandbox.AskedTake
	}{{"a batch's", rhBatch, rhBatchFire, rhBatchTake, rhAskBatch}, {"a Stop's", rhStop, rhStopFire, rhStopTake, rhAskStop}} {
		stop := event.hook == rhStop
		job := rhOn(rcPlain, rhCall("j1"), rhPair(event.hook, event.firing, event.take))
		// The call is record 3, its result 4, the pair's context 7, the next n.
		const call, result, context, n = 3, 4, 7, 8
		if len(job) != context {
			t.Fatalf("the job is %d records; want its pair's context last, record %d", len(job), context)
		}
		whole := []int{call, result, context}
		done := func(parent, n int) string { return rcReply(parent, n, fmt.Sprintf("msg_%d", n), n*100, rcSaid("done")) }
		// compacted is a compaction of metadata at record at, its summary after it.
		compacted := func(at int, metadata string) []string {
			return []string{rcBoundary(at, at*100, metadata), rcSummary(at, at+1, (at+1)*100)}
		}
		restart := func(parent, n int) string { return rcSystem(parent, n, n*100, "microcompact_boundary", "") }
		cleared := rhCleared(`{"applied_edits":[{"type":"clear_tool_uses_20250919","cleared_tool_uses":3}]}`)
		const none = `{"trigger":"auto"}`
		for name, tc := range map[string]struct {
			after [][]string
			read  bool
		}{
			"kept, then a reply":    {[][]string{compacted(n, rcKeeping(n+1, whole...)), {done(n+1, n+2)}}, true},
			"kept, and no reply":    {[][]string{compacted(n, rcKeeping(n+1, whole...))}, false},
			"kept, named by a list": {[][]string{compacted(n, rcListing(n+1, whole...)), {done(n+1, n+2)}}, true},
			"kept, the thread going on under the records kept, as after a person's": {[][]string{
				compacted(n, rcKeeping(n+1, whole...)), {rcPrompt(context, n+2, (n+2)*100), done(n+2, n+3)}}, true},
			"kept by two compactions, then a reply": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				compacted(n+2, rcKeeping(n+3, whole...)), {done(n+3, n+4)}}, true},
			"kept, a reply on no branch of the compaction's": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				{done(call, n+2)}}, false},
			"nothing kept": {[][]string{compacted(n, none), {done(n+1, n+2)}}, false},
			"a list of none": {[][]string{compacted(n, `{"preservedMessages":{"anchorUuid":"`+rcUUID(n+1)+`","uuids":[]}}`),
				{done(n+1, n+2)}}, false},
			// As a `/compact` of its own leaves it (measured on 2.1.330 and 2.1.358).
			"a later record kept alone, the thread going on under it and so under the message": {[][]string{
				{rcAttach(context, n, n*100, rcNote)}, compacted(n+1, rcKeeping(n+2, n)), {done(n, n+3)}}, false},
			"its tool result kept, its words not": {[][]string{compacted(n, rcKeeping(n+1, call, result)),
				{done(n+1, n+2)}}, false},
			"its words kept, its tool result not": {[][]string{compacted(n, rcKeeping(n+1, call, context)),
				{done(n+1, n+2)}}, stop},
			"kept, an entry of the list no record's": {[][]string{compacted(n, ctReplace(t, rcListing(n+1, whole...),
				rcQuoted(call), `"x"`)), {done(n+1, n+2)}}, false},
			"kept, the list unreadable past them": {[][]string{compacted(n, ctReplace(t, rcListing(n+1, whole...),
				`]}}`, `,7]}}`)), {done(n+1, n+2)}}, false},
			"kept, named by a segment alone": {[][]string{compacted(n, rcSegment(n+1, call, context)),
				{done(n+1, n+2)}}, false},
			"kept, then a compaction that names nothing": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				compacted(n+2, none), {done(n+3, n+4)}}, false},
			"kept, then a compaction that keeps another record": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				compacted(n+2, rcKeeping(n+3, n+1)), {done(n+3, n+4)}}, false},
			"nothing kept, then a compaction that names it": {[][]string{compacted(n, none),
				compacted(n+2, rcKeeping(n+3, whole...)), {done(n+3, n+4)}}, false},
			"kept, then a restart": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				{restart(n+1, n+2), done(n+2, n+3)}}, false},
			"a restart, then kept": {[][]string{{restart(context, n)}, compacted(n+1, rcKeeping(n+2, whole...)),
				{done(n+2, n+3)}}, false},
			// Built by hand, never seen: no scene brought Claude Code to clear results
			// after a compaction, so this is no recording of what it writes there.
			"kept, then tool results cleared": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				{cleared(n+1, n+2, (n+2)*100), done(n+2, n+3)}}, stop},
			"kept, then withdrawn": {[][]string{compacted(n, rcKeeping(n+1, whole...)),
				{rcFallback(n+1, n+2, (n+2)*100, rcQuoted(context)), done(n+2, n+3)}}, false},
		} {
			var restarted []string
			if tc.read {
				restarted = []string{event.take}
			}
			lines := append(slices.Clone(job), slices.Concat(tc.after...)...)
			rhWant(t, event.name+" pair, "+name, rhRead(t, "2.1.358", true, lines, event.ask), nil, restarted, nil)
		}
	}
	// ONE BOUNDARY, TWO PAIRS: the one it names is read, the one it does not is not.
	both := rhOn(rcPlain, rhCall("j1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), rhPair(rhStop, rhStopFire, rhStopTake))
	n := len(both) + 1
	both = append(both, rcBoundary(n, n*100, rcKeeping(n+1, n-1)), rcSummary(n, n+1, (n+1)*100),
		rcReply(n+1, n+2, "msg_after", (n+2)*100, rcSaid("done")))
	rhWant(t, "two pairs, the later kept", rhRead(t, "2.1.358", true, both, rhAskBatch, rhAskStop), nil,
		[]string{rhStopTake}, nil)
}

// A READING FOLLOWS A BOUNDED NUMBER OF RECORDS UNDER A MESSAGE, whatever the
// thread hangs there, and drops no other message's.
//
// Mutation: follow without [takeFollowMax], or count one take's records against
// another's, and this goes red.
func TestAReadingFollowsABoundedNumberOfRecordsUnderAMessage(t *testing.T) {
	t.Parallel()
	torn := append(slices.Clone(rcPlain), rcReply(2, 3, "msg_torn", 1500, rcSaid("half"))[:180])
	notes := func(records int) []rhRecord { return slices.Repeat([]rhRecord{rhAttach(rcNote)}, records) }
	later := sandbox.AskedTake{Take: rhLaterTake, Boundary: types.SteerBoundaryToolBatch}
	for _, tc := range []struct {
		notes     int
		restarted []string
	}{{takeFollowMax - 1, []string{rhBatchTake, rhLaterTake}}, {takeFollowMax, []string{rhLaterTake}}} {
		lines := rhOn(rhJob(torn, 2, false), notes(tc.notes), rhCall("j2"), rhPair(rhBatch, rhLaterFire, rhLaterTake),
			[]rhRecord{rhReply(rcSaid("done"))})
		rhWant(t, fmt.Sprintf("%d records before the reply", tc.notes), rhRead(t, "2.1.330", true, lines, rhAskBatch,
			later), nil, tc.restarted, nil)
	}
}

// rhC1 is what readMainThread answers of row c1's main thread
// (testdata/claude/2.1.330/holdings/c1, measured): note A at a batch, answered
// by the next reply, an auto-compaction, then note B at a batch, its reply
// after; padded past 5 MiB, as c1's dispatch and prune rows padded its brief,
// where padded.
func rhC1(t *testing.T, padded bool) sandbox.TakeReceipts {
	t.Helper()
	return rhRead(t, "2.1.330", true, rhC1Lines(t, padded), sandbox.AskedTake{Take: rhC1A,
		Boundary: types.SteerBoundaryToolBatch}, sandbox.AskedTake{Take: rhC1B, Boundary: types.SteerBoundaryToolBatch})
}

// rhC1Lines is c1's main thread, its brief padded past 5 MiB where padded.
func rhC1Lines(t *testing.T, padded bool) []string {
	t.Helper()
	lines := rhProbeWhole(t, "2.1.330/holdings/c1/projects/crewlet/5e55100a-0000-4000-8000-000000000162.jsonl")
	if padded {
		lines[2] = ctReplace(t, lines[2], `"content":"Do the task.`,
			`"content":"Do the task. PAD`+strings.Repeat("p", 6_000_000))
	}
	return lines
}

// The takes of c1's notes A and B, and the line of its boundary.
const (
	rhC1A, rhC1B = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000b2"
	rhC1Boundary = 38
)

// A NOTE TAKEN AFTER A COMPACTION IS CONFIRMED ON THE SMALL PATH (#1532): c1's
// thread, resumed small by 2.1.310, 2.1.322 and 2.1.330, handed the summary,
// the kept segment and note B, never A (measured). B's pair, after the last
// boundary, is held; A's, before it and answered, restarted.
//
// Mutation: bind the thread to the small path at a boundary again, and both
// go undecided.
func TestANoteTakenAfterACompactionIsConfirmedOnTheSmallPath(t *testing.T) {
	t.Parallel()
	rhWant(t, "c1, small", rhC1(t, false), []string{rhC1B}, []string{rhC1A}, nil)
}

// A NOTE TAKEN AFTER A COMPACTION IS CONFIRMED PAST FIVE MEBIBYTES BY THE
// DISPATCH (#1532): c1's thread padded past 5 MiB, resumed by each release's
// default large-file reader, handed what the small path does past the last
// boundary (measured), so B is held, A restarted.
//
// Mutation: answer a thread past the bound only where it is path-free whole,
// and both go undecided.
func TestANoteTakenAfterACompactionIsConfirmedPastFiveMebibytesByTheDispatch(t *testing.T) {
	t.Parallel()
	rhWant(t, "c1, past 5 MiB", rhC1(t, true), []string{rhC1B}, []string{rhC1A}, nil)
}

// A NOTE TAKEN AFTER A COMPACTION IS CONFIRMED PAST FIVE MEBIBYTES BY THE
// PRUNE (#1532): c1's padded thread, resumed under
// CLAUDE_CODE_DISABLE_PRECOMPACT_SKIP=1, handed what the dispatch did
// (measured on each release): the chain answers both readers alike, so B is
// held, A restarted, and the records before the boundary are no answer past
// the bound.
//
// Mutation: hand a record before the last boundary of a thread past the
// bound, and a line before it reads as handed.
func TestANoteTakenAfterACompactionIsConfirmedPastFiveMebibytesByThePrune(t *testing.T) {
	t.Parallel()
	rhWant(t, "c1, pruned", rhC1(t, true), []string{rhC1B}, []string{rhC1A}, nil)
	read := rcChain(t, "", rhC1Lines(t, true)...)
	for n, h := range read.handles {
		if n < rhC1Boundary && read.c.Handed(h) != handedUnknown {
			t.Errorf("line %d, before the boundary, answers %s; want %s", n, read.c.Handed(h), handedUnknown)
		}
	}
}

// NO TAKE IS HELD FOR A RELEASE THE RESUME WAS NOT READ IN, AND A REPLY PROVES
// ONE READ ON ANY: what a resume hands is known of the releases read alone, and
// a reply under a take's pair says the model had it whatever wrote the thread.
//
// Mutation: hold a pair without asking its release, or read no thread of one
// whose resume was not read, and a case goes red.
func TestNoTakeIsHeldForAReleaseTheResumeWasNotReadIn(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"2.1.300", "2.1.309", ""} {
		got := rhRead(t, release, true, rhBase(), rhAskBatch, rhAskStop, rhAskUntaken)
		rhWant(t, "release "+release, got, nil, []string{rhBatchTake}, nil)
		if !strings.Contains(got.Why, "the oldest whose resume was read") {
			t.Errorf("release %q: why %q; want the release named", release, got.Why)
		}
	}
}

// A RUN ON THE PINNED RELEASE CONFIRMS ITS HOOK TAKES: the session Claude
// Code 2.1.330, the release the runner pins, wrote for a run that handed one note at a batch and one at Stop, each
// answered, and which 2.1.330 resumed with both notes in its first request
// (testdata/claude/2.1.330/holdings/n1, measured), holds both takes once its
// job's harness ended, so its notes are confirmed read.
//
// Mutation: raise the oldest release whose resume was read past 2.1.330, and
// both takes read as restarted.
func TestAPinnedReleaseRunConfirmsItsHookTakes(t *testing.T) {
	t.Parallel()
	const batch, stop = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000b2"
	got := rhRead(t, "2.1.330", true,
		rhProbeWhole(t, "2.1.330/holdings/n1/projects/crewlet/5e55100a-0000-4000-8000-000000000160.jsonl"),
		sandbox.AskedTake{Take: batch, Boundary: types.SteerBoundaryToolBatch},
		sandbox.AskedTake{Take: stop, Boundary: types.SteerBoundaryFinish})
	rhWant(t, "2.1.330's n1", got, []string{batch, stop}, nil, nil)
}

// A READ ASKED MORE TAKES THAN A HOOK RECORD NAMES ANSWERS, AND COUNTS: past
// what a record's masks hold, every take is undecided with why, and the
// count is read as the count alone reads it, never a panic that answers
// nothing on every retry.
//
// Mutation: hand the walk every take asked, and this goes red.
func TestAReadAskedMoreTakesThanAHookRecordNamesAnswers(t *testing.T) {
	t.Parallel()
	raw := cntThread(rhBase()...)
	var alone resumedReading
	walkThread(t.Context(), strings.NewReader(raw), threadPlainMax, testPass(t), &alone)
	takes := []sandbox.AskedTake{rhAskBatch, rhAskStop}
	for i := len(takes); i <= maxAskedTakes; i++ {
		takes = append(takes, sandbox.AskedTake{Take: rcUUID(500 + i), Boundary: types.SteerBoundaryToolBatch})
	}
	box, paths := cntBox(raw, nil)
	got := ClaudeCode{}.readMainThread(t.Context(), box, paths, sandbox.MainThreadAsk{Session: ctSession,
		Release: "2.1.322", Count: true, Takes: takes, Ended: true})
	rhWant(t, fmt.Sprintf("%d takes", len(takes)), got.Receipts, nil, nil, nil)
	if got.Receipts.Why == "" || !reflect.DeepEqual(got.Count, alone.count(0)) {
		t.Errorf("%d takes: why %q, count %+v; want why, and the count %+v", len(takes), got.Receipts.Why,
			got.Count, alone.count(0))
	}
}

// ABSENCE IS PROVEN ONLY BY A THREAD THAT MEETS EVERY CONDITION: its harness
// ended it, read whole with no torn piece, unrestarted, another take at the
// same event held, no stray name, every hook record read, and a thread the
// chain places. A held take's own stdout is no stray name.
//
// Mutation: drop any condition, read a held take at the other event, read a
// held take's own stdout as stray, or tell the chain no refused line, and a
// case goes red. Dropping the chain's placing is equivalent: a thread it
// cannot place holds no take, so the held take's condition refuses first.
func TestAbsenceIsProvenOnlyByAThreadThatMeetsEveryCondition(t *testing.T) {
	t.Parallel()
	takes := []sandbox.AskedTake{rhAskBatch, rhAskStop, rhAskUntaken}
	held := []string{rhBatchTake, rhStopTake}
	rhWant(t, "every condition met", rhRead(t, "2.1.322", true, rhBase(), takes...), held, nil,
		[]string{rhUntaken})
	rhWant(t, "a harness that did not end its run", rhRead(t, "2.1.322", false, rhBase(), takes...), held, nil, nil)
	rhWant(t, "another take held at the other event alone", rhRead(t, "2.1.322", true, rhBase(), rhAskBatch,
		rhAskUntaken), []string{rhBatchTake}, nil, nil)
	for name, tc := range map[string]struct {
		lines     func(t *testing.T) []string
		held      []string
		restarted []string
	}{
		"a line that is no record, between the pairs": {lines: func(*testing.T) []string {
			lines := rhBase()
			return slices.Insert(lines, 7, "[1,2]")
		}, held: held},
		"a restart before both pairs": {lines: func(*testing.T) []string {
			return rhChained([]rhRecord{func(parent, n, ms int) string {
				return rcSystem(parent, n, ms, "microcompact_boundary", "")
			}}, rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), []rhRecord{rhReply(rcSaid("done"))},
				rhPair(rhStop, rhStopFire, rhStopTake))
		}, held: held},
		"the untaken take in another firing's stdout": {lines: func(*testing.T) []string {
			lines := rhBase()
			lines[3] = rcAttach(3, 4, 400, rhSuccess(rhBatch, rhBatchFire, rhBatchTake, rhUntaken))
			return lines
		}, held: held},
		"a system message whose firing has no context": {lines: func(*testing.T) []string {
			return append(rhBase(), rcAttach(10, 11, 1100, rhSystem(rhBatch, rhLaterFire, rhLaterTake)))
		}, held: held},
		"a hook record whose event is no string": {lines: func(t *testing.T) []string {
			return append(rhBase(), rcAttach(10, 11, 1100, ctReplace(t, rhSuccess(rhBatch, rhLaterFire),
				`"hookEvent":"PostToolBatch"`, `"hookEvent":7`)))
		}, held: held},
		"a thread the chain cannot place": {lines: func(*testing.T) []string {
			return append(rhBase(), `{"type":"progress","data":{},"sessionId":"`+ctSession+`"}`)
		}, restarted: []string{rhBatchTake}},
	} {
		got := rhRead(t, "2.1.322", true, tc.lines(t), append(slices.Clone(takes),
			sandbox.AskedTake{Take: rhLaterTake, Boundary: types.SteerBoundaryToolBatch})...)
		rhWant(t, name, got, tc.held, tc.restarted, nil)
	}
	box, paths := cntBox(cntThread(rhBase()...)+strings.TrimSuffix(rcPrompt(10, 11, 1100), "}"), nil)
	got := ClaudeCode{}.readMainThread(t.Context(), box, paths, sandbox.MainThreadAsk{Session: ctSession,
		Release: "2.1.322", Takes: takes, Ended: true}).Receipts
	rhWant(t, "a torn last piece", got, held, nil, nil)
}

// AN ASK PAST THE MASKS DECIDES NO TAKE: a row a peer with wider bounds wrote
// may ask more takes than a hook record's masks hold, and the read answers
// none of them, saying why, rather than any it could still tell apart.
//
// Mutation: ask as many of an over-wide ask as the masks hold, and the two pairs
// read as held; ignore the refusal, and the why names no refused ask.
func TestAnAskPastTheMasksDecidesNoTake(t *testing.T) {
	t.Parallel()
	takes := []sandbox.AskedTake{rhAskBatch, rhAskStop}
	for i := len(takes); i <= maxAskedTakes; i++ {
		takes = append(takes, sandbox.AskedTake{Take: rcUUID(300 + i), Boundary: types.SteerBoundaryFinish})
	}
	got := rhRead(t, "2.1.322", true, rhBase(), takes...)
	rhWant(t, fmt.Sprintf("%d asked", len(takes)), got, nil, nil, nil)
	if !strings.Contains(got.Why, errAskedPastMasks.Error()) {
		t.Errorf("%d asked: why %q; want it to name the refused ask", len(takes), got.Why)
	}
	var absent []string
	for _, take := range takes[2:maxAskedTakes] {
		absent = append(absent, take.Take)
	}
	rhWant(t, fmt.Sprintf("%d asked", maxAskedTakes), rhRead(t, "2.1.322", true, rhBase(), takes[:maxAskedTakes]...),
		[]string{rhBatchTake, rhStopTake}, nil, absent)
}

// A HOOK-CANCELLED LINE DENIES NOTHING: a firing past its hook's timeout names
// no take, so it neither proves a take at its event absent nor stands in the
// way of an absence the thread proves otherwise.
//
// Mutation: read a cancelled firing as its event's evidence, and the first
// case goes red; read it as a stray name, and the second does.
func TestAHookCancelledLineDeniesNothing(t *testing.T) {
	t.Parallel()
	later := sandbox.AskedTake{Take: rhLaterTake, Boundary: types.SteerBoundaryToolBatch}
	alone := rhChained(rhCall("x1"), []rhRecord{rhAttach(rhCancelled(rhBatch, rhLaterFire)),
		rhReply(rcSaid("done"))}, rhPair(rhStop, rhStopFire, rhStopTake))
	rhWant(t, "a cancelled firing alone at its event", rhRead(t, "2.1.322", true, alone, later, rhAskStop),
		[]string{rhStopTake}, nil, nil)
	beside := rhChained(rhCall("x1"), rhPair(rhBatch, rhBatchFire, rhBatchTake), rhCall("x2"),
		[]rhRecord{rhAttach(rhCancelled(rhBatch, rhLaterFire)), rhReply(rcSaid("done"))},
		rhPair(rhStop, rhStopFire, rhStopTake))
	rhWant(t, "a cancelled firing beside a held take", rhRead(t, "2.1.322", true, beside, rhAskBatch, later,
		rhAskStop), []string{rhBatchTake, rhStopTake}, nil, []string{rhLaterTake})
}

// rhOpens is a box that counts the files opened through it.
type rhOpens struct {
	*sandbox.FakeSandbox
	opens int
}

func (b *rhOpens) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	b.opens++
	return b.FakeSandbox.OpenFile(ctx, p)
}

// ONE WALK READS THE THREAD FOR THE COUNT AND THE RECEIPTS: one open, its
// bytes streamed once, the count as the count alone reads it, and the takes
// held; a count marked before the walk, or not asked, still reads the takes.
//
// Mutation: open the thread again for the receipts, or end the read at the
// count's mark, and a case goes red.
func TestOneWalkReadsTheThreadForTheCountAndTheReceipts(t *testing.T) {
	t.Parallel()
	raw := cntThread(rhProbe(t, ctProbeThreads[1])...)
	var alone resumedReading
	walkThread(t.Context(), strings.NewReader(raw), threadPlainMax, testPass(t), &alone)
	takes := []sandbox.AskedTake{{Take: ctProbeBatchTake, Boundary: types.SteerBoundaryToolBatch}, {Take: ctProbeStopTake, Boundary: types.SteerBoundaryFinish}}
	saved, _ := claudePrecompact(ctSession)
	for name, tc := range map[string]struct {
		count bool
		files map[string]string
		want  *sandbox.ResumedCount
	}{
		"the count beside the takes":   {count: true, want: alone.count(0)},
		"a count marked before a walk": {count: true, files: map[string]string{saved[0]: "{}"}, want: &sandbox.ResumedCount{Mark: sandbox.CountPrecompact}},
		"no count asked":               {},
	} {
		fake, paths := cntBox(raw, tc.files)
		box := &rhOpens{FakeSandbox: fake}
		got := ClaudeCode{}.readMainThread(t.Context(), box, paths, sandbox.MainThreadAsk{Session: ctSession,
			Release: "2.1.322", Count: tc.count, Takes: takes, Ended: true})
		if box.opens != 1 || fake.Delivered() != int64(len(raw)) {
			t.Errorf("%s: %d opens streamed %d bytes of a %d-byte thread; want one, once", name, box.opens,
				fake.Delivered(), len(raw))
		}
		if !reflect.DeepEqual(got.Count, tc.want) {
			t.Errorf("%s: the count is %+v; want %+v", name, got.Count, tc.want)
		}
		rhWant(t, name, got.Receipts, []string{ctProbeBatchTake, ctProbeStopTake}, nil, nil)
	}
	if got := (ClaudeCode{}).readMainThread(t.Context(), sandbox.NewFakeSandbox("box-none"), Paths{},
		sandbox.MainThreadAsk{Session: ctSession, Release: "2.1.322"}); !reflect.DeepEqual(got,
		sandbox.MainThreadReading{}) {
		t.Errorf("a read asking nothing answers %+v; want no reading", got)
	}
}
