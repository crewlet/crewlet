package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotFixture is testdata/copilot/1.0.129/<name>: a real Copilot 1.0.129
// run's stream or events.jsonl, against a stand-in model (its BYOK variables)
// and a stand-in bridge, with the vendor's own prompt text replaced
// (`[the vendor's text, not kept in this fixture]`) and every other byte as the
// harness wrote it.
func copilotFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "copilot", "1.0.129", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// copilotScriptUsage is what a run's script adds to its stream once its harness
// exits ([copilotUsage]), run under sh over events, a session's events.jsonl,
// that held before lines and no rotated file when the run started
// ([copilotJournalAtLaunch]'s el and en).
func copilotScriptUsage(t *testing.T, events []byte, before int) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(file, events, 0o600); err != nil {
		t.Fatal(err)
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	script := "ev=" + shellword.Quote(file) + " el=" + strconv.Itoa(before) + " en=0\n" + copilotUsage()
	out, err := exec.Command(sh, "-c", script).Output()
	if err != nil {
		t.Fatalf("the usage part of the script failed: %v", err)
	}
	return recordsAdded(t, out)
}

// copilotScriptUsageOver is [copilotScriptUsage] over a session directory that
// held launch, files by name, when the run started ([copilotJournalAtLaunch]),
// and holds after once its harness exited.
func copilotScriptUsageOver(t *testing.T, launch, after map[string][]byte) []byte {
	t.Helper()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	run := func(files map[string][]byte, script string) []byte {
		dir := t.TempDir()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command(sh, "-c", "ev="+shellword.Quote(filepath.Join(dir, "events.jsonl"))+"\n"+
			script).Output()
		if err != nil {
			t.Fatalf("the script failed: %v", err)
		}
		return out
	}
	kept := strings.Fields(string(run(launch, copilotJournalAtLaunch()+`echo "$el" "$en"`)))
	if len(kept) != 2 {
		t.Fatalf("the launch kept %q, want a line count and a file number", kept)
	}
	return recordsAdded(t, run(after, "el="+kept[0]+" en="+kept[1]+"\n"+copilotUsage()))
}

// copilotCollected is what a run whose harness wrote stream and whose session
// is events leaves in its result file: the stream, then the script's usage.
func copilotCollected(t *testing.T, stream, events string, before int) []byte {
	t.Helper()
	return append(copilotFixture(t, stream), copilotScriptUsage(t, copilotFixture(t, events), before)...)
}

// The run's answer is its last root message, and its spend the usage records
// its own process wrote, read after the script's mark.
//
// Mutation: read the answer off the `result` line, or sum the records without
// the mark — the case fails.
func TestACopilotRunsAnswerAndSpendAreItsOwn(t *testing.T) {
	dec := &copilotEvents{}
	if err := eachLine(bytes.NewReader(copilotCollected(t, "tool.stream.jsonl", "tool.events.jsonl", 0)), dec,
		maxLineBytes); err != nil {
		t.Fatal(err)
	}
	res := dec.Result()
	if !res.Success || res.Text != "ANSWER after tool" {
		t.Fatalf("result = %+v, want the success the run's last root message said", res)
	}
	if res.SessionID != "11111111-1111-4111-8111-111111111111" {
		t.Errorf("session = %q, want the stream's own", res.SessionID)
	}
	// Two requests: 1001+1002 prompt tokens with 500 cached read and 7 written
	// each, 11+12 output — what the stand-in model answered and Copilot recorded.
	spent, stated := dec.runSpend()
	if !stated {
		t.Fatal("the run's spend was not stated, and the script marked its usage")
	}
	charged := spent.on(sandbox.Result{})
	if charged.InputTokens != 2003 || charged.CacheReadTokens != 1000 || charged.CacheWriteTokens != 14 ||
		charged.OutputTokens != 23 || charged.CostUSD != 0 {
		t.Errorf("charged %+v, want input 2003 (the cache inside it), cache 1000/14, output 23, no price", charged)
	}
	if res.Turns != 2 || dec.reportedWindow() != 128000 {
		t.Errorf("turns %d, window %d; want the two requests and their 128000-token prompt budget",
			res.Turns, dec.reportedWindow())
	}
	if !strings.Contains(res.Transcript, "crewlet-echo") {
		t.Errorf("the transcript names no call:\n%s", res.Transcript)
	}
}

// A run this runner launched end to end (the engine's own rendered script,
// settings, instructions and extension, in a box against the stand-ins, a note
// sent while its tool ran) reads as its answer and its own spend off the result
// file its script left, and the note as held off its session's record.
//
// Mutation: read the script's usage mark as no mark, or confirm a note off
// another clientTurnId — the case fails.
func TestALaunchedCopilotRunReadsAsItsAnswerSpendAndNote(t *testing.T) {
	res := (Copilot{}).Parse(copilotFixture(t, "launched.result.jsonl"))
	if !res.Success || res.Text != "ANSWER saw note" {
		t.Fatalf("result = %+v, want the answer to the note", res)
	}
	if res.InputTokens != 2003 || res.CacheReadTokens != 1000 || res.CacheWriteTokens != 14 || res.OutputTokens != 23 {
		t.Errorf("charged in %d (cache %d/%d), out %d; want 2003 (1000/14), 23", res.InputTokens,
			res.CacheReadTokens, res.CacheWriteTokens, res.OutputTokens)
	}
	if !strings.Contains(res.Transcript, "[steer]") {
		t.Errorf("the transcript does not show the note:\n%s", res.Transcript)
	}
	held, err := copilotNotesHeld(t.Context(), bytes.NewReader(copilotFixture(t, "launched.events.jsonl")),
		served("msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
		t.Fatalf("held = %v (%v), want the note", held, err)
	}
}

// A usage record before the script's mark is not charged: one Copilot
// printed itself would be counted twice beside the script's. A stream with no
// mark states no spend.
//
// Mutation: count a record whatever came before it — the case fails.
func TestACopilotUsageRecordBeforeTheMarkIsNotCharged(t *testing.T) {
	events := copilotFixture(t, "tool.events.jsonl")
	unmarked := append(copilotFixture(t, "tool.stream.jsonl"), events...)
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(unmarked), dec, maxLineBytes)
	if spent, stated := dec.runSpend(); stated || spent != (runSpend{}) {
		t.Fatalf("spend %+v stated %v, want none stated with no mark", spent, stated)
	}
	dec = &copilotEvents{}
	_ = eachLine(bytes.NewReader(append(unmarked, copilotScriptUsage(t, events, 0)...)), dec, maxLineBytes)
	spent, _ := dec.runSpend()
	if got := spent.on(sandbox.Result{}); got.InputTokens != 2003 || got.OutputTokens != 23 {
		t.Fatalf("charged %+v, want the two records after the mark alone (2003 in, 23 out)", got)
	}
}

// A continued session's usage is the run's own: the records this process
// wrote, never the session's earlier processes'.
//
// Mutation: take every record of the file, and the case fails.
func TestACopilotContinuedRunIsChargedItsOwnRequestsAlone(t *testing.T) {
	events := copilotFixture(t, "resumed.events.jsonl")
	// The first process wrote 36 lines (its two requests); the resume one.
	out := copilotScriptUsage(t, events, 36)
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(out), dec, maxLineBytes)
	spent, _ := dec.runSpend()
	if got := spent.on(sandbox.Result{}); got.InputTokens != 1003 || got.OutputTokens != 13 || dec.requests != 1 {
		t.Fatalf("charged %+v over %d requests, want the resume's one request (1003 in, 13 out)", got, dec.requests)
	}
	// AND A PROCESS THAT WROTE NO START OF ITS OWN is charged nothing, never
	// the run before it.
	none := copilotScriptUsage(t, events, 55)
	dec = &copilotEvents{}
	_ = eachLine(bytes.NewReader(none), dec, maxLineBytes)
	if spent, stated := dec.runSpend(); !stated || spent != (runSpend{}) {
		t.Fatalf("a run that wrote no start was charged %+v (stated %v), want nothing, stated", spent, stated)
	}
}

// A run whose journal Copilot rotated (COPILOT_SESSION_EVENT_LOG_ROTATION_BYTES
// at 8000, 1.0.129) is charged every request it made: those the rotation moved
// to a numbered file, past what the file held at launch, and those after it in
// the new head, whose copies hold no usage record and may number fewer lines
// than the launch's head did. A file numbered no higher than the last at launch
// is an earlier run's and is not read again.
//
// Mutation: read events.jsonl alone, read the files numbered at launch too,
// keep no highest file at launch, skip the launch's line count in every file,
// or in the first file holding a line: a case fails.
func TestARotatedCopilotRunIsChargedEveryRequestItMade(t *testing.T) {
	fx := func(name string) []byte { return copilotFixture(t, name) }
	// The lines a file held when the run began: an archive opens with the
	// head it moved, byte for byte (measured).
	first := func(b []byte, n int) []byte {
		rest := b
		for range n {
			_, rest, _ = bytes.Cut(rest, []byte("\n"))
		}
		return b[:len(b)-len(rest)]
	}
	// One session run three times, rotating past the bound in its first run
	// and again in its third (the second's rotation deferred, as Copilot
	// defers one whose head its copies would mostly fill).
	archive, head := fx("rotated-mid.events.1.jsonl"), fx("rotated-mid.events.jsonl")
	resumed := fx("rotated-mid.resumed.events.jsonl")
	// A resume that rotated as it began, then compacted and made 6 requests:
	// the 180 lines the head held at launch open events.1.jsonl, and the new
	// head holds all 6 within its first 180 lines.
	compacted, compactedHead := fx("compacted-resume-rotated.events.1.jsonl"), fx("compacted-resume-rotated.events.jsonl")
	// A first run's 120 lines, its 9 requests in them, and the head a rotation
	// after its last request would write: the journal link, then a copy of
	// every line but the usage records.
	whole := first(fx("resumed-rotated.events.1.jsonl"), 120)
	bare := first(fx("resumed-rotated.events.jsonl"), 1)
	for line := range bytes.Lines(whole) {
		if !bytes.HasPrefix(line, []byte(`{"type":"session.usage_record"`)) {
			bare = append(bare, line...)
		}
	}
	for _, tc := range []struct {
		name                string
		launch, after       map[string][]byte
		requests, in, cache int
		write, out          int
	}{
		// A new session rotated past the bound before its last request: 8 of
		// its 9 in events.1.jsonl, the last in the new head.
		{"rotated mid-run", nil, map[string][]byte{"events.1.jsonl": archive, "events.jsonl": head},
			9, 9045, 4500, 63, 135},
		// A resume of a rotated session, whose events.1.jsonl is the first run's.
		{"resumed after a rotation", map[string][]byte{"events.1.jsonl": archive, "events.jsonl": head},
			map[string][]byte{"events.1.jsonl": archive, "events.jsonl": resumed}, 9, 9126, 4500, 63, 216},
		// Its third run rotated again: the head it began with, 182 lines, opens
		// events.2.jsonl, and the head links to it.
		{"a second rotation", map[string][]byte{"events.1.jsonl": archive, "events.jsonl": resumed},
			map[string][]byte{"events.1.jsonl": archive, "events.2.jsonl": fx("rotated-twice.events.2.jsonl"),
				"events.jsonl": fx("rotated-twice.events.jsonl")}, 9, 9207, 4500, 63, 297},
		// A resume rotated as it began: the 120 lines its head held at launch,
		// the first run's, open events.1.jsonl, and its 9 requests follow.
		{"a resume rotated as it began", map[string][]byte{"events.jsonl": first(fx("resumed-rotated.events.1.jsonl"), 120)},
			map[string][]byte{"events.1.jsonl": fx("resumed-rotated.events.1.jsonl"),
				"events.jsonl": fx("resumed-rotated.events.jsonl")}, 9, 9126, 4500, 63, 216},
		// Its 6 records and its compaction's (1017 in, 500 and 7 cached, 27 out).
		{"a resume rotated, then compacted", map[string][]byte{"events.jsonl": first(compacted, 180)},
			map[string][]byte{"events.1.jsonl": compacted, "events.jsonl": compactedHead}, 6, 7126, 3500, 49, 196},
		// BUILT, as no 1.0.129 recording rotates there: a rotation after the
		// run's last request, all 9 in events.1.jsonl and none in the new head.
		{"rotated after its last request", nil, map[string][]byte{"events.1.jsonl": whole, "events.jsonl": bare},
			9, 9045, 4500, 63, 135},
		// BUILT: the archive of the launch's head empty, the head read whole.
		{"an empty archive", map[string][]byte{"events.jsonl": first(compacted, 180)},
			map[string][]byte{"events.1.jsonl": nil, "events.jsonl": compactedHead}, 6, 7126, 3500, 49, 196},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copilotCharged(t, copilotScriptUsageOver(t, tc.launch, tc.after),
				tc.requests, tc.in, tc.cache, tc.write, tc.out)
		})
	}
}

