package executor

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// keyEntries is a private key, one transcript entry per line.
func keyEntries() []string {
	key := []string{"-----BEGIN RSA PRIVATE KEY-----"}
	for range 16 {
		key = append(key, "MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun")
	}
	return append(key, "-----END RSA PRIVATE KEY-----")
}

// runEntries is n tool lines with credentials among them and a key split
// across entries at each place in keysAt.
func runEntries(n int, keysAt ...int) []string {
	var out []string
	for i := range n {
		for _, at := range keysAt {
			if at == i {
				out = append(out, keyEntries()...)
			}
		}
		switch i % 97 {
		case 13:
			out = append(out, fmt.Sprintf("[tool %d] bash: export PASSWORD=hunter2hunter%d", i, i))
		case 51:
			out = append(out, fmt.Sprintf("[tool %d] bash: gh auth login --with-token ghp_%036d", i, i))
		default:
			out = append(out, fmt.Sprintf("[tool %d] bash: go test ./pkg/%06d/... %s", i, i, strings.Repeat("-", 80)))
		}
	}
	return out
}

// recordOf is what the run's record keeps of a transcript held whole: its
// redaction written to the halves, as the coordinator bounds one.
func recordOf(text string) (string, int, int) {
	var h sandbox.TranscriptHalves
	_, _ = h.WriteString(redact.Secrets(text))
	return h.Bounded()
}

// recordingDecoders are each harness's decoder, and how its stream carries an
// entry: Claude Code's keeps a line that is no event as an entry of its own,
// OpenCode's a text event's words.
func recordingDecoders(t *testing.T) map[string]struct {
	dec  Decoder
	line func(entry string) []byte
} {
	return map[string]struct {
		dec  Decoder
		line func(entry string) []byte
	}{
		"Claude Code": {&claudeEvents{}, func(e string) []byte { return []byte("  " + e + " ") }},
		"OpenCode":    {&openCodeEvents{}, func(e string) []byte { return openCodeText(t, "m1", e) }},
	}
}

// A TRANSCRIPT PAST ITS HOLD IS THE RECORD OF ITS WHOLE REDACTION: what a
// whole reading hands back is exactly what the coordinator would keep of the
// transcript redacted whole, in text and counts, from either harness's
// decoder, keys split across entries wherever they fall. Within the hold it
// is the entries joined, redacted with the rest of the result.
//
// Mutation: leave the halves' counts out of the transcript's result, and the
// record past the bound reads as whole.
func TestATranscriptPastItsHoldIsTheRecordOfItsWholeRedaction(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string][]string{
		"within the record": runEntries(200, 3),
		"just past it":      runEntries(2500, 0, 1200, 2499),
		"far past it":       runEntries(6000, 0, 380, 3000, 4400, 5999),
	} {
		join := strings.Join(entries, "\n")
		want, lines, bytes := recordOf(join)
		for harness, d := range recordingDecoders(t) {
			for _, e := range entries {
				d.dec.Line(d.line(e))
			}
			got := d.dec.Result()
			if len(join) <= transcriptHoldBytes {
				if got.Transcript != join || got.TranscriptElidedLines != 0 || got.TranscriptElidedBytes != 0 {
					t.Errorf("%s, %s: kept %d bytes and counted %d lines, %d bytes; want the %d bytes of its "+
						"entries joined", harness, name, len(got.Transcript), got.TranscriptElidedLines,
						got.TranscriptElidedBytes, len(join))
				}
				continue
			}
			if got.Transcript != want || got.TranscriptElidedLines != lines || got.TranscriptElidedBytes != bytes {
				t.Errorf("%s, %s: kept %d bytes and counted %d lines, %d bytes; the record of the whole keeps "+
					"%d, %d and %d", harness, name, len(got.Transcript), got.TranscriptElidedLines,
					got.TranscriptElidedBytes, len(want), lines, bytes)
			}
			if strings.Contains(got.Transcript, "MIIEowIBAAKCAQEA") || strings.Contains(got.Transcript, "hunter2") {
				t.Errorf("%s, %s: a credential survived", harness, name)
			}
		}
	}
}

// claudeRun is a box a Claude Code run was installed in, its event stream the
// entries, one plain line each, and the runner.
func claudeRun(t testing.TB, entries []string) (*Runner, *sandbox.FakeSandbox, Paths) {
	t.Helper()
	runner := NewClaudeCode()
	b := sandbox.NewFakeSandbox("box-1")
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	p := PathsFor(b)
	b.Put(p.Stream(), strings.Join(entries, "\n")+"\n")
	b.Put(p.Err(), "")
	return runner, b, p
}

