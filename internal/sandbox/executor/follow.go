package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The live reading of a running job ([Runner.Follow]): the transcript, or the
// error stream until the transcript has an entry, each read FROM ITS FIRST BYTE
// through one live redaction stream kept for the reading's life
// ([redact.NewLiveStream]), so its text is append-only and is the whole text's
// redaction however the reads fell. A read STOPS ON TIME ([liveReadShare]) and
// the next resumes at its offset ([sandbox.Sandbox.OpenRange]), saying how far
// it has to go ([sandbox.LiveRead.Behind]). A stream is followed BY IDENTITY,
// never by path ([sandbox.FileIdentity]): another file at the path, or this one
// cut or changed while read, is a new stream under its own origin, never joined
// to the old; a rewrite in place past the reading's place reads as appended, as
// every reader of a box's file reads it. The argument is in
// docs/concepts/code-sandbox.md, "Watching a run live".

// liveReadShare is how long one read of a live reading reads its streams
// before it stops on time: what a tail's answer waits for the box
// ([sandbox.TailReadBudget] × [sandbox.BoxReadAnswerShare]) less
// [liveAnswerRoom], so a viewer's poll is answered from the read it set off,
// its progress said, rather than with a wait that ran out. On a slow link a
// catch-up so moves at most this much transfer per [sandbox.LiveReuse].
const liveReadShare = time.Duration(float64(sandbox.TailReadBudget)*sandbox.BoxReadAnswerShare) - liveAnswerRoom

// liveAnswerRoom is what of an answer's wait a read leaves to the rest of it:
// the box's attach and the done marker's read, a round trip each to a remote
// box, and the answer's own composing.
const liveAnswerRoom = 500 * time.Millisecond

// liveBatchBytes is how much of the box a read reads before it redacts it
// through a set of stage buffers, taken for that batch alone: a take and a
// park copy what the text holds (about 4.4 MiB after 4 MiB of a session,
// 0.6 ms measured), against about 10 ms to redact 128 KiB, so 6% where a
// batch of one piece (failureReadPiece) would cost a quarter; and a read
// waiting for a set holds no more than this.
const liveBatchBytes = 4 * failureReadPiece

// liveRangeAll asks [sandbox.Sandbox.OpenRange] for all a file holds past an
// offset, short of overflowing one.
const liveRangeAll = math.MaxInt64 / 2

// Follow implements [sandbox.Runner].
func (r *Runner) Follow(_ sandbox.RunHandle, sets *redact.StageBuffers) sandbox.LiveReading {
	now := r.now
	if now == nil {
		now = time.Now
	}
	return &follower{
		harness: r.harness,
		now:     now,
		events:  liveStream{account: "transcript", bound: r.lineBound, newDec: r.harness.Events, sets: sets},
		errs:    liveStream{account: "stderr", sets: sets},
	}
}

// follower is one live reading of one job.
type follower struct {
	harness Harness
	now     func() time.Time

	// events is the event stream, decoded into the transcript.
	events liveStream
	// spoke is whether the transcript has ever had an entry: from then on
	// it is the account shown.
	spoke bool
	// errs is the error stream, read while the transcript has said nothing.
	errs liveStream
}

// Read implements [sandbox.LiveReading].
func (f *follower) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.LiveRead, error) {
	began := f.now()
	by := began.Add(liveReadShare)
	paths := PathsFor(box)
	out := f.harness.Output(paths)
	marker, err := box.ReadFile(ctx, paths.Done())
	if err != nil {
		return sandbox.LiveRead{}, err
	}
	// DONE MEANS WHOLE: the wrapper writes its marker after the harness exits,
	// so a stream read to its end then is ended, its last line a line.
	done := len(marker) > 0
	read := sandbox.LiveRead{AsOf: began.UTC(), Finished: done}
	if out.Events {
		if err := f.events.read(ctx, box, out.Stdout, by, done, f.now); err != nil {
			return sandbox.LiveRead{}, err
		}
		f.spoke = f.spoke || f.events.spoke
	}
	if f.spoke {
		return f.events.reading(read, sandbox.SourceTranscript), nil
	}
	if err := f.errs.read(ctx, box, paths.Err(), by, done, f.now); err != nil {
		return sandbox.LiveRead{}, err
	}
	source := sandbox.SourceNone
	if f.errs.size > 0 {
		source = sandbox.SourceStderr
	}
	read = f.errs.reading(read, source)
	if out.Events {
		// THE TRANSCRIPT NOT YET READ may still take the view over, so a
		// reading is behind until both streams are read.
		read.Behind += f.events.behind()
	}
	return read, nil
}

