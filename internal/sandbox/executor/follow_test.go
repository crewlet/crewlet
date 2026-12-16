package executor_test

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// read is one read of a live reading, failing the case on an error.
func read(t *testing.T, reading sandbox.LiveReading, b sandbox.Sandbox) sandbox.LiveRead {
	t.Helper()
	got, err := reading.Read(t.Context(), b)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return got
}

// grow writes text to the file at p as a writer holding it open does: the
// same file, what it lacks of text appended, or a new file where there is none.
func grow(t *testing.T, b *sandbox.FakeSandbox, p, text string) {
	t.Helper()
	held, err := b.ReadFile(t.Context(), p)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(held) == 0 {
		b.Put(p, text)
		return
	}
	if !strings.HasPrefix(text, string(held)) {
		t.Fatalf("grow: %q does not continue the file", text)
	}
	b.AppendInPlace(p, []byte(text[len(held):]))
}

func textEvent(text string) string {
	return `{"type":"text","part":{"text":"` + text + `"}}` + "\n"
}

// A LIVE READING IS THE PARSED TRANSCRIPT, REDACTED, and touches nothing.
//
// What a person watching a run wants is what it is doing now; the box's
// environment holds the seat's credentials, so a key the agent echoed must not
// reach a screen; and a read racing the completion poll must not change what
// the poll sees.
func TestALiveReadingIsTheTranscriptRedacted(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	p := paths(b)
	secret := "sk-ant-api03-" + strings.Repeat("x", 40)
	b.Put(p.Result(), textEvent("cloning the repository")+textEvent("exporting "+secret+" and running go test"))
	b.Put(p.Err(), "stderr is not what a parsed transcript run shows")

	got := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b)
	if got.Source != sandbox.SourceTranscript || !strings.HasPrefix(got.Origin, "transcript@") || got.Behind != 0 {
		t.Errorf("source %q, origin %q, behind %d; want the transcript, read whole",
			got.Source, got.Origin, got.Behind)
	}
	if strings.Contains(got.Text, secret) {
		t.Error("a credential the agent echoed reached the live output unredacted")
	}
	if got.Text != "cloning the repository\nexporting "+redact.Marker+"api-key] and running go test\n" {
		t.Errorf("text = %q; want every entry, a line each", got.Text)
	}
	if got.Finished || got.AsOf.IsZero() {
		t.Errorf("finished %v, as of %v; want a running job, stamped", got.Finished, got.AsOf)
	}
	if done, _ := b.ReadFile(t.Context(), p.Done()); len(done) != 0 {
		t.Error("a read wrote the done marker")
	}
}

// A READING TAKES ONLY WHAT WAS WRITTEN SINCE: every read adds the entries the
// stream gained, under the same origin, and never repeats one.
//
// Mutation: decode the stream's window again on every read, and the second
// read repeats the first entry; read the harness's end as the job's, and that
// read is finished.
func TestALiveReadingTakesOnlyWhatWasWrittenSince(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	p := paths(b)
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
	stream := textEvent("first")
	b.Put(p.Result(), stream)
	first := read(t, reading, b)
	if first.Text != "first\n" {
		t.Fatalf("first read = %q", first.Text)
	}
	// A partial event is not a line yet: it waits for its line break.
	// So it does once the harness is over: the script may still write its own.
	grow(t, b, p.Result(), stream+textEvent("second")+`{"type":"text","part":{"te`)
	b.Put(p.Done(), "harness-over\n")
	second := read(t, reading, b)
	if second.Text != "second\n" || second.Origin != first.Origin || second.Finished {
		t.Errorf("second read = %q under %q, finished %v; want only the new entry, under %q, of a job not done",
			second.Text, second.Origin, second.Finished, first.Origin)
	}
	grow(t, b, p.Result(), stream+textEvent("second")+`{"type":"text","part":{"text":"third"}}`+"\n")
	if got := read(t, reading, b); got.Text != "third\n" {
		t.Errorf("third read = %q; want the event that finished writing", got.Text)
	}
}

