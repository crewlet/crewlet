package executor

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A run's output is read back as a STREAM, a line at a time, never whole:
// stdout and stderr grow without bound over a long run, while what the engine
// keeps of either (a transcript, a failure's end) is bounded, so nothing is
// refused for its size.

// Decoder reads one harness's event stream a line at a time: ONE STREAM per
// decoder ([Harness.Events]), read either WHOLE (every line, then
// [Decoder.Result]) or LIVE across many reads ([Decoder.Entries],
// [Runner.Follow]).
//
// ITS STATE MUST DEPEND ONLY ON THE LINES FED, never on where one read ended:
// a call is named by its result in a later read, and skipped lines are said
// where they end. Otherwise two owners whose reads fell differently derive
// different text, and the live view's digest resets on every owner move.
type Decoder interface {
	// Line is one complete line, without its line break; the slice is reused
	// once Line returns. An unknown line is skipped, never an error: a stream
	// read mid-write ends in a partial object, and a newer harness prints
	// unknown event types.
	Line(line []byte)

	// Skipped is a line past bound, not read whole. The decoder says so
	// where it was, naming the bound, so a gap never reads as continuity, and
	// reads its ends for a model request ([LongLine]), so a skipped line
	// never hides one.
	Skipped(line LongLine)

	// Undecided is how many skipped lines may hold a model request whose
	// ends showed none the decoder could count: a run with a turn cap and any
	// such line is never judged within it ([Runner.Collect]).
	Undecided() int

	// Result is what the stream said: for a harness whose result is its stream,
	// the whole of it; for one whose result is read apart, its transcript.
	Result() sandbox.Result

	// Ended reports whether the lines fed held the harness's own account of
	// how its run ended, its terminal result whether a success or a failure.
	// A run whose harness exited without one never collects as a success,
	// whatever it wrote, its findings included ([Runner.Collect]).
	Ended() bool

	// Requests is how many model requests the lines fed show, counted by the
	// engine off the stream in the unit its runner's cap is held to: what a
	// run's collection holds to the cap its launch handed it ([Runner.Collect],
	// [sandbox.Result.TurnCapExceeded]). Each decoder says at its count what
	// it counts and where that was measured.
	Requests() int

	// InFlight is the requests the runner's own enforcer cannot stop once it
	// has fired, as measured on the harness's release: a run past its cap by
	// no more than these, whose stream shows that enforcer's stop, collects
	// as stopped at its cap rather than past it ([capVerdict]). It and the stop
	// only choose which failure a run past its cap collects as, never a
	// success.
	InFlight() int

	// Entries hands over the entries decoded since it was last asked, in
	// order, and FORGETS them, or an hours-long live reading would hold the
	// whole transcript. A decoder read this way stops keeping what Result
	// needs, so it is read one way or the other, never both: a live reading
	// asks once before its first line, so the decoder never holds for a
	// Result, however much that line's read hands it.
	//
	// With end (every line was fed and the run is done), a run of skipped
	// lines still open is said too, as Result says it, so a reading ends on
	// the note the record ends on.
	Entries(end bool) []string
}

// maxLineBytes is the longest line of a run's output that is read; a longer
// one is skipped and counted ([Decoder.Skipped]).
//
// A LINE IS READ IN ONE PIECE, so it takes the bound on a piece read whole
// ([sandbox.MaxFileBytes]): one line costs at most what one file read could.
// A runner reads it through [Runner.lineBound], which its suite lowers. A
// session's walk that passes media holds it to what is not media
// ([lineWalk.passImages]).
const maxLineBytes = sandbox.MaxFileBytes

// eachLine feeds r to dec a line at a time, in memory bounded by bound; a
// longer line is counted, never held, and reported to [Decoder.Skipped].
//
// The last line need not end in a line break: it is handed on, and a running
// stream's partial last line is the decoder's to recognise.
func eachLine(r io.Reader, dec Decoder, bound int) error {
	l := streamLines{bound: bound, ends: true}
	return l.read(bufio.NewReaderSize(r, lineChunkBytes), true,
		func(line []byte) error {
			dec.Line(line)
			return nil
		},
		func(n int64, head, tail []byte) error {
			dec.Skipped(LongLine{Size: n, Bound: bound, Head: head, Tail: tail})
			return nil
		})
}

