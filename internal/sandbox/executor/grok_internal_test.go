package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A GROK RUN'S STREAM READS AS THE RUN ENDED, off real 2.0.15 captures: the
// answer is the last response's words that called no tool; the spend is every
// `usage` line's (zero before a response's calls, the turn's total at its end),
// the prompt less its cached part beside the cache; the turns are the model
// calls its `end` counts; a capped run is capped; a refusal is its error, a 402
// and both 429s its limit too; a run cancelled, which this runner's is only on
// a signal, and one cut before its `end` failed.
//
// Mutations, each red: read the answer as every text line joined; count the
// cached part twice; take max_turn_requests for an answer; drop "Some resource
// has been exhausted" from grokLimitWords; read a stream without `end` as a
// success; read a cancel as a success; read the turns off the usage lines.
func TestAGrokStreamReadsAsItsRunEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		success, capped, lim  bool
		text, why             string
		turns, in, cache, out int
	}{
		{name: "plain", success: true, text: "Seq done.", turns: 2, in: 1231 + 800, cache: 800, out: 100},
		{name: "notes", success: true, text: "Seq done.", turns: 4, in: 2466 + 1600, cache: 1600, out: 200},
		{name: "resumed", success: true, text: "Plain answer.", turns: 1, in: 620 + 400, cache: 400, out: 50},
		{name: "subagent-fg", success: true, text: "MAIN-DONE", turns: 4, in: 2554 + 1600, cache: 1600, out: 200},
		{name: "compacted", success: true, text: "Seq done.", turns: 4, in: 251694 + 1600, cache: 1600, out: 200},
		{name: "capped", capped: true, turns: 3, in: 1965 + 1200, cache: 1200, out: 150},
		{name: "err-e402", lim: true, why: "402 Payment Required"},
		{name: "err-rate", lim: true, why: "rate limit"},
		{name: "err-quota", lim: true, why: "credits"},
		{name: "err-e401", why: "Unauthorized (401)"},
		{name: "signed-out", why: "Not signed in"},
		{name: "signalled", why: "signalled to stop"},
		{name: "signalled-idle", why: "signalled to stop"},
		{name: "cut", why: "stopped before", in: 1231 + 800, cache: 800, out: 100},
	} {
		var stream []byte
		if tc.name == "cut" { // plain's stream without its `end`
			lines := bytes.SplitAfter(grokFixture(t, "plain.stream.jsonl"), []byte("\n"))
			stream = bytes.Join(lines[:len(lines)-2], nil)
		} else {
			stream = grokFixture(t, tc.name+".stream.jsonl")
		}
		got := Grok{}.Parse(stream)
		if got.Success != tc.success || got.StoppedAtCap != tc.capped || (got.Limits != "") != tc.lim {
			t.Errorf("%s: success %v, capped %v, limits %q (error %q)", tc.name, got.Success, got.StoppedAtCap,
				got.Limits, got.Error)
		}
		if tc.success && got.Text != tc.text {
			t.Errorf("%s: answer %q, want %q", tc.name, got.Text, tc.text)
		}
		if !tc.success && !tc.capped && !strings.Contains(got.Error, tc.why) {
			t.Errorf("%s: failed with error %q, want one naming %q", tc.name, got.Error, tc.why)
		}
		if got.Turns != tc.turns || got.InputTokens != tc.in || got.CacheReadTokens != tc.cache ||
			got.OutputTokens != tc.out {
			t.Errorf("%s: turns %d, in %d, cache %d, out %d; want %d, %d, %d, %d", tc.name, got.Turns,
				got.InputTokens, got.CacheReadTokens, got.OutputTokens, tc.turns, tc.in, tc.cache, tc.out)
		}
	}
	notes := Grok{}.Parse(grokFixture(t, "notes.stream.jsonl"))
	for _, want := range []string{"run_terminal_command", "crewlet_ab12cd__slow"} {
		if !strings.Contains(notes.Transcript, want) {
			t.Errorf("the transcript names no call of %s:\n%s", want, notes.Transcript)
		}
	}
}

// grokWithRecord is stream with the main record its script adds after the
// mark ([grokMainRecord]): every line of record but a tool's result.
func grokWithRecord(stream, record []byte) []byte {
	out := append(append([]byte(nil), stream...), []byte("\n{\"type\":\""+grokRecordMark+"\"}\n")...)
	for line := range bytes.SplitAfterSeq(record, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte(`{"tool":`)) {
			out = append(out, line...)
		}
	}
	return out
}

// A GROK RUN'S ANSWER IS ITS MAIN SESSION'S, OFF ITS RECORD, NEVER THE STREAM'S
// LAST WORDS: the stream carries a subagent's words untagged, and a
// background one's can stand last (measured on 2.0.15). The record's last
// words after the run's brief stand, a wake turn's included. A brief of the
// run's starts the answer over, and neither a hook's answer nor a notice of
// Grok's own does: an ended command's stands last in a run interrupted before
// the turn on it (measured on 2.0.15 and 2.0.30).
//
// Mutations, each red: read the answer off the stream where a record follows;
// start the answer over on a hook's line or on Grok's notice of a finished
// subagent or command; take a brief for a notice by its words; forget a cut
// sub-agent at a notice; keep an answer a later call took back.
func TestAGrokRunsAnswerIsItsMainSessionsRecord(t *testing.T) {
	t.Parallel()
	stream := grokFixture(t, "subagent-bg.stream.jsonl")
	record := bytes.Replace(grokFixture(t, "subagent-bg.record.jsonl"), []byte(`"SUB-RAN"`), []byte(`"MAIN-WAKE"`), 1)
	if got := (Grok{}).Parse(grokWithRecord(stream, record)); !got.Success || got.Text != "MAIN-WAKE" {
		t.Errorf("answer %q (%q), want the main session's wake turn's, not the subagent's last words", got.Text,
			got.Error)
	}
	notes := append(grokFixture(t, "notes.record.jsonl"), []byte(`{"user":{"content":[{"text":{"text":"## A note"}}]},`+
		`"hook":"Stop","take":"`+claudeTakeToken(grokNotesTake)+`"}`+"\n")...)
	if got := (Grok{}).Parse(grokWithRecord(grokFixture(t, "notes.stream.jsonl"), notes)); got.Text != "Seq done." {
		t.Errorf("answer %q, want the last words before a hook's answer stood", got.Text)
	}
	brief := []byte(`{"user":{"content":[{"text":{"text":"<user_query>\nAgain.\n</user_query>"}}]}}` + "\n")
	if got := (Grok{}).Parse(grokWithRecord(stream, append(append([]byte(nil), record...), brief...))); got.Success {
		t.Errorf("answer %q stood past a new brief of the run's", got.Text)
	}
	ended := []byte(grokCommandEnded + "\n")
	if got := (Grok{}).Parse(grokWithRecord(stream, append(append([]byte(nil), record...), ended...))); !got.Success ||
		got.Text != "MAIN-WAKE" {
		t.Errorf("answer %q (%q) past Grok's notice of an ended command, want the one before it", got.Text, got.Error)
	}
	posing := []byte(`{"user":{"content":[{"text":{"text":"<system_notification>\nis how this file begins: say why."}}]}}` + "\n")
	if got := (Grok{}).Parse(grokWithRecord(stream, append(append([]byte(nil), record...), posing...))); got.Success {
		t.Errorf("answer %q stood past a brief that opens as Grok's notices do", got.Text)
	}
	cut := append(subagentLines(t, Grok{}, "2.0.15", "cut"), grokCommandEnded)
	if gap, _ := subagentsOf(Grok{}, cut); gap != types.SubagentCut {
		t.Errorf("a sub-agent cut short is marked %q once a command's end is told after it, want %q", gap, types.SubagentCut)
	}
	call := []byte(`{"assistant":{"content":[{"text":{"text":"Looking."}},{"toolCall":{"toolCallId":"c","toolName":"Shell","argsJson":"{}"}}]}}` + "\n")
	if got := (Grok{}).Parse(grokWithRecord(stream, append(append([]byte(nil), record...), call...))); got.Success {
		t.Errorf("answer %q stood past a later call", got.Text)
	}
}

// grokCommandEnded is Grok's own notice that a background command ended, as the helper
// exports one of 2.0.30's.
const grokCommandEnded = `{"user":{"content":[{"text":{"text":"<system-reminder>\nBackground task \"252374\" completed ` +
	`(exit code: 0).\nDescription: left running | Duration: 1.1s\nUse Await(\"252374\") to see the full output.\n` +
	`</system-reminder>"}}]},"own":true}`

