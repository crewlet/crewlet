package executor

import (
	"context"
	"errors"
	"hash/maphash"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// openCodeLines is an OpenCode run's event stream: n lines of its answer,
// then the line that ends the run.
func openCodeLines(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(`{"type":"text","part":{"messageID":"msg_1","text":"step ` + strings.Repeat("x", 80) + ` ` +
			string(rune('a'+i%26)) + `"}}` + "\n")
	}
	return b.String() + `{"type":"step_finish","part":{"messageID":"msg_1","reason":"stop"}}` + "\n"
}

// AN EVENT STREAM IS READ AS ONE VERSION OF IT: one still being written when
// its read reaches the size its open found is decoded to its last whole line,
// its unended last line never a line, and its transcript keeps only what its
// redaction settled, so a password's key a later line may answer is left out,
// saying the stream was still being written; one cut or written over
// meanwhile is refused as a piece, the run no success. A local collection
// under no bound reads it whole. Each holds what its brief told of a meet, once.
//
// Mutations, each red: hand on the unended last line of a stream still being
// written; end its transcript as though it had ended; leave the note out;
// show its answer, joined across events, as it stands; take a cut stream for
// whole; drop what the brief told with a cut stream.
func TestAnEventStreamIsReadAsOneVersionOfIt(t *testing.T) {
	t.Parallel()
	// Its answer's last line a password's key, whose value a line written
	// later may hold: no transcript of a stream still being written shows it.
	const key = "the deploy's password:"
	lines := openCodeLines(20)
	whole := lines[:strings.LastIndexByte(lines[:len(lines)-1], '\n')+1] +
		`{"type":"text","part":{"messageID":"msg_1","text":"` + key + `"}}` + "\n" +
		lines[strings.LastIndexByte(lines[:len(lines)-1], '\n')+1:]
	for _, c := range []struct {
		name  string
		edit  func(b *sandbox.FakeSandbox, path string)
		check func(t *testing.T, res sandbox.Result)
	}{
		{"untouched", func(*sandbox.FakeSandbox, string) {}, func(t *testing.T, res sandbox.Result) {
			if !res.Success || strings.Contains(res.Transcript, "still being written") {
				t.Errorf("an untouched stream collected as success %v, transcript %.120q", res.Success, res.Transcript)
			}
		}},
		{"still being written", func(b *sandbox.FakeSandbox, path string) {
			// Opened with its last line, the run's end, not yet broken
			// (unbroken below): the break comes after the open, so that
			// line is not read as one.
			b.AppendInPlace(path, []byte("\n"+`{"type":"text","part":{"messageID":"msg_2","text":"later"}}`))
		}, func(t *testing.T, res sandbox.Result) {
			if !strings.Contains(res.Transcript, "the run's event stream was still being written") ||
				strings.Contains(res.Transcript, "later") || strings.Contains(res.Transcript, key) || res.Success {
				t.Errorf("a stream still being written collected as success %v, its transcript %.300q; want its "+
					"settled whole lines, saying so, and its unbroken last line, the run's end, not read",
					res.Success, res.Transcript)
			}
			// Its answer, joined across events a later one could join, is
			// not shown as it stands.
			if strings.Contains(res.Text, "step x") || !strings.Contains(res.Error, "still being written") {
				t.Errorf("a stream still being written left the answer %.80q and the failure %.200q; want "+
					"neither shown, saying why", res.Text, res.Error)
			}
		}},
		{"cut while read", func(b *sandbox.FakeSandbox, path string) {
			b.TruncateInPlace(path, len(whole)/2)
		}, func(t *testing.T, res sandbox.Result) {
			if res.Success || !strings.Contains(res.Error, "changed while the collection read it") {
				t.Errorf("a stream cut while read collected as success %v with %.300q; want it refused",
					res.Success, res.Error)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := NewOpenCode()
			b := sandbox.NewFakeSandbox("box-1")
			p := PathsFor(b)
			opened := whole
			if c.name == "still being written" {
				opened = strings.TrimSuffix(whole, "\n")
			}
			b.Put(p.Result(), opened)
			b.Put(p.ExitCode(), "0")
			b.Put(p.MeetTold(), leadSaid("Which flag?"))
			b.Streams = func(path string, r io.Reader) io.Reader {
				if path == p.Result() {
					c.edit(b, path)
				}
				return r
			}
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if strings.Count(res.Transcript, "[heard 1 lead] Which flag?") != 1 {
				t.Errorf("what the brief told of a meet is not in the transcript once: %.300q", res.Transcript)
			}
			c.check(t, res)
		})
	}
}

// EVERY RUNNER'S EVENT DECODER ENDS ITS TRANSCRIPT WHERE A STREAM STILL BEING
// WRITTEN SETTLED ([transcribed]), so no runner's transcript takes the size
// its read found for its stream's end.
//
// Mutation: leave a runner's decoder out.
func TestEveryRunnersDecoderEndsItsTranscriptWhereItsStreamSettled(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		if _, ok := h.Events().(transcribed); !ok {
			t.Errorf("%s's event decoder does not end its transcript where its stream settled", h.Name())
		}
	}
}