// A COLLECTED RUN CARRIES ITS TRANSCRIPT'S COUNTS where its result file
// replaces what the stream said, as every Claude Code run's does: the record
// says how much of the transcript's middle was left out, as the stream's
// decoder counted it.
//
// Mutation: drop the counts where the parsed result file takes the stream's
// transcript, and the run's record reads as whole.
func TestACollectedRunCarriesItsTranscriptsCounts(t *testing.T) {
	t.Parallel()
	entries := runEntries(6000, 0, 3000)
	runner, b, p := claudeRun(t, entries)
	const result = `{"type":"result","subtype":"success","is_error":false,"result":"done"}`
	b.Put(p.Result(), result)
	b.Put(p.ExitCode(), "0")
	b.Put(p.SessionRecord(), "id 9a8b7c6d-0000-4000-8000-000000000003\ncontinued no\n")
	got, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want, lines, bytes := recordOf(strings.Join(entries, "\n"))
	if lines == 0 || got.TranscriptElidedLines != lines || got.TranscriptElidedBytes != bytes {
		t.Errorf("the collected run counts %d lines and %d bytes left out; its stream's record counts %d and %d",
			got.TranscriptElidedLines, got.TranscriptElidedBytes, lines, bytes)
	}
	if got.Transcript != redact.Secrets(want) {
		t.Errorf("the collected transcript is %d bytes, not the %d of its stream's record", len(got.Transcript),
			len(want))
	}
}

// discardStream is a stream that counts what it is fed and writes nothing,
// or, refusing, writes a line and then answers [redact.ErrDecidedEarly].
type discardStream struct {
	w      io.Writer
	fed    int
	refuse bool
	parksAsAStream
}

const refusedWrite = "written before the refusal"

func (s *discardStream) Write(p []byte) (int, error) {
	s.fed += len(p)
	if s.refuse {
		_, _ = io.WriteString(s.w, refusedWrite+"\n")
	}
	return len(p), nil
}

func (s *discardStream) Flush() (int64, int, error) {
	if s.refuse {
		return 0, 0, fmt.Errorf("refused: %w", redact.ErrDecidedEarly)
	}
	return 0, 0, nil
}

func (s *discardStream) Close() error {
	if s.refuse {
		return fmt.Errorf("refused: %w", redact.ErrDecidedEarly)
	}
	return nil
}

// A TRANSCRIPT PAST ITS HOLD HOLDS ONLY ITS HALVES: however long a whole
// reading runs, no entry is held raw past the hold and the one chunk gathered
// for the redaction's next write ([transcriptLines.write]).
//
// Mutation: gather the entries until the result, and 64 MiB is held raw.
func TestATranscriptPastItsHoldHoldsOnlyItsHalves(t *testing.T) {
	t.Parallel()
	stream := &discardStream{}
	tr := transcriptLines{newStream: func(w io.Writer) liveRedaction {
		stream.w = w
		return stream
	}}
	entry := strings.Repeat("x", 4<<10)
	total := 0
	for total < 64<<20 {
		tr.add(entry)
		total += len(entry) + 1
		if tr.held > transcriptHoldBytes || len(tr.pending) > lineChunkBytes {
			t.Fatalf("%d bytes of entries and %d gathered are held raw", tr.held, len(tr.pending))
		}
	}
	if len(tr.lines) != 0 {
		t.Errorf("after 64 MiB, %d entries are held raw", len(tr.lines))
	}
	if stream.fed+len(tr.pending) != total {
		t.Errorf("the stream was fed %d bytes, %d gathered, of %d", stream.fed, len(tr.pending), total)
	}
}

// A TRANSCRIPT THE STREAM REFUSES IS WITHHELD: a note says so, the counts
// are all it was fed, and nothing the stream wrote is kept.
func TestATranscriptTheStreamRefusesIsWithheld(t *testing.T) {
	t.Parallel()
	tr := transcriptLines{hold: 1 << 10, newStream: func(w io.Writer) liveRedaction {
		return &discardStream{w: w, refuse: true}
	}}
	entries := runEntries(200)
	for _, e := range entries {
		tr.add(e)
	}
	text, lines, bytes := tr.result()
	join := strings.Join(entries, "\n")
	if strings.Contains(text, refusedWrite) || strings.Contains(text, "[tool") {
		t.Errorf("a withheld transcript kept what the stream wrote or was fed: %.200q", text)
	}
	if !strings.Contains(text, "is not kept") || strings.Contains(text, "\n") {
		t.Errorf("a withheld transcript is not the one note saying so: %q", text)
	}
	if lines != len(entries) || bytes != len(join) {
		t.Errorf("counted %d lines and %d bytes; want the %d lines and %d bytes fed", lines, bytes,
			len(entries), len(join))
	}
}

