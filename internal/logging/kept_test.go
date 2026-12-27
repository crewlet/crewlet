package logging

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// keeps has this process keep its copy in the returned buffer beside a console, both cleared at the end.
func keeps(t *testing.T, level slog.Level) (kept, console *bytes.Buffer) {
	t.Helper()
	kept, console = &bytes.Buffer{}, &bytes.Buffer{}
	Configure(level, FormatText, console)
	t.Cleanup(func() {
		SetConsole(true)
		Configure(slog.LevelInfo, FormatConsole, io.Discard)
	})
	SetKept(kept)
	return kept, console
}

// WHAT A NODE ANSWERS FROM DOESN'T DEPEND ON HOW IT IS SET TO LOG. One that logs at error alone still says what
// happened, and one at debug says nothing more, since a line there may carry what the company wrote.
//
// Mutation: install the copy at the process's level, or in its format.
func TestTheNodesOwnCopyIsTheSameWhateverTheLogIsSetTo(t *testing.T) {
	kept, console := keeps(t, slog.LevelError)
	log := Get("copy")
	log.Debug("a_detail")
	log.Info("a_start")
	SetVerbosity(slog.LevelDebug, FormatConsole)
	log.Debug("another_detail")
	log.Warn("a_wait")
	quiet := slog.LevelError
	SetFile(FileSink{Writer: io.Discard, Level: &quiet})
	log.Info("an_end")
	SetFile(FileSink{})

	var names []string
	for raw := range bytes.Lines(kept.Bytes()) {
		l, err := ParseLine(raw)
		if err != nil || l.Component != "copy" || l.At.IsZero() {
			t.Fatalf("the copy holds %q, read as %+v: %v", raw, l, err)
		}
		names = append(names, l.Level.String()+" "+l.Event)
	}
	if want := []string{"INFO a_start", "WARN a_wait", "INFO an_end"}; !slices.Equal(names, want) {
		t.Errorf("the copy holds %v, want %v", names, want)
	}
	if said := console.String(); strings.Contains(said, "a_start") || !strings.Contains(said, "another_detail") {
		t.Errorf("the copy changed what the console says: %q", said)
	}

	SetKept(nil)
	before := kept.Len()
	log.Error("afterwards")
	if kept.Len() != before || !strings.Contains(console.String(), "afterwards") {
		t.Errorf("a copy that was taken away got %q, and the console says %q", kept.String()[before:], console)
	}
}

// NOBODY ASKED FOR THE COPY, so it is no destination that an operator can do with alone: a process told to be
// silent with no file named keeps its console, as it does without the copy.
//
// Mutation: count the copy among the destinations before the console is given up.
func TestTheNodesOwnCopyIsNoReasonToBeSilent(t *testing.T) {
	kept, console := keeps(t, slog.LevelInfo)
	SetConsole(false)
	Get("copy").Info("a_line")
	for name, out := range map[string]string{"copy": kept.String(), "console": console.String()} {
		if !strings.Contains(out, "a_line") {
			t.Errorf("the %s doesn't have the line: %q", name, out)
		}
	}
}