// A TRANSCRIPT OF A STREAM STILL BEING WRITTEN KEEPS ONLY WHAT ITS REDACTION
// SETTLED, to its last whole entry: a line ending in a password's key, whose
// value a later line may hold, is left out with all after it, held raw or
// streamed past its hold; where the redaction refused, a note stands for it.
//
// Mutation: take the transcript as though its stream had ended.
func TestATranscriptOfAStreamStillBeingWrittenKeepsWhatSettled(t *testing.T) {
	t.Parallel()
	entries := []string{"compiling the build", "linking the build", "the deploy's password:"}
	refused := func(w io.Writer) liveRedaction { return &discardStream{w: w, refuse: true} }
	for name, c := range map[string]struct {
		tr   transcriptLines
		want string
	}{
		"held raw": {transcriptLines{}, "compiling the build\nlinking the build"},
		"streamed": {transcriptLines{hold: 1}, "compiling the build\nlinking the build"},
		"refused":  {transcriptLines{hold: 1, newStream: refused}, "is not kept: its event stream was still being written"},
	} {
		for _, e := range entries {
			c.tr.add(e)
		}
		c.tr.unended = true
		if text, _, _ := c.tr.result(); name == "refused" && !strings.Contains(text, c.want) ||
			name != "refused" && text != c.want {
			t.Errorf("%s: the transcript is %q; want %q", name, text, c.want)
		}
	}
}

// A STAND-IN RESULT COMES ONLY FROM THE ONE CHECKED READ OF THE STREAM: where
// Claude Code's result file is empty, its stream's last whole line stands in,
// marked as the one read goes and read back from that open, never by path,
// which could read the next job's file. A stream cut while read stands nothing
// in; one still being written has its unended result line taken for no line;
// one written over after the read, or its line rewritten and the stream grown
// past it, stands nothing in: a cut or changed line never collects as a
// success, nor shows its answer.
//
// Mutations, each red: read the stream again by path; keep the last line of a
// stream refused as changed; take the unended line for a line; skip the change
// check after reading the line back; skip the check of its bytes.
func TestAStandInResultComesOnlyFromTheOneCheckedRead(t *testing.T) {
	t.Parallel()
	line := `{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}` + "\n"
	const result = `{"type":"result","subtype":"success","is_error":false,"result":"Built it."}`
	other := strings.Replace(result, "Built it.", "Fails it.", 1)
	none := func(*sandbox.FakeSandbox, string) {}
	for _, c := range []struct {
		name, stream string
		// edit runs at the stream's open, after the one read its result file's
		// read, before the line is read back.
		edit, after func(b *sandbox.FakeSandbox, path string)
		success     bool
	}{
		{"whole", strings.Repeat(line, 40) + result + "\n", none, none, true},
		// A fake box's read reads the bytes its open found, its result line
		// the last whole one; the cut tells only in what became of the file.
		{"cut while read", strings.Repeat(line, 40) + result + "\n",
			func(b *sandbox.FakeSandbox, path string) { b.TruncateInPlace(path, 40) }, none, false},
		{"its result line not yet ended", strings.Repeat(line, 40) + result,
			func(b *sandbox.FakeSandbox, path string) { b.AppendInPlace(path, []byte(" and more words\n")) },
			none, false},
		// Its line as it was, the stream before it not.
		{"written over after its read", strings.Repeat(line, 40) + result + "\n", none,
			func(b *sandbox.FakeSandbox, path string) {
				b.RewriteInPlace(path, []byte(strings.Replace(strings.Repeat(line, 40), "working", "WORKING", 1)+
					result+"\n"))
			}, false},
		// An append, which alone leaves what was read as it was.
		{"its line rewritten and grown past", strings.Repeat(line, 40) + other + "\n", none,
			func(b *sandbox.FakeSandbox, path string) {
				b.RewriteInPlace(path, []byte(strings.Repeat(line, 40)+result+"\n"))
				b.AppendInPlace(path, []byte(line))
			}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := NewClaudeCode()
			b := sandbox.NewFakeSandbox("box-1")
			p := PathsFor(b)
			b.Put(p.Stream(), c.stream)
			b.Put(p.Result(), "")
			b.Put(p.ExitCode(), "0")
			var mu sync.Mutex
			opens := 0
			b.Streams = func(path string, r io.Reader) io.Reader {
				switch path {
				case p.Stream():
					mu.Lock()
					opens++
					mu.Unlock()
					c.edit(b, path)
				case p.Result():
					return &beforeRead{Reader: r, then: func() { c.after(b, p.Stream()) }}
				}
				return r
			}
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if opens != 1 {
				t.Errorf("the stream was opened %d times, want once", opens)
			}
			// Neither the success nor the answer: a refused stream's failure
			// alone keeps the first, and its line must not give the second.
			stood := strings.Contains(res.Text, "Built it.")
			if res.Success != c.success || stood != c.success {
				t.Errorf("a stream %s collected as success %v, text %q, error %.200q; want success and "+
					"its answer %v", c.name, res.Success, res.Text, res.Error, c.success)
			}
		})
	}
}