// A LIVE READING SHOWS THE RECORD FROM ITS FIRST READ: however many entries
// the read that begins it hands the decoder, past the record or not, the view
// is the redaction the record keeps and its last break, from the one whole
// decoder its collection would go on with, which holds no entry raw.
//
// Mutation: leave the reading's transcript unwatched at its start, and the
// first read shows nothing.
func TestALiveReadingShowsTheRecordFromItsFirstRead(t *testing.T) {
	t.Parallel()
	entries := runEntries(400, 100)
	join := strings.Join(entries, "\n")
	runner, b, p := claudeRun(t, entries)
	b.Put(p.Done(), "0")
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
	got, err := reading.Read(t.Context(), b)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := redact.Secrets(join + "\n"); got.Source != sandbox.SourceTranscript || got.Text != want {
		t.Errorf("the first read shows %d bytes from %q; want every entry, %d bytes of the transcript",
			len(got.Text), got.Source, len(want))
	}
	tr := reading.(*follower).events.decoded.transcript()
	if tr.live || len(tr.lines) != 0 {
		t.Errorf("the reading's decoder reads live (%t) or holds %d entries", tr.live, len(tr.lines))
	}
}

// leadSaid is a message the seat lead said in a meet, as a run is told it.
func leadSaid(words string) string {
	return provenance.Fence(provenance.NewBoundary(), provenance.SourceMeetMessage, provenance.TrustColleague,
		[]provenance.Author{{Kind: iam.ActorAgent, Seat: "lead"}}, words)
}

// A TRANSCRIPT OPENS ONCE, BEFORE ITS FIRST ENTRY, whatever that entry is: its harness's
// words, the note of lines too long to read, said once, or a message the run heard, which
// is numbered on from the opening's. One that has had no entry holds nothing.
//
// Mutations, each red: clear the skipped lines' count after their note is pushed
// ([transcriptLines.flushSkipped]); number a message the run heard before the opening's.
func TestATranscriptOpensOnceBeforeItsFirstEntry(t *testing.T) {
	t.Parallel()
	const opening = "[heard 1 lead] Which flag?\n"
	for name, tc := range map[string]struct {
		entries func(*transcriptLines)
		want    string
	}{
		"its harness's words": {func(tr *transcriptLines) {
			tr.said("On it.")
			tr.said("Done.")
		}, opening + "On it.\nDone."},
		"lines too long to read": {func(tr *transcriptLines) {
			tr.skip(3<<20, 2<<20)
			tr.said("Done.")
		}, opening + "[note] 1 line(s) of output, 3.0 MiB, not read: past the 2.0 MiB one line of a run's output may hold\nDone."},
		"a message it heard": {func(tr *transcriptLines) { tr.heard("qa", "The old one.") }, opening + "[heard 2 qa] The old one."},
		"none":               {func(*transcriptLines) {}, ""},
	} {
		var tr transcriptLines
		tr.opens(leadSaid("Which flag?"))
		tc.entries(&tr)
		if got, _, _ := tr.result(); got != tc.want {
			t.Errorf("%s: the transcript is\n%s\nwant\n%s", name, got, tc.want)
		}
	}
}

// AN OPENING PAST WHAT A TRANSCRIPT HOLDS RAW IS KEPT AS ANY TRANSCRIPT IS, its start and
// its end with the middle counted, where its harness said nothing for it to come before.
//
// Mutations, each red: answer the lines held, which its redaction has taken ([openingOf]);
// leave what it left out uncounted.
func TestAnOpeningPastItsHoldIsKeptAsAnyTranscriptIs(t *testing.T) {
	t.Parallel()
	var told strings.Builder
	messages := 0
	for ; told.Len() <= 2*transcriptHoldBytes; messages++ {
		told.WriteString(leadSaid(strings.Repeat("What the lead said.\n", 40) + "The end."))
	}
	b := sandbox.NewFakeSandbox("box-1")
	p := PathsFor(b)
	b.Put(p.Stream(), "")
	b.Put(p.MeetTold(), told.String())
	b.Put(p.Err(), "error: no such model\n")
	b.Put(p.ExitCode(), "1")
	res, err := NewClaudeCode().Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got, end := res.Transcript, fmt.Sprintf("\n[heard %d lead] The end.\nerror: no such model", messages)
	if !strings.HasPrefix(got, "[heard 1 lead] What the lead said.\n") || !strings.HasSuffix(got, end) ||
		res.TranscriptElidedLines == 0 || res.TranscriptElidedBytes == 0 {
		t.Errorf("the transcript is %d bytes, from %.60q to %q, %d lines and %d bytes left out; want its opening's "+
			"start, its end %q and its middle counted", len(got), got, got[max(0, len(got)-80):],
			res.TranscriptElidedLines, res.TranscriptElidedBytes, end)
	}
}