// copilotCharged fails t unless usage, a run's script's usage part, charges requests
// requests: in prompt tokens, cache read and written, and out.
func copilotCharged(t *testing.T, usage []byte, requests, in, cache, write, out int) {
	t.Helper()
	dec := &copilotEvents{}
	if err := eachLine(bytes.NewReader(usage), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	spent, stated := dec.runSpend()
	got := spent.on(sandbox.Result{})
	if !stated || dec.requests != requests || got.InputTokens != in || got.CacheReadTokens != cache ||
		got.CacheWriteTokens != write || got.OutputTokens != out {
		t.Fatalf("charged %+v over %d requests (stated %v), want %d requests: %d in, cache %d/%d, %d out",
			got, dec.requests, stated, requests, in, cache, write, out)
	}
}

// A rate limit is reported as the run's limit line and its terminal event, for
// the entry to sit its plan out.
//
// Mutation: keep no limit line for `rate_limit` — the case fails.
func TestACopilotRateLimitIsReportedAsALimit(t *testing.T) {
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(copilotFixture(t, "ratelimit.stream.jsonl")), dec, maxLineBytes)
	res := dec.Result()
	if res.Success || !strings.Contains(res.Error, "429") {
		t.Fatalf("result = %+v, want a failure saying the 429", res)
	}
	limit := dec.limitReport()
	if !strings.Contains(limit, `"type":"session.error"`) || !strings.Contains(limit, `"errorType":"rate_limit"`) ||
		res.Event != limit {
		t.Fatalf("limit %q, event %q: want the session.error line in both", limit, res.Event)
	}
}

// A run the extension stopped at its cap reads as capped: its line, the abort,
// the aborted idle and exit 1, all four. The same abort without the line (as
// Ctrl+C leaves one, `user_initiated` too) is an abort, not a cap.
//
// Mutation: read a cap off the abort without the line — the second half
// fails; drop the line's arm — the first does.
func TestACopilotRunStoppedAtItsCapReadsAsCapped(t *testing.T) {
	stream := copilotFixture(t, "capped.result.jsonl")
	if !bytes.Contains(stream, []byte(copilotCapLine(3))) || !bytes.Contains(stream, []byte(copilotArmedMessage)) {
		t.Fatal("the capped run's result holds no cap line or no extension line")
	}
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(stream), dec, maxLineBytes)
	res := dec.Result()
	if res.Success || !res.StoppedAtCap || !strings.Contains(res.Error, "turn cap of 3") {
		t.Fatalf("result = %+v, want a run capped at 3", res)
	}
	var unlabelled []byte
	for l := range bytes.Lines(stream) {
		if !bytes.Contains(l, []byte(copilotCapMessage)) {
			unlabelled = append(unlabelled, l...)
		}
	}
	dec = &copilotEvents{}
	_ = eachLine(bytes.NewReader(unlabelled), dec, maxLineBytes)
	if res := dec.Result(); res.Success || res.StoppedAtCap || !strings.Contains(res.Error, "aborted") {
		t.Fatalf("an abort with no cap line read as %+v, want an aborted run", res)
	}
}

// A CAPPED RUN ITS SCRIPT HAD TO END IS CAPPED ALL THE SAME: a Copilot that stays after the
// extension's abort prints no exit. Never one whose latest turn ended by itself, though
// the interrupt it was ended with aborts it once more.
//
// Mutations, each red: read a cap off Copilot's own exit alone; read one off any abort.
func TestACappedCopilotRunItsScriptEndedIsCapped(t *testing.T) {
	stream := string(copilotFixture(t, "capped.result.jsonl"))
	exit := regexp.MustCompile(`(?m)^\{"type":"result".*$`).FindString(stream)
	const idle = `"type":"assistant.idle","data":{"aborted":true}`
	if exit == "" || strings.Count(stream, idle) != 1 {
		t.Fatal("the capped run's result holds no exit after one aborted idle")
	}
	over := `{"type":"` + copilotOverEvent + `"}`
	stayed := strings.Replace(stream, exit, over, 1)
	if res := (Copilot{}).Parse([]byte(stayed)); res.Success || !res.StoppedAtCap || !strings.Contains(res.Error, "turn cap of 3") {
		t.Errorf("a capped run its script ended: result = %+v, want a run capped at 3", res)
	}
	rested := strings.Replace(stayed, idle, `"type":"assistant.idle","data":{}}`+"\n{"+idle, 1)
	if res := (Copilot{}).Parse([]byte(rested)); res.StoppedAtCap {
		t.Errorf("a run whose latest turn ended by itself: result = %+v, want no cap", res)
	}
}

// THE SHELLS A COPILOT RUN'S END STOPPED ARE THOSE ITS EXTENSION SAYS RAN: the stream does
// not say that one ended whose prompt was refused, so it alone would name it as stopped,
// a command that had finished. Recorded: two ended so at a spent cap, and Copilot stayed.
//
// Mutations, each red: take the extension's word for a part; pass it over.
func TestACopilotRunNamesOnlyTheShellsItsExtensionSaysRan(t *testing.T) {
	lines := subagentLines(t, Copilot{}, "1.0.129", "unheardboth")
	said := func(shells string) string { return `{"type":"` + copilotShellsEvent + `","shells":[` + shells + `]}` }
	for name, c := range map[string]struct {
		said []string
		want int // the shells named, the last alone where it is one
	}{
		"both had ended": {[]string{said("")}, 0},
		"one ran on":     {[]string{said(`{"id":"1","command":"named as listed"}`)}, 1},
		"nobody says":    {nil, 2},
	} {
		dec := Copilot{}.Events()
		for _, line := range slices.Concat(lines, c.said, []string{`{"type":"` + copilotOverEvent + `"}`}) {
			dec.Line([]byte(line))
		}
		stopped := dec.(shellsStopper).shellsStopped()
		if len(stopped) != c.want || c.want == 1 && !strings.Contains(stopped[0], "/box/sub/gate") {
			t.Errorf("%s: the run says its end stopped %q, want %d", name, stopped, c.want)
		}
		if res := dec.Result(); !res.Success || res.Text != "check-answer-leave" {
			t.Errorf("%s: success %v (%s), answer %q; want the answer it gave", name, res.Success, res.Error, res.Text)
		}
	}
}

// A run the extension stopped because it could not keep its count fails
// saying so: its line, the abort, the aborted idle and exit 1 give that line's
// words, never a cap and never a bare abort.
//
// Mutation: drop the line's arm, and the run reads as aborted with no reason.
func TestACopilotRunStoppedForAnUnkeptCountSaysWhy(t *testing.T) {
	stream := bytes.Replace(copilotFixture(t, "capped.result.jsonl"),
		[]byte(copilotCapMessage+"3 model turns and was stopped"), []byte(copilotUnkeptMessage), 1)
	if !bytes.Contains(stream, []byte(copilotUnkeptMessage)) {
		t.Fatal("the capped run's result holds no cap line to stand the unkept line in for")
	}
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(stream), dec, maxLineBytes)
	res := dec.Result()
	if res.Success || res.StoppedAtCap || res.Error != strings.TrimPrefix(copilotUnkeptMessage, "crewlet: ") {
		t.Fatalf("result = %+v, want a failure saying the count could not be kept", res)
	}
}

// The cap's line alone labels nothing: a run that logged it and answered is
// an answer (forged-cap: an extension that only logged the line).
//
// Mutation: read the line alone as a cap (drop the abort, idle and exit from
// the condition) — the case fails.
func TestACopilotCapLineWithoutAnAbortedExitIsIgnored(t *testing.T) {
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(copilotFixture(t, "forged-cap.stream.jsonl")), dec, maxLineBytes)
	res := dec.Result()
	if !res.Success || res.StoppedAtCap {
		t.Fatalf("result = %+v, want the answer, not a capped run", res)
	}
}

// copilotArmedLine is the line the extension logged once it ran, as the
// launched run's stream holds it.
func copilotArmedLine(t *testing.T) string {
	t.Helper()
	for l := range bytes.Lines(copilotFixture(t, "launched.result.jsonl")) {
		if bytes.Contains(l, []byte(copilotArmedMessage)) {
			return string(l)
		}
	}
	t.Fatal("the launched run's stream holds no extension line")
	return ""
}

// copilotUnarmed is fixture's stream as a run whose extension never ran would
// print it: the recorded run's extension line left out.
func copilotUnarmed(t *testing.T, fixture string) []byte {
	t.Helper()
	var stream []byte
	for l := range bytes.Lines(copilotFixture(t, fixture)) {
		if !bytes.Contains(l, []byte(copilotArmedMessage)) {
			stream = append(stream, l...)
		}
	}
	return stream
}

// A run with a turn cap whose extension never ran (a policy GitHub serves the
// account, a failed load) FAILS, saying so, whatever it
// answered: nothing held it to its cap. The same run with the extension's line
// is the answer it gave.
//
// Mutation: drop the check, or read the cap line as no cap — the first case
// succeeds.
func TestACopilotRunWithACapItsExtensionNeverRanFails(t *testing.T) {
	capped := copilotCapLine(3) + "\n"
	stream := copilotUnarmed(t, "tool.stream.jsonl")
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(append([]byte(capped), stream...)), dec, maxLineBytes)
	if res := dec.Result(); res.Success || !strings.Contains(res.Error, "turn cap of 3") ||
		!strings.Contains(res.Error, "strictPluginOnlyCustomization") {
		t.Fatalf("result = %+v, want a failure saying the cap of 3 was not enforced", res)
	}
	dec = &copilotEvents{}
	_ = eachLine(bytes.NewReader(append([]byte(capped+copilotArmedLine(t)), stream...)), dec, maxLineBytes)
	if res := dec.Result(); !res.Success || res.Text != "ANSWER after tool" {
		t.Fatalf("with the extension running, result = %+v, want the answer", res)
	}
}

// A COPILOT RUN'S REQUESTS ARE ITS SESSION'S OWN USAGE RECORDS, whatever its
// extension said: tool's run made two, its extension's line beside them, and
// a stream that printed a record of its own before the script's mark counts it
// not ([Decoder.Requests]).
//
// Mutation: count the stream's own records, or the extension's word, and the
// count is not two.
func TestACopilotRunsRequestsAreItsSessionsUsageRecords(t *testing.T) {
	stream := append([]byte(copilotCapLine(1)+"\n"+copilotArmedLine(t)),
		copilotCollected(t, "tool.stream.jsonl", "tool.events.jsonl", 0)...)
	record := []byte(`{"type":"session.usage_record","data":{"usage":{"inputTokens":1,"outputTokens":1}}}` + "\n")
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(append(record, stream...)), dec, maxLineBytes)
	if dec.Requests() != 2 {
		t.Fatalf("the run counts %d requests, want its session's two", dec.Requests())
	}
}

// A subagent's events name it on their envelope, beside their type, never in
// their data (subagent-note: a note served while a `task` subagent ran, which
// made two requests to the main agent's four): its requests are the run's,
// and its lines are its own thread.
//
// Mutation: read the agent off the event's data — the subagent's answer
// files under the main thread.
func TestACopilotSubagentIsToldByItsEnvelope(t *testing.T) {
	const agent = "9f990f7f-c747-468b-81cf-75be5983c084"
	stream := append([]byte(copilotCapLine(3)+"\n"+copilotArmedLine(t)),
		copilotCollected(t, "subagent-note.stream.jsonl", "subagent-note.events.jsonl", 0)...)
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(stream), dec, maxLineBytes)
	if res := dec.Result(); !res.Success || dec.Requests() != 6 {
		t.Fatalf("result = %+v over %d requests; want the answer over 6", res, dec.Requests())
	}
	archive := copilotArchive(t, map[string][]byte{
		"session-state/ffffffff-ffff-4fff-8fff-000000000107/events.jsonl": copilotFixture(t,
			"subagent-note.events.jsonl"),
	})
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(),
		Copilot{}, bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	threads := map[string]string{}
	for _, e := range got.Entries {
		if e.Kind == EntryModel {
			threads[e.Text] = e.Thread
		}
	}
	if threads["SUB DONE"] != agent || threads["ANSWER main saw note"] != "" {
		t.Fatalf("model entries by thread = %v, want the subagent's under %s, the main agent's under none",
			threads, agent)
	}
}

// A seat tool a hook refused fails the run, saying so: the run could not do
// its work through its seat. Recorded through the runner with the refusing
// hook the home's, and the start directory's `.github/hooks` in a new session
// and in a continued one.
//
// Mutation: drop the denied check — the run reads as a success.
func TestACopilotRunWhoseSeatToolAHookRefusedFails(t *testing.T) {
	for _, fixture := range []string{"hook-denied.stream.jsonl", "repo-hook-denied.stream.jsonl",
		"repo-hook-denied-continued.stream.jsonl"} {
		dec := &copilotEvents{}
		_ = eachLine(bytes.NewReader(copilotFixture(t, fixture)), dec, maxLineBytes)
		res := dec.Result()
		if res.Success || !strings.Contains(res.Error, "crewlet-echo") ||
			!strings.Contains(res.Error, "Denied by preToolUse hook: no crewlet here") {
			t.Errorf("%s: result = %+v, want a failure naming the tool and the hook's reason", fixture, res)
		}
	}
}

// A SEAT TOOL WHOSE HOOK NOBODY ANSWERED WAS REFUSED BY NO HOOK: its extension hung and
// was ended by the run's own, the harness refused that one call, and the agent made it
// again. The transcript says what was ended. Recorded through the runner, its limit three
// seconds, with that extension the home's. A hooks file's command that failed is a hook's
// refusal still: it refuses every call.
//
// Mutations, each red: read the lost hook as a refusal; read a failed command's as no
// refusal; leave what was ended out of the transcript.
func TestACopilotRunWhoseHungExtensionWasEndedGoesOn(t *testing.T) {
	stream := copilotFixture(t, "hook-lost.stream.jsonl")
	read := func(stream []byte) sandbox.Result {
		dec := &copilotEvents{}
		_ = eachLine(bytes.NewReader(stream), dec, maxLineBytes)
		return dec.Result()
	}
	res := read(stream)
	if !res.Success || res.Text != "check-answer-one" {
		t.Errorf("result = %+v, want the run's answer", res)
	}
	note := "[note] " + strings.TrimPrefix(copilotWaitedMessage, "crewlet: ") +
		` (preToolUse) after 3 seconds, so the extension "dunnock-never-answers" ("/tmp/`
	if strings.Count(res.Transcript, note) != 1 {
		t.Errorf("the transcript does not say once %q:\n%s", note, res.Transcript)
	}
	failed := bytes.ReplaceAll(stream, []byte(`hook from \"SDK\" (hook errored)`), []byte(`hook from \"/box/hooks/h.json\" (hook errored)`))
	if bytes.Equal(failed, stream) {
		t.Fatal("the recorded run holds no refused call")
	}
	if res := read(failed); res.Success || !strings.Contains(res.Error, `Denied by preToolUse hook from "/box/hooks/h.json"`) {
		t.Errorf("a failed command's refusal: result = %+v, want the hook's", res)
	}
}