// liveStream is where a reading is in one of a box's streams.
type liveStream struct {
	account string
	// newDec makes the decoder an event stream is read through, with bound
	// its line bound; nil for a stream shown as written.
	newDec func() Decoder
	bound  int
	// newRed is the redaction its text is made final through:
	// [redact.NewLiveStream] where nil; a suite injects a refusal. sets
	// are the node's stage buffers each read writes it through
	// ([liveText.resume]).
	newRed func(io.Writer) liveRedaction
	sets   *redact.StageBuffers

	// began is whether a version of the stream is being read: id is the
	// file it is, as its last open found it, and versions how many the
	// reading began after its first, part of its origin.
	began    bool
	id       sandbox.FileIdentity
	versions int
	// pos is how far the reading has read, size the file's size at its
	// last open.
	pos, size int64
	// ended is whether it was read to its end once the job was done.
	ended bool

	lines streamLines
	br    *bufio.Reader
	dec   Decoder
	// spoke is whether the decoder made an entry of this version.
	spoke bool
	text  liveText
	// joined is the buffer a read's entries are joined in.
	joined []byte
}

// begin starts reading the version of the stream id names, from its first byte.
func (s *liveStream) begin(id sandbox.FileIdentity) {
	if s.began {
		s.versions++
	}
	s.began, s.id, s.pos, s.size, s.ended, s.spoke = true, id, 0, 0, false, false
	s.text = newLiveText(s.newRed)
	if s.newDec == nil {
		return
	}
	s.lines = streamLines{bound: s.bound, ends: true}
	if s.br == nil {
		s.br = bufio.NewReaderSize(nil, lineChunkBytes)
	}
	s.dec = s.newDec()
	// Read through Entries from its first line ([Decoder.Entries]).
	_ = s.dec.Entries(false)
}

// origin names the version of the stream being read as one account.
func (s *liveStream) origin() string {
	if s.id.Absent {
		return fmt.Sprintf("%s@absent#%d", s.account, s.versions)
	}
	return fmt.Sprintf("%s@%d.%d#%d", s.account, s.id.Dev, s.id.Ino, s.versions)
}

// read reads on from where the reading stopped until the stream's end or by,
// and ends the stream where the job is done and it read to that end.
func (s *liveStream) read(ctx context.Context, box sandbox.Sandbox, path string, by time.Time, done bool,
	now func() time.Time) error {
	if s.ended {
		return nil
	}
	body, size, err := s.open(ctx, box, path)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	s.size = size
	buf := make([]byte, min(liveBatchBytes, max(size-s.pos, 1)))
	src := io.LimitReader(body, size-s.pos)
	for ended := false; s.pos < size && !s.text.declined && !ended; {
		n, late := 0, false
		for n < len(buf) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				// Unfed, the batch is read again from s.pos next time.
				return fmt.Errorf("executor: reading the %s: %w", s.account, ctxErr)
			}
			if late = !now().Before(by); late {
				// ON TIME, never an error: the next read resumes here.
				break
			}
			k, readErr := src.Read(buf[n:min(len(buf), n+failureReadPiece)])
			n += k
			if ended = errors.Is(readErr, io.EOF); ended {
				break
			}
			if readErr != nil {
				return fmt.Errorf("executor: reading the %s: %w", s.account, readErr)
			}
		}
		if n > 0 {
			if redactErr := s.redacting(ctx, func() { s.feed(buf[:n]) }); redactErr != nil {
				return redactErr
			}
			s.pos += int64(n)
		}
		if late {
			return nil
		}
	}
	if s.text.declined {
		return nil
	}
	change, err := sandbox.ChangeOf(body)
	if err != nil {
		return fmt.Errorf("executor: telling whether the %s changed while it was read: %w", s.account, err)
	}
	switch {
	case s.pos < size || change == sandbox.FileChanged:
		// TWO VERSIONS ARE NEVER JOINED: the next read begins anew.
		s.restart()
	case done && change == sandbox.FileUnchanged:
		return s.redacting(ctx, s.end)
	}
	return nil
}

// redacting runs f, which writes the text, with its redaction resumed with
// one of the node's sets of stage buffers and parked after, the set waited
// for under ctx: a set is held while a read decodes and redacts, never while
// it reads the box.
func (s *liveStream) redacting(ctx context.Context, f func()) error {
	if err := s.text.resume(ctx, s.sets); err != nil {
		return fmt.Errorf("executor: reading the %s: %w", s.account, err)
	}
	defer s.text.park()
	f()
	return nil
}

// restart has the next read begin the stream anew, under another origin.
func (s *liveStream) restart() {
	s.versions++
	s.text.park()
	s.began, s.pos, s.text = false, 0, newLiveText(s.newRed)
}

