package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// chatTrimHarness is a chat harness the trim's cases pack: its runner's
// harness, the directory its chat file sits under, and the file's member.
type chatTrimHarness struct {
	name   string
	t      recordTrimmer
	cfg    func(Paths) string
	member string
}

var qwenTrimHarness = chatTrimHarness{"qwen", QwenCode{}, func(p Paths) string { return p.QwenDir() },
	"projects/-tmp-sb-work-proj/chats/11111111-2222-4333-8444-0000000005b5.jsonl"}

// chatTrimFixture is testdata's chat file name of h's measured release.
func chatTrimFixture(t *testing.T, h chatTrimHarness, name string) []byte {
	t.Helper()
	dir := map[string]string{"qwen": "qwen/0.28.4"}[h.name]
	return codexFile(t, filepath.Join("testdata", dir, name))
}

// chatPackRun packs record as h's chat file in a box of its own at at, its
// session written by release and its run begun after start lines ("" for not
// known), and returns the file as packed, the archive and the word beside it
// ("" for none).
func chatPackRun(t *testing.T, h chatTrimHarness, record []byte, release, start string,
	at trimPoints) (string, []byte, string) {
	t.Helper()
	p := Paths{Home: t.TempDir()}
	file := filepath.Join(h.cfg(p), h.member)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, record, 0o600); err != nil {
		t.Fatal(err)
	}
	q := shellword.Quote
	staged, dest := p.SessionPackStaging("trim"), p.SessionPackHeld("trim")
	script := "s=x cm=" + q(h.member) + " " + trimRelVar + "=" + q(release) + " " + trimStartVar + "=" + q(start) +
		" packed=\n" + chatPackAt(p, packAt{staged: staged, dest: dest}, h.cfg(p), h.t, at) +
		`[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, p.Home, script); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	archive := codexFile(t, dest)
	word, err := os.ReadFile(trimMarkOf(dest))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	members := codexMembers(t, archive)
	if len(members) != 1 {
		t.Fatalf("the archive holds %d members, want the chat file alone", len(members))
	}
	return members[h.member], archive, string(word)
}

// chatLinesOf is record's lines, each with its break.
func chatLinesOf(record []byte) [][]byte {
	lines := bytes.SplitAfter(record, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// chatCutOf is record as the measured rule cuts it before the line its newest
// compaction opens on (boundary, from 1; 0 for none) for a run begun after
// start lines: line 1 and every line past min(boundary-1, start), where that
// is 2 or more, whole otherwise; and where cut, the cut copy's lines that held
// the run's start, digested as the box's `cksum` digests them.
func chatCutOf(record []byte, boundary, start int) ([]byte, sandbox.LinePrefix) {
	c := min(boundary-1, start)
	if boundary == 0 || c < 2 {
		return record, sandbox.LinePrefix{}
	}
	lines := chatLinesOf(record)
	kept := slices.Concat(append([][]byte{lines[0]}, lines[c:]...)...)
	n := start - c + 1
	var sum cksum
	_, _ = sum.Write(slices.Concat(chatLinesOf(kept)[:n]...))
	return kept, chatRunStartOf(strconv.Itoa(n) + " " + sum.String())
}

// qwenNewestCompaction is the line (from 1) record's newest compaction opens
// on, decoded: its newest `chat_compression` system record; 0 for none.
func qwenNewestCompaction(record []byte) int {
	newest := 0
	for i, l := range chatLinesOf(record) {
		var e struct{ Type, Subtype string }
		if json.Unmarshal(l, &e) == nil && e.Type == "system" && e.Subtype == "chat_compression" {
			newest = i + 1
		}
	}
	return newest
}

// chatTrimCase is one pack of a record from its run's start.
type chatTrimCase struct {
	h        chatTrimHarness
	fixture  string
	boundary func([]byte) int
}

// A TRIMMED QWEN CODE PACK KEEPS WHAT ITS LOAD LOADS FROM ITS RUN'S START, at
// its newest `chat_compression` record, a run's in a git work tree and one's
// outside it alike.
//
// Mutation: cut at the oldest record, match it with its git branch alone, or
// past the run's start, and a case goes red.
func TestATrimmedQwenPackKeepsWhatItsResumeLoads(t *testing.T) {
	t.Parallel()
	chatTrimCases(t, []chatTrimCase{{qwenTrimHarness, "chat-compacted-thrice.jsonl", qwenNewestCompaction},
		{qwenTrimHarness, "chat-compact.jsonl", qwenNewestCompaction}}, qwenRelease())
}

// chatTrimCases packs each case's fixture from every run start that cuts it
// differently, and holds each pack to [chatCutOf].
func chatTrimCases(t *testing.T, cases []chatTrimCase, release string) {
	t.Helper()
	for _, c := range cases {
		record := chatTrimFixture(t, c.h, c.fixture)
		lines, boundary := len(chatLinesOf(record)), c.boundary(record)
		if boundary < 3 {
			t.Fatalf("%s holds no compression past its second line: the case proves nothing", c.fixture)
		}
		for _, start := range []int{lines, boundary + 1, boundary, boundary - 1, boundary - 5, 3, 2} {
			t.Run(fmt.Sprintf("%s from %d", c.fixture, start), func(t *testing.T) {
				t.Parallel()
				want, prefix := chatCutOf(record, boundary, start)
				got, archive, mark := chatPackRun(t, c.h, record, release, strconv.Itoa(start), trimEverything)
				if got != string(want) {
					t.Errorf("the pack kept %d of %d lines, want %d", strings.Count(got, "\n"), lines,
						strings.Count(string(want), "\n"))
				}
				wantMark := sandbox.ArchiveTrim{RecordBytes: int64(len(record)), KeptBytes: int64(len(want)),
					Prefix: prefix}
				if got := parseTrimMark(mark, int64(len(archive))); got != wantMark {
					t.Errorf("the pack's word %q reads as %+v, want %+v", mark, got, wantMark)
				}
			})
		}
	}
}

// A CHAT PACK IS NEVER CUT PAST ITS RUN'S START: a run that began its session
// (0), one whose start is not known, or a line, packs its file whole past the
// point, and says nothing.
//
// Mutation: read a start not known as 0 lines, cut a session its run began, or
// cut line 2 of a one-line start, and a case goes red.
func TestAChatPackIsNeverCutPastItsRunsStart(t *testing.T) {
	t.Parallel()
	record := chatTrimFixture(t, qwenTrimHarness, "chat-compacted-thrice.jsonl")
	for _, start := range []string{"0", "", "1", "x", "-5"} {
		t.Run("from "+start, func(t *testing.T) {
			t.Parallel()
			got, _, mark := chatPackRun(t, qwenTrimHarness, record, qwenRelease(), start, trimEverything)
			if got != string(record) || mark != "" {
				t.Errorf("the pack kept %d of %d bytes and said %q, want it whole and unsaid", len(got),
					len(record), mark)
			}
		})
	}
}

// A CHAT PACK WITH NOTHING TO TRIM AT IS PACKED WHOLE: a file with no
// compaction, and one whose message names a compaction's fields, keep every
// line, and no word says otherwise.
//
// Mutation: match a form anywhere in a line, and a case goes red.
func TestAChatPackWithNothingToTrimAtIsPackedWhole(t *testing.T) {
	t.Parallel()
	qwen := chatTrimFixture(t, qwenTrimHarness, "chat-note.jsonl")
	boundary := chatLinesOf(chatTrimFixture(t, qwenTrimHarness, "chat-compacted-thrice.jsonl"))[63]
	said, _ := json.Marshal(string(boundary))
	named := slices.Concat(qwen, []byte(`{"uuid":"n","parentUuid":null,"sessionId":"s","timestamp":"t",`+
		`"type":"user","message":{"role":"user","parts":[{"text":`+string(said)+`}]}}`+"\n"), qwen[bytes.IndexByte(qwen, '\n')+1:])
	for name, record := range map[string][]byte{
		"with no compaction":        qwen,
		"naming one in its message": named,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := strconv.Itoa(len(chatLinesOf(record)))
			got, _, mark := chatPackRun(t, qwenTrimHarness, record, qwenRelease(), start, trimEverything)
			if got != string(record) || mark != "" {
				t.Errorf("the pack kept %d of %d bytes and said %q, want it whole and unsaid", len(got),
					len(record), mark)
			}
		})
	}
}

// ONLY THE MEASURED CHAT RELEASES ARE TRIMMED: a session another release
// wrote, or one whose writer the pack was not told, is packed whole past the
// point, and so is one below the points.
//
// Mutation: drop the release's check or the points', and a case goes red.
func TestOnlyTheMeasuredChatReleasesAreTrimmed(t *testing.T) {
	t.Parallel()
	record := chatTrimFixture(t, qwenTrimHarness, "chat-compacted-thrice.jsonl")
	start := strconv.Itoa(len(chatLinesOf(record)))
	for _, run := range []struct {
		release string
		at      trimPoints
	}{{"", trimEverything}, {"0.1.0", trimEverything}, {qwenRelease() + "1", trimEverything},
		{qwenRelease(), trimPoints{plain: 1 << 40, packed: 1 << 40}}} {
		t.Run(fmt.Sprintf("%q %d", run.release, run.at.plain), func(t *testing.T) {
			t.Parallel()
			got, _, mark := chatPackRun(t, qwenTrimHarness, record, run.release, start, run.at)
			if got != string(record) || mark != "" {
				t.Errorf("packed %d of %d bytes, saying %q; want it whole", len(got), len(record), mark)
			}
		})
	}
}

// EVERY CHAT PACK TRIMS AT THE TAKE'S BOUNDS FROM ITS RUN'S START: the run's
// end, a pack on demand (a stop's) and a save of the chat harness run the one
// trim at [trimAt], the run's end naming the box's bare release and its
// script's own start (its line count where it continued, 0 where it began its
// session, none where neither is known), and every pack the engine runs the
// release and the start its record names.
//
// Mutation: pack one path at other points or untrimmed, set no start on a
// path, or read a start not known as 0, and a case goes red.
func TestEveryChatPackTrimsAtTheTakesBoundsFromItsRunsStart(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const session = "7c0ffee0-5b5b-4a4a-8c8c-000000002020"
	continued := Session{ID: session, Continues: true, Fresh: "7c0ffee0-5b5b-4a4a-8c8c-000000002021"}
	script := qwenScript(sandbox.RunRequest{Brief: "x", Resume: session}, continued, p, time.Second)
	h := qwenTrimHarness
	save, err := QwenCode{}.PackSave(p, sessionRecord{id: session}, p.SessionSaveStaging("t", "1"),
		p.SessionSave("t", "1"))
	if err != nil {
		t.Fatal(err)
	}
	end := bareReleaseShell(trimRelVar) + chatPackAt(p, packAt{staged: p.SessionStaging(),
		dest: p.SessionCapture()}, h.cfg(p), h.t, trimAt())
	for name, c := range map[string]struct{ script, want string }{
		"end": {script, strings.TrimSuffix(end, "\n")},
		"stop": {QwenCode{}.Pack(p, session, p.SessionPackStaging("1"), p.SessionPackHeld("1"), true),
			chatPackAt(p, packAt{staged: p.SessionPackStaging("1"), dest: p.SessionPackHeld("1"), working: true},
				h.cfg(p), h.t, trimAt())},
		"save": {save, chatPackAt(p, packAt{staged: p.SessionSaveStaging("t", "1"), dest: p.SessionSave("t", "1"),
			working: true}, h.cfg(p), h.t, trimAt())},
	} {
		if !strings.Contains(c.script, c.want) || !strings.Contains(c.want, fmt.Sprint(trimPlainPoint)) {
			t.Errorf("the %s pack does not trim at the take's bounds by its release", name)
		}
	}
	if !strings.Contains(script, chatRunStartFrom()) {
		t.Errorf("the run's script sets no start to trim from")
	}
	for name, c := range map[string]struct{ vars, want string }{
		"continued":           {`k=yes cf=f; printf '1\n2\n3\n' > f`, "3"},
		"began":               {`k=no cf=`, "0"},
		"continued with none": {`k=yes cf=`, "unset"},
	} {
		out, errText, code := codexShell(t, t.TempDir(), c.vars+"\n"+chatRunStartFrom()+"\n"+
			`printf '%s' "${`+trimStartVar+`:-unset}"`)
		if code != 0 || out != c.want {
			t.Errorf("a run %s trims from %q (exit %d: %s), want %q", name, out, code, errText, c.want)
		}
	}
	for name, c := range map[string]struct{ record, want string }{
		"continued": {"continued yes\nwhy \nfrom 7 123 456\n", "\n" + trimStartVar + "=7\n"},
		"began":     {"continued no\nwhy \n", "\n" + trimStartVar + "=0\n"},
		"not known": {"continued yes\nwhy \n", "\n" + trimStartVar + "=\n"},
	} {
		box := sandbox.NewFakeSandbox("box-1")
		box.Put(PathsFor(box).SessionRecord(), "id "+session+"\n"+c.record+"release "+qwenRelease()+"\n")
		box.ExecFunc = func(_ context.Context, _ string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{ExitCode: packNothing}, nil
		}
		if _, err := NewQwenCode().PackSave(t.Context(), box, "node:1", session); err != nil {
			t.Fatal(err)
		}
		if execs := box.Execs(); len(execs) == 0 || !strings.Contains(execs[len(execs)-1].Command, c.want) {
			t.Errorf("a save of a run %s names no start %q off its record: %+v", name, c.want, execs)
		}
	}
}

// A TRIMMED CHAT TAKE FINDS ITS RUN START IN THE CUT COPY: a continued
// Qwen Code run's pack trimmed past its record's start is taken with the
// start its pack restated, found whole in the archive, so the capture keeps
// the run's start at the cut copy's line; without the restatement, restating
// the record's own, or beside a record naming fewer lines than it restates,
// the take keeps none, since the record's lines are no longer the archive's.
//
// Mutation: check the record's start on a trimmed archive, or take a
// restatement longer than the record's, and a case goes red.
func TestATrimmedChatTakeFindsItsRunStartInTheCutCopy(t *testing.T) {
	t.Parallel()
	record := chatTrimFixture(t, qwenTrimHarness, "chat-compacted-thrice.jsonl")
	// BOUNDARY is the newest compaction's line: the cut keeps line 1 and every
	// line from it on, so the start's line lands at start-boundary+2.
	const start, boundary, session = 75, 64, "11111111-2222-4333-8444-0000000005b5"
	if got := qwenNewestCompaction(record); got != boundary {
		t.Fatalf("the fixture's newest compaction opens on line %d, want %d", got, boundary)
	}
	fromOf := func(lines int) string {
		var sum cksum
		_, _ = sum.Write(slices.Concat(chatLinesOf(record)[:lines]...))
		return strconv.Itoa(lines) + " " + sum.String()
	}
	from := fromOf(start)
	_, archive, mark := chatPackRun(t, qwenTrimHarness, record, qwenRelease(), strconv.Itoa(start), trimEverything)
	restated := parseTrimMark(mark, int64(len(archive))).Prefix
	if restated.Lines != start-boundary+2 {
		t.Fatalf("the pack restated %+v, want the cut copy's %d lines", restated, start-boundary+2)
	}
	kept := strings.Join(strings.SplitN(mark, " ", 4)[:3], " ")
	for name, c := range map[string]struct {
		mark, from string
		want       int64
	}{
		"restated":                    {mark, from, restated.Lines},
		"not restated":                {"", from, 0},
		"restated as its record":      {kept + " " + from + "\n", from, 0},
		"beside a record of fewer":    {mark, fromOf(int(restated.Lines) - 1), 0},
		"beside a record of no start": {mark, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := sandbox.NewFakeSandbox("box-1")
			paths := PathsFor(box)
			rec := "id " + session + "\ncontinued yes\nwhy \n"
			if c.from != "" {
				rec += "from " + c.from + "\n"
			}
			box.Put(paths.SessionRecord(), rec+"release "+qwenRelease()+"\n")
			box.Put(paths.SessionCapture(), string(archive))
			if c.mark != "" {
				box.Put(trimMarkOf(paths.SessionCapture()), c.mark)
			}
			spool := unboundSpool(t.TempDir())
			taken, err := NewQwenCode().TakeSession(t.Context(), box, sandbox.SessionTake{Spool: spool,
				MaxBytes: int64(len(archive)), Session: session})
			if err != nil || taken.Body == nil {
				t.Fatalf("the take: %+v, %v", taken, err)
			}
			if _, err := io.Copy(io.Discard, taken.Body); err != nil {
				t.Errorf("reading the take: %v", err)
			}
			_ = taken.Body.Close()
			if got := taken.RunLines(); got != c.want {
				t.Errorf("the take keeps the run's start at line %d, want %d", got, c.want)
			}
		})
	}
}

// A LINE FORM READS ALIKE IN GO AND IN AWK: every form a pack's awk is built
// from holds the same lines under `LC_ALL=C awk` as under [lineForm.holds],
// the Go reading of its definition: every line of the measured chat files,
// and lines whose holes escape a quote or a backslash, end on a backslash at
// the bound, run to the bound and one past it, or hold a character of several
// bytes before it.
//
// Mutation: count the bound in characters, walk a hole past an escaped quote,
// or stop a hole at its first backslash, in either, and a line goes red.
func TestALineFormReadsAlikeInGoAndInAwk(t *testing.T) {
	t.Parallel()
	forms := qwenCompressions()
	var lines [][]byte
	for _, name := range []string{"chat-compacted-thrice.jsonl", "chat-compact.jsonl"} {
		for _, l := range chatLinesOf(chatTrimFixture(t, qwenTrimHarness, name)) {
			lines = append(lines, bytes.TrimSuffix(l, []byte("\n")))
		}
	}
	head := `{"uuid":"u","parentUuid":null,"sessionId":"s","timestamp":"t","type":"system",` +
		`"provenance":"system","cwd":"`
	tail := `","version":"0.28.4","subtype":"chat_compression","systemPayload":{`
	opening := func(cwd string) string { return head + cwd + tail }
	// fill is the x's that take an opening to n bytes.
	fill := func(n int) string { return strings.Repeat("x", n-len(opening(""))) }
	for _, l := range []string{
		opening(`a\"b`), opening(`a\\`), opening(`a\\\"`), opening(`a\`), opening(`é`),
		opening(fill(lineFormMaxBytes)), opening(fill(lineFormMaxBytes + 1)),
		opening(fill(lineFormMaxBytes)) + `"summary":"x"}}`,
		opening("é" + fill(lineFormMaxBytes-1)), opening(strings.Repeat("x", lineFormMaxBytes)),
		head + strings.Repeat("x", lineFormMaxBytes-len(head)-1) + `\` + tail,
		head + strings.Repeat("é", (lineFormMaxBytes-len(head))/2+1) + tail,
		head, `{"uuid":"`, "", `"`, `\`,
	} {
		lines = append(lines, []byte(l))
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lines"), append(bytes.Join(lines, []byte("\n")), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := make([]string, len(forms))
	for i, f := range forms {
		calls[i] = "holds($0, " + awkString(f.name) + ")"
	}
	out, errText, code := codexShell(t, dir, "LC_ALL=C awk "+shellword.Quote(lineFormsAwk(forms...)+
		"{ print "+strings.Join(calls, " ")+" }")+" lines")
	if code != 0 {
		t.Fatalf("awk exited %d: %s", code, errText)
	}
	read := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(read) != len(lines) {
		t.Fatalf("awk read %d lines of %d", len(read), len(lines))
	}
	for i, l := range lines {
		var want strings.Builder
		for _, f := range forms {
			if f.form.holds(l) {
				want.WriteString("1")
			} else {
				want.WriteString("0")
			}
		}
		if read[i] != want.String() {
			t.Errorf("line %d (%.60q, %d bytes): awk holds %s, Go %s", i, l, len(l), read[i], want.String())
		}
	}
}

// holds reports whether line, a line's raw bytes without its break, is of
// form f within its first [lineFormMaxBytes].
func (f lineForm) holds(line []byte) bool {
	if len(line) > lineFormMaxBytes {
		line = line[:lineFormMaxBytes]
	}
	rest, ok := bytes.CutPrefix(line, []byte(f.pieces[0]))
	for _, p := range f.pieces[1:] {
		end := jsonBodyEnd(rest)
		if !ok || end < 0 {
			return false
		}
		rest, ok = bytes.CutPrefix(rest[end:], []byte(p))
	}
	return ok
}

// jsonBodyEnd is where the JSON string body s opens with ends, at its closing
// quote, a backslash escaping the byte after it; -1 where s never closes it.
func jsonBodyEnd(s []byte) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}