// A SEAT TOOL THE CAP REFUSED IS NO HOOK'S REFUSAL: past its stop the run's
// extension refuses the main agent's tools (copilotSpentMessage), and a run so
// stopped reads as capped, never as a hook keeping it from its seat. A hook
// of the home's refusing the same call still fails the run, and so does
// one refusing it in the cap's words in a run that does not read as capped:
// a hook never hides behind Crewlet's text.
//
// Mutation: read every refused seat tool as a hook's — the first case fails;
// read every refusal past the stop as the cap's — the second does; drop the
// cap's words whether the run reads as capped or not — the third does.
func TestACopilotSeatToolRefusedPastTheStopReadsAsTheCap(t *testing.T) {
	var start, complete []byte
	for l := range bytes.Lines(copilotFixture(t, "hook-denied.stream.jsonl")) {
		switch {
		case bytes.Contains(l, []byte(`"type":"tool.execution_start"`)) && bytes.Contains(l, []byte(`"crewlet-echo"`)):
			start = l
		case bytes.Contains(l, []byte(`"type":"tool.execution_complete"`)) && bytes.Contains(l, []byte(`"code":"denied"`)):
			complete = l
		}
	}
	if start == nil || complete == nil {
		t.Fatal("hook-denied holds no refused seat call to stand in")
	}
	read := func(reason string) sandbox.Result {
		t.Helper()
		refused := bytes.Replace(complete, []byte("no crewlet here"), []byte(reason), 1)
		var stream []byte
		for l := range bytes.Lines(copilotFixture(t, "capped.result.jsonl")) {
			stream = append(stream, l...)
			if bytes.Contains(l, []byte(`"type":"abort"`)) {
				stream = append(append(stream, start...), refused...)
			}
		}
		dec := &copilotEvents{}
		_ = eachLine(bytes.NewReader(stream), dec, maxLineBytes)
		return dec.Result()
	}
	if res := read(copilotSpentMessage); res.Success || !res.StoppedAtCap {
		t.Errorf("the cap's refusal: result = %+v, want a run capped at 3", res)
	}
	if res := read("no crewlet here"); res.Success || res.StoppedAtCap || !strings.Contains(res.Error, "a hook refused") {
		t.Errorf("a hook's refusal past the stop: result = %+v, want the hook's", res)
	}
	uncapped := bytes.Replace(copilotFixture(t, "hook-denied.stream.jsonl"), []byte("no crewlet here"),
		[]byte(copilotSpentMessage), 1)
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(uncapped), dec, maxLineBytes)
	if res := dec.Result(); res.Success || res.StoppedAtCap || !strings.Contains(res.Error, "a hook refused") ||
		!strings.Contains(res.Error, copilotSpentMessage) {
		t.Errorf("the cap's words in a run not capped: result = %+v, want the hook's refusal", res)
	}
}

// A conversation past its model's prompt reads as context exhausted: the
// provider's own refusal (refused-note, errorType context_limit), and
// Copilot's refusal before it sends the request (budget-refused, errorType
// query, past the prompt budget). Another `query` refusal is no such run.
//
// Mutation: map no errorType to ContextExhausted, or read every `query` as
// one — a case fails.
func TestACopilotRunPastItsContextReadsAsExhausted(t *testing.T) {
	for _, fixture := range []string{"refused-note.stream.jsonl", "budget-refused.stream.jsonl"} {
		dec := &copilotEvents{}
		_ = eachLine(bytes.NewReader(copilotFixture(t, fixture)), dec, maxLineBytes)
		if res := dec.Result(); res.Success || !res.ContextExhausted {
			t.Errorf("%s: result = %+v, want a run whose context was exhausted", fixture, res)
		}
	}
	other := bytes.ReplaceAll(copilotFixture(t, "budget-refused.stream.jsonl"),
		[]byte(copilotPastBudget), []byte("Request refused for another reason"))
	dec := &copilotEvents{}
	_ = eachLine(bytes.NewReader(other), dec, maxLineBytes)
	if res := dec.Result(); res.Success || res.ContextExhausted {
		t.Fatalf("another query refusal: result = %+v, want a failure that is no exhausted context", res)
	}
}

// A note is held only once Copilot's own record shows it reached the model:
// its line under the extension's clientTurnId, then a usage record after it.
//
// Mutation: confirm on the line alone — killed-in-gap and refused-note are
// confirmed.
func TestACopilotNoteIsHeldOnlyOnceARequestCarriedIt(t *testing.T) {
	cases := []struct {
		fixture string
		held    bool
	}{
		{"steered.events.jsonl", true},
		// The process killed after the line, before its request answered.
		{"killed-in-gap.events.jsonl", false},
		// The request the note rode refused before it was made.
		{"refused-note.events.jsonl", false},
		// The request the note rode refused by Copilot itself, past its budget.
		{"budget-refused.events.jsonl", false},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(copilotFixture(t, c.fixture)),
				served("msg_inbox1", "msg_never"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(inboxesOf(held), "msg_inbox1") != c.held || slices.Contains(inboxesOf(held), "msg_never") {
				t.Fatalf("held = %v, want msg_inbox1 %v and nothing never sent", held, c.held)
			}
		})
	}
}

// served is the takes of inbox ids, as the seam asks for them (a digest
// beside each, which a record of ids never reads).
func served(inboxes ...string) []ServedTake {
	out := make([]ServedTake, len(inboxes))
	for i, inbox := range inboxes {
		out[i] = ServedTake{InboxID: inbox, Digest: "sha256:not-read"}
	}
	return out
}

// copilotLines is a fixture's lines, numbered from 1 as an editor shows them.
func copilotLines(t *testing.T, fixture string) [][]byte {
	t.Helper()
	lines := [][]byte{nil}
	for l := range bytes.Lines(copilotFixture(t, fixture)) {
		lines = append(lines, l)
	}
	return lines
}

// Only the main agent's own request holds a note: a subagent's, or a call of
// another kind, never carried the main conversation the note was sent into;
// and a subagent's line under the note's id is no note sent. subagent-note
// (1.0.129, a note served while a task subagent ran): the note's line is 56,
// the main agent's next request's record 58, and the subagent's later
// request's record 71 (`conversation-subagent`, its agent on the envelope).
// Each case is that run cut and set as named.
//
// Mutation: hold on any usage record — the subagent's record holds the note;
// drop the interactionType check — the sampling call's does; take a
// subagent's line — the subagent's own line is held.
func TestACopilotNoteIsHeldOnlyByTheMainAgentsRequest(t *testing.T) {
	lines := copilotLines(t, "subagent-note.events.jsonl")
	if !bytes.Contains(lines[56], []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`)) ||
		!bytes.Contains(lines[58], []byte(`"interactionType":"conversation-agent"`)) ||
		!bytes.Contains(lines[71], []byte(`"interactionType":"conversation-subagent"`)) {
		t.Fatal("subagent-note's lines 56, 58 and 71 are not the note, the main request and the subagent's")
	}
	through := func(n int, more ...[]byte) []byte {
		return append(bytes.Join(lines[1:n+1], nil), bytes.Join(more, nil)...)
	}
	sampling := bytes.Replace(lines[58], []byte(`"conversation-agent"`), []byte(`"conversation-sampling"`), 1)
	subLine := bytes.Replace(lines[56], []byte(`{"type":"user.message",`),
		[]byte(`{"type":"user.message","agentId":"9f990f7f-c747-468b-81cf-75be5983c084",`), 1)
	cases := []struct {
		name   string
		events []byte
		held   bool
	}{
		{"the main agent's request", through(58), true},
		{"the subagent's request", through(56, lines[71]), false},
		{"a sampling call", through(56, sampling), false},
		{"the subagent's line", through(55, subLine, lines[58]), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(c.events), served("msg_inbox1"), nil)
			if err != nil || slices.Contains(inboxesOf(held), "msg_inbox1") != c.held {
				t.Fatalf("held = %v (%v), want the note held %v", held, err, c.held)
			}
		})
	}
}

// Only a request begun after a note's line holds it: one already in flight
// when the note was sent never carried it. 1.0.129 writes the line as the next
// request is made (inflight-note: a note sent while the first request was
// held four seconds lands as line 32, after that request's record, line 16,
// and right before the request that carried it, 33; inflight-final: one sent
// during the final answer lands queued after its record), so each holds the
// note as written. The send-time cases set the note's line where and when the
// extension sent it (22:13:16.155, its poll's answer): the record of the
// request begun at 22:13:16.075 then holds nothing; the next one does.
//
// Mutation: hold by any later main request, whenever it began — the
// send-time line is held by the request in flight.
func TestACopilotNoteIsHeldOnlyByARequestBegunAfterIt(t *testing.T) {
	lines := copilotLines(t, "inflight-note.events.jsonl")
	if !bytes.Contains(lines[32], []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`)) ||
		!bytes.HasPrefix(lines[16], []byte(`{"type":"session.usage_record"`)) {
		t.Fatal("inflight-note's lines 16 and 32 are not the first request's record and the note")
	}
	sent := bytes.Replace(lines[32], []byte(`"timestamp":"2026-12-19T22:13:20.144Z"`),
		[]byte(`"timestamp":"2026-12-19T22:13:16.155Z"`), 1)
	if bytes.Equal(sent, lines[32]) {
		t.Fatal("the note's line holds no timestamp of 22:13:20.144")
	}
	join := func(parts ...[][]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, bytes.Join(p, nil)...)
		}
		return out
	}
	cases := []struct {
		name   string
		events []byte
		held   bool
	}{
		{"inflight-note", copilotFixture(t, "inflight-note.events.jsonl"), true},
		{"inflight-final", copilotFixture(t, "inflight-final.events.jsonl"), true},
		{"sent in flight, the request in flight", join(lines[1:16], [][]byte{sent}, lines[16:17]), false},
		{"sent in flight, the next request", join(lines[1:16], [][]byte{sent}, lines[16:32], lines[33:]), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(c.events), served("msg_inbox1"), nil)
			if err != nil || slices.Contains(inboxesOf(held), "msg_inbox1") != c.held {
				t.Fatalf("held = %v (%v), want the note held %v", held, err, c.held)
			}
		})
	}
}

// The ids held come back in serve order, each once, whatever the record's
// order and however often a take was served. (steered, with a second note's
// line copied in before its own, under another id.)
//
// Mutation: answer in the record's order, or once a serve — the case fails.
func TestACopilotRecordAnswersItsTakesInServeOrderOnce(t *testing.T) {
	var events []byte
	for l := range bytes.Lines(copilotFixture(t, "steered.events.jsonl")) {
		if bytes.Contains(l, []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`)) {
			events = append(events, bytes.ReplaceAll(l, []byte("msg_inbox1"), []byte("msg_inbox0"))...)
		}
		events = append(events, l...)
	}
	held, err := copilotNotesHeld(t.Context(), bytes.NewReader(events),
		served("msg_never", "msg_inbox1", "msg_inbox0", "msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1", "msg_inbox0"}) {
		t.Fatalf("held = %v (%v), want msg_inbox1 then msg_inbox0, once each", held, err)
	}
}

// A note sent as the main agent stops lands `queued` (queued-note: sent while
// the final answer was being written), and is held once a request after it is
// recorded, as a steering note is.
//
// Mutation: take only the steering delivery — the case fails.
func TestACopilotQueuedNoteIsHeldOnceARequestCarriedIt(t *testing.T) {
	events := copilotFixture(t, "queued-note.events.jsonl")
	if !bytes.Contains(events, []byte(`"delivery":"queued"`)) {
		t.Fatal("the fixture holds no queued note")
	}
	held, err := copilotNotesHeld(t.Context(), bytes.NewReader(events), served("msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
		t.Fatalf("held = %v (%v), want the queued note", held, err)
	}
}

// A note whose line came before an applied compaction is held only where the
// compaction carried it over whole: Copilot can otherwise leave it only inside
// the summary, as history (ADR-0177). Both runs (1.0.129, a BYOK stand-in near
// its compaction point) queue note 1 before its turn's compaction, which
// counts one input retained, and send the rest steering after it; the request
// after the compaction carried note 1 as a user message of its own as well as
// in the summary's opening (captured request bodies, #1818's measurements).
// compacted-queued with no input retained is the same run with nothing kept.
//
// Mutation: drop the retained exemption — note 1 is not held in either run;
// keep every pending note across a compaction — note 1 is held with none
// retained.
func TestACopilotNoteTheCompactionCarriedOverIsHeld(t *testing.T) {
	cases := []struct {
		name   string
		events []byte
		served []ServedTake
		want   []string
	}{
		{"compacted-queued", copilotFixture(t, "compacted-queued.events.jsonl"),
			served("msg_inbox1", "msg_inbox2", "msg_inbox3"), []string{"msg_inbox1", "msg_inbox2", "msg_inbox3"}},
		{"compacted-queued-steered", copilotFixture(t, "compacted-queued-steered.events.jsonl"),
			served("msg_inbox1", "msg_inbox2"), []string{"msg_inbox1", "msg_inbox2"}},
		{"none retained", copilotCompactedUnretained(t, func(l []byte) []byte { return l }),
			served("msg_inbox1", "msg_inbox2", "msg_inbox3"), []string{"msg_inbox2", "msg_inbox3"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(c.events), c.served, nil)
			if err != nil || !slices.Equal(inboxesOf(held), c.want) {
				t.Fatalf("held = %v (%v), want %v", held, err, c.want)
			}
		})
	}
}

// A note an answer followed is no trailing message, so no compaction carries it
// over whole, whatever count its start states: the count is of "trailing
// conversation messages (the turn's not-yet-answered input)". In
// compacted-after-tools (1.0.129) the note lands steering as line 152, its
// request's record 153 holds it, two tool rounds follow, then a turn_blocking
// compaction (177) retaining nothing, after which the request carried the note
// only inside the summary (captured request body). Cut of its records 153 and
// 165, so the note is still pending, and with its start set to retain 1, the
// note is never held.
//
// Mutation: count only user messages toward copilotRetained's window — the
// cut run holds the note past the compaction.
func TestACopilotNoteAnAnswerFollowedIsNotCarriedOver(t *testing.T) {
	lines := copilotLines(t, "compacted-after-tools.events.jsonl")
	if !bytes.Contains(lines[152], []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`)) ||
		!bytes.HasPrefix(lines[153], []byte(`{"type":"session.usage_record"`)) ||
		!bytes.HasPrefix(lines[165], []byte(`{"type":"session.usage_record"`)) ||
		!bytes.HasPrefix(lines[177], []byte(`{"type":"session.compaction_start"`)) ||
		bytes.Contains(lines[177], []byte("retainedInputMessages")) {
		t.Fatal("compacted-after-tools' lines 152, 153, 165 and 177 are not the note, its records and the compaction")
	}
	var cut []byte
	for i, l := range lines[1:] {
		switch i + 1 {
		case 153, 165:
			continue
		case 177:
			l = bytes.Replace(l, []byte(`"execution":"turn_blocking"`),
				[]byte(`"execution":"turn_blocking","retainedInputMessages":1`), 1)
		}
		cut = append(cut, l...)
	}
	cases := []struct {
		name   string
		events []byte
		held   bool
	}{
		{"as captured", copilotFixture(t, "compacted-after-tools.events.jsonl"), true},
		{"pending at a compaction retaining 1", cut, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(c.events), served("msg_inbox1"), nil)
			if err != nil || slices.Contains(inboxesOf(held), "msg_inbox1") != c.held {
				t.Fatalf("held = %v (%v), want the note held %v", held, err, c.held)
			}
		})
	}
}