// A GROK RUN THE ENGINE ENDED ANSWERS WITH THE WORDS IT WAS ENDED ON, which its Stop hook
// kept: its record goes on past them, with a notice of work that ended since and the turn
// Grok may have opened on it. That turn's outcome is not the run's, nor is one's before it:
// the hook fires for no turn that failed or was capped (measured on 2.0.15 and 2.0.31). Grok
// cuts a message it tells a hook at 32,768 characters, so one it cut is read whole off the
// record. A run nobody ended is judged and answers as its stream and record say.
//
// Mutations, each red: take the record's last words whatever the hook kept; take the kept
// ones where the engine ended nothing; leave a cut one cut; complete one with another
// message, or with the first that opens as it does; fail the run on a turn that failed or
// was capped; report that one's limit; say nothing where it was ended on no words.
func TestAGrokRunTheEngineEndedAnswersWithTheWordsItWasEndedOn(t *testing.T) {
	t.Parallel()
	quoted := func(text string) string {
		raw, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	said := func(text string) string {
		return `{"assistant":{"content":[{"text":{"text":` + quoted(text) + `}}]}}` + "\n"
	}
	const (
		mark   = "4096\nchosen\n"
		brief  = `{"user":{"content":[{"text":{"text":"Do the task."}}]}}` + "\n"
		notice = grokCommandEnded + "\n"
		call   = `{"assistant":{"content":[{"toolCall":{"toolCallId":"c","toolName":"Shell","argsJson":"{}"}}]}}` + "\n"
	)
	long := strings.Repeat("a long answer, ", 3000) + "and its end."
	cut := long[:32768] + fmt.Sprintf("… [+%d chars]", len(long)-32768)
	const (
		refused = `{"type":"error","message":"a turn the agent ran after the prompt failed: API error (status 402 Payment Required)"}` + "\n"
		capped  = `{"type":"max_turns_reached"}` + "\n" + `{"type":"end","stopReason":"max_turn_requests","sessionId":"s"}` + "\n"
	)
	for name, tc := range map[string]struct {
		ended, kept, record string // the engine's mark, the words its hook kept, the session's record
		stream              string // what the stream ends with beside the signalled run's
		alone               bool   // Grok left before the script ended it
		want, fails         string // the answer, or the start of what the run fails on
	}{
		"nothing since":                 {ended: mark, kept: quoted("First."), record: brief + said("First."), want: "First."},
		"a notice since":                {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice, want: "First."},
		"a turn since, cut at its call": {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice + call, want: "First."},
		"a turn since, answered":        {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice + said("Second."), want: "First."},
		"a turn since, refused": {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice, stream: refused,
			want: "First."},
		"a turn since, capped": {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice + call, stream: capped,
			want: "First."},
		"a turn since, capped, and Grok gone at it": {ended: mark, kept: quoted("First."), record: brief + said("First.") + notice + call,
			stream: capped, alone: true, want: "First."},
		"a turn refused before it": {ended: mark, kept: quoted("Second."), record: brief + notice + said("Second."), stream: refused,
			want: "Second."},
		"a long answer, and a turn since": {ended: mark, kept: quoted(cut), record: brief + said(long) + notice + said("Second."), want: long},
		"a long answer told twice, the second its own": {ended: mark, kept: quoted(cut),
			record: brief + said(long+" Not yet.") + notice + said(long) + notice, want: long},
		"a long answer the record is short of": {ended: mark, kept: quoted(cut), record: brief + said("Second."), want: cut},
		"ended by nobody":                      {kept: quoted("First."), record: brief + said("First.") + notice + said("Second."), want: "Second."},
		"ended by nobody, its last turn refused": {kept: quoted("First."), record: brief + said("First.") + notice, stream: refused,
			fails: "a turn the agent ran after the prompt failed"},
		"ended by nobody, its last turn capped": {kept: quoted("First."), record: brief + said("First.") + notice + call, stream: capped,
			fails: "the run reached its turn cap"},
		"ended on no words":  {ended: mark, kept: quoted(""), record: brief + said("First.") + notice, stream: refused, want: "First."},
		"its words not kept": {ended: mark, record: brief + said("First."), want: "First."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			for path, body := range map[string]string{p.HoldEnded(): tc.ended, p.GrokSaid(): tc.kept} {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stream := append(grokFixture(t, "signalled-idle.stream.jsonl"), "\n"+tc.stream...)
			if !tc.alone {
				stream = append(stream, "{\"type\":\""+grokOverEvent+"\"}\n"...)
			}
			stream = append(stream, runSh(t, grokSaidLine(p))...)
			got := Grok{}.Parse(grokWithRecord(stream, []byte(tc.record)))
			if tc.fails != "" {
				if got.Success || !strings.HasPrefix(got.Error, tc.fails) {
					t.Errorf("the run ends with success %v and %q, want a failure that opens %q", got.Success, got.Error, tc.fails)
				}
				return
			}
			if !got.Success || got.Text != tc.want || got.StoppedAtCap || got.Limits != "" {
				t.Errorf("the run answers %.60q of %d (%q, stopped at its cap %v, limited by %q), want %.60q of %d", got.Text, len(got.Text),
					got.Error, got.StoppedAtCap, got.Limits, tc.want, len(tc.want))
			}
		})
	}
}

// A SUB-AGENT HEARD ONLY PAST THE WORDS A GROK RUN WAS ENDED ON IS CUT: Grok handed its end
// over in a turn it opened past them, whose reply is no answer of the run's. One the answer
// itself followed was heard, whatever the run had said before in the same words.
//
// Mutations, each red: hear it by a reply past the words; hear none once words like them
// came.
func TestASubagentHeardPastAGrokRunsAnswerIsCut(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, Grok{}, "2.0.15", "bg")
	first, last := `{"text":{"text":"MAIN-DONE"}}`, `{"text":{"text":"MAIN-HEARD"}}`
	if n := len(lines) - 1; strings.Contains(lines[n], first) {
		lines[n] = strings.Replace(lines[n], first, last, 1)
	} else {
		t.Fatalf("the recording ends with %q, not the reply that heard its sub-agent", lines[n])
	}
	mark := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"crewlet.main_record"`) })
	for said, want := range map[string]types.SubagentGap{"MAIN-DONE": types.SubagentCut, "MAIN-HEARD": ""} {
		ended := slices.Insert(slices.Clone(lines), mark, `{"type":"`+grokSaidEvent+`","said":"`+said+`"}`)
		if gap, _ := subagentsOf(Grok{}, ended); gap != want {
			t.Errorf("a run ended on %q marks %q, want %q", said, gap, want)
		}
	}
	twice := slices.Insert(slices.Clone(subagentLines(t, Grok{}, "2.0.15", "bg")), mark, `{"type":"`+grokSaidEvent+`","said":"MAIN-DONE"}`)
	if gap, _ := subagentsOf(Grok{}, twice); gap != "" {
		t.Errorf("a run ended on words it had said before marks %q, want none", gap)
	}
}

// A GROK TAKE IS HELD ONCE ITS TOKEN ENDS A HOOK'S ANSWER ON THE RECORD AND A
// MODEL'S ANSWER FOLLOWS: the PostToolUse, PostToolUseFailure and Stop answers
// of a real run each; a record that ends before the model answered holds none,
// and a token anywhere else holds nothing.
//
// Mutation: hold a token without the answer after it, or read one out of a
// line no hook answered.
func TestAGrokTakeIsHeldOnceAModelAnsweredAfterItsHook(t *testing.T) {
	t.Parallel()
	record := grokFixture(t, "notes.record.jsonl")
	held, err := grokHeld(t.Context(), bytes.NewReader(record), "ab12cd", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, take := range []string{grokNotesTake, "11111111-0000-4000-8000-00000000c0a3",
		"11111111-0000-4000-8000-00000000c0a2"} {
		if !tokensOf(held)[claudeTakeToken(take)] {
			t.Errorf("take %s is not held, though a model answered after its hook", take)
		}
	}
	lines := bytes.SplitAfter(record, []byte("\n"))
	cut := bytes.Join(lines[:len(lines)-2], nil) // the Stop answer, no model's after it
	held, err = grokHeld(t.Context(), bytes.NewReader(cut), "ab12cd", nil)
	if err != nil || tokensOf(held)[claudeTakeToken("11111111-0000-4000-8000-00000000c0a2")] {
		t.Errorf("the Stop's take is held (%v) with no model's answer after it", err)
	}
	said := `{"assistant":{"content":[{"text":{"text":"` + claudeTakeToken("0f0e0d0c-0000-4000-8000-000000000009") + `"}}]}}` + "\n" +
		`{"assistant":{"content":[{"text":{"text":"done"}}]}}` + "\n"
	held, err = grokHeld(t.Context(), strings.NewReader(said), "ab12cd", nil)
	if err != nil || len(held) != 0 {
		t.Errorf("held %v (%v) off the model's own words", held, err)
	}
}

// A GROK COMPACTION READS AS ITS SUMMARY, off a real run's record: the
// message 2.0.15 leaves in place of what it summarised is the thread's newest
// summary, its frame cut off.
//
// Mutation: read no summary, or keep its "[Previous conversation summary]"
// frame.
func TestAGrokCompactionReadsAsItsSummary(t *testing.T) {
	t.Parallel()
	read := &summaryRead{}
	_, err := grokHeld(t.Context(), bytes.NewReader(grokFixture(t, "compacted.record.jsonl")), "ab12cd", read)
	summary := read.reading().Text
	if err != nil || summary == "" || strings.HasPrefix(summary, "[Previous") {
		t.Errorf("summary %.80q (%v), want the compaction's own words", summary, err)
	}
}

// A GROK ARCHIVE READS AS ITS TRANSCRIPT: its record's briefs, calls and words,
// each note a hook handed on under an engine heading a note with no token (a
// hook's other words nothing), and a subagent's record a thread of its own;
// its store is passed unread.
//
// Mutations, each red: read the store as a record; read a subagent's record
// into the main thread; keep a hook's take in its words.
func TestAGrokArchiveReadsAsItsTranscript(t *testing.T) {
	t.Parallel()
	got := grokTranscriptOf(t, grokFixture(t, "plain.session.tgz"))
	kinds := map[EntryKind][]string{}
	for _, e := range got {
		kinds[e.Kind] = append(kinds[e.Kind], e.Tool+"|"+e.Text)
	}
	if b := kinds[EntryBrief]; len(b) != 3 || b[0] != "|Do the task." {
		t.Errorf("briefs %q, want the task of each of the session's three launches, as written", b)
	}
	if c := kinds[EntryToolCall]; len(c) != 1 || !strings.HasPrefix(c[0], "Shell|") {
		t.Errorf("calls %q, want the shell's", c)
	}
	if m := kinds[EntryModel]; len(m) != 3 || m[0] != "|Seq done." || m[2] != "|Plain answer." {
		t.Errorf("the model's words %q, want the answer last", m)
	}
	briefs, failures := 0, false
	for _, e := range grokTranscriptOf(t, grokFixture(t, "notes.session.tgz")) {
		if strings.Contains(e.Text, "[crewlet take") || strings.Contains(e.Text, "NOTE-") {
			t.Errorf("entry %+v carries a hook's words no engine heading opens, or a take's token", e)
		}
		if e.Kind == EntryBrief {
			briefs++
		}
		failures = failures || e.Kind == EntryToolResult && e.Failed
	}
	if !failures {
		t.Error("the result of the call that timed out is not marked failed")
	}
	if briefs != 1 {
		t.Errorf("%d briefs, want the task alone: a hook's words are never a brief", briefs)
	}
	var notes []string
	for _, e := range GrokWakeRead(t, noteHeadOpen+"ada"+noteHeadClose+"\n\nUse main.") {
		if e.Kind == EntryNote {
			notes = append(notes, e.Text)
		}
	}
	if len(notes) != 1 || strings.Contains(notes[0], "[crewlet take") {
		t.Errorf("notes %q, want the one the hook handed on, without its take", notes)
	}
	threads := map[string]bool{}
	for _, e := range grokTranscriptOf(t, grokFixture(t, "subagent-fg.session.tgz")) {
		threads[e.Thread] = true
	}
	if len(threads) != 2 || !threads[""] {
		t.Errorf("threads %v, want the main one and the subagent's", threads)
	}
}

// A CALL GROK BUILD FAILED ITSELF READS AS FAILED BY ITS WORDS ALONE: the record of a
// real 2.0.15 run cut off by a signal says its call failed to spawn, with no mark
// beside it, and a person reading the run must not take it for one that worked.
//
// Mutation: mark a result by the record's mark alone.
func TestAGrokCallFailedInWordsAloneReadsAsFailed(t *testing.T) {
	t.Parallel()
	record := grokFixture(t, "signalled.record.jsonl")
	if bytes.Contains(record, []byte("isError")) {
		t.Fatal("the record marks its failed call, so its words decide nothing here")
	}
	results := 0
	for _, e := range grokTranscriptOf(t, museArchive(t, map[string][]byte{"s.jsonl": record})) {
		if e.Kind != EntryToolResult {
			continue
		}
		results++
		if !e.Failed {
			t.Errorf("the result of the call that failed to spawn reads as %+v, want it failed", e)
		}
	}
	if results != 1 {
		t.Errorf("%d results, want the failed call's", results)
	}
	for _, e := range grokTranscriptOf(t, grokFixture(t, "plain.session.tgz")) {
		if e.Failed {
			t.Errorf("entry %+v is marked failed in a run whose call worked", e)
		}
	}
}

// grokNode is a node the helper runs on, as a box's Grok runtime holds one:
// `<runtime>/<build>/node/bin/node`, a link to the machine's.
func grokNodeRuntime(t *testing.T) string {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the Grok Build runner's helper runs under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	rt := t.TempDir()
	bin := filepath.Join(rt, "build", "node", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(node, filepath.Join(bin, "node")); err != nil {
		t.Fatal(err)
	}
	return rt
}

// untar extracts archive into dir.
func untar(t *testing.T, archive []byte, dir string) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, filepath.Clean(h.Name)) //nolint:gosec // the suite's own fixture
		if h.Typeflag == tar.TypeDir {
			_ = os.MkdirAll(path, 0o700)
			continue
		}
		writeHere(t, path)
		body, _ := io.ReadAll(tr)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A CALL GROK STORED AS FAILED IS EXPORTED AS FAILED, its hooks' answers beside it:
// the export of a real 2.0.15 session whose call timed out is the record the notes
// cases read and the one its archive carries.
//
// Mutation: read the failure off the result's part alone, where Grok writes none.
func TestTheGrokHelperExportsAFailedCallAsFailed(t *testing.T) {
	t.Parallel()
	node, dir := filepath.Join(grokNodeRuntime(t), "build", "node", "bin", "node"), t.TempDir()
	untar(t, grokFixture(t, "notes.session.tgz"), dir)
	const session = "11111111-2222-4333-8444-00000000a003"
	if code, out := grokHelperRun(t, node, "export", filepath.Join(dir, session, "session.sqlite"), dir+"/out.jsonl"); code != 0 {
		t.Fatalf("export exit %d: %s", code, out)
	}
	want := grokFixture(t, "notes.record.jsonl")
	if got, err := os.ReadFile(dir + "/out.jsonl"); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the export (%v) is\n%s\nwant the notes' record\n%s", err, got, want)
	}
	if kept, err := os.ReadFile(filepath.Join(dir, session+".jsonl")); err != nil || !bytes.Equal(kept, want) {
		t.Errorf("the archive (%v) carries\n%s\nwant the notes' record\n%s", err, kept, want)
	}
}

// THE HELPER EXPORTS A GROK STORE AS ITS RECORD AND COPIES IT WHOLE: the
// export of a real 2.0.15 session's store is the record its archive carries,
// and its copy exports the same; a store it cannot read, a command it does
// not know, or an error it did not foresee (an output under a file) fails
// closed, exit 3 with its reason.
//
// Mutations, each red: walk the root's messages out of order; keep the system
// prompt; copy the store with cp; answer an unforeseen error with exit 1.
func TestTheGrokHelperExportsAStoreAsItsRecord(t *testing.T) {
	t.Parallel()
	node, dir := filepath.Join(grokNodeRuntime(t), "build", "node", "bin", "node"), t.TempDir()
	untar(t, grokFixture(t, "plain.session.tgz"), dir)
	const session = "11111111-2222-4333-8444-00000000a001"
	run := func(args ...string) (int, string) {
		t.Helper()
		return grokHelperRun(t, node, args...)
	}
	store := filepath.Join(dir, session, "session.sqlite")
	want, _ := os.ReadFile(filepath.Join(dir, session+".jsonl"))
	if code, out := run("export", store, dir+"/out.jsonl"); code != 0 {
		t.Fatalf("export exit %d: %s", code, out)
	}
	if got, _ := os.ReadFile(dir + "/out.jsonl"); !bytes.Equal(got, want) || len(want) == 0 {
		t.Errorf("the export is\n%s\nwant the archive's record\n%s", got, want)
	}
	if code, out := run("snapshot", store, dir+"/copy.sqlite"); code != 0 {
		t.Fatalf("snapshot exit %d: %s", code, out)
	}
	if code, out := run("export", dir+"/copy.sqlite", dir+"/copy.jsonl"); code != 0 {
		t.Fatalf("export of the copy exit %d: %s", code, out)
	}
	if got, _ := os.ReadFile(dir + "/copy.jsonl"); !bytes.Equal(got, want) {
		t.Errorf("the copy exports\n%s\nwant\n%s", got, want)
	}
	if code, _ := run("export", dir+"/none.sqlite", dir+"/x"); code != 3 {
		t.Errorf("a missing store exit %d, want 3", code)
	}
	if code, _ := run("renew", store); code != 3 {
		t.Errorf("an unknown command exit %d, want 3", code)
	}
	if code, out := run("export", store, dir+"/out.jsonl/x.jsonl"); code != 3 ||
		!strings.Contains(out, "crewlet: the helper failed: ") {
		t.Errorf("an export under a file exit %d, saying %q: want 3 and the helper's reason", code, out)
	}
}

// grokStoreSays adds messages, as Grok stores one, to the end of the conversation the store
// at path holds: each a blob, listed last by the root its manifest names. The store is one
// 2.0.15 left, and nothing reads a blob's id as its content's.
func grokStoreSays(t *testing.T, node, path string, messages ...string) {
	t.Helper()
	const script = `import { DatabaseSync } from 'node:sqlite'
import { createHash } from 'node:crypto'
const [path, ...messages] = process.argv.slice(1)
const db = new DatabaseSync(path)
const text = (v) => typeof v === 'string' ? v : Buffer.from(v).toString('utf8')
const key = 'agentKv:blob:' + JSON.parse(text(db.prepare("select value from ItemTable where key = 'agentHost:sessionManifest'").get().value)).latestRootBlobIdHex
let root = Buffer.from(db.prepare('select value from cursorDiskKV where key = ?').get(key).value)
for (const m of messages) {
  const id = createHash('sha256').update(m).digest()
  db.prepare('insert or replace into cursorDiskKV(key, value) values (?, ?)').run('agentKv:blob:' + id.toString('hex'), Buffer.from(m))
  root = Buffer.concat([root, Buffer.from([0x0a, 0x20]), id])
}
db.prepare('update cursorDiskKV set value = ? where key = ?').run(root, key)`
	args := append([]string{"--no-warnings", "--input-type=module", "-e", script, path}, messages...)
	if out, err := exec.Command(node, args...).CombinedOutput(); err != nil { //nolint:gosec // the test's own script
		t.Fatalf("adding to %s: %v %s", path, err, out)
	}
}

// THE HELPER TELLS A PROMPT GROK WROTE ITSELF FROM ONE IT WAS HANDED by the frame a brief
// and a Stop hook's feedback stand in whole, and never by words it knows: a sub-agent's
// notice and a compaction's summary off real 2.0.15 stores, and the notice of a command's
// end 2.0.30 leaves, which each ends or begins as it likes. A sub-agent whose end the main
// agent has yet to answer is owed through any of Grok's own, and only a new brief of the
// run's, whatever that opens with, leaves an earlier run's behind.
//
// Mutations, each red: mark none; mark every prompt; mark one by the opening of a
// sub-agent's notice or of a summary; mark a hook's feedback; read a brief behind Grok's
// reminder beside it as Grok's; forget what is owed at a notice of Grok's; keep it past a
// brief that opens as one of them.
func TestTheGrokHelperTellsGroksOwnPromptsByTheirFrame(t *testing.T) {
	t.Parallel()
	node, dir := filepath.Join(grokNodeRuntime(t), "build", "node", "bin", "node"), t.TempDir()
	for _, name := range []string{"over", "compacted", "notes"} {
		untar(t, grokFixture(t, name+".session.tgz"), dir)
	}
	user := func(parts ...string) string {
		content := make([]map[string]string, len(parts))
		for i, p := range parts {
			content[i] = map[string]string{"type": "text", "text": p}
		}
		raw, err := json.Marshal(map[string]any{"role": "user", "content": content})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const (
		ended    = "<system-reminder>\nBackground task \"252374\" completed (exit code: 0).\nDescription: left running\n</system-reminder>"
		reopened = "<system_reminder>\nThis session was reopened.\n</system_reminder>"
		done     = `{"role":"assistant","content":[{"type":"text","text":"MAIN-DONE"}]}`
	)
	store := func(name string) string { return filepath.Join(dir, name) }
	compacted := store("11111111-2222-4333-8444-00000000a010/session.sqlite")
	for _, tc := range []struct {
		name, store string
		says        []string
		own, others []string // the openings of the record's prompts, Grok's own and not
		over        bool     // whether nothing is owed the main agent
	}{
		{name: "a sub-agent's notice", store: store("heard.sqlite"), own: []string{"<system_notification>"},
			others: []string{"MAINBRIEF"}, over: true},
		{name: "a compaction's summary", store: compacted, own: []string{grokSummaryOpen}, others: []string{"Second task.", "Third task."}, over: true},
		{name: "a hook's feedback", store: store("11111111-2222-4333-8444-00000000a003/session.sqlite"), others: []string{"Do the task."}, over: true},
		{name: "a command's notice, a sub-agent's end owed", store: store("owed.sqlite"), says: []string{user(ended), done},
			own: []string{"<system-reminder>"}, others: []string{"MAINBRIEF"}},
		{name: "a command's notice, nothing owed", store: store("heard.sqlite"), says: []string{user(ended), done},
			own: []string{"<system_notification>", "<system-reminder>"}, others: []string{"MAINBRIEF"}, over: true},
		{name: "a command's notice yet to be answered", store: store("heard.sqlite"), says: []string{user(ended)},
			own: []string{"<system_notification>", "<system-reminder>"}, others: []string{"MAINBRIEF"}},
		{name: "a new brief that opens as a notice", store: store("owed.sqlite"),
			says:   []string{user(reopened, "<user_query>\n<system_notification> is how it begins\n</user_query>"), done},
			others: []string{"MAINBRIEF", "<system_notification> is"}, over: true},
		{name: "a hook's feedback, a sub-agent's end owed", store: store("owed.sqlite"),
			says:   []string{user("<user_query>\n" + grokFeedbackOpen + "\n- Go on.\n\n</user_query>"), done},
			others: []string{"MAINBRIEF", grokFeedbackOpen}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := t.TempDir()
			copied, record := filepath.Join(at, "session.sqlite"), filepath.Join(at, "out.jsonl")
			raw, err := os.ReadFile(tc.store)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(copied, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if len(tc.says) > 0 {
				grokStoreSays(t, node, copied, tc.says...)
			}
			if code, out := grokHelperRun(t, node, "export", copied, record); code != 0 {
				t.Fatalf("export exit %d: %s", code, out)
			}
			raw, err = os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var own, others []string
			for line := range bytes.Lines(raw) {
				var l grokRecordLine
				if err := json.Unmarshal(line, &l); err != nil {
					t.Fatal(err)
				}
				switch {
				case l.User == nil || l.Hook != "":
				case l.Own:
					own = append(own, l.User.Content[0].words())
				default:
					others = append(others, l.User.Content[0].words())
				}
			}
			opens := func(prompts, want []string) bool {
				return slices.EqualFunc(prompts, want, strings.HasPrefix)
			}
			if !opens(own, tc.own) || !opens(others, tc.others) {
				t.Errorf("the record's prompts are Grok's own %.90q and others %.90q, want ones opening %q and %q", own, others, tc.own, tc.others)
			}
			code, out := grokHelperRun(t, node, "over", copied, grokFeedbackOpen)
			if want := map[bool]int{true: 0, false: 1}[tc.over]; code != want {
				t.Errorf("over exit %d (%s), want %d", code, out, want)
			}
		})
	}
}

// A GROK SESSION CARRIES TO ANOTHER BOX'S HOME WITH ITS SUBAGENTS AND
// TRANSCRIPTS: the pack is the record first, then the session's directory,
// its store a copy and no lock or link in it, then each subagent its
// transcripts name, then those transcripts; the other box's gate restores
// each directory under its own sessions, the transcripts in place of the
// box's own, where a summary names them and the next pack finds the
// subagents, and continues the session (2.0.15 resumed such a copy in another
// home, measured).
//
// Mutations, each red: drop the subagents' loop; pack a lock; restore the
// session under the writer's path; leave the transcripts out or the box's own
// in place.
func TestAGrokSessionCarriesToAnotherBoxsHome(t *testing.T) {
	t.Parallel()
	rt := grokNodeRuntime(t)
	const session, child = "11111111-2222-4333-8444-00000000a004", "719f6d55-d3d1-41e1-934d-6d792832f144"
	from, to := Paths{Home: t.TempDir() + "/a"}, Paths{Home: t.TempDir() + "/b"}
	untar(t, grokFixture(t, "subagent-fg.session.tgz"), from.GrokSessions())
	writeHere(t, filepath.Join(from.GrokSessions(), session, "usage.json.lock"))
	writeHere(t, filepath.Join(from.GrokProjects(), "tmp-a", "agent-transcripts", session, "subagents", child+".jsonl"))
	transcript := filepath.Join("tmp-a", "agent-transcripts", session, session+".jsonl")
	if err := os.WriteFile(filepath.Join(from.GrokProjects(), transcript), []byte("the whole conversation\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(to.GrokProjects(), "tmp-b", "agent-transcripts", session, session+".jsonl")
	writeHere(t, stale)
	if err := os.Symlink("/etc/hostname", filepath.Join(from.GrokSessions(), session, "linked")); err != nil {
		t.Fatal(err)
	}
	writeHere(t, from.GrokHelper())
	if err := os.WriteFile(from.GrokHelper(), grokHelperScript, 0o600); err != nil {
		t.Fatal(err)
	}
	pack := exec.Command("sh", "-c", Grok{}.Pack(from, session, from.WorkDir()+"/staged", from.WorkDir()+"/held", false)) //nolint:gosec // the test's own script
	pack.Env = append(os.Environ(), "GROK_AGENT_HOST_RUNTIME_DIR="+rt)
	if out, err := pack.CombinedOutput(); err != nil {
		t.Fatalf("the pack: %v %s", err, out)
	}
	list, err := exec.Command("tar", "-tzf", from.WorkDir()+"/held").Output()
	members := strings.Fields(string(list))
	if err != nil || len(members) == 0 || members[0] != session+".jsonl" ||
		!slices.Contains(members, session+"/session.sqlite") || !slices.Contains(members, session+"/meta.json") ||
		!slices.Contains(members, child+".jsonl") || !slices.Contains(members, child+"/session.sqlite") ||
		!slices.Contains(members, "projects/"+filepath.ToSlash(transcript)) ||
		strings.Contains(string(list), ".lock") || strings.Contains(string(list), "linked") {
		t.Fatalf("the archive lists %q (%v), want the record first, the store, the subagent, its transcripts, "+
			"no lock or link", list, err)
	}
	writeHere(t, to.SessionCarried())
	archive, _ := os.ReadFile(from.WorkDir() + "/held")
	_ = os.WriteFile(to.SessionCarried(), archive, 0o600)
	gate := grokBoxVersion + grokSessionGate(Session{ID: session, Continues: true,
		Fresh: "11111111-2222-4333-8444-0000000000a9"}.by(grokSupported()), to, false) + `printf '%s %s %s %s' "$s" "$sf" "$k" "$w"`
	out, err := exec.Command("sh", "-c", gate).Output() //nolint:gosec // the test's own script
	if err != nil || string(out) != session+" -r yes " {
		t.Fatalf("the gate answered %q (%v), want the session continued", out, err)
	}
	for _, name := range []string{session + "/session.sqlite", session + "/meta.json", child + "/session.sqlite"} {
		if _, err := os.Stat(filepath.Join(to.GrokSessions(), name)); err != nil {
			t.Errorf("%s is not under the continuing box's sessions: %v", name, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(to.GrokProjects(), transcript)); string(got) != "the whole conversation\n" {
		t.Errorf("the continuing box's transcript is %q, want the carried one", got)
	}
	if _, err := os.Stat(filepath.Join(to.GrokProjects(), "tmp-a", "agent-transcripts", session, "subagents",
		child+".jsonl")); err != nil {
		t.Errorf("the subagent's transcript is not restored, so the next pack would not find it: %v", err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Errorf("the box's own transcript of the session stayed beside the carried one")
	}
}

// grokBoxVersion is a box's `grok --version` on 2.0.15 as a run's script holds
// it, for a gate case to run on.
const grokBoxVersion = "v='grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'\n"

// A BOX RUNS GROK BUILD 2.0.15 OR NEWER, its release read off `grok --version`
// as 2.0.15 prints it; a pre-release or an unread release counts as older.
//
// Mutation: compare the release as text, or read its first word.
func TestABoxRunsGrok2015OrNewer(t *testing.T) {
	t.Parallel()
	for printed, want := range map[string]string{
		"grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]": "ok",
		"grok 2.1.0 (0a, public 1.0.110) [unified]":            "ok",
		"grok 2.0.14 (0b, public 1.0.106) [unified]":           "no",
		"grok 1.0.106 (0c)":                                    "no",
		"grok 2.0.15-beta.1 (0d) [unified]":                    "no",
		"grok":                                                 "no",
	} {
		bin := t.TempDir()
		writeHostProgram(t, bin+"/grok", []byte("#!/bin/sh\necho '"+printed+"'\n"), 0o700)
		script := "PATH=" + bin + ":$PATH\n" + grokRelease + `if [ -n "$n" ] && at ` + floorArgs(grokSupported()) + `; then echo ok; else echo no; fi`
		out, err := exec.Command("sh", "-c", script).Output() //nolint:gosec // the test's own script
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%q: %q (%v), want %s", printed, out, err, want)
		}
	}
}

// A GROK RUN DENIES ONLY TOOLS 2.0.15 OFFERS IT, each by a name its
// --disallowed-tools takes: no dead name (the harness profile's measured list
// of what 2.0.15 offers).
//
// Mutation: deny a 1.0 name (ask_user_question), or Read, a name 2.0.15 refuses.
func TestGrokDeniesOnlyToolsItIsOffered(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "providers", "llm", "harness", "testdata", "grok", "2.0.15", "tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tools struct {
		Offered     []string `json:"offered"`
		DenyRefused []string `json:"deny_refused"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil {
		t.Fatal(err)
	}
	for _, d := range grokDenied {
		if !slices.Contains(tools.Offered, d) || slices.Contains(tools.DenyRefused, d) {
			t.Errorf("the run denies %s, which 2.0.15 does not offer as a name it denies", d)
		}
	}
}