// WHAT A READING SHOWS IS THE WHOLE TEXT REDACTED, however the reads fell: an
// error stream written a few bytes at a time, with a private key and a
// password on a later line in it, settles to exactly what redacting the whole
// stream gives — and shows neither secret in clear at any read.
//
// Mutation: show every complete line as it lands, and the key's body is on
// screen before its END line redacts it.
func TestALiveReadingIsTheWholeTextRedactedHoweverItArrives(t *testing.T) {
	t.Parallel()
	const body = "MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun"
	stderr := "cloning\n-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(body+"\n", 6) +
		"-----END RSA PRIVATE KEY-----\nlogin password:\n  hunter2\nbuilding\nlast line, unfinished"
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))

	var shown strings.Builder
	var origin string
	for at := 0; at < len(stderr); at += 37 {
		grow(t, b, p.Err(), stderr[:min(at+37, len(stderr))])
		got := read(t, reading, b)
		shown.WriteString(got.Text)
		if strings.Contains(shown.String(), body) || strings.Contains(shown.String(), "hunter2") {
			t.Fatalf("a secret was shown before its shape was whole: %q", shown.String())
		}
		if origin == "" {
			origin = got.Origin
		}
		if got.Source != sandbox.SourceStderr || got.Origin != origin {
			t.Fatalf("source %q, origin %q; want the error stream, under %q", got.Source, got.Origin, origin)
		}
	}
	b.Put(p.Done(), "0")
	final := read(t, reading, b)
	shown.WriteString(final.Text)
	if !final.Finished || final.Held != 0 {
		t.Errorf("finished %v, held %d; want a done job with nothing held back", final.Finished, final.Held)
	}
	if want := redact.Secrets(stderr); shown.String() != want {
		t.Errorf("shown:\n%q\nwant the whole stream redacted:\n%q", shown.String(), want)
	}
}

// THE READING SWITCHES TO THE TRANSCRIPT WHEN IT SPEAKS: a job whose stream
// has said nothing shows its error stream, and the moment the transcript has
// an entry it is the account shown, under its own origin.
func TestAReadingSwitchesToTheTranscriptWhenItSpeaks(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	p := paths(b)
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))

	if got := read(t, reading, b); got.Source != sandbox.SourceNone || got.Text != "" {
		t.Fatalf("an empty box = %+v; want nothing to show", got)
	}
	b.Put(p.Err(), "starting the agent\n")
	early := read(t, reading, b)
	if early.Source != sandbox.SourceStderr || early.Text != "starting the agent\n" {
		t.Fatalf("a box with only stderr = %+v; want its stderr", early)
	}
	b.Put(p.Result(), textEvent("on it"))
	spoke := read(t, reading, b)
	if spoke.Source != sandbox.SourceTranscript || spoke.Origin == early.Origin || spoke.Text != "on it\n" {
		t.Errorf("once the transcript speaks = %+v; want it, under its own origin", spoke)
	}
}

// TWO READINGS OF ONE STREAM AGREE: the same origin and the same text, which is
// what lets a run's next owner continue a viewer where its last owner left it.
func TestTwoReadingsOfOneStreamAgree(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	var stream strings.Builder
	for i := range 50 {
		stream.WriteString(textEvent(fmt.Sprintf("step %d", i)))
	}
	b.Put(paths(b).Result(), stream.String())

	one := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b)
	other := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b)
	if one.Origin != other.Origin || one.Text != other.Text {
		t.Errorf("two readings disagree: %q/%d bytes and %q/%d bytes",
			one.Origin, len(one.Text), other.Origin, len(other.Text))
	}
}