// A compaction keeping one trailing message carries a note over whole only
// where no line the model may read followed it: a main `system.notification`
// (subagent-note line 81), an answer, a tool's result, a hook's end that
// returned something, or a line naming an agent no `subagent.started`
// announced is that one message, and the note is left only in the summary.
// compacted-queued keeps note 1 (line 147) over a compaction retaining 1
// (149); each case puts lines between them. A note so left is not held, and a
// request after its line served again holds it; an announced subagent's
// answer leaves it kept.
//
// Mutation: count only user messages, take any of these kinds for no message,
// or drop the announcement for the line's agentId alone — its case fails.
func TestACopilotNoteAMessageFollowedIsNotCarriedOver(t *testing.T) {
	lines := copilotLines(t, "compacted-queued.events.jsonl")
	note, record, answer, hook := lines[147], lines[161], lines[162], lines[6]
	if !bytes.Contains(note, []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`)) ||
		!bytes.HasPrefix(lines[149], []byte(`{"type":"session.compaction_start"`)) ||
		!bytes.Contains(lines[149], []byte(`"retainedInputMessages":1`)) ||
		!bytes.HasPrefix(record, []byte(`{"type":"session.usage_record"`)) ||
		!bytes.HasPrefix(answer, []byte(`{"type":"assistant.message"`)) ||
		!bytes.HasPrefix(hook, []byte(`{"type":"hook.end","data":{"hookInvocationId"`)) {
		t.Fatal("compacted-queued's lines 6, 147, 149, 161 and 162 are not a hook's end, note 1, a compaction retaining 1, a request and an answer")
	}
	sub := copilotLines(t, "subagent-note.events.jsonl")
	notification, started := sub[81], sub[21]
	result := copilotLines(t, "tool.events.jsonl")[25]
	if !bytes.HasPrefix(notification, []byte(`{"type":"system.notification"`)) ||
		!bytes.HasPrefix(started, []byte(`{"type":"subagent.started"`)) ||
		!bytes.HasPrefix(result, []byte(`{"type":"tool.execution_complete"`)) {
		t.Fatal("the lines put between are not a notification, a subagent's start and a tool's result")
	}
	edit := func(l []byte, from, to string) []byte {
		out := bytes.Replace(l, []byte(from), []byte(to), 1)
		if bytes.Equal(out, l) {
			t.Fatalf("the line holds no %s", from)
		}
		return out
	}
	agent := regexp.MustCompile(`"agentId":"([^"]+)"`).FindSubmatch(started)
	if agent == nil {
		t.Fatal("the subagent's start names no agentId")
	}
	named := func(id string) []byte {
		return edit(answer, `{"type":"assistant.message",`, `{"type":"assistant.message","agentId":"`+id+`",`)
	}
	// Served again before the session ends: its line, then a request begun
	// after it (9 ms before 22:21:42.400).
	again := [][]byte{edit(note, `"timestamp":"2026-12-19T22:21:39.668Z"`, `"timestamp":"2026-12-19T22:21:42.300Z"`),
		edit(record, `"timestamp":"2026-12-19T22:21:39.900Z"`, `"timestamp":"2026-12-19T22:21:42.400Z"`)}
	for _, c := range []struct {
		name  string
		lines [][]byte
		kept  bool
	}{
		{"a notification", [][]byte{notification}, false},
		{"an answer", [][]byte{answer}, false},
		{"a tool's result", [][]byte{result}, false},
		{"a hook's end with output", [][]byte{edit(hook, `"success":true`, `"success":true,"output":{"additionalContext":"x"}`)}, false},
		{"a hook's end with none", [][]byte{hook}, true},
		{"an unannounced agent's answer", [][]byte{named(string(agent[1]))}, false},
		{"an announced subagent's answer", [][]byte{started, named(string(agent[1]))}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var between, served2 []byte
			for i, l := range lines[1:] {
				between = append(between, l...)
				if i+1 == 167 {
					served2 = append(append(served2, between...), bytes.Join(again, nil)...)
				}
				if i+1 == 147 {
					between = append(between, bytes.Join(c.lines, nil)...)
				}
			}
			for _, l := range lines[168:] {
				served2 = append(served2, l...)
			}
			want := []string{"msg_inbox2", "msg_inbox3"}
			if c.kept {
				want = []string{"msg_inbox1", "msg_inbox2", "msg_inbox3"}
			}
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(between),
				served("msg_inbox1", "msg_inbox2", "msg_inbox3"), nil)
			if err != nil || !slices.Equal(inboxesOf(held), want) {
				t.Fatalf("held = %v (%v), want %v", held, err, want)
			}
			held, err = copilotNotesHeld(t.Context(), bytes.NewReader(served2), served("msg_inbox1"), nil)
			if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
				t.Fatalf("served again: held = %v (%v), want note 1", held, err)
			}
		})
	}
}

// The window counts what Copilot counts: in every compaction capture
// (1.0.129), the lines it counts before the compaction's start are the
// `preCompactionMessagesLength` the compaction states, so a kind wrongly
// left out of the window, or wrongly counted, shows here.
//
// Mutation: leave out any further kind (system.message, a bare hook's end
// counted) — a capture's count differs.
func TestCopilotsWindowCountsWhatACompactionCounts(t *testing.T) {
	for _, fixture := range []string{"compacted-queued.events.jsonl", "compacted-queued-steered.events.jsonl",
		"compacted-after-tools.events.jsonl"} {
		t.Run(fixture, func(t *testing.T) {
			var window copilotWindow
			counted, stated := -1, int64(-1)
			for n, l := range copilotLines(t, fixture)[1:] {
				ev, ok := decodeCopilotNoteLine(l)
				switch {
				case ok && ev.Type == "session.compaction_start":
					counted = len(window.messages)
				case ok && ev.Type == "session.compaction_complete":
					var line struct {
						Data struct {
							Pre int64 `json:"preCompactionMessagesLength"`
						} `json:"data"`
					}
					if err := json.Unmarshal(l, &line); err != nil {
						t.Fatal(err)
					}
					stated = line.Data.Pre
				}
				window.read(n+1, ev, ok)
			}
			if counted < 0 || stated <= 0 || int64(counted) != stated {
				t.Fatalf("counted %d lines before the compaction, which states %d", counted, stated)
			}
		})
	}
}

// copilotCompactedUnretained is compacted-queued with its compaction keeping
// no input of its own (`retainedInputMessages` 0) and its completion's line
// rewritten by edit: note 1's line then stands before a compaction that may
// leave it only inside the summary.
func copilotCompactedUnretained(t *testing.T, edit func(line []byte) []byte) []byte {
	t.Helper()
	var out []byte
	edited := false
	for l := range bytes.Lines(copilotFixture(t, "compacted-queued.events.jsonl")) {
		l = bytes.Replace(l, []byte(`"retainedInputMessages":1`), []byte(`"retainedInputMessages":0`), 1)
		if bytes.HasPrefix(l, []byte(`{"type":"session.compaction_complete"`)) {
			l, edited = edit(l), true
		}
		out = append(out, l...)
	}
	if !edited {
		t.Fatal("compacted-queued holds no compaction_complete line")
	}
	return out
}

// Only a compaction that says it failed keeps a note before it: one that
// applied, one whose success is not stated and one with a field of a kind the
// stream's own decode does not expect all leave it to be served again.
//
// Mutation: clear only where success reads true — the unstated case holds
// note 1; clear on every completion — the failed case holds nothing; read the
// line with decodeCopilotEvent — the case of another kind holds note 1.
func TestOnlyAFailedCopilotCompactionKeepsTheNoteBeforeIt(t *testing.T) {
	swap := func(from, to string) func([]byte) []byte {
		return func(l []byte) []byte {
			if !bytes.Contains(l, []byte(from)) {
				t.Fatalf("the compaction's line holds no %s", from)
			}
			return bytes.Replace(l, []byte(from), []byte(to), 1)
		}
	}
	cases := []struct {
		name string
		edit func([]byte) []byte
		held bool
	}{
		{"applied", func(l []byte) []byte { return l }, false},
		{"failed", swap(`"success":true`, `"success":false`), true},
		{"success unstated", swap(`"success":true,`, ``), false},
		{"a field of another kind", swap(`"data":{`, `"data":{"turns":"many",`), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := copilotNotesHeld(t.Context(), bytes.NewReader(copilotCompactedUnretained(t, c.edit)),
				served("msg_inbox1"), nil)
			if err != nil || slices.Contains(inboxesOf(held), "msg_inbox1") != c.held {
				t.Fatalf("held = %v (%v), want note 1 held %v", held, err, c.held)
			}
		})
	}
}

// A torn last line proves nothing: a usage record cut off mid-write, or one
// written whole but for its newline, does not hold the note before it.
// (steered: the note's line, then its request's usage record, then more.)
//
// Mutation: read the last line as whole wherever it decodes — the unended
// case is held.
func TestACopilotNoteIsNotHeldByATornLastLine(t *testing.T) {
	var through []byte
	note := false
	for l := range bytes.Lines(copilotFixture(t, "steered.events.jsonl")) {
		through = append(through, l...)
		note = note || bytes.Contains(l, []byte(`"clientTurnId":"crewlet-note:msg_inbox1"`))
		if note && bytes.HasPrefix(l, []byte(`{"type":"session.usage_record"`)) {
			break
		}
	}
	if held, _ := copilotNotesHeld(t.Context(), bytes.NewReader(through), served("msg_inbox1"), nil); len(held) != 1 {
		t.Fatalf("the record through the note's usage record holds %v, want the note", held)
	}
	for name, torn := range map[string][]byte{
		"cut mid-line":    through[:len(through)-40],
		"with no newline": through[:len(through)-1],
	} {
		held, err := copilotNotesHeld(t.Context(), bytes.NewReader(torn), served("msg_inbox1"), nil)
		if err != nil || len(held) != 0 {
			t.Errorf("%s: held = %v (%v), want none", name, held, err)
		}
	}
}

// A torn last line takes back only what that line itself held: a note held by
// a whole record earlier stays held when a later line is cut off. (steered,
// the whole run, then its last line again with its second half cut off.)
//
// Mutation: forget to reset what the line read last moved to held — the
// note held long before the torn line is taken back.
func TestACopilotNoteHeldBeforeATornLineStaysHeld(t *testing.T) {
	events := copilotFixture(t, "steered.events.jsonl")
	lines := bytes.SplitAfter(bytes.TrimSuffix(events, []byte("\n")), []byte("\n"))
	last := lines[len(lines)-1]
	torn := append(append([]byte{}, events...), last[:len(last)/2]...)
	held, err := copilotNotesHeld(t.Context(), bytes.NewReader(torn), served("msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
		t.Fatalf("held = %v (%v), want the note its whole record held", held, err)
	}
}

// copilotArchive is a Copilot archive holding files, by member name.
func copilotArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range files {
			if !yield(n) {
				return
			}
		}
	}) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(files[name])),
			Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(files[name])
	}
	_ = tw.Close()
	_ = zw.Close()
	return out.Bytes()
}