// LongLine is a line of the stream past its bound ([Decoder.Skipped]): its
// size, the bound, and its first and last bytes ([skipHeadBytes],
// [skipTailBytes]), the line's break left out. Head and Tail are reused once
// Skipped returns.
type LongLine struct {
	Size       int64
	Bound      int
	Head, Tail []byte
}

// skipHeadBytes and skipTailBytes are the ends of a skipped line handed to its
// decoder, which reads its request marker in one or the other. SIZED FROM
// MEASUREMENT against each runner's pinned release: a marker-first runner's
// lies within 196 bytes of the start (OpenCode's messageID; Claude Code's id
// at 31), and a marker-last runner's within 135 bytes of the end, whatever the
// payload before it (Pi's stopReason 135 on a 300 KB line, Qwen Code's usage
// 123). Each window holds many
// times that, so a field a later release adds beside the marker still fits.
const (
	skipHeadBytes = 4 << 10
	skipTailBytes = 16 << 10
)

// lineEndsBytes is what a [streamLines] keeps of a line past its bound: its
// ends, each held in a buffer of exactly its size.
const lineEndsBytes = skipHeadBytes + skipTailBytes

// undecidedLines is a decoder's count of skipped lines that may hold a model
// request it could not read ([Decoder.Undecided]).
type undecidedLines struct{ undecided int }

// Undecided implements [Decoder].
func (u *undecidedLines) Undecided() int { return u.undecided }

// lineChunkBytes is the read buffer; a longer line is gathered across chunks,
// so it bounds how many reads a line takes, not how long one may be.
const lineChunkBytes = 64 << 10

// readLines hands line every line br reads up to bound bytes, without its
// line break (the slice reused), and skipped the size of every longer line,
// which is counted, never held. The first error either returns ends the read
// (how [ReadTranscript] stops early), as does br's own failure, and the line
// it cut short is handed to neither.
//
// THE BUFFER IS THE CALLER'S, so a reader of many records (a transcript per
// subagent) resets one. ONE IMPLEMENTATION for [eachLine] and a captured
// session's transcript, so there is one answer to how long a line may be: a
// [streamLines] used for one whole read.
func readLines(br *bufio.Reader, bound int, line func([]byte) error, skipped func(int64) error) error {
	l := streamLines{bound: bound}
	return l.read(br, true, line, func(n int64, _, _ []byte) error { return skipped(n) })
}

// streamLines is [readLines] with its place kept between reads that may end
// anywhere, so a stream read in pieces is read as one read whole.
type streamLines struct {
	bound int
	// held is the line so far while within bound, and over the size so far
	// of one already past it.
	held []byte
	over int64
	// head and tail are the first and last bytes of a line past bound
	// ([skipHeadBytes], [skipTailBytes]), all it keeps of one, and only for a
	// decoder ([eachLine], ends): a record's other readers hold none.
	head, tail []byte
	ends       bool
	// taken is how many bytes of the stream the reads consumed: handed on,
	// held or counted.
	taken int64
	// broken is whether the line last handed on, or counted as skipped, ended
	// in a break rather than at the stream's end.
	broken bool
}

// read hands line and skipped every line br completes, as [readLines] says.
// At br's end with end set (the stream is whole), an unfinished last line is
// handed on; without it, the line waits for the next read. br's own failure
// returns with the place kept, and hands on nothing it cut short. Without end
// the reader is kept for the next read, and keeps no buffer it holds no line
// in ([streamLines.kept]).
func (l *streamLines) read(br *bufio.Reader, end bool, line func([]byte) error,
	skipped func(n int64, head, tail []byte) error) error {
	err := l.readOn(br, end, line, skipped)
	if !end && len(l.held) == 0 {
		l.held = nil
	}
	return err
}