// A READING IS THE SAME HOWEVER ITS READS FELL. One decoder follows the stream
// for the whole reading, so a tool call read in one poll is still known when
// its result lands in a later one, and two owners derive the same text, which
// lets a viewer continue across an owner move rather than reset.
//
// Mutation: take a fresh decoder for every read, and the failed call read a
// poll after it was made loses its number and its time.
func TestAReadingIsTheSameHoweverItsReadsFell(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	whole := strings.Join(claudeRunStream[:len(claudeRunStream)-1], "\n") + "\n"
	b.Put(p.Stream(), whole)
	once := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b)

	b.Put(p.Stream(), "")
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
	var polled strings.Builder
	for i := range len(claudeRunStream) - 1 {
		grow(t, b, p.Stream(), strings.Join(claudeRunStream[:i+1], "\n")+"\n")
		polled.WriteString(read(t, reading, b).Text)
	}
	if !strings.Contains(once.Text, "[failed 3 1250ms]") {
		t.Fatalf("the stream read at once = %q; want its failed call numbered and timed", once.Text)
	}
	if polled.String() != once.Text {
		t.Errorf("read a line a poll:\n%s\nwant what one read of the whole stream says:\n%s",
			polled.String(), once.Text)
	}
}

// A READING SHOWS WHAT A CLAUDE RUN IS DOING: the transcript of the stream so
// far, before the run ends.
func TestALiveReadingShowsARunningClaudeRun(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	// Mid-run: the stream so far, no result and no done marker.
	b.Put(p.Stream(), strings.Join(claudeRunStream[:7], "\n")+"\n")
	b.Put(p.Err(), "not what a run that streams shows")

	got := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b)
	want := "I'll run the suite first.\n[tool 1] Bash: go test ./...\n[ok 1 2400ms]\n" +
		"[tool 2] Read: /home/user/repo/flaky_test.go\n[ok 2]\n[tool 3] Bash: go test -run TestFlaky -count=20 ./...\n"
	if got.Source != sandbox.SourceTranscript || got.Text != want || got.Finished {
		t.Errorf("read = source %q, finished %v, text\n%s\nwant the stream's transcript so far",
			got.Source, got.Finished, got.Text)
	}
}

// A LIVE READING ENDS ON THE NOTE ITS SKIPPED LINES ARE OWED: once the job is
// done, a stream that ends on lines past the bound is said to its end as the
// record says it, every entry a line, whether the last read brings those lines
// or an earlier one did. At [testLineBound], for both harnesses.
//
// Mutation: take a done reading's entries without the end, and it stops short
// of the note the record ends on.
func TestALiveReadingEndsOnTheNoteItsSkippedLinesAreOwed(t *testing.T) {
	t.Parallel()
	skipped := strings.Repeat("x", testLineBound+1)
	for _, tc := range []struct {
		name   string
		runner func() *executor.Runner
		stream func(executor.Paths) string
		lines  []string
	}{
		{"claude code", executor.NewClaudeCode, executor.Paths.Stream, claudeRunStream[:3]},
		{"opencode", executor.NewOpenCode, executor.Paths.Result,
			[]string{strings.TrimSuffix(textEvent("working"), "\n")}},
	} {
		for _, readFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, read before done %v", tc.name, readFirst), func(t *testing.T) {
				t.Parallel()
				runner := executor.Bounded(tc.runner(), sandbox.MaxFailureBytes, testLineBound)
				b := box(t, runner)
				p := paths(b)
				b.Put(tc.stream(p), strings.Join(slices.Concat(tc.lines, []string{skipped, skipped}), "\n")+"\n")
				reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
				var shown strings.Builder
				if readFirst {
					shown.WriteString(read(t, reading, b).Text)
				}
				b.Put(p.Done(), "0")
				shown.WriteString(read(t, reading, b).Text)

				res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
				if err != nil {
					t.Fatalf("Collect: %v", err)
				}
				if !strings.HasSuffix(res.Transcript, "[note] 2 line(s) of output, 128 KiB, not read: "+
					"past the 64 KiB one line of a run's output may hold") {
					t.Fatalf("the record = %q; want it to end on the note for the two lines", res.Transcript)
				}
				if shown.String() != res.Transcript+"\n" {
					t.Errorf("the reading showed:\n%q\nwant the record, a line each:\n%q",
						shown.String(), res.Transcript+"\n")
				}
			})
		}
	}
}