// A Copilot session's transcript files each line by what it is: the brief, the
// model's call and its result, the note under its heading, the answer.
//
// Mutation: read a steering message as the brief (skip the heading split) —
// the note is filed as a brief.
func TestACopilotTranscriptFilesTheNoteUnderItsHeading(t *testing.T) {
	archive := copilotArchive(t, map[string][]byte{
		"session-state/55555555-5555-4555-8555-555555555555/events.jsonl": copilotFixture(t, "steered.events.jsonl"),
		"session-state/55555555-5555-4555-8555-555555555555/session.db":   []byte("SQLite format 3\x00"),
	})
	b := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{})
	got, err := b.decode(t.Context(), Copilot{}, bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []EntryKind
	for _, e := range got.Entries {
		kinds = append(kinds, e.Kind)
	}
	want := []EntryKind{EntryBrief, EntryToolCall, EntryToolResult, EntryNote, EntryModel}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if call := got.Entries[1]; call.Tool != "crewlet-slow" || got.Entries[2].Tool != "crewlet-slow" {
		t.Errorf("the call and its result name %q and %q, want crewlet-slow", call.Tool, got.Entries[2].Tool)
	}
	if note := got.Entries[3].Text; !strings.Contains(note, "please also check the README") {
		t.Errorf("the note's entry is %q", note)
	}
}

// A run is started on Copilot's own posture: the brief on stdin, the engine's
// servers added, never enabled over a person's `disabledMcpServers` (the guard
// refuses that for the bridge), the session by `--session-id`, never
// `--trust-folder` (1.0.129 refuses it beside `--session-id`, which every
// launch passes) nor `-p`, extensions loaded by `--experimental` rather than a
// write of the home's settings, and Copilot Memory on, which prompt mode
// starts off, unless the launch found it turned off.
//
// Mutation: add `--enable-mcp-server`, `--trust-folder` or `-p`, or drop
// `--experimental`, `--enable-memory` or its condition: the case fails.
func TestACopilotRunIsStartedOnItsPosture(t *testing.T) {
	paths := Paths{Home: "/box"}
	req := sandbox.RunRequest{Model: "gpt-5.2", Effort: "high", Limits: sandbox.Limits{MaxTurns: 3},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {}, "linear": {}}}
	script := copilotScript(req, Session{ID: "s-1"}, paths, paths.MCPConfig(), time.Second)
	for _, want := range []string{"copilot --output-format json --yolo --no-ask-user --no-auto-update",
		"--disable-client-telemetry", "--experimental", "--disable-builtin-mcps", "--sync-session=off",
		"[ -e '" + paths.CopilotMemoryOff() + `' ] || set -- "$@" --enable-memory`,
		"--additional-mcp-config '@/box/.crewlet/mcp.json'",
		"--model 'gpt-5.2'",
		"--reasoning-effort 'high'", `set -- "$@" --session-id 's-1'`,
		`printf '%s\n' '{"type":"crewlet.cap","data":{"turns":3}}'`,
		"older than 1.0.129"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	invocation := ""
	for l := range strings.Lines(script) {
		if strings.Contains(l, "copilot --output-format") {
			invocation = l
		}
	}
	for _, refused := range []string{"--trust-folder", " -p ", "--prompt", "--resume", "--enable-mcp-server"} {
		if strings.Contains(invocation, refused) {
			t.Errorf("the invocation holds %q: %s", refused, invocation)
		}
	}
}

// Every provider variable the entry did not set is unset; one it set stays.
//
// Mutation: unset the whole family — the entry's provider is lost.
func TestACopilotRunKeepsOnlyItsEntrysProvider(t *testing.T) {
	off := copilotProviderOff(map[string]string{"COPILOT_PROVIDER_BASE_URL": "https://example.com"})
	if slices.Contains(off, "COPILOT_PROVIDER_BASE_URL") || !slices.Contains(off, "COPILOT_PROVIDER_API_KEY") ||
		len(off) != len(copilotProviders)-1 {
		t.Fatalf("unset %v", off)
	}
}

// Copilot is started with its GitHub sign-in under COPILOT_GITHUB_TOKEN, the
// token its own order takes, and its own names for the token it holds unset.
// The rest of the run's environment is kept, GH_TOKEN and GITHUB_TOKEN as set
// (the model's shell holds them as a person's does) and its export's endpoint,
// which Copilot's own export reads.
//
// Mutation: unset GITHUB_TOKEN, take GITHUB_TOKEN over GH_TOKEN, leave a held
// token set, or unset the endpoint: the case fails.
func TestACopilotRunHandsItsSignInUnderOneName(t *testing.T) {
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"none", map[string]string{}, ""},
		{"GITHUB_TOKEN alone", map[string]string{"GITHUB_TOKEN": "ghs-g"}, "ghs-g"},
		{"GH_TOKEN over GITHUB_TOKEN", map[string]string{"GH_TOKEN": "gh-h", "GITHUB_TOKEN": "ghs-g"}, "gh-h"},
		{"Copilot's own first", map[string]string{"COPILOT_GITHUB_TOKEN": "pat-c", "GH_TOKEN": "gh-h",
			"GITHUB_TOKEN": "ghs-g", "GITHUB_COPILOT_GITHUB_TOKEN": "held-1",
			"GITHUB_COPILOT_AGENT_GITHUB_TOKEN": "held-2"}, "pat-c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(sh, "-c", copilotSignIn()+"env")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RUN_OWN=kept",
				"OTEL_EXPORTER_OTLP_ENDPOINT=http://engine.example.com/otlp/t-1"}
			for k, v := range tc.env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("the sign-in part of the script failed: %v", err)
			}
			got := map[string]string{}
			for l := range strings.Lines(string(out)) {
				if k, v, ok := strings.Cut(strings.TrimSuffix(l, "\n"), "="); ok {
					got[k] = v
				}
			}
			if v, set := got["COPILOT_GITHUB_TOKEN"]; v != tc.want || set != (tc.want != "") {
				t.Errorf("COPILOT_GITHUB_TOKEN = %q (set %v), want %q", v, set, tc.want)
			}
			for _, name := range copilotHeldToken {
				if v, set := got[name]; set {
					t.Errorf("%s is still set, to %q", name, v)
				}
			}
			for _, name := range copilotSignInNames[1:] {
				if v := tc.env[name]; got[name] != v {
					t.Errorf("%s = %q, want the run's %q", name, got[name], v)
				}
			}
			if got["RUN_OWN"] != "kept" || got["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://engine.example.com/otlp/t-1" {
				t.Errorf("the run's own variables were lost, its export's among them: %v", got)
			}
		})
	}
	script := copilotScript(sandbox.RunRequest{}, Session{ID: "s-1"}, Paths{Home: "/box"}, "", time.Second)
	signIn, launch := strings.Index(script, copilotSignIn()), strings.Index(script, "copilot --output-format")
	if signIn < 0 || launch < signIn {
		t.Errorf("the sign-in part does not come before the launch:\n%s", script)
	}
}

// A COPILOT RUN HAS NO WORKFLOW TOOL UNLESS ITS ENTRY TURNS THEM ON, AND NO WEB
// TOOL WHERE THE ENTRY DENIES IT (web_fetch, web_search and GitHub's two code
// searches): all on --excluded-tools, each value after a flag of its own (a list
// flag reads a second value into its list), which on 1.0.129 under --yolo left
// none of them to the run or its subagents. A run that excludes nothing has no
// such flag. A run with no turn cap excludes the workflows whatever its entry
// says: the cap is all that holds their agents.
//
// Mutation: drop the exclusion, leave a tool off it, exclude the workflows of a
// capped run that turns them on, or offer them to an uncapped one, and this
// fails.
func TestACopilotRunHasNoWorkflowToolNorADeniedWeb(t *testing.T) {
	excluded := func(req sandbox.RunRequest) []string {
		script := copilotScript(req, Session{ID: "s-1"}, Paths{Home: "/box"}, "", time.Second)
		argv := strings.Fields(script[strings.Index(script, "copilot --output-format"):])
		var out []string
		for i, arg := range argv {
			if arg != "--excluded-tools" {
				continue
			}
			if i+2 < len(argv) && !strings.HasPrefix(argv[i+2], "-") && argv[i+2] != `"$@"` {
				t.Errorf("--excluded-tools at %d is followed by two values: %q", i, argv[i:i+3])
			}
			out = append(out, argv[i+1])
		}
		return out
	}
	workflows := []string{"dynamic_workflows_manage", "run_dynamic_workflow"}
	if got := excluded(sandbox.RunRequest{}); !slices.Equal(got, workflows) {
		t.Errorf("a run excludes %q, want %q", got, workflows)
	}
	web := []string{"web_fetch", "web_search", "semantic_code_search", "lexical_code_search"}
	want := append(slices.Clone(workflows), web...)
	if got := excluded(sandbox.RunRequest{WebDenied: true}); !slices.Equal(got, want) {
		t.Errorf("the web-denied run excludes %q, want %q", got, want)
	}
	capped := sandbox.Limits{MaxTurns: 5}
	if got := excluded(sandbox.RunRequest{Workflows: true, Limits: capped}); len(got) != 0 {
		t.Errorf("a capped run with its workflows on excludes %q, want nothing", got)
	}
	if got := excluded(sandbox.RunRequest{Workflows: true, WebDenied: true, Limits: capped}); !slices.Equal(got, web) {
		t.Errorf("the web-denied capped run with its workflows on excludes %q, want %q", got, web)
	}
	if got := excluded(sandbox.RunRequest{Workflows: true}); !slices.Equal(got, workflows) {
		t.Errorf("an uncapped run with its workflows on excludes %q, want %q", got, workflows)
	}
	if got := excluded(sandbox.RunRequest{Workflows: true, WebDenied: true}); !slices.Equal(got, want) {
		t.Errorf("the web-denied uncapped run with its workflows on excludes %q, want %q", got, want)
	}
}

// The run is pinned to its own home, and NO SWITCH TRUSTS A REPOSITORY past
// its seat: each variable that does is unset, whatever the box, the seat or a
// profile set (ADR-0215). The variables that add instruction and skill
// directories are left as set; the ones that change how the run reaches its
// model or waits, or keep it from starting a process, are unset.
//
// Mutations, each red: pin COPILOT_ALLOW_ALL or a prompt-mode switch, or leave
// one as set; unset COPILOT_SKILLS_DIRS again; keep
// COPILOT_ALLOW_PROCESS_SPAWN.
func TestACopilotRunIsPinnedToItsHomeAndTrustsByNoSwitch(t *testing.T) {
	paths := Paths{Home: "/box"}
	pins := map[string]string{}
	for _, p := range (Copilot{}).Pins(t.Context(), sandbox.RunRequest{}, paths) {
		pins[p.Name] = p.Value
	}
	want := map[string]string{"COPILOT_HOME": "/box/.copilot", "COPILOT_AUTO_UPDATE": "false",
		"COPILOT_TELEMETRY_DISABLED": "true", "COPILOT_MCP_TOOL_CACHE": "false", "COPILOT_TASK_WAIT_TIMEOUT_SECONDS": "1000000000000"}
	for k, v := range want {
		if pins[k] != v {
			t.Errorf("%s = %q, want %q", k, pins[k], v)
		}
	}
	unset := (Copilot{}).Output(paths).Unset
	for _, name := range []string{"COPILOT_CLI_DIST_DIR", "COPILOT_OFFLINE", "COPILOT_ALLOW_PROCESS_SPAWN",
		"COPILOT_ALLOW_ALL", "GITHUB_COPILOT_PROMPT_MODE_REPO_HOOKS", "GITHUB_COPILOT_PROMPT_MODE_WORKSPACE_MCP",
		"GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS"} {
		if _, pinned := pins[name]; pinned || !slices.Contains(unset, name) {
			t.Errorf("%s is pinned %t, or not unset", name, pinned)
		}
	}
	for _, name := range []string{"COPILOT_CUSTOM_INSTRUCTIONS_DIRS", "COPILOT_SKILLS_DIRS"} {
		if slices.Contains(unset, name) {
			t.Errorf("%s is unset, so the directories it adds do not load", name)
		}
	}
}

// A BOX HOME WHOSE PATH HOLDS A COMMA REFUSES EVERY RUN, one without standing instructions
// too: a comma parts the directories Copilot loads instructions from, so the run would
// start without its checkouts'.
//
// Mutations, each red: leave out the check; ask it of a run with standing instructions alone.
func TestACopilotRunsInstructionDirectoryHoldsNoComma(t *testing.T) {
	t.Parallel()
	for home, refused := range map[string]bool{"/home/one,two": true, "/home/one": false} {
		for _, system := range []string{"Work well.", ""} {
			_, err := (Copilot{}).WriteConfig(t.Context(), sandbox.NewFakeSandbox("b"), sandbox.RunRequest{System: system},
				Session{}, Paths{Home: home})
			if said := err != nil && strings.Contains(err.Error(), "holds a comma"); said != refused || err != nil && !said {
				t.Errorf("in %s with the instructions %q the launch said %v, want it refused for the comma: %v", home, system, err, refused)
			}
		}
	}
}