// beforeRead is a read that runs then once, before its first read.
type beforeRead struct {
	io.Reader
	then func()
	done bool
}

func (f *beforeRead) Read(p []byte) (int, error) {
	if !f.done {
		f.done = true
		f.then()
	}
	return f.Reader.Read(p)
}

// A STAND-IN LINE IS NEVER READ FROM A READ THAT CANNOT READ IT AGAIN: an open
// with no [sandbox.ReadAgain] fails closed, as a refusal, rather than reading
// the stream by path.
//
// Mutation: read the line from anything but the read's own open.
func TestAStandInLineFromAnOpenThatCannotReadAgainIsRefused(t *testing.T) {
	t.Parallel()
	stream := &piece{path: "/home/user/.crewlet/stream.jsonl", what: "the event stream",
		body: io.NopCloser(strings.NewReader("{}\n")), size: 3}
	last := streamLast{seed: maphash.MakeSeed()}
	last.mark(0, []byte("{}"))
	raw, refusal, err := last.resultLine(stream)
	if err != nil || raw != nil || !strings.Contains(refusal, "could not be read again") {
		t.Errorf("a stand-in from an open that cannot read again gave %q, refusal %q, %v; want a refusal",
			raw, refusal, err)
	}
}

// AN EVENT STREAM'S READ ENDED BY ITS CONTEXT IS AN ERROR, never the stream's
// end: a collection cancelled while it decodes stops there, holding its opens
// and weight no longer, and what it decoded is never taken for the stream.
//
// Mutation: take the context's end for the stream's.
func TestAnEventStreamsReadEndedByItsContextIsAnError(t *testing.T) {
	t.Parallel()
	runner := NewOpenCode()
	b := sandbox.NewFakeSandbox("box-1")
	path := PathsFor(b).WorkDir() + "/stream.jsonl"
	// Past one buffered read, so the read goes on after the cancel.
	b.Put(path, openCodeLines(2000))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Streams = func(_ string, r io.Reader) io.Reader {
		return &beforeRead{Reader: r, then: cancel}
	}
	stream, _, err := openStream(t.Context(), b, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	read, refusal, err := runner.decodeStream(ctx, &collectionPieces{stream: stream, told: &piece{}}, false)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a stream read whose context ended decoded %d bytes of answer, refusal %q, error %v; "+
			"want the context's end as the error", len(read.result.Text), refusal, err)
	}
}