// kept is the bytes the reader keeps between reads: the capacity of its held
// line's buffer and of its line ends' ([lineEndsBytes]).
func (l *streamLines) kept() int { return cap(l.held) + cap(l.head) + cap(l.tail) }

// readOn is [streamLines.read] but for what it releases on returning.
func (l *streamLines) readOn(br *bufio.Reader, end bool, line func([]byte) error,
	skipped func(n int64, head, tail []byte) error) error {
	for {
		chunk, err := br.ReadSlice('\n')
		l.taken += int64(len(chunk))
		switch {
		case l.over > 0:
			l.over += int64(len(chunk))
			if l.ends {
				l.keepTail(chunk)
			}
		case len(l.held)+len(chunk) > l.bound:
			l.over = int64(len(l.held) + len(chunk))
			if l.ends {
				l.makeEnds()
				l.head = append(l.head[:0], l.held[:min(len(l.held), skipHeadBytes)]...)
				l.head = append(l.head, chunk[:min(len(chunk), skipHeadBytes-len(l.head))]...)
				l.tail = l.tail[:0]
				l.keepTail(l.held)
				l.keepTail(chunk)
			}
			// RELEASED, not truncated: the buffer has grown to the bound,
			// and keeping it would hold that much for the rest of the read.
			l.held = nil
		default:
			l.held = append(l.held, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// A READ THAT FAILED MID-LINE HANDS NOTHING ON: a record cut in two
		// (by a budget, a store that stopped answering) would pass for whole.
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		eof := errors.Is(err, io.EOF)
		if eof && !end {
			return nil
		}
		var stop error
		if l.over > 0 {
			l.broken = !eof
			stop = skipped(l.over, l.head, bytes.TrimRight(l.tail, "\r\n"))
			l.over = 0
			if !end {
				// A KEPT READER HOLDS A LINE'S ENDS only while it is past the
				// bound, as it holds a line only in transit.
				l.head, l.tail = nil, nil
			}
		} else if len(l.held) > 0 {
			l.broken = !eof
			stop = line(bytes.TrimRight(l.held, "\r\n"))
		}
		// A long line's buffer serves the next line only while a read with end
		// ([readLines]' one read) goes on; otherwise it goes with its line, so
		// a reader kept between reads holds only a line in transit.
		if cap(l.held) > lineChunkBytes && (!end || stop != nil || eof) {
			l.held = nil
		}
		l.held = l.held[:0]
		switch {
		case stop != nil:
			return stop
		case eof:
			return nil
		}
	}
}

// drop passes the unfinished line held over as one past the bound: held no
// further, its ends kept as such a line's are, read on to its end and handed
// on as skipped. A live count drops a line it has no room to hold
// ([spawnedRecords.read]).
func (l *streamLines) drop() {
	if len(l.held) == 0 {
		return
	}
	l.over = int64(len(l.held))
	if l.ends {
		l.makeEnds()
		l.head = append(l.head[:0], l.held[:min(len(l.held), skipHeadBytes)]...)
		l.tail = l.tail[:0]
		l.keepTail(l.held)
	}
	l.held = nil
}

// rewind gives back the last n bytes taken, a line handed on as skipped that
// the next read reads again from its start: nothing of it is kept.
func (l *streamLines) rewind(n int64) {
	l.taken -= n
	l.held, l.over, l.head, l.tail = nil, 0, nil, nil
}

// makeEnds gives a line past the bound buffers of exactly its ends' sizes,
// which [streamLines.keepTail] and the head's fill never grow: what the reader
// keeps of the line is [lineEndsBytes], whatever the line.
func (l *streamLines) makeEnds() {
	if l.head == nil {
		l.head, l.tail = make([]byte, 0, skipHeadBytes), make([]byte, 0, skipTailBytes)
	}
}

// keepTail keeps the last [skipTailBytes] of the line past bound, b appended.
func (l *streamLines) keepTail(b []byte) {
	if len(b) >= skipTailBytes {
		l.tail = append(l.tail[:0], b[len(b)-skipTailBytes:]...)
		return
	}
	if cut := len(l.tail) + len(b) - skipTailBytes; cut > 0 {
		l.tail = append(l.tail[:0], l.tail[cut:]...)
	}
	l.tail = append(l.tail, b...)
}

// decodeAll runs a whole text through a decoder: a harness's Parse for a
// stream already in hand.
func decodeAll(dec Decoder, text []byte) sandbox.Result {
	// A bytes.Reader cannot fail, so neither can this.
	_ = eachLine(bytes.NewReader(text), dec, maxLineBytes)
	return dec.Result()
}

// transcriptHoldBytes is how much of a run's transcript an unwatched whole
// reading holds raw: what the run's record keeps of one
// ([sandbox.MaxRunTextBytes]), redacted with the rest of the result. Past it,
// held raw any further, it would be held only to be redacted whole, another
// copy, and cut ([sandbox.BoxReadHeldBytes]).
const transcriptHoldBytes = sandbox.MaxRunTextBytes

// transcriptLines builds a run's activity transcript one entry at a time, and
// is where a skipped line becomes a note. Each entry is trimmed and a blank one
// dropped, so the transcript is its entries joined by line breaks.
//
// PAST ITS HOLD, OR WATCHED FROM ITS FIRST ENTRY, A WHOLE READING REDACTS AS
// IT GOES: each entry, ended by its line break, is written to ONE live
// redaction stream ([redact.NewLiveStream]) whose output is what the record
// keeps ([sandbox.TranscriptHalves]), the last break held back, and, for a
// reading somebody may watch, what the redaction made final, shown as it is
// made ([transcriptLines.watch]): so the live view is the record and one
// break, from one decoder. A live reading through [Decoder.Entries] (the turn
// cap's count) takes its entries raw after every read, so it never streams.
type transcriptLines struct {
	// lines is the entries held raw: a live reading's not yet taken, or an
	// unwatched whole reading's within its hold; held is their bytes and the
	// breaks joining them, hold [transcriptHoldBytes] where zero (a suite
	// lowers it), and live is set once a live reading took entries.
	lines      []string
	held, hold int
	live       bool
	// unended says the stream was still being written when its reading
	// ended: the transcript keeps only what its redaction made final
	// ([transcriptLines.settled]).
	unended bool
	// newStream is [redact.NewLiveStream] where nil; a suite injects a refusal.
	newStream func(io.Writer) liveRedaction
	// stream is made at the first entry past the hold, or the first of a
	// watched transcript; out is what it writes to, and
	// fedBytes and fedBreaks are the transcript's bytes and the breaks
	// joining its entries, the last entry's own break not counted.
	stream              liveRedaction
	out                 transcriptOut
	fedBytes, fedBreaks int
	// pending is entries not written yet, written a chunk at a time
	// ([transcriptLines.write]); chunk is the buffer a long entry goes through.
	pending, chunk []byte

	// skipped, skippedBytes and skippedBound are a run of consecutive lines
	// past the bound, said in ONE note where they were, not one per line.
	skipped      int
	skippedBytes int64
	skippedBound int

	// steps counts the calls the lines tell ([transcriptLines.call]), every one
	// of them whatever the record's bound leaves out of the text.
	steps runstep.Tally
	// answered is whether the lines tell the model's own words or any call
	// ([sandbox.Result.ModelAnswered]).
	answered bool
	// messages counts those the run heard in a meet ([transcriptLines.heard]).
	messages int
	// opening is what the transcript opens with ([transcriptLines.opens]), until its
	// first entry.
	opening string
	// behind is the calls whose command's end is still to be told, by the id it
	// will be told under ([transcriptLines.left], [transcriptLines.unfinished]).
	behind peakMap[string, behindCall]
}

// behindCall is a call's number, and the tag of the result it has meanwhile, none
// where its command was left running.
type behindCall struct {
	seq   int
	shown activityline.Tag
}

// call adds the lines of the call numbered seq, of tool with subject (what the run
// said where it speaks in a meet, [saidInMeet], and what a record keeps of its input
// where one leaves words out, [recordedSubject]), and counts it among the run's
// steps, told from another call by input, the whole of what it was given
// ([whatGiven]). A live reading, which counts requests alone, counts no step.
func (t *transcriptLines) call(seq int, tool, subject string, input []byte) {
	t.answered = true
	given := activityline.Redact(recordedSubject(tool, subject, input))
	shown := given
	if words := saidInMeet(tool, input); words != "" {
		shown = activityline.Redact(words)
	}
	for _, l := range activityline.Call(seq, tool, shown) {
		t.add(l)
	}
	if !t.live {
		t.steps.Call(seq, tool, given, whatGiven(tool, input))
	}
}

// given adds what the call numbered seq was given, for a harness that says so
// only with the call's result: its lines, and the step it is one of.
func (t *transcriptLines) given(seq int, tool, subject string, input []byte) {
	given := activityline.Redact(recordedSubject(tool, subject, input))
	for _, l := range activityline.Input(seq, given) {
		t.add(l)
	}
	if !t.live {
		t.steps.Call(seq, tool, given, whatGiven(tool, input))
	}
}

// ok adds the result of the call numbered seq, which went well.
func (t *transcriptLines) ok(seq int, took activityline.Took) {
	t.add(activityline.OK(seq, took))
	t.steps.OK(seq)
}

// failed adds the result of the call numbered seq, which failed, why whole.
func (t *transcriptLines) failed(seq int, why string, took activityline.Took) {
	said := activityline.Redact(why)
	t.add(activityline.Failed(seq, said, took))
	t.steps.Failed(seq, said)
}

// exited adds the result of the call numbered seq, a shell command that exited
// code after printing printed: failed where code is not zero, WHATEVER ITS
// HARNESS CALLS IT. Several file one as a call that completed, and a reader of
// the run, its reviewer first, would take a red test run for a clean one. A
// command that only answers no, as a search that finds nothing does, fails too:
// which it was is the reader's to judge.
func (t *transcriptLines) exited(seq, code int, printed string, took activityline.Took) {
	if why := exitFailure(code, printed); why != "" {
		t.failed(seq, why, took)
		return
	}
	t.ok(seq, took)
}

// left notes that the call numbered seq returned with its command still
// running, which its harness calls id. THE CALL HAS NO RESULT YET, whatever the
// harness calls what it returned: that says the command started, and a reader
// would take one that fails a minute later for one that worked. Its result is
// written once the stream says how the command ended ([transcriptLines.ended]),
// and never where the stream does not say.
func (t *transcriptLines) left(seq int, id string) {
	t.wait(id, behindCall{seq: seq})
}

// unfinished adds the result of the call numbered seq as its harness's stream
// shows it, one that leaves out how the command ended: failed where why says so.
// What its step tells waits for the run's record of id, which may contradict the
// stream ([transcriptLines.ended]).
func (t *transcriptLines) unfinished(seq int, id, why string) {
	call := behindCall{seq: seq, shown: activityline.TagOK}
	if why == "" {
		t.add(activityline.OK(seq, activityline.Took{}))
	} else {
		call.shown = activityline.TagFailed
		t.failed(seq, why, activityline.Took{})
	}
	t.wait(id, call)
}

func (t *transcriptLines) wait(id string, call behindCall) {
	if id != "" && t.behind.len() < maxPendingCalls {
		t.behind.put(id, call)
	}
}

// ended adds the result of the call whose command id is, once: failed where why
// says so, gone well where it is blank. One that has it already
// ([transcriptLines.unfinished]) has its step told alone, and a second result
// where the first said a failed command went well: A CALL'S LAST RESULT IS ITS
// RESULT. A command no call waits for, or already told ended, has none.
func (t *transcriptLines) ended(id, why string) {
	switch call, ok := t.behind.take(id); {
	case !ok:
	case why == "" && call.shown == "":
		t.ok(call.seq, activityline.Took{})
	case why == "":
		t.steps.OK(call.seq)
	case call.shown == activityline.TagFailed:
		t.steps.Retell(call.seq, activityline.Redact(why))
	default:
		t.failed(call.seq, why, activityline.Took{})
	}
}

// cut forgets the command id, stopped before it could end by the model or with
// its run: how it would have ended nobody knows, so its call has no result.
func (t *transcriptLines) cut(id string) { t.behind.take(id) }

// exitFailure is why a shell command that exited code failed, "" for one that
// did not: the code and, on the same line, the first of what it printed, since
// the code alone tells a reader of one line next to nothing.
func exitFailure(code int, printed string) string {
	if code == 0 {
		return ""
	}
	why := runstep.ExitCode + strconv.Itoa(code)
	if printed = strings.TrimSpace(printed); printed != "" {
		why += ": " + printed
	}
	return why
}

// hand puts on res what the run's record keeps of the transcript, how much of
// it was left out, and the steps its lines told.
func (t *transcriptLines) hand(res *sandbox.Result) {
	res.Transcript, res.TranscriptElidedLines, res.TranscriptElidedBytes = t.result()
	res.Steps, res.StepsDropped = t.steps.Steps()
	res.ModelAnswered = t.answered
}

// said adds text, the model's own words. A harness's words for a refused request
// go by [transcriptLines.add], or an outage would read as an answer.
func (t *transcriptLines) said(text string) {
	t.answered = t.answered || strings.TrimSpace(text) != ""
	t.add(text)
}

// add adds entry in its own words, trimmed. One with NO WORDS IS NONE: it
// leaves an open run of skipped lines open, as a line that adds no entry does.
func (t *transcriptLines) add(entry string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return
	}
	t.flushSkipped()
	t.push(entry)
}

func (t *transcriptLines) push(entry string) {
	t.open()
	switch {
	case t.stream != nil:
	case t.live || t.out.view == nil && t.held+len(entry)+1 <= cmp.Or(t.hold, transcriptHoldBytes):
		if len(t.lines) > 0 {
			t.held++
		}
		t.held += len(entry)
		t.lines = append(t.lines, entry)
		return
	default:
		t.startStream()
	}
	t.feed(entry)
}

// startStream begins the transcript's redaction stream, fed the entries held
// raw so far, entry by entry, never their whole join at once.
func (t *transcriptLines) startStream() {
	newStream := t.newStream
	if newStream == nil {
		newStream = func(w io.Writer) liveRedaction { return redact.NewLiveStream(w) }
	}
	t.stream = newStream(&t.out)
	for _, line := range t.lines {
		t.feed(line)
	}
	t.lines, t.held = nil, 0
}

// feed counts entry among what the stream was fed and writes it.
func (t *transcriptLines) feed(entry string) {
	if t.fedBytes > 0 {
		t.fedBytes++
		t.fedBreaks++
	}
	t.fedBytes += len(entry)
	t.write(entry)
}

// write hands the stream entry and its line break: gathered with the entries
// before it up to [lineChunkBytes], since each write of a live stream asks
// what is settled, and a longer one through one buffer it reuses, since a
// copy of a long entry whole would hold it twice. What the stream writes is
// [redact.Secrets] however its writes are cut.
func (t *transcriptLines) write(entry string) {
	if len(entry) < lineChunkBytes {
		if len(t.pending)+len(entry) >= lineChunkBytes {
			t.writePending()
		}
		t.pending = append(append(t.pending, entry...), '\n')
		return
	}
	t.writePending()
	for s := entry; len(s) > 0; {
		n := min(len(s), lineChunkBytes)
		t.chunk = append(t.chunk[:0], s[:n]...)
		// A refusal is answered again by Flush and Close, which read it.
		_, _ = t.stream.Write(t.chunk)
		s = s[n:]
	}
	t.pending = append(t.pending, '\n')
}

// writePending writes the entries gathered.
func (t *transcriptLines) writePending() {
	if len(t.pending) > 0 {
		_, _ = t.stream.Write(t.pending)
		t.pending = t.pending[:0]
	}
}

func (t *transcriptLines) skip(n int64, bound int) {
	t.skipped++
	t.skippedBytes += n
	t.skippedBound = bound
}

func (t *transcriptLines) flushSkipped() {
	if t.skipped == 0 {
		return
	}
	note := activityline.Words(activityline.TagNote, fmt.Sprintf("%d line(s) of output, %s, "+
		"not read: past the %s one line of a run's output may hold", t.skipped, humanSize(t.skippedBytes),
		humanSize(int64(t.skippedBound))))
	// SAID BEFORE IT IS PUSHED: as the first entry, it has the opening added first
	// ([transcriptLines.open]), whose entries would say it again.
	t.skipped, t.skippedBytes = 0, 0
	t.push(note)
}

// result is what the record keeps of the transcript's redaction and how much
// of its middle was left out ([sandbox.TranscriptHalves]). A transcript the
// stream refused is WITHHELD: a note saying so stands for it, counted whole,
// and nothing the stream wrote is kept. A watched transcript shows its rest.
func (t *transcriptLines) result() (text string, elidedLines, elidedBytes int) {
	t.flushSkipped()
	if t.unended {
		return t.settled()
	}
	if t.stream == nil {
		return strings.Join(t.lines, "\n"), 0, 0
	}
	t.writePending()
	t.out.closed = true
	if err := t.stream.Close(); err != nil {
		t.out.view.decline()
		return t.withheld("its text could not be redacted in one pass")
	}
	t.out.view.end(t.out.written)
	return t.out.halves.Bounded()
}

// withheld is the note standing for a transcript not kept, and its counts.
func (t *transcriptLines) withheld(why string) (string, int, int) {
	lines := t.fedBreaks + 1
	note := activityline.Words(activityline.TagNote, fmt.Sprintf("the run's transcript, %d line(s), %s, is "+
		"not kept: %s", lines, humanSize(int64(t.fedBytes)), why))
	return note, lines, t.fedBytes
}

// settled is the transcript of a stream still being written
// ([transcriptLines.unended]): only what its redaction made final, which
// nothing written after can change ([redact.Stream.Flush]), to its last whole
// entry; a note in its place where that cannot be kept.
func (t *transcriptLines) settled() (text string, elidedLines, elidedBytes int) {
	if t.stream == nil {
		// HELD WHOLE, raw, to be redacted with the rest of the result: cut at
		// what [redact.Settled] settles, whose redaction nothing after it can
		// change.
		text := strings.Join(t.lines, "\n") + "\n"
		return strings.TrimSuffix(text[:redact.Settled(text)], "\n"), 0, 0
	}
	t.writePending()
	final, _, err := t.stream.Flush()
	why := "its event stream was still being written, and its redaction had not settled"
	switch {
	case err != nil:
		return t.withheld(why)
	case final < t.out.written && !t.out.halves.Cut(int(final)):
		return t.withheld(why)
	}
	return t.out.halves.Bounded()
}

// watch has what the redaction makes final kept to be shown, the last keep
// bytes of it between takes ([transcriptLines.shown]), from the first entry
// on: a whole reading's, before its first line.
func (t *transcriptLines) watch(keep int) {
	t.out.view = &transcriptView{written: writtenText{keep: keep}, shown: endRing{keep: keep}}
	if len(t.lines) > 0 && !t.live {
		t.startStream()
	}
}

// shown is what the redaction made final since it was last taken, how much of
// that is past what is kept, and how many bytes of the transcript are not
// final yet; once [transcriptLines.result] closed the redaction, the rest.
func (t *transcriptLines) shown() (text string, skipped int64, held int) {
	v := t.out.view
	if v == nil {
		return "", 0, 0
	}
	t.settle()
	text, skipped = v.shown.String(), v.shown.dropped()
	v.shown = endRing{keep: v.shown.keep}
	return text, skipped, v.held
}

// settle moves what the redaction made final into what is shown, its last
// [sandbox.LiveHoldBytes] alone: after every read of a watched transcript,
// viewed or not, so it holds no more of the stream's text between reads than
// the redaction has not made final, and of that its last bytes ([writtenText]).
func (t *transcriptLines) settle() {
	v := t.out.view
	if v == nil || t.stream == nil || v.declined || t.out.closed {
		return
	}
	t.writePending()
	final, held, err := t.stream.Flush()
	if err != nil {
		v.decline()
		return
	}
	v.show(final)
	v.held = held
}

// lent is the redaction a live reading's read lends a set of stage buffers
// to ([liveStream.redacting]): the watched transcript's stream, begun here
// where it has none yet, so its first entry is redacted through the set too;
// nil where nothing is watched or the stream is closed.
func (t *transcriptLines) lent() liveRedaction {
	if t.out.view == nil || t.out.closed {
		return nil
	}
	if t.stream == nil {
		t.startStream()
	}
	return t.stream
}

// unwatch has nothing more kept to be shown: a reading its collection took.
func (t *transcriptLines) unwatch() { t.out.view = nil }

// take hands over the entries added since the last take and forgets them,
// and marks the reading live.
//
// A RUN OF SKIPPED LINES STILL OPEN IS NOT FLUSHED until end ([Decoder.Entries]):
// the next entry says it, so a reading in pieces names the same lines as one
// taken whole, and at the stream's end nothing follows to say it.
func (t *transcriptLines) take(end bool) []string {
	t.live = true
	if end {
		t.flushSkipped()
	}
	lines := t.lines
	t.lines, t.held = nil, 0
	return lines
}

// transcriptOut is what a transcript's redaction stream writes to: the halves
// the record keeps, its last line break held back (the record's last entry
// ends on its words), and a watched transcript's view.
type transcriptOut struct {
	halves sandbox.TranscriptHalves
	// written is every byte the stream wrote; brk whether the last was a line
	// break the halves were not given yet; closed whether the stream was.
	written int64
	brk     bool
	view    *transcriptView
	closed  bool
}

func (o *transcriptOut) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	o.written += int64(n)
	if o.view != nil {
		_, _ = o.view.written.Write(p)
	}
	if o.brk {
		_, _ = o.halves.WriteString("\n")
	}
	o.brk = p[n-1] == '\n'
	if o.brk {
		p = p[:n-1]
	}
	_, _ = o.halves.Write(p)
	return n, nil
}