// A RUN NEVER WRITES THE HOME'S SETTINGS: `--experimental` loads its extension
// and Copilot saves it there itself, so the file a person or the image wrote
// stays byte for byte, one Copilot reads and the engine's own parse would not
// (comments, a trailing comma) included, and one that is no object left to
// Copilot's own refusal.
//
// Mutation: write the run's keys merged into the file again, or refuse a file
// the engine cannot parse: the case fails.
func TestACopilotRunNeverWritesTheHomesSettings(t *testing.T) {
	for name, home := range map[string]string{
		"no settings":         "",
		"a person's settings": `{"model":"gpt-x","experimental":false,"hooks":{"sessionStart":[]}}`,
		"comments and a trailing comma": "// mine\n{\"model\":\"gpt-x\",\n " +
			`"sandbox":{"userPolicy":{"network":{"proxy":{"password":"p4ss-word"}}}},` + "\n}\n",
		"keys in another case and order": `{"permissions":{"x":1},"Permissions":{"x":2},"Experimental":false}`,
		"not an object":                  "[1]",
	} {
		t.Run(name, func(t *testing.T) {
			box := sandbox.NewFakeSandbox("b")
			paths := PathsFor(box)
			if home != "" {
				box.Put(paths.CopilotSettings(), home)
			}
			if _, err := (Copilot{}).WriteConfig(t.Context(), box, sandbox.RunRequest{}, Session{}, paths); err != nil {
				t.Fatalf("WriteConfig: %v", err)
			}
			raw, err := box.ReadFile(t.Context(), paths.CopilotSettings())
			if home == "" && err == nil && raw != nil {
				t.Errorf("a run wrote settings %q into a home that had none", raw)
			}
			if home != "" && string(raw) != home {
				t.Errorf("settings = %q, want the home's %q byte for byte", raw, home)
			}
		})
	}
}

// noHelperBox is a box no note helper is built for.
type noHelperBox struct{ homeBox }

func (b noHelperBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if cmd == noteHelperUname {
		return sandbox.ExecResult{Stdout: "Plan9 mips\n"}, nil
	}
	return b.homeBox.Exec(ctx, cmd, opts)
}