// A GROK RUN IS OFFERED NO GOAL TOOL, CAPPED OR NOT: 2.0.15 continues a goal
// with no bound that stops it cleanly ([grokDenied]), so the script denies
// CreateGoal and UpdateGoal on an uncapped run and on a capped one alike.
//
// Mutation: deny them only where uncapped, or nowhere — a case fails.
func TestAGrokRunIsOfferedNoGoalToolCappedOrNot(t *testing.T) {
	t.Parallel()
	denied := regexp.MustCompile(`--disallowed-tools '?([A-Za-z,]+)'?`)
	for _, turnCap := range []int{0, 3} {
		req := sandbox.RunRequest{Limits: sandbox.Limits{MaxTurns: turnCap}}
		script := grokScript(req, Session{ID: "11111111-2222-4333-8444-00000000a001"}, Paths{Home: t.TempDir()}, time.Minute)
		m := denied.FindStringSubmatch(script)
		if m == nil {
			t.Fatalf("cap %d: the script passes no --disallowed-tools:\n%s", turnCap, script)
		}
		for _, tool := range []string{"CreateGoal", "UpdateGoal"} {
			if !slices.Contains(strings.Split(m[1], ","), tool) {
				t.Errorf("cap %d: --disallowed-tools %s, want %s among them", turnCap, m[1], tool)
			}
		}
	}
}