// transcriptView is what of a watched transcript's redaction is shown: what
// the stream wrote and has not made final yet ([writtenText]), and what it
// made final since the last take, its last [sandbox.LiveHoldBytes] alone.
type transcriptView struct {
	written writtenText
	shown   endRing
	// held is how many bytes of the transcript the redaction has not written
	// as final ([redact.Stream.Flush]).
	held int
	// declined is whether the redaction refused the text: nothing more is
	// shown, and a note says why.
	declined bool
}

// show moves what the stream wrote up to final into what is shown. Safe on nil.
func (v *transcriptView) show(final int64) {
	if v == nil || v.declined {
		return
	}
	v.written.show(final, &v.shown)
}

// end shows all the stream wrote, its redaction closed. Safe on nil.
func (v *transcriptView) end(written int64) {
	if v != nil {
		v.show(written)
		v.held = 0
	}
}

// decline stops the view where its redaction refused the text
// ([redact.ErrDecidedEarly]): what it wrote past what it made final is
// dropped, and a note stands for the rest. Safe on nil.
func (v *transcriptView) decline() {
	if v == nil || v.declined {
		return
	}
	v.declined, v.held, v.written.b = true, 0, nil
	note := activityline.Words(activityline.TagNote, "the rest of this stream is not shown: "+redactionRefused)
	_, _ = v.shown.Write([]byte(note + "\n"))
}

// humanSize renders a byte count as a reader would say it.
func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// boundedEvent is line as a result carries an event, or "" past
// [sandbox.MaxRunEventBytes], which the record would drop.
func boundedEvent(line []byte) string {
	if len(line) > sandbox.MaxRunEventBytes {
		return ""
	}
	return string(line)
}