// open opens the stream from where the reading stopped, or from its first
// byte where it is not the version the reading began on.
func (s *liveStream) open(ctx context.Context, box sandbox.Sandbox, path string) (io.ReadCloser, int64, error) {
	at := s.pos
	body, size, err := s.openAt(ctx, box, path)
	if err != nil {
		return nil, 0, err
	}
	id, _ := sandbox.IdentityOf(body)
	switch {
	case s.began && s.id.Absent && id.Absent:
		return body, size, nil
	case s.began && s.id.SameFile(id) && s.id.Change(id) != sandbox.FileChanged:
		s.id = id
		return body, size, nil
	}
	// ANOTHER VERSION, or the first: read from its first byte.
	s.begin(id)
	if at == 0 {
		return body, size, nil
	}
	_ = body.Close()
	return s.openAt(ctx, box, path)
}

// openAt opens the stream at the reading's place, the file named.
func (s *liveStream) openAt(ctx context.Context, box sandbox.Sandbox, path string) (io.ReadCloser, int64, error) {
	body, size, err := box.OpenRange(ctx, path, s.pos, liveRangeAll)
	if err != nil {
		return nil, 0, fmt.Errorf("executor: opening the %s: %w", s.account, err)
	}
	if _, named := sandbox.IdentityOf(body); !named {
		_ = body.Close()
		return nil, 0, fmt.Errorf("executor: the box cannot say which file its %s is, so a reading of it "+
			"could join two: %w", s.account, errUnnamedFile)
	}
	return body, size, nil
}

// errUnnamedFile is a box read whose body names no file ([sandbox.IdentityOf]).
var errUnnamedFile = errors.New("the box's read names no file")

// feed hands the stream's next bytes on: an event stream's to its decoder,
// whose new entries are its text, and another's as its text.
func (s *liveStream) feed(chunk []byte) {
	if s.dec == nil {
		s.text.write(chunk)
		return
	}
	s.br.Reset(bytes.NewReader(chunk))
	// The bytes come from memory, so the line reader cannot fail.
	_ = s.lines.read(s.br, false, s.line, s.skipped)
	s.take(false)
}

func (s *liveStream) line(line []byte) error {
	s.dec.Line(line)
	return nil
}

func (s *liveStream) skipped(n int64, head, tail []byte) error {
	s.dec.Skipped(LongLine{Size: n, Bound: s.bound, Head: head, Tail: tail})
	return nil
}

// take writes the decoder's new entries as text, a line each, in ONE piece:
// a write per entry would flush once per entry, as many reads of the text
// held back as a read of many short events has entries.
func (s *liveStream) take(end bool) {
	entries := s.dec.Entries(end)
	if len(entries) == 0 {
		return
	}
	s.spoke = true
	size := len(entries)
	for _, entry := range entries {
		size += len(entry)
	}
	if cap(s.joined) < size {
		s.joined = make([]byte, 0, size)
	}
	s.joined = s.joined[:0]
	for _, entry := range entries {
		s.joined = append(append(s.joined, entry...), '\n')
	}
	s.text.write(s.joined)
}

// end ends the stream, read to its end once the job was done: an event
// stream's unended last line is a line, and every byte its redaction held is
// shown.
func (s *liveStream) end() {
	if s.dec != nil {
		s.br.Reset(eofReader{})
		_ = s.lines.read(s.br, true, s.line, s.skipped)
		s.take(true)
	}
	s.text.close()
	s.ended = true
}

// reading is read with what this stream gained since its last reading.
func (s *liveStream) reading(read sandbox.LiveRead, source sandbox.OutputSource) sandbox.LiveRead {
	read.Origin, read.Source = s.origin(), source
	read.Text, read.Skipped = s.text.take()
	read.Held = s.text.held + len(s.lines.held)
	read.Behind = s.behind()
	return read
}

// behind is how many bytes of the stream the reading has not read yet.
func (s *liveStream) behind() int64 {
	if !s.began {
		return s.size
	}
	return max(s.size-s.pos, 0)
}

// liveText is a stream's text as its redaction makes it final: what a live
// redaction stream wrote waits in written until a flush says it is final, and
// what is final since the last reading waits in shown, its last
// [sandbox.LiveHoldBytes] alone, since a host keeps no more of a reading.
type liveText struct {
	red     liveRedaction
	written *writtenText
	shown   endRing
	// held is how many bytes of the text the redaction has not written.
	held int
	// declined is whether the redaction refused the text: nothing more is
	// shown, and a note says why. resumed is whether it holds a set of
	// stage buffers, from [liveText.resume] to [liveText.park].
	declined bool
	resumed  bool
}

// liveRedaction is a live [redact.Stream] read as it is written, lent a set
// of stage buffers for each advance ([liveText.resume]): a failure tail's
// stream ([tailStream]) that resumes and parks.
type liveRedaction interface {
	tailStream
	Resume(set *redact.StageSet)
	Park()
}