// A GROK SUB-AGENT IS OFFERED NO GOAL TOOL, as recorded on the supported
// release, with the runner's denial (subagent-denied.json) and without the goal
// tools in it (subagent-control.json): in both a Task sub-agent was offered
// none and its CreateGoal call was refused, while the control's main agent was
// offered both. So 2.0.15 keeps goals from sub-agents itself, and the denial is
// the main agent's ([grokDenied]). A denial or a release the recordings were
// not made with fails until a sub-agent is recorded again.
//
// Mutation: deny one tool fewer, or support another release — the case fails.
func TestAGrokSubagentIsOfferedNoGoalTool(t *testing.T) {
	t.Parallel()
	type recording struct {
		Release    string   `json:"release"`
		Disallowed string   `json:"disallowed"`
		Main       []string `json:"main_offered"`
		Offered    []string `json:"subagent_offered"`
		CreateGoal string   `json:"subagent_create_goal"`
	}
	read := func(name string) recording {
		raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", name))
		if err != nil {
			t.Fatal(err)
		}
		var rec recording
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Release != grokSupported() {
			t.Fatalf("%s was recorded on %s, the runner drives %s: record a Task sub-agent again", name, rec.Release, grokSupported())
		}
		if !strings.HasPrefix(rec.CreateGoal, "Tool not found: CreateGoal") {
			t.Errorf("%s: the sub-agent's CreateGoal returned %q, want it refused", name, rec.CreateGoal)
		}
		return rec
	}
	denied, control := read("subagent-denied.json"), read("subagent-control.json")
	if want := strings.Join(grokDenied, ","); denied.Disallowed != want {
		t.Fatalf("the recording denied %s, the runner %s: record a Task sub-agent again", denied.Disallowed, want)
	}
	for _, d := range grokDenied {
		if slices.Contains(denied.Offered, d) {
			t.Errorf("the recorded sub-agent was offered %s, which its run denied", d)
		}
	}
	for _, goal := range []string{"CreateGoal", "UpdateGoal"} {
		if strings.Contains(control.Disallowed, goal) || !slices.Contains(control.Main, goal) || slices.Contains(control.Offered, goal) {
			t.Errorf("the control (denying %s) offered %s to its main agent %v and its sub-agent %v: want the main agent alone",
				control.Disallowed, goal, slices.Contains(control.Main, goal), slices.Contains(control.Offered, goal))
		}
	}
}

// grokDaemonRun runs a Grok Build run's daemon log parts of its script in a
// box home holding launch as its daemon logs (name to bytes), then after, and
// returns its home, and the stream lines the script adds once grok exits.
func grokDaemonRun(t *testing.T, launch, after map[string][]byte) (Paths, []byte) {
	t.Helper()
	p := museScriptHome(t, nil)
	return p, grokDaemonRunIn(t, p, "s", launch, after)
}