// A TRANSCRIPT'S ENTRIES ARE THEIR OWN WORDS: each is trimmed, so a done job's
// live text, a line an entry, is the collected transcript and one break, even
// where an error ends in spaces or says nothing, or a call's subject holds a
// blank line or one ending in spaces. One with nothing left is none
// (TestAnEntryWithNoWordsIsNone).
//
// Mutation: add each entry as its decoder wrote it, and the reading ends on the
// spaces the record trims, and both keep those of a line inside.
func TestALiveTranscriptsEntriesEndOnTheirWords(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Result(), strings.Join([]string{
		`{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed",` +
			`"input":{"command":"make build   \n\nmake test"}}}}`,
		`{"type":"error","error":""}`,
		`{"type":"error","error":"boom \n"}`,
	}, "\n")+"\n")
	b.Put(p.Done(), "0")
	shown := read(t, runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1)), b).Text

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !strings.Contains(res.Transcript, "\n[input 1]\n") || !strings.HasSuffix(res.Transcript, "\n[error] boom") {
		t.Fatalf("the record = %q; want the blank subject line and the error read", res.Transcript)
	}
	for _, line := range strings.Split(res.Transcript, "\n") {
		if line != strings.TrimSpace(line) {
			t.Errorf("the record's line %q does not end on its words", line)
		}
	}
	if shown != res.Transcript+"\n" {
		t.Errorf("the reading showed:\n%q\nwant the record, a line each:\n%q", shown, res.Transcript+"\n")
	}
}

// A LIVE READ WRITES THROUGH ONE OF THE NODE'S SETS AND GIVES IT BACK: each
// read of a reading takes one of the stage buffers' sets its node lends live
// readings, so a read finding none free waits until one is given back, then
// reads; and every read gives its set back, the free list's one set taken
// again by the next read and free once the reads are done.
//
// Mutation: read without a set ([liveStream.redacting]), and the waiting
// read does not wait; or keep the set past the read, and the next read waits
// for ever.
func TestALiveReadWritesThroughOneOfTheNodesSetsAndGivesItBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runner := executor.NewOpenCode()
		b := box(t, runner)
		p := paths(b)
		sets := redact.NewStageBuffers(1)
		reading := runner.Follow(sandbox.RunHandle{}, sets)
		stream := textEvent("first")
		b.Put(p.Result(), stream)
		if got := read(t, reading, b); got.Text != "first\n" {
			t.Fatalf("first read = %q", got.Text)
		}
		held, err := sets.Take(t.Context())
		if err != nil {
			t.Fatalf("the read kept its set: %v", err)
		}
		grow(t, b, p.Result(), stream+textEvent("second"))
		got := make(chan sandbox.LiveRead, 1)
		go func() {
			r, err := reading.Read(t.Context(), b)
			if err != nil {
				t.Errorf("the read that waited for a set: %v", err)
			}
			got <- r
		}()
		synctest.Wait()
		select {
		case r := <-got:
			t.Fatalf("a read with no set free read %q", r.Text)
		default:
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(held)
		s.Park()
		if r := <-got; r.Text != "second\n" {
			t.Fatalf("the read that waited for a set read %q", r.Text)
		}
		grow(t, b, p.Result(), stream+textEvent("second")+textEvent("third"))
		if r := read(t, reading, b); r.Text != "third\n" {
			t.Fatalf("third read = %q", r.Text)
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := sets.Take(ended); err != nil {
			t.Fatalf("after the reads, the set is not free: %v", err)
		}
	})
}

// A READING KEEPS NO STAGE BUFFER BETWEEN ITS READS: what a read gathered of
// the transcript is written and settled while the read holds its set, so its
// redaction parks after, keeping only what it holds, and the reading is
// charged less than half a set of stage buffers: neither the stages' buffers
// nor the node's sets it was lent them from. The first entry is long enough
// that the redaction runs its stages; the short one after waits to be written.
//
// Mutations, each red: settle after the set is given back
// ([liveStream.readLines]), and the entry is written through stages that
// allocate buffers and keep them; charge the node's sets ([sharedType]).
func TestAReadingKeepsNoStageBufferBetweenItsReads(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := box(t, runner)
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
	long := strings.Repeat("words ", 40<<10)
	b.Put(paths(b).Result(), textEvent(long)+textEvent("second"))
	if got := read(t, reading, b); !strings.HasSuffix(got.Text, "\nsecond\n") {
		t.Fatalf("the read did not show the short entry: it ends %q", got.Text[max(0, len(got.Text)-64):])
	}
	if held, set := reading.Held(), int64(redact.StageSetBytes()); held >= set/2 {
		t.Errorf("between reads the reading is charged %d bytes, half a set of stage buffers (%d) or more",
			held, set)
	}
}