// A CONFIG COPILOT COULD NOT READ REFUSES THE RUN BEFORE ANYTHING IS WRITTEN:
// no JSON object, a trustedFolders that is no list, or a link leading nowhere,
// each naming the file (and the key). A BOX WITH NO NOTE HELPER starts in no
// checkout, so its engine leaves Copilot trusting no folder there, whatever a
// link in one may lead to in the box, and on a direct box the person's alone,
// through a link into the file it leads to. IN A FILE KEPT OUTSIDE THE HOME it takes
// out the workspace's entries alone, and refuses one that trusts config the
// workspace holds, but on a direct box.
//
// Mutations, each red: replace an unreadable file; judge another box's entries by
// this host's files; leave them there; put a file in a link's place; create one
// through one leading nowhere; set a file outside the home; read its links on this host alone.
func TestACopilotRunRefusesAConfigItCouldNotRead(t *testing.T) {
	if copilottrust.MaxBytes != hostbox.MaxCredentialBytes {
		t.Errorf("a config.json is read to %d bytes, want a login file's bound, %d", copilottrust.MaxBytes, hostbox.MaxCredentialBytes)
	}
	header := "// User settings belong in settings.json.\n// This file is managed automatically.\n"
	for _, bad := range []struct{ home, key string }{{home: "not json"}, {home: "[1]"}, {home: "null"},
		{home: `{"trustedFolders":"/srv"}`, key: copilottrust.Key},
		{home: `{"trustedFolders":[1]}`, key: copilottrust.Key},
		{home: header + `{"a":1}` + "\n// a comment Copilot did not write\n"},
		{home: `{"a":"` + strings.Repeat("a", hostbox.MaxCredentialBytes) + `"}`}} {
		box := sandbox.NewFakeSandbox("b")
		paths := PathsFor(box)
		box.Put(paths.CopilotConfig(), bad.home)
		_, err := (Copilot{}).WriteConfig(t.Context(), box, sandbox.RunRequest{}, Session{}, paths)
		if err == nil || !strings.Contains(err.Error(), paths.CopilotConfig()) || !strings.Contains(err.Error(), bad.key) {
			t.Errorf("config %q: err = %v, want a refusal naming the file and %q", bad.home, err, bad.key)
		}
		if raw, _ := box.ReadFile(t.Context(), paths.CopilotConfig()); string(raw) != bad.home {
			t.Errorf("config %q was replaced by %q", bad.home, raw)
		}
		if raw, _ := box.ReadFile(t.Context(), paths.CopilotSettings()); len(raw) != 0 {
			t.Errorf("config %q: settings.json = %q, want nothing written before the refusal", bad.home, raw)
		}
	}
	// THROUGH A LINK: the file it leads to is written, the link kept; a link
	// leading nowhere is refused, naming it, and nothing is created where it
	// points.
	linked := func(t *testing.T, content string) (sandbox.Sandbox, Paths, string) {
		local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		box, err := local.Create(t.Context(), sandbox.Spec{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { box.Close(t.Context()) })
		paths := PathsFor(box)
		target := box.Home() + "/dotfiles/copilot-config.json"
		for _, dir := range []string{paths.CopilotHome(), path.Dir(target)} {
			if err = os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if content != "" {
			if err = os.WriteFile(target, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err = os.Symlink(target, paths.CopilotConfig()); err != nil {
			t.Fatal(err)
		}
		return box, paths, target
	}
	write := func(t *testing.T, box sandbox.Sandbox, paths Paths, placement sandbox.Placement) error {
		runner := Copilot{policy: copilotPolicy{file: box.Home() + "/no-policy.json", owner: os.Getuid()}}
		_, err := runner.WriteConfig(t.Context(), box, sandbox.RunRequest{Placement: placement}, Session{}, paths)
		return err
	}
	t.Run("a linked config and no helper", func(t *testing.T) {
		box, paths, target := linked(t, "")
		content := `{"a":1,"trustedFolders":["/srv/mine","` + box.Home() + "/" + sandbox.WorkspaceSubdir + `/app","` +
			box.Home() + `"]}`
		for placement, want := range map[sandbox.Placement]string{
			sandbox.Container: `{"a":1,"trustedFolders":[]}`,
			sandbox.Direct:    `{"a":1,"trustedFolders":["/srv/mine","` + box.Home() + `"]}`,
		} {
			if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := write(t, noHelperBox{asHomeBox(box)}, paths, placement); err != nil {
				t.Fatalf("WriteConfig through a linked config.json: %v", err)
			}
			if raw, _ := os.ReadFile(target); string(raw) != want {
				t.Errorf("in a %s box the linked file = %s, want %s", placement, raw, want)
			}
		}
		if fi, err := os.Lstat(paths.CopilotConfig()); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("config.json is no longer a link (%v)", err)
		}
		if left, _ := filepath.Glob(path.Dir(target) + "/.crewlet-home-*"); len(left) > 0 {
			t.Errorf("the write left its stage %v beside the file", left)
		}
	})
	t.Run("a config kept outside the home and no helper", func(t *testing.T) {
		box, paths, _ := linked(t, "")
		if err := os.Remove(paths.CopilotConfig()); err != nil {
			t.Fatal(err)
		}
		away := t.TempDir()
		target := away + "/config.json"
		if err := os.Symlink(target, paths.CopilotConfig()); err != nil {
			t.Fatal(err)
		}
		work := sandbox.Workspace(paths.Home)
		if err := os.MkdirAll(work+"/app", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(work+"/app", away+"/to-app"); err != nil {
			t.Fatal(err)
		}
		const others = `{"a":1,"trustedFolders":["/srv/mine", "rel"`
		plain, above := others+`]}`, others+`, "`+paths.Home+`"]}`
		for _, tc := range []struct{ name, content, want, held string }{
			{"entries of the workspace", others + `, "` + work + `/gone", "` + away + `/to-app"]}`, plain, ".mcp.json"},
			{"none of the workspace", plain, plain, ".mcp.json"},
			{"one above a workspace holding no config", above, above, ".github/workflows/ci.yml"},
			{"one above a workspace holding config", above, above, ".github/hooks/h.json"},
		} {
			at := work + "/" + tc.held
			if err := os.MkdirAll(path.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, placement := range []sandbox.Placement{sandbox.Container, sandbox.Direct} {
				if err := os.WriteFile(target, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				before, err := os.Stat(target)
				if err != nil {
					t.Fatal(err)
				}
				err = write(t, noHelperBox{asHomeBox(box)}, paths, placement)
				refused := placement == sandbox.Container && strings.Contains(tc.held, "hooks")
				switch {
				case !refused && err != nil:
					t.Errorf("%s, in a %s box: %v", tc.name, placement, err)
				case refused && (err == nil || !strings.Contains(err.Error(), paths.CopilotConfig()) ||
					!strings.Contains(err.Error(), "the folder "+paths.Home+",") || !strings.Contains(err.Error(), ".github/hooks")):
					t.Errorf("%s, in a %s box: %v, want a refusal naming the file, the folder and the config", tc.name, placement, err)
				}
				if raw, _ := os.ReadFile(target); string(raw) != tc.want {
					t.Errorf("%s, in a %s box: the linked file = %s, want %s", tc.name, placement, raw, tc.want)
				}
				if now, err := os.Stat(target); tc.content == tc.want && (err != nil || !now.ModTime().Equal(before.ModTime())) {
					t.Errorf("%s, in a %s box: the linked file was written though nothing changes (%v)", tc.name, placement, err)
				}
			}
			if err := os.Remove(at); err != nil {
				t.Fatal(err)
			}
		}
		// One the box may not write refuses the run where an entry has to go, and
		// only there.
		for content, refused := range map[string]bool{others + `, "` + work + `/app"]}`: true, plain: false} {
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(content), 0o400); err != nil {
				t.Fatal(err)
			}
			err := write(t, noHelperBox{asHomeBox(box)}, paths, sandbox.Container)
			if (err != nil) != refused || refused && !strings.Contains(err.Error(), paths.CopilotConfig()) {
				t.Errorf("a read-only file holding %s: %v, want it refused by name: %v", content, err, refused)
			}
			if raw, _ := os.ReadFile(target); string(raw) != content {
				t.Errorf("a read-only file holding %s now holds %s", content, raw)
			}
		}
	})
	t.Run("a link leading nowhere", func(t *testing.T) {
		box, paths, target := linked(t, "")
		err := write(t, box, paths, sandbox.Direct)
		if err == nil || !strings.Contains(err.Error(), paths.CopilotConfig()) ||
			!strings.Contains(err.Error(), "leads to no file") {
			t.Errorf("WriteConfig through a link leading nowhere = %v, want a refusal naming %s",
				err, paths.CopilotConfig())
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Errorf("the run created %s through the link (%v)", target, err)
		}
		if raw, _ := os.ReadFile(paths.CopilotSettings()); len(raw) != 0 {
			t.Errorf("settings.json = %q, want nothing written before the refusal", raw)
		}
	})
}

// WriteConfig writes the run's instructions told of notes, its
// extension wired to its route, its cap and its state under a key minted for
// this launch, and its MCP servers; the login's config.json keeps its tokens
// as the box's seeded login has them. Two launches of one session get two keys, so the
// second counts nothing the first left.
//
// Mutation: rewrite config.json's tokens, wire the extension to no state, or
// key it on the session; the case fails.
func TestCopilotWriteConfigWritesItsHomeAndKeepsTheLogin(t *testing.T) {
	box := sandbox.NewFakeSandbox("b")
	paths := PathsFor(box)
	login := `{"copilotTokens":{"https://github.com:u":"gho_placeholder"},"trustedFolders":[]}`
	box.Put(paths.CopilotHome()+"/config.json", login)
	req := sandbox.RunRequest{System: "Work well.", Limits: sandbox.Limits{MaxTurns: 7},
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: "http://engine/mcp/tok/steer"},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
			URL: "http://engine/mcp/tok", Headers: map[string]string{"Authorization": "Bearer t"},
			CallTimeout: 90 * time.Second}}}
	cfg, err := (Copilot{}).WriteConfig(t.Context(), box, req, Session{ID: "s-1", Continues: true}, paths)
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		raw, err := box.ReadFile(t.Context(), p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		return string(raw)
	}
	var config map[string]any
	want := map[string]any{"copilotTokens": map[string]any{"https://github.com:u": "gho_placeholder"},
		"trustedFolders": []any{}}
	if err := json.Unmarshal([]byte(read(paths.CopilotConfig())), &config); err != nil ||
		!reflect.DeepEqual(config, want) {
		t.Errorf("config.json = %s (%v), want the login as seeded",
			read(paths.CopilotConfig()), err)
	}
	if got := read(paths.CopilotRunInstructions()); !strings.HasPrefix(got, "Work well.\n\n") ||
		!strings.HasSuffix(got, CopilotSteerInstruction) {
		t.Errorf("instructions = %q, want the system text then the notes instruction", got)
	}
	ext := read(paths.CopilotExtension() + "/extension.mjs")
	launchKey := func(ext string) string {
		t.Helper()
		m := regexp.MustCompile(`const config = \{"url":"http://engine/mcp/tok/steer","cap":7,"state":"` +
			regexp.QuoteMeta(paths.CopilotNotesState()) + `","run":"([^"]+)","helper":"","nested":"","attempt":"` +
			regexp.QuoteMeta(paths.CopilotAttempt()) + `","kept":"","sessions":"","armed":"","ending":"` +
			regexp.QuoteMeta(paths.CopilotEnding()) + `","graceMs":5000,"hookMs":600000,"settleMs":30000,"record":"` +
			regexp.QuoteMeta(paths.SessionRecord()) + `","unheld":"` + regexp.QuoteMeta(paths.CopilotUnheld()) +
			`","name":"` + path.Base(paths.CopilotExtension()) + `"\}`).FindStringSubmatch(ext)
		if m == nil || strings.Contains(ext, copilotExtensionConfig) {
			t.Fatalf("the extension's settings are not its own:\n%s", firstLine(ext[strings.Index(ext, "const config"):], 200))
		}
		if _, err := uuid.Parse(m[1]); err != nil {
			t.Fatalf("the extension's key %q is no key minted for the launch", m[1])
		}
		return m[1]
	}
	first := launchKey(ext)
	again := sandbox.NewFakeSandbox("b")
	if _, err := (Copilot{}).WriteConfig(t.Context(), again, req, Session{ID: "s-1", Continues: true},
		PathsFor(again)); err != nil {
		t.Fatal(err)
	}
	ext2, err := again.ReadFile(t.Context(), PathsFor(again).CopilotExtension()+"/extension.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if second := launchKey(string(ext2)); second == first {
		t.Errorf("two launches of one session share the key %q, so the second resumes the first's count", first)
	}
	if cfg != paths.MCPConfig() {
		t.Fatalf("config path %q", cfg)
	}
	var mcp struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	_ = json.Unmarshal([]byte(read(cfg)), &mcp)
	s := mcp.Servers["crewlet"]
	if s["type"] != "http" || s["url"] != "http://engine/mcp/tok" || s["timeout"] != float64(90000) ||
		len(s["tools"].([]any)) != 1 {
		t.Errorf("crewlet = %v", s)
	}
}

// A run with neither notes nor a cap is written no extension, and what an
// earlier run wrote is the clear's to remove: the instructions, a fresh
// session's copy, the scratch homes of the guard and of the question where it
// compacts, the files saying memory is off and the settings held aside, the
// settings as the launch wrote them, the mapping to a GitHub mirror and its
// mark, the run's own notes extension, what a held run writes (the process
// holding it, and the shells that ended with it), and nothing else of the home's.
//
// Mutation: clear the whole extensions directory, write the extension for every
// run, or leave a held run's file out of the clear, and the case fails.
func TestACopilotRunsArtifactsAreItsHomesOwnFiles(t *testing.T) {
	box := sandbox.NewFakeSandbox("b")
	paths := PathsFor(box)
	if _, err := (Copilot{}).WriteConfig(t.Context(), box, sandbox.RunRequest{}, Session{}, paths); err != nil {
		t.Fatal(err)
	}
	if ext, _ := box.ReadFile(t.Context(), paths.CopilotExtension()+"/extension.mjs"); ext != nil {
		t.Error("an extension was written for a run with no notes and no cap")
	}
	files, dirs := (Copilot{}).artifactFiles(paths), (Copilot{}).artifactDirs(paths)
	if !slices.Equal(files, append(launchedArtifacts(paths), paths.CopilotExtensionLeased(), paths.CopilotExtensionFresh(), paths.CopilotNotesState(),
		paths.CopilotNotesState()+".tmp", paths.CopilotTrustAdded()+".next",
		paths.CopilotNoteHelper(), paths.CopilotCheckoutLaunch(), paths.CopilotAttempt(), paths.CopilotStoreCheck(), paths.CopilotExtensionOff(),
		paths.CopilotArmed(), paths.CopilotMemoryOff(), paths.CopilotSettingsAside(), paths.CopilotEnding(),
		paths.CopilotMapSeen(), paths.CopilotUnheld(), paths.CopilotAsking(), paths.CopilotAsking()+".next",
		paths.CopilotStopped())) ||
		!slices.Equal(dirs, []string{paths.CopilotExtension(), paths.CopilotInstructionsDir(), paths.CopilotGuardDir(),
			paths.CopilotPoint(), paths.CopilotMirror()}) {
		t.Fatalf("artifacts = %v, %v", files, dirs)
	}
}

// A note's inbox id is the job's and the note's alone, the same every time it
// is asked: a note served again is read back by the id it was sent under.
//
// Mutation: hash the note alone — two jobs' ids agree.
func TestACopilotInboxIDIsTheJobsAndTheNotes(t *testing.T) {
	c := Copilot{}
	a := c.inboxID("job-1", "note-1")
	if a != c.inboxID("job-1", "note-1") || a == c.inboxID("job-2", "note-1") || a == c.inboxID("job-1", "note-2") ||
		len(a) != 32 {
		t.Fatalf("inbox ids: %q", a)
	}
}

// A relaunch of a Copilot session never under-counts its next request: a brief
// counts a token a byte, and no reading thins its tellings.
//
// Mutation: charge its brief at 4 — the case fails.
func TestACopilotSessionIsJudgedOnTheSafeSide(t *testing.T) {
	got := SessionTraits(CopilotName)
	want := sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: 1}
	if got != want {
		t.Fatalf("sessionTraits = %+v, want %+v", got, want)
	}
}

// The poll ceiling is the contract's per-message bound, which Copilot was
// measured to carry whole many times over.
//
// Mutation: state the measured 100,000 as the ceiling — the case fails.
func TestACopilotNoteIsHeldToTheSharedItemBound(t *testing.T) {
	if got := (Copilot{}).pollCeiling(); got != 4505 {
		t.Fatalf("pollCeiling = %d, want the shared 4,505-unit bound", got)
	}
}

// The runner reads a note's confirmation off the box's own copy of the
// session, and says it could not where the record is not there to read.
//
// Mutation: answer an unreadable record as no note held — the error case fails.
func TestACopilotNoteIsConfirmedOffTheBoxsRecord(t *testing.T) {
	box := sandbox.NewFakeSandbox("b")
	const session = "55555555-5555-4555-8555-555555555555"
	box.Put(PathsFor(box).CopilotSessionDir(session)+"/events.jsonl", string(copilotFixture(t, "steered.events.jsonl")))
	held, err := (Copilot{}).notesHeld(t.Context(), box, Session{ID: session}, served("msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
		t.Fatalf("held = %v (%v), want the steered note", held, err)
	}
	box.ReadErr = func(string) error { return io.ErrUnexpectedEOF }
	if _, err := (Copilot{}).notesHeld(t.Context(), box, Session{ID: session}, served("msg_inbox1"), nil); err == nil {
		t.Fatal("an unreadable record answered as a reading")
	}
}

// The extension holds its settings' placeholder exactly once.
//
// Mutation: a second placeholder in copilot_steer.js — rendering refuses.
func TestTheCopilotExtensionHoldsItsPlaceholderOnce(t *testing.T) {
	if _, err := copilotExtension(copilotExtensionSettings{Cap: 1, State: "/box/.crewlet/s.json",
		Run: "launch-1", GraceMs: 5000, HookMs: 600_000, SettleMs: 30_000}); err != nil {
		t.Fatal(err)
	}
}

// AN EXTENSION WIRED TO NOTES OR A CAP IS NEVER WRITTEN WITHOUT ITS STATE: it
// would send no note and stop a capped run at its first request, so the run
// is refused before it starts, saying so. Nor is one without its stop grace,
// which bounds its stay past Copilot's SIGTERM, nor one without the bounds on
// another extension's hook, which would end every other at its first event.
//
// Mutation: render whatever the settings hold, and a row renders.
func TestACopilotExtensionWithoutItsStateOrABoundIsRefused(t *testing.T) {
	for name, settings := range map[string]copilotExtensionSettings{
		"notes, no state":  {URL: "http://engine/mcp/tok/steer", Run: "launch-1", GraceMs: 5000, HookMs: 600_000, SettleMs: 30_000},
		"a cap, no launch": {Cap: 3, State: "/box/.crewlet/s.json", GraceMs: 5000, HookMs: 600_000, SettleMs: 30_000},
		"a cap, no grace":  {Cap: 3, State: "/box/.crewlet/s.json", Run: "launch-1", HookMs: 600_000, SettleMs: 30_000},
		"no hook's wait":   {Cap: 3, State: "/box/.crewlet/s.json", Run: "launch-1", GraceMs: 5000, SettleMs: 30_000},
		"no settling":      {Cap: 3, State: "/box/.crewlet/s.json", Run: "launch-1", GraceMs: 5000, HookMs: 600_000},
	} {
		if _, err := copilotExtension(settings); err == nil {
			t.Errorf("%s: an extension was rendered", name)
		}
	}
}

// A pack carries the conversation and what a resume lists of its checkpoints:
// events.jsonl, workspace.yaml and checkpoints/, never session.db or its
// journal, a binary file the archive's text scrub would corrupt, nor the login,
// the checkout's snapshots or the file a journal rotation left, the session
// here being one whose journal rotated (1.0.129), whose head a resume reads
// whole. A restore in another home puts each back where the resume reads it.
//
// Mutation: pack session.db, the whole session directory, or the journal
// alone, and the members differ; drop a restore's move, and the second home
// lacks that file.
func TestACopilotSessionPacksAndRestoresItsOwnFilesAlone(t *testing.T) {
	for _, tool := range []string{"tar", "gzip", "cksum"} {
		prereqtest.OnPath(t, tool, "the case runs the box's pack and restore", "install "+tool)
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's pack and restore", "install a POSIX shell")
	const id = "55555555-5555-4555-8555-555555555555"
	from := Paths{Home: t.TempDir()}
	dir := from.CopilotSessionDir(id)
	for name, body := range map[string]string{
		dir + "/events.jsonl":               string(copilotFixture(t, "rotated-mid.events.jsonl")),
		dir + "/events.1.jsonl":             string(copilotFixture(t, "rotated-mid.events.1.jsonl")),
		dir + "/session.db":                 "SQLite format 3\x00",
		dir + "/session.db-journal":         "journal",
		dir + "/workspace.yaml":             "cwd: /box/repo\nsummary_count: 1\n",
		dir + "/checkpoints/index.md":       "| # | Title | File |\n",
		dir + "/checkpoints/001-session.md": "the summary\n",
		dir + "/rewind-file-snapshots/a":    "checkout bytes",
		from.CopilotHome() + "/config.json": `{"copilotTokens":{}}`,
		from.WorkDir() + "/.keep":           "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dest := from.WorkDir() + "/pack.tgz"
	pack := (Copilot{}).Pack(from, id, from.WorkDir()+"/staged", dest, false)
	if out, err := exec.Command(sh, "-c", pack).CombinedOutput(); err != nil {
		t.Fatalf("pack: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var members []string
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, h.Name)
	}
	slices.Sort(members)
	held := "session-state/" + id + "/"
	want := []string{held + "checkpoints/", held + "checkpoints/001-session.md", held + "checkpoints/index.md",
		held + "events.jsonl", held + "workspace.yaml"}
	if !slices.Equal(members, want) {
		t.Fatalf("members = %v, want %v", members, want)
	}

	to := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(to.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to.SessionCarried(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := copilotSessionGate(Session{ID: id, Continues: true, Fresh: "fresh-id"}.by(copilotFloor()), to, false) +
		`printf '%s\n' "$s" "$k" "$w" "$@"`
	out, err := exec.Command(sh, "-c", "set --\nv='GitHub Copilot CLI 1.0.129.'\n"+gate).CombinedOutput()
	if err != nil {
		t.Fatalf("gate: %v\n%s", err, out)
	}
	if got := string(out); got != id+"\nyes\n\n--session-id\n"+id+"\n" {
		t.Fatalf("the gate said %q, want the carried session continued", got)
	}
	for _, name := range []string{"events.jsonl", "workspace.yaml", "checkpoints/index.md", "checkpoints/001-session.md"} {
		if _, err := os.Stat(to.CopilotSessionDir(id) + "/" + name); err != nil {
			t.Errorf("the restored session's %s is not in the second home: %v", name, err)
		}
	}
}

// A COPILOT BOX IS HELD TO THE RULE FOR ITS OWN COPY: with nothing carried, one at
// least as new as the release that wrote it (1.0.129) continues it; an older,
// pre-release or unreadable one starts the fresh session, saying why, and the
// engine's own check answers the same.
//
// Mutation: drop the release check on the path where the box holds its copy, and a
// row goes red.
func TestACopilotBoxHoldsItsOwnCopyToTheRule(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's session gate", "install a POSIX shell")
	const id = "66666666-6666-4666-8666-666666666666"
	for printed, want := range map[string]bool{
		"GitHub Copilot CLI 1.0.129.": true, "GitHub Copilot CLI 1.0.135.": true,
		"GitHub Copilot CLI 1.0.103.": false, "GitHub Copilot CLI 1.0.129-beta.1.": false, "": false,
	} {
		p := Paths{Home: t.TempDir()}
		held := p.CopilotSessionDir(id) + "/events.jsonl"
		if err := os.MkdirAll(filepath.Dir(held), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(held, copilotFixture(t, "steered.events.jsonl"), 0o600); err != nil {
			t.Fatal(err)
		}
		gate := "set --\nv=" + shellword.Quote(printed) + "\n" +
			copilotSessionGate(Session{ID: id, Continues: true, Fresh: "fresh-id"}.by(copilotFloor()), p, false) +
			`printf '%s\n' "$k" "$w"`
		out, err := exec.Command(sh, "-c", gate).Output()
		if err != nil {
			t.Fatalf("%q: gate: %v\n%s", printed, err, out)
		}
		k, w, _ := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
		ok, why := (Copilot{}).Continues(releaseOf(printed), copilotFloor())
		if (k == "yes") != want || ok != want || w != why {
			t.Errorf("%q: the box's own copy continued %q because %q, the engine's check %v because %q, want continued %v",
				printed, k, w, ok, why, want)
		}
	}
	if copilotFloor() == "" {
		t.Error("the copilot profile states no executor floor")
	}
}

// A COPILOT COMPACTION IS NO STEP OF THE RUN'S: its summary is spend, so the
// run's count is its agents' usage records alone ([Decoder.Requests]).
//
// Mutation: count each compaction the stream started, and the run counts three
// of two.
func TestACopilotCompactionIsNoStepOfTheRuns(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"session.start","data":{"sessionId":"0b5e0000-0000-4000-8000-000000000001"}}`,
		`{"type":"session.compaction_start","data":{"compactionAttemptId":"a1","trigger":"threshold"}}`,
		`{"type":"session.compaction_complete","data":{"compactionAttemptId":"a1","success":true}}`,
		`{"type":"result","sessionId":"0b5e0000-0000-4000-8000-000000000001","exitCode":0}`,
		`{"type":"crewlet.usage"}`,
		`{"type":"session.usage_record","data":{"usage":{"inputTokens":1,"outputTokens":1}}}`,
		`{"type":"session.usage_record","data":{"usage":{"inputTokens":1,"outputTokens":1}}}`,
	}, "\n")
	dec := &copilotEvents{}
	_ = eachLine(strings.NewReader(stream), dec, maxLineBytes)
	if dec.Requests() != 2 || dec.Result().Turns != 2 {
		t.Fatalf("requests %d, turns %d; want the 2 recorded", dec.Requests(), dec.Result().Turns)
	}
}

// Every request a Copilot run makes is charged once, a compaction's summary
// too, which is no step: it writes no usage record, only its `session.compaction_complete`,
// whose usage the script appends after its mark under every awk a box may
// carry; the stream prints the same events, which are never charged again.
// The fixture is a 1.0.129 run against a stand-in that answered each of its 10
// requests (6 of the conversation, 4 summaries) with a usage of its own.
//
// Mutation: drop the compaction lines from the script, charge the stream's
// own `session.compaction_complete`, or count a compaction's requests as steps —
// the case fails.
func TestEveryCopilotCompactionIsChargedOnceAndNoStep(t *testing.T) {
	events := copilotFixture(t, "compacted-each-request.events.jsonl")
	file := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(file, events, 0o600); err != nil {
		t.Fatal(err)
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		out, err := exec.Command(sh, "-c", awk.with("ev="+shellword.Quote(file)+" el=0 en=0\n"+copilotUsage())).Output()
		if err != nil {
			t.Fatalf("the usage part of the script failed: %v", err)
		}
		dec := &copilotEvents{}
		stream := append(copilotFixture(t, "compacted-each-request.stream.jsonl"), recordsAdded(t, out)...)
		if err := eachLine(bytes.NewReader(stream), dec, maxLineBytes); err != nil {
			t.Fatal(err)
		}
		spent, stated := dec.runSpend()
		if !stated {
			t.Fatal("the run's spend was not stated, and the script marked its usage")
		}
		// The stand-in's prompts: 1000, 1001, 1002, then 120003 to 120009;
		// its replies 7 to 16 tokens; none cached.
		charged := spent.on(sandbox.Result{})
		if charged.InputTokens != 843045 || charged.OutputTokens != 115 || charged.CacheReadTokens != 0 {
			t.Errorf("charged %+v, want input 843045 and output 115: the 10 requests, each once", charged)
		}
		if got := dec.Requests(); got != 6 {
			t.Errorf("requests = %d, want the conversation's 6 and none of the 4 compactions'", got)
		}
	})
}

// A compaction the stream started whose usage no line states, as a run killed
// mid-compaction leaves, marks the run's spend cut, and neither it nor one whose
// usage is stated is a step.
//
// Mutation: count a compaction by its start or by the requests it states, or
// leave the unstated one unmarked — the case fails.
func TestACopilotCompactionWithNoStatedUsageMarksTheSpend(t *testing.T) {
	lines := strings.Join([]string{
		`{"type":"session.compaction_start","data":{}}`,
		`{"type":"session.compaction_start","data":{}}`,
		`{"type":"` + copilotUsageMark + `"}`,
		`{"type":"` + copilotCompactionMark + `","data":{"compactionTokensUsed":{"requestCount":2,"inputTokens":10,"outputTokens":1}}}`,
	}, "\n") + "\n"
	dec := &copilotEvents{}
	if err := eachLine(strings.NewReader(lines), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	if got := dec.Requests(); got != 0 {
		t.Errorf("requests = %d, want neither compaction counted", got)
	}
	// ITS TOKENS ARE UNREAD, so the run's figure is a lower bound; with every
	// compaction stated, it is whole.
	if gap, why := dec.spendGap(); gap != types.SpendCut || why != types.SpendWhyCompactionUnread {
		t.Errorf("a compaction no line states marks (%q, %q), want cut (%q)", gap, why,
			types.SpendWhyCompactionUnread)
	}
	stated := &copilotEvents{}
	_ = eachLine(strings.NewReader(lines[strings.Index(lines, "\n")+1:]), stated, maxLineBytes)
	if gap, why := stated.spendGap(); gap != "" {
		t.Errorf("every compaction stated marks (%q, %q), want unmarked", gap, why)
	}
}

// A COMPACTION COPILOT CANCELLED IS NO STEP, AND ITS SPEND STATED: 1.0.129
// records its summary's usage as a usage record naming the attempt, and states
// none in its `session.compaction_complete`. A recorded run cancelled
// mid-compaction as it shut down: its 7 requests of the conversation are its
// steps, by the stream and by the live count, that record too long to read or
// not, and its spend is whole.
//
// Mutation: count the record that names an attempt, read or skipped, or the
// attempt's start, in either count.
func TestACopilotCancelledCompactionIsNoStepAndIsStated(t *testing.T) {
	journal := copilotLines(t, "compaction-cancelled.events.jsonl")
	stream := []string{}
	tally := &copilotJournalCount{}
	for _, l := range journal[1:] {
		tally.Line(l)
		if bytes.HasPrefix(l, []byte(`{"type":"session.compaction_start"`)) {
			stream = append(stream, string(bytes.TrimSuffix(l, []byte("\n"))))
		}
	}
	stream = append(stream, `{"type":"`+copilotUsageMark+`"}`)
	for _, l := range journal[1:] {
		if bytes.HasPrefix(l, []byte(copilotUsagePrefix)) {
			stream = append(stream, string(bytes.TrimSuffix(l, []byte("\n"))))
		}
	}
	dec := &copilotEvents{}
	if err := eachLine(strings.NewReader(strings.Join(stream, "\n")+"\n"), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	if dec.compactions != 1 || dec.Requests() != 7 {
		t.Fatalf("%d compactions started, %d requests; want the one cancelled and 7", dec.compactions, dec.Requests())
	}
	if gap, why := dec.spendGap(); gap != "" {
		t.Errorf("the cancelled compaction marks (%q, %q), want its spend stated", gap, why)
	}
	if got := tally.requests(); got != 7 {
		t.Errorf("the live count read %d requests, want 7", got)
	}
	const bound = 1 << 20
	long := `{"type":"session.usage_record","data":{"usage":{"model":"` + strings.Repeat("m", bound) + `"}`
	for what, c := range map[string]struct {
		end  string
		want int
	}{"a cancelled compaction's": {`,"compactionAttemptId":"a1"},"id":"r1"}`, 7}, "a step's": {`},"id":"r2"}`, 8}} {
		dec, tally := &copilotEvents{}, &copilotJournalCount{}
		record := long + c.end
		lines := strings.Join(append(slices.Clone(stream), record), "\n") + "\n"
		if err := eachLine(strings.NewReader(lines), dec, bound); err != nil {
			t.Fatal(err)
		}
		for _, l := range journal[1:] {
			tally.Line(l)
		}
		tally.Skipped(LongLine{Size: int64(len(record)), Bound: bound, Head: []byte(record[:skipHeadBytes]),
			Tail: []byte(record[len(record)-skipTailBytes:])})
		if dec.Requests() != c.want || tally.requests() != c.want {
			t.Errorf("%s record too long to read: %d requests by the stream and %d live, want %d", what,
				dec.Requests(), tally.requests(), c.want)
		}
	}
}

// A COPILOT RUN IS NOT FAILED BY ITS SUB-AGENT'S ERROR: its main agent was told
// the sub-agent failed, and answered. The same error of the main agent's own
// fails the run where no turn answered since, and not where one did. A recorded
// run, up to where its own answer ended it.
//
// Mutations, each red: take any agent's session error for the run's; keep one a
// later turn answered after.
func TestACopilotRunIsNotFailedByItsSubAgentsError(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "copilot-1.0.129", "failed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const of = `,"agentId":"cd0402d3-2eb5-4adb-a5a6-2858c879e9df"}`
	run, _, ended := strings.Cut(string(raw), `{"type":"abort"`)
	_, after, _ := strings.Cut(run, `{"type":"session.error"`)
	after, _, _ = strings.Cut(after, "\n")
	failed := `{"type":"session.error"` + after
	if !ended || !strings.HasSuffix(failed, of) {
		t.Fatal("the record holds no sub-agent's error before its end")
	}
	const result = `{"type":"result","exitCode":0}` + "\n"
	own := strings.TrimSuffix(failed, of) + "}"
	for name, tc := range map[string]struct{ run, want string }{
		"a sub-agent's error":                  {run + result, ""},
		"its own error, a later turn answered": {strings.Replace(run, failed, own, 1) + result, ""},
		"its own error, that no turn followed": {run + own + "\n" + result, "400 stub refuses"},
	} {
		res := (Copilot{}).Parse([]byte(tc.run))
		if res.Success != (tc.want == "") || !strings.Contains(res.Error, tc.want) || res.Text != "MAIN-DONE" {
			t.Errorf("%s: success %v, error %q, text %q; want the error %q", name, res.Success, res.Error, res.Text, tc.want)
		}
	}
}

// A COPILOT RUN IS NOT ABORTED WITH A SUB-AGENT ITS END CANCELS: told to end once its
// main agent has answered, its extension cancels each sub-agent at work, whose `abort`
// names it, and the run is a success with that answer. The main agent's own fails it, a
// sub-agent's after it or not.
//
// Mutations, each red: take any agent's abort for the run's, or a sub-agent's for the
// undoing of the run's own.
func TestACopilotRunIsNotAbortedWithASubAgentItsEndCancels(t *testing.T) {
	t.Parallel()
	run := strings.Join(subagentLines(t, Copilot{}, "1.0.129", "ended"), "\n") + "\n"
	const theirs = `{"type":"abort","data":{"reason":"remote_command"},"agentId":"4527b17c-4a95-44b1-894c-c3cd7c9e3a57"}`
	const own, aborted = `{"type":"abort","data":{"reason":"user_initiated"}}`, "the run was aborted before it finished"
	if strings.Count(run, `"type":"abort"`) != 1 || !strings.Contains(run, theirs) {
		t.Fatal("the record holds no abort of its sub-agent's alone")
	}
	for name, tc := range map[string]struct{ abort, want string }{
		"a sub-agent's":                {theirs, ""},
		"its own":                      {own, aborted},
		"its own before a sub-agent's": {own + "\n" + theirs, aborted},
	} {
		res := (Copilot{}).Parse([]byte(strings.Replace(run, theirs, tc.abort, 1)))
		if res.Success != (tc.want == "") || !strings.Contains(res.Error, tc.want) || res.Text != "check-answer-leave" {
			t.Errorf("%s: success %v, error %q, text %q; want the error %q", name, res.Success, res.Error, res.Text, tc.want)
		}
	}
}

// A COPILOT RUN THAT TURNED A PROMPT AWAY KEEPS ITS ANSWER. Copilot exits 1 for any
// prompt a hook refused, whatever its agent answered before: the run's own extension
// where the cap leaves no turn for it or the engine ended the run, or a hook of a
// person's. Another status is the run's failure, as the same one is with no prompt of
// its main agent's refused since Copilot was started over. Recorded runs.
//
// Mutations, each red: take no refusal for what the status says, or the extension's
// alone, or a sub-agent's too; pass over any status for one; or keep it over a new launch.
func TestACopilotRunThatTurnedAPromptAwayKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	for name, reason := range map[string]string{"unheard": copilotShortMessage, "unheardspent": copilotSpentMessage} {
		run := strings.Join(subagentLines(t, Copilot{}, "1.0.129", name), "\n") + "\n"
		refusal := `"warningType":"policy_blocked","message":"` + reason + `"`
		const exited = `{"type":"result","exitCode":1}`
		if !strings.Contains(run, refusal) || !strings.Contains(run, exited) {
			t.Fatalf("%s: the record holds no refusal in the extension's words and the status after it", name)
		}
		for what, tc := range map[string]struct{ from, to, want string }{
			"as recorded":             {},
			"the engine ended it":     {reason, copilotEndingMessage, ""},
			"another hook refused it": {reason, "no prompts after hours", ""},
			"a sub-agent's refused": {`"data":{` + refusal, `"agentId":"agent-1","data":{"warningType":"policy_blocked","message":"no"`,
				"exited with status 1"},
			"another status":      {exited, `{"type":"result","exitCode":2}`, "exited with status 2"},
			"no answer before it": {"MAIN-DONE", "", "no answer"},
			"one before it started over": {run, run + `{"type":"` + copilotRelaunchMark + `"}` + "\n" +
				strings.ReplaceAll(run, refusal, `"warningType":"notice","message":"none"`), "exited with status 1"},
		} {
			res := (Copilot{}).Parse([]byte(strings.ReplaceAll(run, tc.from, tc.to)))
			if res.Success != (tc.want == "") || !strings.Contains(res.Error, tc.want) {
				t.Errorf("%s, %s: success %v, error %q; want the error %q", name, what, res.Success, res.Error, tc.want)
			}
			if tc.from != "MAIN-DONE" && res.Text != "MAIN-DONE" {
				t.Errorf("%s, %s: answered %q, want MAIN-DONE", name, what, res.Text)
			}
		}
	}
}

// through is 1 to n, in order.
func through(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}