// A LINE SAYS WHAT ITS NUMBERS ARE. JSON has a duration as bare nanoseconds, which no reader of an answer can tell
// from a count.
//
// Mutation: leave a duration as it is written.
func TestTheNodesOwnCopySaysADurationInWords(t *testing.T) {
	kept, _ := keeps(t, slog.LevelInfo)
	Get("copy").Info("a_wait", "waited", 1500*time.Millisecond, "tries", 3, slog.Group("next", "in", time.Minute))
	l, err := ParseLine(kept.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if said := l.Said(); said != (Said{Rest: "waited=1.5s tries=3 next.in=1m0s"}) {
		t.Errorf("the line says %q", said)
	}
}

// A LINE IS READ BACK AS IT WAS LOGGED: every attribute in its order, a name that a logger and a call both gave,
// words that are quoted, what is no text at all, and one that has the name of a field of the line's own. What it failed
// with and what the engine makes of that are apart from the rest, which is where who did it is named.
//
// Mutations: read it into a map; leave out a group's name; quote nothing; refuse a name that stands twice; have the
// last of a name be the line's; leave what it failed with, or what is made of that, among the rest.
func TestALineIsReadBackAsItWasLogged(t *testing.T) {
	kept, _ := keeps(t, slog.LevelInfo)
	Get("copy").With("seat", "eng.alice").Info("a_line", "seat", "eng.bob", "error", errors.New("dial tcp: refused\nagain"),
		"detail", "it is tried again", "by", "ada", "empty", "", "ok", true, "none", nil, "names", []string{"a", "b"},
		"bytes", "\xff", slog.Group("run", "id", 7, "level", 2, slog.Group("box", "node", "node-a")), "time", "noon",
		"component", "cable", "error", "and once more")
	l, err := ParseLine(kept.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	want := Said{Error: "dial tcp: refused\nagain", Detail: "it is tried again",
		Rest: `seat=eng.alice seat=eng.bob by=ada empty="" ok=true none=null names=["a","b"] bytes=` + "\ufffd" +
			` run.id=7 run.level=2 run.box.node=node-a time=noon component=cable error="and once more"`}
	if said := l.Said(); said != want || l.Event != "a_line" || l.Level != slog.LevelInfo || l.Component != "copy" || l.At.IsZero() {
		t.Errorf("%+v says\n%+v, want\n%+v", l, said, want)
	}
	if text := want.String(); text != want.Rest+` error="dial tcp: refused\nagain" detail="it is tried again"` {
		t.Errorf("all of it reads %s", text)
	}
	if text := (Said{Error: "EOF"}).String(); text != "error=EOF" {
		t.Errorf("an error alone reads %s", text)
	}

	whole := kept.String()
	for name, raw := range map[string]string{"half a line": whole[:len(whole)/2], "one and the next": whole[:40] + whole,
		"two lines in one": whole + whole, "no object": `"a_line"`, "nothing": "\n", "zeros": "\x00\x00\x00\n",
		"no time": `{"level":"INFO","msg":"a_line"}`} {
		if l, err := ParseLine([]byte(raw)); err == nil {
			t.Errorf("%s is read as %+v", name, l)
		}
	}

	// Its reader goes on to use the bytes for the next.
	held := l.Clone()
	clear(kept.Bytes())
	if said := held.Said(); said != want {
		t.Errorf("a line that was held on to says %+v", said)
	}
}

// A COPY THAT CAN'T BE WRITTEN IS NO REASON FOR A NODE NOT TO START, OR TO LOSE IT FOR GOOD: it is said once, with
// what is lost by it, and tried again at the next line. What it holds from before is read meanwhile.
//
// Mutations: refuse to open; say what a log file's failure means; give the file up.
func TestTheNodesOwnCopyOutlivesADiskItCantBeWrittenTo(t *testing.T) {
	at := filepath.Join(t.TempDir(), "store")
	if err := os.WriteFile(at, nil, FileMode); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	f := OpenKept(filepath.Join(at, "node.log"), 1, 1, &report)
	t.Cleanup(func() { _ = f.Close() })
	for range 3 {
		if _, err := f.Write([]byte("lost\n")); err == nil {
			t.Fatal("a line was written below a file")
		}
	}
	if said := report.String(); strings.Count(said, "\n") != 1 || !strings.Contains(said, "the log itself goes on") ||
		strings.Contains(said, "LOST") {
		t.Errorf("of a copy that can't be written it is said %q", said)
	}
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("kept\n")); err != nil {
		t.Errorf("the copy isn't tried again: %v", err)
	}
	if got := holds(t, f); !slices.Equal(got, []string{"kept\n"}) || !strings.Contains(report.String(), "writing again") {
		t.Errorf("the copy holds %q, and it is said %q", got, &report)
	}

	// As a full disk leaves it: nothing more can be written, and what there is can be read.
	f.mu.Lock()
	_ = f.f.Close()
	f.f = nil
	f.mu.Unlock()
	if got := holds(t, f); !slices.Equal(got, []string{"kept\n"}) {
		t.Errorf("with nothing to write to, the copy holds %q", got)
	}
}

// holds is what each of f's files holds, the newest first.
func holds(t *testing.T, f *File) []string {
	t.Helper()
	parts, err := f.Parts()
	if err != nil {
		t.Fatal(err)
	}
	return readsParts(t, parts)
}

func readsParts(t *testing.T, parts []*Part) (out []string) {
	t.Helper()
	for _, part := range parts {
		text, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		if err := part.Close(); err != nil {
			t.Error(err)
		}
		out = append(out, string(text))
	}
	return out
}

// WHOEVER READS A LOG HAS WHAT IT HELD WHEN THEY BEGAN, the newest file first, each line once and none cut: it goes
// on being written, and rotated, under them.
//
// Mutations: open the files by name as they are read; leave out the rotated ones; read a file to its end then.
func TestALogIsReadAsItStoodWhileItIsWritten(t *testing.T) {
	f, _, _ := sink(t, "crewlet.log", 1, 3)
	const size = 256 << 10
	want := make([]string, 0, 4)
	for i := range 10 {
		if _, err := f.Write(record(i, size)); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range [][]int{{8, 9}, {4, 5, 6, 7}, {0, 1, 2, 3}} {
		var text []byte
		for _, i := range file {
			text = append(text, record(i, size)...)
		}
		want = append(want, string(text))
	}
	parts, err := f.Parts()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, err := f.Write(record(10+i, size)); err != nil {
			t.Fatal(err)
		}
	}
	if got := readsParts(t, parts); !slices.Equal(got, want) {
		t.Errorf("the log is read as %d files of %v, want %v", len(got), firsts(got), firsts(want))
	}
}

// firsts is the beginning of each text.
func firsts(texts []string) (out []string) {
	for _, text := range texts {
		out = append(out, text[:min(len(text), 12)])
	}
	return out
}