// resume lends the redaction one of sets, waited for under ctx while none is
// free: the node's live readings advance at most that many at once.
func (t *liveText) resume(ctx context.Context, sets *redact.StageBuffers) error {
	if t.declined || t.resumed {
		return nil
	}
	set, err := sets.Take(ctx)
	if err != nil {
		return err
	}
	t.red.Resume(set)
	t.resumed = true
	return nil
}

// park gives the set back, the redaction keeping only what it holds.
func (t *liveText) park() {
	if t.resumed {
		t.red.Park()
		t.resumed = false
	}
}

// newLiveText is a text made final through newRed, [redact.NewLiveStream]
// where nil.
func newLiveText(newRed func(io.Writer) liveRedaction) liveText {
	written := &writtenText{keep: sandbox.LiveHoldBytes}
	var red liveRedaction
	if newRed != nil {
		red = newRed(written)
	} else {
		red = redact.NewLiveStream(written)
	}
	return liveText{red: red, written: written, shown: endRing{keep: sandbox.LiveHoldBytes}}
}

// write redacts p as the text's next piece, and shows what that made final.
func (t *liveText) write(p []byte) {
	if t.declined {
		return
	}
	if _, err := t.red.Write(p); err != nil {
		t.decline()
		return
	}
	final, held, err := t.red.Flush()
	if err != nil {
		t.decline()
		return
	}
	t.held = held
	t.show(final)
}

// close shows the rest of the text, its redaction ended.
func (t *liveText) close() {
	if t.declined {
		return
	}
	if err := t.red.Close(); err != nil {
		t.decline()
		return
	}
	t.held = 0
	t.show(t.written.end())
}

// show moves what the redaction wrote up to final into what is shown.
func (t *liveText) show(final int64) { t.written.show(final, &t.shown) }

// decline stops the text where its redaction refused it ([redact.ErrDecidedEarly]):
// what it wrote past what it made final is dropped, and a note stands for the rest.
func (t *liveText) decline() {
	t.declined, t.held, t.written.b = true, 0, nil
	note := activityline.Words(activityline.TagNote, "the rest of this stream is not shown: "+redactionRefused)
	_, _ = t.shown.Write([]byte(note + "\n"))
}

// take is the text shown since it was last taken, and how much of it came
// before that and is not carried.
func (t *liveText) take() (string, int64) {
	text, skipped := t.shown.String(), t.shown.dropped()
	t.shown = endRing{keep: t.shown.keep}
	return text, skipped
}

// writtenText is what a live redaction stream wrote and nobody has shown yet,
// its last keep bytes at least and twice that at most: base is the offset of
// its first byte in all the stream wrote, shownTo where what was shown ends.
//
// IT LETS GO OF ALL BUT ITS LAST keep BYTES AT TWICE keep, however much the
// stream writes before a flush says what is final: one flush may write a long
// line's whole redaction, several times the line where passwords are dense
// (117 MiB of a 31.5 MiB line), and a buffer grown to it kept that size
// between reads. A show carries only its last keep bytes ([endRing]), so what
// is let go is shown only where the final point lands in it, and then as bytes
// skipped, as the ring's own are; at twice keep, a byte is moved once at most.
type writtenText struct {
	b             []byte
	base, shownTo int64
	keep          int
}

// Write keeps p, and of all it holds the last keep bytes once that passes
// twice keep, in a buffer never larger than that.
func (w *writtenText) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > 2*w.keep-len(w.b) {
		if len(p) >= w.keep {
			w.base += int64(len(w.b)) + int64(len(p)-w.keep)
			p, w.b = p[len(p)-w.keep:], w.b[:0]
		} else {
			drop := len(w.b) - (w.keep - len(p))
			w.base += int64(drop)
			w.b = append(w.b[:0], w.b[drop:]...)
		}
	}
	// The capacity doubles from what the buffer has, never from p's length,
	// so no size reaches an allocation but one twice keep bounds.
	if len(p) > cap(w.b)-len(w.b) {
		c := max(1, 2*cap(w.b))
		for c-len(w.b) < len(p) && c < 2*w.keep {
			c *= 2
		}
		grown := make([]byte, len(w.b), min(c, 2*w.keep))
		w.b = grown[:copy(grown, w.b)]
	}
	w.b = append(w.b, p...)
	return n, nil
}

// end is the offset of all the stream wrote.
func (w *writtenText) end() int64 { return w.base + int64(len(w.b)) }

// show moves what was written up to final into shown: what it let go of
// before final as bytes skipped, the rest as text.
func (w *writtenText) show(final int64, shown *endRing) {
	if final <= w.shownTo {
		return
	}
	if gap := min(w.base, final) - w.shownTo; gap > 0 {
		shown.skip(gap)
	}
	if n := int(final - w.base); n > 0 {
		_, _ = shown.Write(w.b[:n])
		w.b = append(w.b[:0], w.b[n:]...)
		w.base = final
	}
	w.shownTo = final
}