// THE READ THAT ENDS A STREAM ENDS ITS REDACTION THROUGH A SET: once the job
// is done, the read that finds nothing new still closes the stream's
// redaction, which writes what it held through its stages, so it waits for
// one of the node's sets like any other and shows the rest once it has one.
//
// Mutation: end the stream outside its set ([liveStream.read]), and the read
// that ends it does not wait.
func TestTheReadThatEndsAStreamWaitsForASet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runner := executor.NewOpenCode()
		b := box(t, runner)
		p := paths(b)
		sets := redact.NewStageBuffers(1)
		reading := runner.Follow(sandbox.RunHandle{}, sets)
		b.Put(p.Result(), textEvent("first"))
		if got := read(t, reading, b); got.Text != "first\n" || got.Finished {
			t.Fatalf("the premise: the first read showed %q, finished %v", got.Text, got.Finished)
		}
		held, err := sets.Take(t.Context())
		if err != nil {
			t.Fatalf("the read kept its set: %v", err)
		}
		b.Put(p.Done(), "0")
		got := make(chan sandbox.LiveRead, 1)
		go func() {
			r, err := reading.Read(t.Context(), b)
			if err != nil {
				t.Errorf("the read that ends the stream: %v", err)
			}
			got <- r
		}()
		synctest.Wait()
		select {
		case r := <-got:
			t.Fatalf("with no set free, the read that ends the stream ended it, finished %v", r.Finished)
		default:
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(held)
		s.Park()
		if r := <-got; !r.Finished {
			t.Errorf("the read that waited for a set did not end the stream")
		}
	})
}

// A LIVE READ HOLDS NO SET WHILE IT READS THE BOX: a read whose box stalls
// mid-stream leaves the node's one set of stage buffers free the while, and
// once the box answers it redacts what it read and shows it.
//
// Mutation: take the set before reading the box rather than around each
// batch's redaction ([liveStream.redacting]), and a take while the box stalls
// finds none free.
func TestALiveReadHoldsNoSetWhileItReadsTheBox(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runner := executor.NewOpenCode()
		b := box(t, runner)
		p := paths(b)
		stall := make(chan struct{})
		b.Streams = func(name string, r io.Reader) io.Reader {
			if name != p.Result() {
				return r
			}
			return stalled{gate: stall, r: r}
		}
		b.Put(p.Result(), textEvent("first"))
		sets := redact.NewStageBuffers(1)
		reading := runner.Follow(sandbox.RunHandle{}, sets)
		got := make(chan sandbox.LiveRead, 1)
		go func() {
			r, err := reading.Read(t.Context(), b)
			if err != nil {
				t.Errorf("the read of a stalled box: %v", err)
			}
			got <- r
		}()
		synctest.Wait()
		select {
		case r := <-got:
			t.Fatalf("the premise: the read of a stalled box read %q", r.Text)
		default:
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		set, err := sets.Take(ended)
		if err != nil {
			t.Fatalf("while the box stalled the read held the node's one set: %v", err)
		}
		s := redact.NewLiveStream(io.Discard)
		s.Resume(set)
		s.Park()
		close(stall)
		if r := <-got; r.Text != "first\n" {
			t.Fatalf("the read, once the box answered, read %q", r.Text)
		}
	})
}

// stalled is r, each read waiting for gate to close.
type stalled struct {
	gate <-chan struct{}
	r    io.Reader
}

func (s stalled) Read(p []byte) (int, error) {
	<-s.gate
	return s.r.Read(p)
}