// grokDaemonRunIn is [grokDaemonRun] of the run of session in the box home p.
func grokDaemonRunIn(t *testing.T, p Paths, session string, launch, after map[string][]byte) []byte {
	t.Helper()
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SessionRecord(), []byte("id "+session+"\ncontinued no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	put := func(logs map[string][]byte) {
		if err := os.MkdirAll(p.GrokDaemonLogs(), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range logs {
			if err := os.WriteFile(filepath.Join(p.GrokDaemonLogs(), name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(launch)
	// The one script's word that it measured the logs, carried to its part after exit.
	gsz := string(runSh(t, grokRunStart(p)+`printf '%s' "$gsz"`))
	put(after)
	return recordsAdded(t, runSh(t, "s="+session+" gsz="+gsz+"\n"+grokDaemonUsage(p)))
}

// grokDaemonCharged is what grokEvents charges and counts of a run whose
// stream is stream then added.
func grokDaemonCharged(t *testing.T, stream string, added []byte) (sandbox.Result, int) {
	t.Helper()
	dec := &grokEvents{}
	if err := eachLine(bytes.NewReader(append([]byte(stream), added...)), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	return dec.Result(), dec.Requests()
}

// grokDaemonGap is the gap a run whose stream is stream, with added after it,
// states ([spendGapper]).
func grokDaemonGap(t *testing.T, stream string, added []byte) (types.SpendGap, types.SpendGapWhy) {
	t.Helper()
	return gapOf(&grokEvents{}, stream+string(added))
}

// A LAUNCH NOTES THE SIZE OF GROK'S OWN LOG, so a Stop hook reads the run's lines of it and
// no earlier run's: 0 where none is there yet, and nothing where it is no plain file, which
// the hook then goes without. The daemon logs are measured whichever it is.
//
// Mutations: the log left out; one not there yet left out; a link measured; one that
// cannot be measured failing the daemon logs' own.
func TestALaunchNotesTheSizeOfGroksOwnLog(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lay  func(log string) error
		want string
	}{
		"an earlier run's": {func(log string) error { return os.WriteFile(log, []byte("{}\n"), 0o600) }, "3 unified.jsonl\n"},
		"none yet":         {func(string) error { return nil }, "0 unified.jsonl\n"},
		"a link":           {func(log string) error { return os.Symlink("/dev/null", log) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, map[string]string{".grok/logs/other.log": ""})
			if err := c.lay(p.GrokLog()); err != nil {
				t.Fatal(err)
			}
			if gsz := string(runSh(t, grokRunStart(p)+`printf '%s' "$gsz"`)); gsz != "1" {
				t.Errorf("the daemon logs were measured %q, want 1", gsz)
			}
			if got, err := os.ReadFile(p.GrokDaemonStart()); err != nil || string(got) != c.want {
				t.Errorf("the launch noted %q (%v), want %q", got, err, c.want)
			}
		})
	}
}

// grokStream is a run's stream as 2.0.15 prints it, its one turn's `usage`
// short of what its requests spent: no title's, no compaction's.
const grokStream = `{"type":"usage","usage":{"input_tokens":601,"output_tokens":8,"cache_read_input_tokens":400}}
{"type":"end","stopReason":"end_turn","sessionId":"0b5e0000-0000-4000-8000-0000000000a9","modelUsage":{"stub-model":{"modelCalls":1}}}
`

// A GROK RUN IS CHARGED EVERY REQUEST ITS DAEMON LOGS GAINED, once each, AND
// ITS CAP COUNTS ITS AGENTS' STEPS ([grokCapLines]): a new session's ten
// charged, its title's and three compactions' among them, six counted; a
// resume's four in its new log, its subagent's (under its own conversation)
// included, the earlier run's log left out, three counted; a log grown since
// the launch from where it stood; a line written twice charged once; a
// capture's two attempts charged, not counted. The prompt is charged whole,
// its cached share apart, the reply as stated, its reasoning in it (2.0.15).
//
// Mutation: read every log whole, skip a log the launch did not list, add the
// cached tokens to the prompt, add the reasoning to the reply, charge a line
// written twice twice, or count a compaction, and a case goes red.
func TestAGrokRunIsChargedAndCountedOffItsDaemonLogs(t *testing.T) {
	a, b := grokFixture(t, "compacted-cached.daemon-log.txt"), grokFixture(t, "resumed-subagent.daemon-log.txt")
	const aName, bName = "daemon-105-df10d70ef90aff7a.log", "daemon-257-effcc2d8460e694c.log"
	// A MEMORY CAPTURE AND ITS RETRY, each a request of its own id (measured: a
	// capture answered unreadably twice), are both charged.
	retried := grokFixture(t, "capture-retried.daemon-log.txt")
	const retriedName = "daemon-1510-6a1f0e9c3b2d4875.log"
	// The BUILT launch of a log that then grew: it as it stood once its
	// third request's line was written; and a log with its first request's
	// line written again at its end.
	var third int
	var first []byte
	for n, l := 0, a; n < 3; {
		line := l[:bytes.IndexByte(l, '\n')+1]
		if bytes.HasPrefix(line, []byte(grokUsagePrefix)) {
			n++
		}
		third, l = third+len(line), l[len(line):]
	}
	for _, l := range bytes.SplitAfter(b, []byte("\n")) {
		if first == nil && bytes.HasPrefix(l, []byte(grokUsagePrefix)) {
			first = l
		}
	}
	twice := append(slices.Clone(b), first...)
	for _, tc := range []struct {
		name                             string
		launch, after                    map[string][]byte
		requests, in, cache, out, capped int
	}{
		{"a new session", nil, map[string][]byte{aName: a}, 10, 13303045, 4000, 115, 6},
		{"a resume with a subagent", map[string][]byte{aName: a}, map[string][]byte{bName: b}, 4, 4006, 1600, 34, 3},
		{"a log grown since the launch", map[string][]byte{aName: a[:third]}, map[string][]byte{aName: a},
			7, 7 * 1900006, 7 * 400, 10 + 11 + 12 + 13 + 14 + 15 + 16, 4},
		{"a line written twice", map[string][]byte{aName: a}, map[string][]byte{bName: twice}, 4, 4006, 1600, 34, 3},
		{"a capture and its retry", nil, map[string][]byte{retriedName: retried}, 4, 40, 0, 20, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, added := grokDaemonRun(t, tc.launch, tc.after)
			res, requests := grokDaemonCharged(t, grokStream, added)
			if requests != tc.requests || res.Turns != tc.requests || res.InputTokens != tc.in ||
				res.CacheReadTokens != tc.cache || res.OutputTokens != tc.out {
				t.Errorf("charged %d in (%d cached), %d out over %d requests (turns %d); want %d (%d), %d over %d",
					res.InputTokens, res.CacheReadTokens, res.OutputTokens, requests, res.Turns, tc.in, tc.cache, tc.out,
					tc.requests)
			}
			if n, ok, err := (Grok{}).storeRequests(t.Context(), shellBox(t), p); n.requests != tc.capped || !ok || err != nil {
				t.Errorf("the cap's count read %+v (%v, %v), want %d", n, ok, err, tc.capped)
			}
		})
	}
}

// shellBox is a box that runs each command in this machine's shell.
func shellBox(t *testing.T) *sandbox.FakeSandbox {
	box := sandbox.NewFakeSandbox("b")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Stdout: string(runSh(t, cmd))}, nil
	}
	return box
}

// GROK COUNTS EACH AGENT STEP OF EVERY RECORDED LOG: the cap's count of each
// daemon log recorded under testdata/grok is the steps its recording measured
// (testdata/grok/steps.txt, which the Stop hook's count is held to too), a
// subagent's included, the title, compactions and captures left out. Every
// recording has its row, so one of a new release whose wording moved goes red;
// an empty log is no step, and one with requests and no step line an unknown
// count, never 0 nor its requests.
//
// Mutation: count usage lines or compactions, leave a subagent's step out
// (toolName TASK), or read no step as 0, and a case goes red.
func TestGrokCountsEachAgentStepOfEveryRecordedLog(t *testing.T) {
	root := filepath.Join("testdata", "grok")
	steps := map[string]int{}
	table, err := os.ReadFile(filepath.Join(root, "steps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(table)) {
		name, n, _ := strings.Cut(strings.TrimSpace(l), " ")
		if want, err := strconv.Atoi(n); err == nil && !strings.HasPrefix(name, "#") {
			steps[name] = want
		}
	}
	seen := map[string]bool{}
	count := func(log []byte) (storeTally, bool, error) {
		p, _ := grokDaemonRun(t, nil, map[string][]byte{"daemon-1-aa.log": log})
		return (Grok{}).storeRequests(t.Context(), shellBox(t), p)
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".daemon-log.txt") {
			return err
		}
		name, _ := filepath.Rel(root, path)
		name = filepath.ToSlash(name)
		seen[name] = true
		want, ok := steps[name]
		if !ok {
			t.Errorf("%s has no row in steps.txt: state the steps its recording measured", name)
			return nil
		}
		log, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if n, ok, err := count(log); n.requests != want || !ok || err != nil {
			t.Errorf("%s: the cap's count read %+v (%v, %v), want its %d steps", name, n, ok, err, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range steps {
		if !seen[name] {
			t.Errorf("%s has a row and no recording", name)
		}
	}
	if n, ok, err := count(nil); n.requests != 0 || !ok || err != nil {
		t.Errorf("an empty log read %+v (%v, %v), want no step", n, ok, err)
	}
	var unmarked []byte
	for l := range bytes.Lines(grokFixture(t, "turn-cap-title.daemon-log.txt")) {
		if !bytes.HasPrefix(l, []byte(grokStepPrefix)) {
			unmarked = append(unmarked, l...)
		}
	}
	if n, _, err := count(unmarked); !errors.Is(err, errGrokUnmarked) {
		t.Errorf("a log of requests and no step read %+v (%v), want unknown", n, err)
	}
}

// A GROK RUN THAT USES ITS LAST TURN IS WITHIN ITS CAP: at a cap of 3, a run
// whose main agent made its 3 requests is never past it, live or at its
// collection, for the session's title or its memory capture, which no step of
// an agent's asks and --max-turns does not bound; it is still charged them.
// The fixtures are 2.0.15's logs of those runs at --max-turns 3 against a
// stand-in, memory off and on (testdata/grok/2.0.15/turn-cap.measured.txt).
//
// Mutation: count the daemon logs' usage lines, as the charge does, and both
// are past the cap; count them but the title, and the capture's run is.
func TestAGrokRunThatUsesItsLastTurnIsWithinItsCap(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		charged       int
	}{
		{"its title", "turn-cap-title.daemon-log.txt", 4},
		{"its title and its memory capture", "turn-cap-capture.daemon-log.txt", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, added := grokDaemonRun(t, nil, map[string][]byte{"daemon-1-aa.log": grokFixture(t, tc.fixture)})
			if res, requests := grokDaemonCharged(t, grokStream, added); requests != tc.charged || res.Turns != tc.charged {
				t.Errorf("charged %d requests (turns %d), want %d", requests, res.Turns, tc.charged)
			}
			n, ok, err := (Grok{}).storeRequests(t.Context(), shellBox(t), p)
			count := sandbox.RequestCount{Requests: n.requests, InFlight: (&grokEvents{}).InFlight()}
			if !ok || err != nil || n.requests != 3 || count.PastCap(3) {
				t.Errorf("the cap's count read %+v (%v, %v), past a cap of 3: %v; want 3, within it", n, ok, err, count.PastCap(3))
			}
		})
	}
}

// A GROK DAEMON LOG IS READ AS 2.0.15 WRITES IT, OR NOT AT ALL: every request
// line of the fixtures opens with [grokUsagePrefix] and reads in full; a
// request line in any other shape, or one past the line bound, leaves the
// figure partial, and so does a log that holds no request where the stream
// shows one answered, and the run is charged its stream's `usage`, the lower
// bound, never a crash; a run whose script added no lines likewise.
//
// Mutation: read a line whose shape moved as zero, or charge a partial figure,
// and a case goes red.
func TestAGrokDaemonLogIsReadAsPinnedOrNotAtAll(t *testing.T) {
	for _, name := range []string{"compacted-cached.daemon-log.txt", "resumed-subagent.daemon-log.txt"} {
		for _, l := range bytes.Split(grokFixture(t, name), []byte("\n")) {
			if !bytes.Contains(l, []byte(`"invocationId"`)) {
				continue
			}
			var g grokDaemon
			if g.line(l); g.partial || g.seen.len() != 1 {
				t.Errorf("%s: a request line read partial: %.120s", name, l)
			}
		}
	}
	whole := `{"type":"` + grokUsageMark + `"}` + "\n" + grokUsagePrefix +
		`{"conversationId":"c","usage":{"invocationId":"i1","usage":{"inputTokens":1000,"outputTokens":7,"inputTokensDetails":{"cachedTokens":400}}}}` + "\n"
	if res, n := grokDaemonCharged(t, grokStream, []byte(whole)); res.InputTokens != 1000 || res.CacheReadTokens != 400 ||
		res.OutputTokens != 7 || n != 1 {
		t.Fatalf("a whole line charged %d (%d), %d over %d, want 1000 (400), 7 over 1", res.InputTokens,
			res.CacheReadTokens, res.OutputTokens, n)
	}
	if gap, why := grokDaemonGap(t, grokStream, []byte(whole)); gap != "" {
		t.Errorf("a whole log marks its run (%q, %q), want unmarked", gap, why)
	}
	for _, tc := range []struct {
		name, added string
		why         types.SpendGapWhy
	}{
		{"no lines added", "", types.SpendWhyRequestLogsUnread},
		{"a renamed field", whole + grokUsagePrefix + `{"usage":{"invocationId":"i2","usage":{"promptTokens":5,"outputTokens":1}}}` + "\n", types.SpendWhyRequestLogPartial},
		{"a line cut short", whole + grokUsagePrefix + `{"conversationId":"c","usage":{"invoc` + "\n", types.SpendWhyRequestLogPartial},
		{"cached past the prompt", whole + grokUsagePrefix + `{"usage":{"invocationId":"i2","usage":{"inputTokens":5,"outputTokens":1,"inputTokensDetails":{"cachedTokens":6}}}}` + "\n", types.SpendWhyRequestLogPartial},
		{"another line after the mark", whole + "listening unix:///home/user/.grok/agent-host/daemon-105.sock\n", types.SpendWhyRequestLogPartial},
		{"no request where the stream shows one", `{"type":"` + grokUsageMark + `"}` + "\n", types.SpendWhyRequestLogsUnread},
	} {
		// THE STREAM'S FIGURE IS A LOWER BOUND, marked cut: its `usage` lines
		// leave out the title's and each compaction's requests.
		res, n := grokDaemonCharged(t, grokStream, []byte(tc.added))
		gap, why := grokDaemonGap(t, grokStream, []byte(tc.added))
		if res.InputTokens != 1001 || res.CacheReadTokens != 400 || res.OutputTokens != 8 || n != 1 ||
			gap != types.SpendCut || why != tc.why {
			t.Errorf("%s: charged %d (%d), %d over %d, marked (%q, %q); want the stream's 1001 (400), 8 over "+
				"its end's 1, cut (%q)", tc.name, res.InputTokens, res.CacheReadTokens, res.OutputTokens, n,
				gap, why, tc.why)
		}
	}
	dec := &grokEvents{}
	_ = eachLine(bytes.NewReader([]byte(grokStream+whole[:strings.Index(whole, "\n")+1])), dec, maxLineBytes)
	dec.Skipped(LongLine{Size: 1 << 20, Bound: maxLineBytes, Head: []byte(grokUsagePrefix)})
	if !dec.daemon.partial {
		t.Error("a request line past the bound left the figure whole")
	}
	// A STREAM'S USAGE LINE PAST THE BOUND is named where the stream is what
	// the run is charged by, and is nothing where the logs are.
	for added, want := range map[string]types.SpendGapWhy{"": types.SpendWhyUsageLineUnread, whole: ""} {
		dec := &grokEvents{}
		dec.Skipped(LongLine{Size: 1 << 20, Bound: maxLineBytes, Head: []byte(`{"type":"usage","usage":{`)})
		if _, why := gapOf(dec, grokStream+added); why != want {
			t.Errorf("a usage line past the bound, then %q, marks %q, want %q", added, why, want)
		}
	}
}

// A CONTINUED GROK SESSION IS HANDED EACH LAUNCH'S STANDING INSTRUCTIONS,
// over two resumes (ruling 2): each launch writes its own rule file into the
// rules directory its settings name, which 2.0.15 reads afresh on every
// launch, a resumed session's too (measured: RULE-ONE, then RULE-TWO, then
// RULE-THREE reached each launch's requests, and a resumed session kept the
// --rules it started with, so none rides that flag).
//
// Mutations, each red: write the rule file once per session; drop the rules
// directory from the settings; pass --rules.
func TestAContinuedGrokSessionIsHandedEachLaunchsInstructions(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	paths := PathsFor(box)
	const session = "11111111-2222-4333-8444-00000000a001"
	for i, system := range []string{"RULE-ONE", "RULE-TWO", "RULE-THREE"} {
		s := Session{ID: session}
		req := sandbox.RunRequest{Brief: "Do the task.", System: system}
		if i > 0 {
			s = Session{ID: session, Continues: true, Fresh: "11111111-2222-4333-8444-0000000000a9"}.by(grokSupported())
			req.Resume = session
		}
		if _, err := (Grok{}).WriteConfig(t.Context(), box, req, s, paths); err != nil {
			t.Fatalf("launch %d: %v", i+1, err)
		}
		if got := readBox(t, box, paths.GrokRules()+"/"+grokRuleName); strings.TrimSpace(got) != system {
			t.Errorf("launch %d's rule file is %q, want %q", i+1, got, system)
		}
		config := readBox(t, box, paths.LaunchedSettings())
		if !strings.Contains(config, "extra_rule_dirs") || !strings.Contains(config, paths.GrokRules()) {
			t.Errorf("launch %d's settings name no rules directory:\n%s", i+1, config)
		}
		if script := grokScript(req, s, paths, sandbox.JobStopGrace); strings.Contains(script, "--rules") ||
			strings.Contains(script, "--agent") {
			t.Errorf("launch %d hands its instructions on argv, which a resumed session keeps as it started", i+1)
		}
	}
}

// NO GROK LAUNCH STOPS A SHELL ITS SUB-AGENTS STILL USE: Grok Build 2.0.15 counts
// --background-shell-timeout from the main agent's turn, a sub-agent at work or
// not, so every launch hands it a wait no run reaches and is ended by its own
// script ([grokOver]); and the wait for its sub-agents is left unbounded, which
// --background-wait-timeout would bound as well.
//
// Mutation, red: drop the flag, hand it a second, pass the other, or launch
// with no watch.
func TestEveryGrokLaunchIsEndedByItsScriptAlone(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	const session = "11111111-2222-4333-8444-00000000a001"
	for name, launch := range map[string]struct {
		req sandbox.RunRequest
		s   Session
	}{
		"fresh": {sandbox.RunRequest{Brief: "Do the task."}, Session{ID: session}},
		"resumed": {sandbox.RunRequest{Brief: "Go on.", Resume: session, Limits: sandbox.Limits{MaxTurns: 3}},
			Session{ID: session, Continues: true, Fresh: "11111111-2222-4333-8444-0000000000a9"}.by(grokSupported())},
	} {
		launches := 0
		script := grokScript(launch.req, launch.s, paths, sandbox.JobStopGrace)
		if watch, _ := overWatch(paths, grokOver(paths), overInterrupt); !strings.Contains(script, watch) {
			t.Errorf("the %s launch's script never ends it", name)
		}
		for line := range strings.Lines(script) {
			if !strings.Contains(line, "grok --output-format") {
				continue
			}
			launches++
			if !strings.Contains(line, " --background-shell-timeout 31536000 ") || strings.Contains(line, "--background-wait-timeout") {
				t.Errorf("the %s launch stops a shell, or no longer waits on its sub-agents: %s", name, line)
			}
		}
		if launches == 0 {
			t.Errorf("the %s launch's script runs no grok", name)
		}
	}
}

// A GROK RUN'S CAPTURE WAIT RUNS WHILE GROK DOES, so no bound of the engine's
// cuts a natural end's capture: the engine times a script only once it says its
// harness is over ([sayHarnessOver], [sandbox.JobEndWait], 135 s against the
// wait's 240), and a hold told to end not at all. So the wait is the
// over-watch's, which looks only while the harness runs and interrupts it once
// done; in the script's way out it would outlast that bound, and the run would
// be ended as one past its harness, its capture cut.
//
// Mutation: the wait moved past the harness's end, or a copy of it there.
func TestAGrokCaptureWaitRunsWhileGrokDoes(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	script := grokScript(sandbox.RunRequest{Brief: "Do it.", Hold: "https://engine.example.com/hold"},
		Session{ID: "s"}, paths, sandbox.JobStopGrace)
	watch, _ := overWatch(paths, grokOver(paths), overInterrupt)
	wait := fmt.Sprintf(`[ "$ce" -ge %d ]`, int(grokCaptureWait/time.Second))
	at, over := strings.Index(script, watch), strings.Index(script, sayHarnessOver(paths))
	switch {
	case !strings.Contains(watch, wait) || !strings.Contains(watch, `while kill -0 "$harness"`):
		t.Errorf("Grok's over-watch holds no capture wait, or looks with no harness running:\n%s", watch)
	case at < 0 || over < 0 || at > over:
		t.Errorf("the script says its harness is over (at %d) before its watch waits on the capture (at %d)", over, at)
	case strings.Count(script, wait) != 1:
		t.Errorf("the script waits on a capture %d times, want once, in its watch", strings.Count(script, wait))
	}
}

// EVERY GROK LAUNCH WAITS FOR ITS CAPTURE AND TURNS MEMORY-V2 ON BELOW THE
// PERSON'S OWN SETTINGS: --memory-flush, without which 2.0.15 cancels a capture
// still out as it exits, never --no-memory, and no pin or unset of GROK_MEMORY,
// which outranks every file (measured). Its settings file turns
// memory_v2.enabled on only where neither the box's config.toml nor a
// managed_config.toml sets a memory key (measured: a file's false keeps memory
// off), a cut answer read as setting one; every other key stays the box's.
//
// Mutation, red: drop --memory-flush, put --no-memory or the GROK_MEMORY pin
// back, unset GROK_MEMORY, write the switch over the box's own, read neither
// managed file, read a cut answer as whole, or wait on it unbounded.
func TestEveryGrokLaunchKeepsMemoryOnAndCaptured(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	const session = "11111111-2222-4333-8444-00000000a001"
	fresh := sandbox.RunRequest{Brief: "Do the task.", System: "RULE"}
	resumed := sandbox.RunRequest{Brief: "Go on.", Resume: session, WebDenied: true, Model: "grok-x", Effort: "high",
		Limits: sandbox.Limits{MaxTurns: 3}}
	for name, launch := range map[string]struct {
		req sandbox.RunRequest
		s   Session
	}{
		"fresh":   {fresh, Session{ID: session}},
		"resumed": {resumed, Session{ID: session, Continues: true, Fresh: "11111111-2222-4333-8444-0000000000a9"}.by(grokSupported())},
	} {
		var lines []string
		for line := range strings.Lines(grokScript(launch.req, launch.s, paths, sandbox.JobStopGrace)) {
			if strings.Contains(line, "grok --output-format") {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			t.Fatalf("the %s launch's script runs no grok", name)
		}
		for _, line := range lines {
			fields := strings.Fields(line)
			if !slices.Contains(fields, "--memory-flush") || slices.Contains(fields, "--no-memory") {
				t.Errorf("the %s launch runs grok without --memory-flush, or with --no-memory: %s", name, line)
			}
		}
		for _, pin := range (Grok{}).Pins(t.Context(), launch.req, paths) {
			if pin.Name == "GROK_MEMORY" {
				t.Errorf("the %s launch pins %s=%s, over the person's own settings", name, pin.Name, pin.Value)
			}
		}
		if slices.Contains((Grok{}).Output(paths).Unset, "GROK_MEMORY") {
			t.Errorf("the %s launch unsets GROK_MEMORY, so the box's own word on memory is lost", name)
		}
	}
	managedHome := paths.GrokHome() + "/managed_config.toml"
	for _, c := range []struct {
		name    string
		files   map[string]string
		enabled string
		kept    map[string]string
		cut     bool // the box's answer ends in its output bound's note
	}{
		{"nothing set", nil, "true", nil, false},
		{"the box's memory_v2 false", map[string]string{"": "[memory_v2]\nenabled = false\n"}, "false", nil, false},
		{"the box's memory_v2 true", map[string]string{"": "[memory_v2]\nenabled = true\n"}, "true", nil, false},
		{"the box's memory false", map[string]string{"": "[memory]\nenabled = false\n"}, "",
			map[string]string{"memory.enabled": "false"}, false},
		{"another memory_v2 key", map[string]string{"": "[memory_v2]\nbatch_dream_enabled = true\n"}, "true",
			map[string]string{"memory_v2.batch_dream_enabled": "true"}, false},
		{"~/.grok's managed false", map[string]string{managedHome: "[memory]\nenabled = false\n"}, "", nil, false},
		{"the machine's managed false", map[string]string{grokSystemManaged: "[memory_v2]\nenabled = false\n"}, "",
			nil, false},
		{"a managed file setting nothing of memory", map[string]string{grokSystemManaged: "[models]\ndefault = \"x\"\n"},
			"true", nil, false},
		{"an answer cut short", map[string]string{grokSystemManaged: "[models]\ndefault = \"x\"\n"}, "", nil, true},
	} {
		box := sandbox.NewFakeSandbox("b")
		p := PathsFor(box)
		for file, content := range c.files {
			if file == "" {
				file = p.GrokConfig()
			}
			if err := box.WriteFile(t.Context(), file, []byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		// THE BOX'S OWN VIEW OF ITS MANAGED FILES, as its user reads them.
		read := boxFilesCommand([]string{managedHome, grokSystemManaged})
		box.ExecFunc = func(_ context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
			var out strings.Builder
			if cmd != read {
				return sandbox.ExecResult{}, nil
			}
			if opts.TimeoutSec <= 0 {
				t.Errorf("%s: the managed files' read has no timeout", c.name)
			}
			for _, f := range []string{managedHome, grokSystemManaged} {
				if content, held := c.files[f]; held {
					fmt.Fprintf(&out, "%s%d %s\n%s", boxFilesMark, len(content), f, content)
				}
			}
			if c.cut {
				out.WriteString("\n(1 more bytes of output not kept: past the 256 KiB a control command's output may hold)")
			} else {
				out.WriteString(boxFilesEnd)
			}
			return sandbox.ExecResult{Stdout: out.String()}, nil
		}
		answersHolds(box, [2]string{p.GrokConfig(), p.GrokConfigBox()})
		if _, err := (Grok{}).WriteConfig(t.Context(), box, fresh, Session{ID: session}, p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		settings := map[string]any{}
		if _, err := toml.Decode(readBox(t, box, p.LaunchedSettings()), &settings); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		flat := flatSettings(t, settings)
		if got := flat["memory_v2.enabled"]; got != c.enabled {
			t.Errorf("%s: the run's settings hold memory_v2.enabled %q, want %q", c.name, got, c.enabled)
		}
		for k, v := range c.kept {
			if flat[k] != v {
				t.Errorf("%s: the run's settings hold %s %q, want the box's %q", c.name, k, flat[k], v)
			}
		}
	}
}

// GROK'S SETTINGS THAT DO NOT READ ARE SAID WITHOUT THEIR VALUES, which may be
// a server's credential, and so are ones a run nested without end, whichever
// part of a launch reads them first.
//
// Mutations: say the parser's message; read the nested ones, which ends the test's process.
func TestGrokSettingsThatAreNoTOMLAreSaidWithoutTheirValue(t *testing.T) {
	t.Parallel()
	for settings, says := range map[string]string{
		"key = placeholdervalue\n": `(line 1, at the key "key")`,
		"key = \"placeholdervalue\"\nskills = " + strings.Repeat("[", 2_000_000): "(line 2: nested more than",
	} {
		_, _, err := grokMergeConfig([]byte(settings), "")
		if err == nil || !strings.Contains(err.Error(), says) || strings.Contains(err.Error(), "placeholdervalue") {
			t.Errorf("said as %v, want %s alone", err, says)
		}
		if err = grokSkillsSwitchedOff([]byte(settings), []sandbox.Skill{{Name: "review"}}, Paths{}); err != nil {
			t.Errorf("settings that don't read are the merge's to refuse, yet a skill is switched off: %v", err)
		}
	}
}

// A TURN GROK COMPLETED IS A CLEAN EXIT THOUGH ITS MEMORY FLUSH DID NOT FINISH OR
// FOUND MEMORY OFF: 2.0.15 exits 1 then, its error stream ending on one of the
// flush's two lines (measured), and the script records 0 and marks the stream
// with which, and for memory off with the launch's word on a temporary home;
// the decoder puts the matching note in the run's transcript. An exit 1 of any
// other kind (another last line, none at all, a turn not completed or never
// settled) and any other status stay as they were, unmarked.
//
// Mutation: drop the turn's outcome, the status or either line from the test,
// read the line anywhere in the error stream, swap the marks, ignore the
// temporary home's record, or drop a mark's note, and a case goes red.
func TestAGrokTurnWhoseFlushGaveUpExitsClean(t *testing.T) {
	t.Parallel()
	unsaved := `{"type":"` + grokUnsavedMark + `"}`
	off, temp := `{"type":"`+grokMemoryOffMark+`"}`, `{"type":"`+grokMemoryOffMark+`","why":"temp"}`
	skipped := "Error: memory flush skipped: Memory flush did not finish; capture will retry in the background.\n"
	offLine := "Error: memory flush skipped: Memory is turned off for this session.\n"
	completed, failed := `{"msg":"agent-host live turn settled","outcome":"Completed"}`, `{"outcome":"Failed"}`
	for _, c := range []struct {
		name, code, turn, errs, recorded, want, mark string
	}{
		{"flush gave up", "1", completed, "warn\n" + skipped, "", "0", unsaved},
		{"memory off", "1", completed, offLine, "", "0", off},
		{"memory off for a temporary home", "1", completed, offLine, "temp", "0", temp},
		{"another failure", "1", completed, "Error: something else\n", "temp", "1", ""},
		{"a failed flush", "1", completed, "Error: memory flush failed: memory: a request to Grok's background " +
			"service failed: transport error\n", "", "1", ""},
		{"no error stream", "1", completed, "", "", "1", ""},
		{"the line not last", "1", completed, skipped + "Error: then this\n", "", "1", ""},
		{"the off line not last", "1", completed, offLine + "Error: then this\n", "", "1", ""},
		{"the turn failed", "1", failed, skipped, "", "1", ""},
		{"the turn never settled", "1", "", offLine, "", "1", ""},
		{"a signal", "143", completed, skipped, "", "143", ""},
		{"a clean exit", "0", completed, "", "temp", "0", ""},
	} {
		paths := Paths{Home: t.TempDir()}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.Err(), []byte(c.errs), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.GrokMemoryTemp(), []byte(c.recorded), 0o600); err != nil {
			t.Fatal(err)
		}
		turn := ":"
		if c.turn != "" {
			turn = "printf '%s\\n' " + shellword.Quote(c.turn)
		}
		script := "code=" + c.code + "; grokturn() { " + turn + "; }\n" + grokFlushSkipped(paths) + `echo "code=$code"`
		out := string(runSh(t, script))
		if !strings.Contains(out, "code="+c.want+"\n") {
			t.Errorf("%s: the script left %q, want code=%s", c.name, out, c.want)
		}
		for _, m := range []string{unsaved, off, temp} {
			if marked := strings.Contains(out, "\n"+m+"\n"); marked != (m == c.mark) {
				t.Errorf("%s: the script marked %s: %v", c.name, m, marked)
			}
		}
	}
	paths := Paths{Home: "/home/crewlet"}
	script := grokScript(sandbox.RunRequest{}, Session{ID: "11111111-2222-4333-8444-00000000a001"}, paths, time.Minute)
	if at, exit := strings.Index(script, grokFlushSkipped(paths)), strings.LastIndex(script, `exit "$code"`); at < 0 ||
		at < strings.Index(script, "wait \"$harness\"; code=$?") || at > exit ||
		at > strings.Index(script, grokDaemonUsage(paths)) {
		t.Errorf("the run's script reads a skipped flush at %d: want it after the harness exits, before the "+
			"daemon lines' mark and the script's exit", at)
	}
	stream := `{"type":"text","data":"done"}` + "\n" + `{"type":"usage","usage":{"input_tokens":1,"output_tokens":1}}` +
		"\n" + `{"type":"end","stopReason":"end_turn"}` + "\n"
	notes := map[string]string{unsaved: grokUnsavedNote, off: grokMemoryOffNote, temp: grokMemoryTempNote}
	for _, mark := range []string{"", unsaved, off, temp} {
		d := &grokEvents{}
		text := stream
		if mark != "" {
			text += mark + "\n"
		}
		decodeAll(d, []byte(text))
		for m, note := range notes {
			if got := strings.Contains(d.Result().Transcript, note); got != (m == mark) {
				t.Errorf("a stream marked %q: the run's transcript says %q: %v", mark, note, got)
			}
		}
	}
}

// A GROK LAUNCH RECORDS WHETHER GROK STARTS IN A TEMPORARY DIRECTORY, the box's
// home, where 2.0.15 keeps its memory off (measured, by the start directory and
// not the home, testdata/grok/2.0.15/memory/measured.txt): a start under /tmp,
// /var/tmp or TMPDIR, one equal to one, and one reached through a link into one
// are; one beside TMPDIR, sharing its name's prefix, or holding it, is not.
//
// The launch asks with the run's environment, whose TMPDIR the job's start has.
//
// Mutation: drop /var/tmp or TMPDIR from the check, compare the paths unresolved,
// match a sibling sharing a prefix, or ask without the run's env: a case goes red.
func TestAGrokLaunchRecordsAStartInATemporaryDirectory(t *testing.T) {
	t.Parallel()
	if !slices.Equal(grokTempDirs, []string{"/tmp", "/var/tmp"}) {
		t.Errorf("the launch looks for a temporary start under %q, want /tmp and /var/tmp as measured", grokTempDirs)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(rel string) string {
		dir := filepath.Join(base, rel)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	link := filepath.Join(mk("links"), "into-tmpdir")
	if err := os.Symlink(mk("t2"), link); err != nil {
		t.Fatal(err)
	}
	fixed := mk("fixed")
	for _, c := range []struct {
		name, home, tmpdir string
		want               bool
	}{
		{"under TMPDIR", mk("t1/home"), filepath.Join(base, "t1"), true},
		{"TMPDIR itself", mk("t3"), filepath.Join(base, "t3"), true},
		{"through a link into TMPDIR", link, filepath.Join(base, "t2"), true},
		{"under a fixed one", mk("fixed/home"), mk("elsewhere"), true},
		{"beside TMPDIR", mk("box/home"), mk("box/.tmp"), false},
		{"sharing TMPDIR's prefix", mk("t4x/home"), mk("t4"), false},
		{"sharing a fixed one's prefix", mk("fixedx/home"), mk("elsewhere"), false},
		{"holding TMPDIR", mk("h5"), mk("h5/tmp"), false},
		{"TMPDIR unset", mk("h6"), "", false},
	} {
		env := append(os.Environ(), "TMPDIR="+c.tmpdir)
		cmd := exec.Command(prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell"), "-c", grokTempScript(c.home, []string{fixed, filepath.Join(base, "absent")}))
		cmd.Env = env
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)) == "temp"; err != nil || got != c.want {
			t.Errorf("%s: a temporary start %v (%v), want %v", c.name, got, err, c.want)
		}
	}
	box := sandbox.NewFakeSandbox("b")
	box.ExecFunc = func(_ context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd != grokTempScript("/home/crewlet", grokTempDirs) {
			return sandbox.ExecResult{}, fmt.Errorf("unexpected command %q", cmd)
		}
		if opts.Env["TMPDIR"] != "/home" {
			return sandbox.ExecResult{}, nil
		}
		return sandbox.ExecResult{Stdout: "temp\n"}, nil
	}
	got, err := grokTempStart(t.Context(), box, Paths{Home: "/home/crewlet"}, map[string]string{"TMPDIR": "/home"})
	if err != nil || !got {
		t.Errorf("the run's TMPDIR holds its home, and the launch read a temporary start %v (%v)", got, err)
	}
}

// ONE GROK HOOK ANSWER CARRIES ITS NOTES AND TOKEN WITHIN THE 10,000
// CHARACTERS 2.0.15 HANDS ITS MODEL, the head that names the hook counted, so
// the token stays whole at its end.
//
// Mutation: drop the head, or the token, from the budget.
func TestAGrokHookAnswerFitsWhatGrokHandsOn(t *testing.T) {
	t.Parallel()
	note := strings.Repeat("n", grokContextBudget)
	answer := Grok{}.hookAnswer(claudeEventToolBatch, "0f0e0d0c-0000-4000-8000-000000000001",
		[]HookNote{{Message: note}})
	var a struct {
		Out struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(answer), &a); err != nil {
		t.Fatal(err)
	}
	if n := grokHookHead + UTF16Len(a.Out.Context); n >= grokContextChars {
		t.Errorf("the head and answer are %d characters, past the %d Grok hands on whole", n, grokContextChars)
	}
	if (Grok{}).notesThatFit([]string{note, "x"}) != 1 {
		t.Error("a note filling the budget shares its answer")
	}
}

// writeHere makes the file path and its parents.
func writeHere(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readBox is path's content in b.
func readBox(t *testing.T, b sandbox.Sandbox, path string) string {
	t.Helper()
	raw, err := b.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(raw)
}

// grokMemoryDB makes a memory-v2 scope's memory_state.sqlite under scope with
// node: from 2.0.15's schema (testdata/grok/2.0.15/memory/schema.sql), or from
// meta alone as 2.0.15 makes the global one, then runs statements on it.
func grokMemoryDB(t *testing.T, node, scope string, full bool, statements ...string) {
	t.Helper()
	schema := "CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);"
	if full {
		raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", "memory", "schema.sql"))
		if err != nil {
			t.Fatal(err)
		}
		// The file holds a workspace scope's database, then the global one's.
		workspace, global, ok := strings.Cut(string(raw), "-- The global scope's")
		if !ok {
			t.Fatal("schema.sql holds no global scope's database")
		}
		schema = workspace
		if filepath.Base(scope) == "global" {
			schema = global[strings.IndexByte(global, '\n')+1:]
		}
	}
	if err := os.MkdirAll(scope, 0o700); err != nil {
		t.Fatal(err)
	}
	made := exec.Command(node, "--no-warnings", "-e", `const { DatabaseSync } = require('node:sqlite')
const d = new DatabaseSync(process.argv[1])
for (const sql of process.argv.slice(2)) d.exec(sql)
d.close()`, filepath.Join(scope, "memory_state.sqlite"), schema)
	made.Args = append(made.Args, statements...)
	if out, err := made.CombinedOutput(); err != nil {
		t.Fatalf("making %s's database: %v %s", scope, err, out)
	}
}

// A RUN WHOSE GROK DREAM STARTED MARKS ITS STREAM, and only one whose did: a
// Dream claims its notes in a scope's database before any request (schema.sql),
// and a launch starts every database afresh, so any claim is the run's, ended
// or not. No claim is no Dream, an archived note beside it too; where the
// helper cannot say (an unreadable database, a link, no node) it is said short.
// A whole daemon figure is marked cut for memory, which raises nothing, never
// named over daemon logs unread, which raise.
//
// Mutation, red: mark on an archived note's time or any memory file, read the
// global scope alone, leave the mark out where the helper cannot say, print it
// after the daemon lines', let a whole daemon figure clear it, or name memory
// first.
func TestARunWhoseGrokDreamRanMarksItsSpendShort(t *testing.T) {
	t.Parallel()
	mark := `{"type":"` + grokMemoryMark + `"}`
	rt := grokNodeRuntime(t)
	node := filepath.Join(rt, "build", "node", "bin", "node")
	const ws = "workspaces/home-32e2a881"
	store := func(t *testing.T, scope string, full bool, claims ...string) {
		t.Helper()
		var rows []string
		for i, st := range claims {
			rows = append(rows, fmt.Sprintf("INSERT INTO consolidation_operations(operation_id, status, owner, "+
				"generation, created_at) VALUES ('op%d', '%s', 'o', 1, 0)", i, st))
		}
		grokMemoryDB(t, node, scope, full, rows...)
	}
	archived := func(t *testing.T, scope string) {
		t.Helper()
		note := filepath.Join(scope, "archive", "old.md")
		writeHere(t, note)
		past := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(note, past, past); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name    string
		make    func(t *testing.T, memory string)
		runtime string
		want    bool
	}{
		{"a Dream cancelled at the exit", func(t *testing.T, m string) { store(t, m+"/"+ws, true, "claimed") }, rt,
			true},
		{"a Dream that folded restored notes", func(t *testing.T, m string) {
			store(t, m+"/"+ws, true, "completed")
			archived(t, m+"/"+ws)
		}, rt, true},
		{"a Dream that failed, beside a global store", func(t *testing.T, m string) {
			store(t, m+"/global", false)
			store(t, m+"/"+ws, true, "failed")
		}, rt, true},
		{"no claim, an archived note", func(t *testing.T, m string) {
			store(t, m+"/global", false)
			store(t, m+"/"+ws, true)
			archived(t, m+"/"+ws)
			writeHere(t, m+"/"+ws+"/topics/t.md")
			writeHere(t, m+"/"+ws+"/observations/_inbox/o.md")
		}, rt, false},
		{"no memory-v2", func(*testing.T, string) {}, rt, false},
		// Past one page: SQLite reads a file shorter than a page as empty.
		{"a database that does not read", func(t *testing.T, m string) {
			writeHere(t, m+"/"+ws+"/memory_state.sqlite")
			if err := os.WriteFile(m+"/"+ws+"/memory_state.sqlite", bytes.Repeat([]byte("x"), 8192), 0o600); err != nil {
				t.Fatal(err)
			}
		}, rt, true},
		{"a linked memory-v2", func(t *testing.T, m string) {
			if err := os.MkdirAll(filepath.Dir(m), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), m); err != nil {
				t.Fatal(err)
			}
		}, rt, true},
		{"no node", func(t *testing.T, m string) { store(t, m+"/"+ws, true) }, t.TempDir(), true},
	} {
		paths := Paths{Home: t.TempDir()}
		c.make(t, paths.GrokHome()+"/memory-v2")
		writeHere(t, paths.GrokHelper())
		if err := os.WriteFile(paths.GrokHelper(), grokHelperScript, 0o600); err != nil {
			t.Fatal(err)
		}
		run := exec.Command(prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell"),
			"-c", grokMemoryWritten(paths))
		run.Env = append(os.Environ(), "GROK_AGENT_HOST_RUNTIME_DIR="+c.runtime)
		out, err := run.Output()
		if err != nil {
			t.Fatalf("%s: the script failed: %v", c.name, err)
		}
		if strings.Contains(string(out), mark) != c.want {
			t.Errorf("%s: the script printed %q, want the mark %v", c.name, out, c.want)
		}
	}
	paths := Paths{Home: t.TempDir()}
	script := grokScript(sandbox.RunRequest{}, Session{ID: "11111111-2222-4333-8444-00000000a001"}, paths,
		time.Minute)
	if at, logs := strings.Index(script, grokMemoryWritten(paths)), strings.Index(script, grokDaemonUsage(paths)); at < 0 || at > logs {
		t.Errorf("the run's script marks memory at %d and adds the daemon lines at %d: want the mark before", at, logs)
	}

	whole := `{"type":"` + grokUsageMark + `"}` + "\n" + grokUsagePrefix +
		`{"usage":{"invocationId":"i1","usage":{"inputTokens":10,"outputTokens":2}}}` + "\n"
	for name, c := range map[string]struct {
		stream string
		gap    types.SpendGap
		why    types.SpendGapWhy
	}{
		"daemon logs whole": {mark + "\n" + whole, types.SpendCut, types.SpendWhyMemoryUncounted},
		"spend stated": {`{"type":"usage","usage":{"input_tokens":10,"output_tokens":2}}` + "\n" + mark + "\n",
			types.SpendCut, types.SpendWhyRequestLogsUnread},
		"none stated": {mark + "\n", types.SpendUnknown, types.SpendWhyRequestLogsUnread},
	} {
		if gap, why := gapOf(&grokEvents{}, c.stream); gap != c.gap || why != c.why {
			t.Errorf("%s: a run whose Dream ran marks (%q, %q), want (%q, %q)", name, gap, why, c.gap, c.why)
		}
	}
	if gap, _ := gapOf(&grokEvents{}, whole); gap != "" {
		t.Errorf("a run whose Dream did not run marks %q, want no gap", gap)
	}
}

// A GROK RUN WHOSE MAIN AGENT WAS REFUSED ONCE AND WENT ON SUCCEEDS: 2.0.15 writes
// the first prompt's `error` only as it exits, though a turn a sub-agent's end
// opened answered since. The script's line says the latest turn ended by itself;
// without it the refusal is how the run ended.
//
// Mutations, each red: take the error for the run's end whatever followed; take
// any failed run for one that went on.
func TestAGrokRunThatWentOnFromARefusalSucceeds(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"recovered", "recoveredshell"} {
		lines := subagentLines(t, Grok{}, "2.0.15", name)
		if res := (Grok{}).Parse([]byte(strings.Join(lines, "\n") + "\n")); !res.Success || res.Text != "MAIN-DONE" || res.Error != "" {
			t.Errorf("%s: success %v, text %q, error %q; want a success and MAIN-DONE", name, res.Success, res.Text, res.Error)
		}
		refused := slices.DeleteFunc(lines, func(l string) bool { return strings.Contains(l, `"`+grokTurnDone+`"`) })
		if res := (Grok{}).Parse([]byte(strings.Join(refused, "\n") + "\n")); res.Success || !strings.Contains(res.Error, "refuses this request") {
			t.Errorf("%s, its latest turn failed: success %v, error %q; want the refusal", name, res.Success, res.Error)
		}
	}
}
