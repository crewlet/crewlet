package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The live reading of a running job ([Runner.Follow]): the transcript, or the
// error stream until the transcript has an entry, each read FROM ITS FIRST BYTE
// and kept for the reading's life, so its text is the whole text's redaction
// however the reads fell. A read STOPS ON TIME ([liveReadShare]) and the next
// resumes at its offset, saying how far it has to go. A stream is followed BY
// IDENTITY ([sandbox.FileIdentity]): another file at the path, or this one cut
// or changed while read, is a new stream, never joined to the old. The event
// stream is decoded as its collection decodes it, and the reading is the
// CHECKPOINT its collection goes on from ([sandbox.RunHandle.Reading]), so it
// stops on time only at a line's end or inside a line past the bound, holding
// no line between reads. The argument is in docs/concepts/code-sandbox.md,
// "Watching a run live".

// liveReadShare is how long one read of a live reading reads its streams
// before it stops on time: what a tail's answer waits for the box
// ([sandbox.TailReadBudget] × [sandbox.BoxReadAnswerShare]) less
// [liveAnswerRoom], so a viewer's poll is answered from the read it set off,
// its progress said, rather than with a wait that ran out. On a slow link a
// catch-up so moves at most this much transfer per [sandbox.LiveReuse]; an
// advance on the completion poll takes the same share, which at the box-read
// floor keeps up with a stream written at 68 KiB/s, 2.5 times the fastest
// four-hour stream measured (#2217).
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

// stageSets is the node's stage buffers as a read takes them
// ([redact.StageBuffers]): in the ordinary line, or in the first.
type stageSets interface {
	Take(ctx context.Context) (*redact.StageSet, error)
	TakeFirst(ctx context.Context) (*redact.StageSet, error)
}

// firstBatches is how many batches of a turn cap's count's read take the
// first line of the node's stage buffers ([redact.StageBuffers.TakeFirst]):
// those past where the stream stood at the count's last read, once the
// reading has caught up to it. Two of [liveBatchBytes], 256 KiB a 2 s tick,
// at least what the fastest stream measured writes in one (68 KiB/s, 136
// KiB), so a count keeping up never queues behind the node's catch-ups, and a
// catch-up (a backlog, a new version read from its first byte) is queued as
// any other: the first line's takes are bounded, so the rest meet a bound.
const firstBatches = 2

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
		runner: r,
		now:    now,
		events: liveStream{account: "transcript", events: r, sets: sets},
		errs:   liveStream{account: "stderr", sets: sets},
	}
}

// follower is one live reading of one job.
type follower struct {
	runner *Runner
	now    func() time.Time

	// events is the event stream, decoded into the transcript: the
	// checkpoint a collection resumes from.
	events liveStream
	// spoke is whether the transcript has ever had an entry: from then on
	// it is the account shown.
	spoke bool
	// errs is the error stream, read while the transcript has said nothing.
	errs liveStream
}

// Read implements [sandbox.LiveReading].
func (f *follower) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.LiveRead, error) {
	box = homeFiles(box)
	began := f.now()
	by := began.Add(liveReadShare)
	paths := PathsFor(box)
	out := f.runner.harness.Output(paths)
	done, err := f.doneIn(ctx, box, paths)
	if err != nil {
		return sandbox.LiveRead{}, err
	}
	read := sandbox.LiveRead{AsOf: began.UTC(), Finished: done}
	if out.Events {
		f.events.keepLast = out.keepsLast()
		if err := f.events.read(ctx, box, out.Stdout, by, done, f.now); err != nil {
			return sandbox.LiveRead{}, err
		}
		f.hear()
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

// Advance implements [sandbox.LiveReading]: the event stream alone, read on
// for its collection, or for a turn cap's count where count says so, under
// the share a view's read takes; what it settles waits in the transcript's
// view for the next Read. A count's read takes the first line of the node's
// stage buffers for its new bytes alone ([firstBatches]).
func (f *follower) Advance(ctx context.Context, box sandbox.Sandbox, count bool) error {
	box = homeFiles(box)
	paths := PathsFor(box)
	out := f.runner.harness.Output(paths)
	if !out.Events {
		return nil
	}
	done, err := f.doneIn(ctx, box, paths)
	if err != nil {
		return err
	}
	f.events.keepLast = out.keepsLast()
	f.events.counting = count
	err = f.events.read(ctx, box, out.Stdout, f.now().Add(liveReadShare), done, f.now)
	f.events.counting, f.events.firstLeft = false, 0
	f.hear()
	return err
}

// Count implements [sandbox.LiveReading]: what the event stream's decoder has
// counted, the decoder its collection goes on from.
func (f *follower) Count() sandbox.LiveCount {
	s := &f.events
	if !s.began {
		return sandbox.LiveCount{}
	}
	return sandbox.LiveCount{RequestCount: decoderCount(s.decoded.dec), Counted: true, File: s.id, At: s.pos,
		Behind: s.behind()}
}

// Demote implements [sandbox.LiveReading]: the event stream's decoder and its
// place, its transcript, redaction and text let go of ([demotedCount]); nil
// where the reading has begun no event stream.
func (f *follower) Demote() sandbox.KeptCount {
	s := &f.events
	if !s.began {
		return nil
	}
	countOnly(s.decoded.dec)
	_ = s.decoded.dec.Entries(false)
	k := &demotedCount{runner: f.runner, now: f.now, began: true,
		id: s.id, dec: s.decoded.dec, lines: s.decoded.lines, size: s.size}
	f.events, f.errs = liveStream{}, liveStream{}
	return k
}

// decoderCount is what dec has counted.
func decoderCount(dec Decoder) sandbox.RequestCount {
	return sandbox.RequestCount{Requests: dec.Requests(), Main: mainRequests(dec), InFlight: dec.InFlight(),
		Undecided: dec.Undecided()}
}

// hear makes the transcript the account shown once it has had an entry, and
// lets go of the error stream, which is never read again: a reading kept
// between reads then holds one stream's redaction, never two
// ([ReadingAtBoundBytes]), however long the error stream ran before.
func (f *follower) hear() {
	if !f.spoke && f.events.spoke() {
		f.spoke, f.errs = true, liveStream{}
	}
}

// doneIn reads whether the job is done. DONE MEANS WHOLE: the wrapper writes
// its marker after the harness exits, so a stream read to its end then is
// ended, its last line a line.
func (f *follower) doneIn(ctx context.Context, box sandbox.Sandbox, paths Paths) (bool, error) {
	marker, err := box.ReadFile(ctx, paths.Done())
	return isDone(marker), err
}

// liveStream is where a reading is in one of a box's streams.
type liveStream struct {
	account string
	// events is the runner whose harness decodes an event stream, nil for
	// a stream shown as written; keepLast whether its last line is marked
	// ([Output.keepsLast]).
	events   *Runner
	keepLast bool
	// newRed is the redaction a stream shown as written is made final
	// through: [redact.NewLiveStream] where nil; a suite injects a refusal.
	// sets are the node's stage buffers each read redacts through
	// ([liveStream.redacting]).
	newRed func(io.Writer) liveRedaction
	sets   stageSets

	// began is whether a version of the stream is being read: id is the
	// file it is, as its last open found it, and versions how many the
	// reading began after its first, part of its origin.
	began    bool
	id       sandbox.FileIdentity
	versions int
	// pos is how far the reading has read, size the file's size at its
	// last open, and unended how many bytes past pos its last read found
	// of an event stream's unended last line, which it does not keep.
	pos, size int64
	unended   int
	// ended is whether it was read to its end once the job was done.
	ended bool
	// counting is whether the read under way is a turn cap's count's, mark
	// the size its last such read opened the stream at (-1 for a version
	// begun since, all of which is a backlog), and firstFrom and firstLeft
	// where the read under way's first-line batches may begin and how many
	// it has left ([firstBatches]).
	counting        bool
	mark, firstFrom int64
	firstLeft       int

	// text is a stream shown as written; an event stream's is its
	// transcript's ([transcriptLines.watch]).
	text liveText
	// decoded is an event stream's decoding so far ([eventReading]), and
	// br the buffer its reads go through.
	decoded eventReading
	br      *bufio.Reader
}

// begin starts reading the version of the stream id names, from its first byte,
// an event stream's transcript opening with told ([transcriptLines.opens]).
func (s *liveStream) begin(id sandbox.FileIdentity, told string) {
	s.mark = -1
	if s.began {
		s.versions++
	}
	s.began, s.id, s.pos, s.size, s.unended, s.ended = true, id, 0, 0, 0, false
	if s.events == nil {
		s.text = newLiveText(s.newRed)
		return
	}
	s.decoded = s.events.newEventReading(s.keepLast)
	s.decoded.transcript().watch(sandbox.LiveHoldBytes)
	s.decoded.transcript().opens(told)
	if s.br == nil {
		s.br = bufio.NewReaderSize(nil, lineChunkBytes)
	}
}

// spoke is whether the transcript has had an entry of this version.
func (s *liveStream) spoke() bool { return s.began && s.decoded.transcript().fedBytes > 0 }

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
	if s.counting {
		s.firstFrom, s.firstLeft = s.mark, firstBatches
		if s.firstFrom < 0 {
			s.firstFrom = size
		}
		s.mark = size
	}
	src := io.LimitReader(body, size-s.pos)
	var whole bool
	if s.events != nil {
		whole, err = s.readLines(ctx, src, size, by, now)
	} else {
		whole, err = s.readText(ctx, src, size, by, now)
	}
	if err != nil || !whole {
		s.letGo()
		return err
	}
	change, err := sandbox.ChangeOf(body)
	if err != nil {
		s.letGo()
		return fmt.Errorf("executor: telling whether the %s changed while it was read: %w", s.account, err)
	}
	switch {
	case change == sandbox.FileChanged:
		// TWO VERSIONS ARE NEVER JOINED: the next read begins anew.
		s.restart()
	case done && change == sandbox.FileUnchanged:
		return s.redacting(ctx, s.end)
	default:
		s.letGo()
	}
	return nil
}

// letGo ends a read that did not end the stream: an event stream's unended
// last line is let go, to be read again by the next read ([eventReading.unkeep]).
func (s *liveStream) letGo() {
	if s.events != nil && s.began {
		s.unended = s.decoded.unkeep()
		s.pos = s.decoded.lines.taken
	}
}

// readText reads a stream shown as written on from pos, a batch at a time,
// until size or by; whole reports whether it read to size, false where it
// stopped on time, and where the file held less than its open's size it
// begins anew.
func (s *liveStream) readText(ctx context.Context, src io.Reader, size int64, by time.Time,
	now func() time.Time) (bool, error) {
	buf := make([]byte, min(liveBatchBytes, max(size-s.pos, 1)))
	for ended := false; s.pos < size && !s.text.declined && !ended; {
		n, late := 0, false
		for n < len(buf) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				// Unfed, the batch is read again from s.pos next time.
				return false, fmt.Errorf("executor: reading the %s: %w", s.account, ctxErr)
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
				return false, fmt.Errorf("executor: reading the %s: %w", s.account, readErr)
			}
		}
		if n > 0 {
			if err := s.redacting(ctx, func() { s.text.write(buf[:n]) }); err != nil {
				return false, err
			}
			s.pos += int64(n)
		}
		if late {
			return false, nil
		}
	}
	if s.text.declined {
		return false, nil
	}
	if s.pos < size {
		s.restart()
		return false, nil
	}
	return true, nil
}

// readLines feeds the decoder an event stream's lines on from pos until size,
// or once by has passed until a line ends ([pacedLines]), a batch at a time;
// whole reports whether it read to size. A line it leaves unended is the
// caller's to let go of or end ([liveStream.letGo], [liveStream.end]).
//
// SETTLED AFTER EVERY BATCH, in the batch's redaction: what the view keeps
// between reads is then bounded however the read ends
// ([transcriptLines.settle]).
func (s *liveStream) readLines(ctx context.Context, src io.Reader, size int64, by time.Time,
	now func() time.Time) (bool, error) {
	paced := &pacedLines{ctx: ctx, src: src, by: by, now: now, lines: &s.decoded.lines}
	buf := make([]byte, min(liveBatchBytes, max(size-s.pos, 1)))
	tr := s.decoded.transcript()
	for {
		n, readErr := io.ReadFull(paced, buf)
		if n > 0 {
			var feedErr error
			err := s.redacting(ctx, func() {
				s.br.Reset(bytes.NewReader(buf[:n]))
				feedErr = s.decoded.feed(s.br, false)
				tr.settle()
			})
			s.br.Reset(nil)
			s.pos = s.decoded.lines.taken
			if err == nil {
				err = feedErr
			}
			if err != nil {
				return false, fmt.Errorf("executor: reading the %s: %w", s.account, err)
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return false, fmt.Errorf("executor: reading the %s: %w", s.account, readErr)
		}
	}
	switch {
	case !paced.eof:
		// ON TIME, never an error: the next read resumes at the line's end.
		return false, nil
	case s.pos < size:
		// The file held less than its open's size: cut, so begun anew.
		s.restart()
		return false, nil
	}
	return true, nil
}

// pacedLines is an event stream's bytes from where its reading stands: all of
// them until by, then up to the end of the line in hand, or none more inside
// a line past the bound, which its reader keeps only the ends of
// ([streamLines]). So a reading on time stops at a line's end and keeps no
// line between reads, while a line of any length within the bound is read
// whole by the read that begins it.
type pacedLines struct {
	ctx   context.Context
	src   io.Reader
	by    time.Time
	now   func() time.Time
	lines *streamLines
	// atBreak is whether the last byte handed out ended a line, eof whether
	// src was read to its end, and stopped whether the read stopped on time.
	atBreak, eof, stopped bool
}

func (p *pacedLines) Read(b []byte) (int, error) {
	if p.stopped {
		return 0, io.EOF
	}
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	late := !p.now().Before(p.by)
	if late && (p.atBreak || p.lines.over > 0) {
		p.stopped = true
		return 0, io.EOF
	}
	n, err := p.src.Read(b)
	if late && n > 0 {
		if i := bytes.IndexByte(b[:n], '\n'); i >= 0 {
			// What follows the break is read again by the next read.
			n, err, p.stopped = i+1, nil, true
		}
	}
	if n > 0 {
		p.atBreak = b[n-1] == '\n'
	}
	if errors.Is(err, io.EOF) && !p.stopped {
		p.eof = true
	}
	return n, err
}

// redacting runs f, which writes the text, with its redaction resumed with
// one of the node's sets of stage buffers and parked after, the set waited
// for under ctx: a set is held while a read decodes and redacts, never while
// it reads the box.
func (s *liveStream) redacting(ctx context.Context, f func()) error {
	red := s.redaction()
	if red == nil {
		f()
		return nil
	}
	take := s.sets.Take
	if s.firstLeft > 0 && s.pos >= s.firstFrom {
		take = s.sets.TakeFirst
		s.firstLeft--
	}
	set, err := take(ctx)
	if err != nil {
		return fmt.Errorf("executor: reading the %s: %w", s.account, err)
	}
	red.Resume(set)
	defer red.Park()
	f()
	return nil
}

// redaction is the stream's redaction a read lends a set to: an event
// stream's transcript's ([transcriptLines.lent]), or the text's own; nil
// where it has refused the text, whose writes it no longer redacts.
func (s *liveStream) redaction() liveRedaction {
	if s.events != nil {
		return s.decoded.transcript().lent()
	}
	if s.text.declined {
		return nil
	}
	return s.text.red
}

// restart has the next read begin the stream anew, under another origin.
func (s *liveStream) restart() {
	s.versions++
	s.began, s.pos, s.unended = false, 0, 0
	s.text, s.decoded = newLiveText(s.newRed), eventReading{}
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
	// ANOTHER VERSION, or the first: read from its first byte. What an event
	// stream's transcript opens with is read before it begins, so no version is
	// read without it.
	var told string
	if s.events != nil {
		if told, err = readTold(ctx, box); err != nil {
			_ = body.Close()
			return nil, 0, err
		}
	}
	s.begin(id, told)
	if at == 0 {
		return body, size, nil
	}
	_ = body.Close()
	return s.openAt(ctx, box, path)
}

// readTold is what the brief of the run in box told of a meet; "" where the box
// refuses it, which its collection says.
func readTold(ctx context.Context, box sandbox.Sandbox) (string, error) {
	p, err := openTold(ctx, box, PathsFor(box))
	if err != nil {
		return "", err
	}
	told, _, err := p.text()
	return told, err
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

// end ends the stream, read to its end once the job was done: an event
// stream's unended last line is a line, its decoding is ended
// ([eventReading.end]), and every byte its redaction held is shown.
func (s *liveStream) end() {
	if s.events != nil {
		s.decoded.end()
		s.unended = 0
	} else {
		s.text.close()
	}
	s.ended = true
}

// reading is read with what this stream gained since its last reading.
func (s *liveStream) reading(read sandbox.LiveRead, source sandbox.OutputSource) sandbox.LiveRead {
	read.Origin, read.Source = s.origin(), source
	if s.events != nil {
		var held int
		read.Text, read.Skipped, held = s.decoded.transcript().shown()
		read.Held = held + s.unended
	} else {
		read.Text, read.Skipped = s.text.take()
		read.Held = s.text.held
	}
	read.Behind = s.behind()
	return read
}

// behind is how many bytes of the stream the reading has not read yet, an
// event stream's unended last line, read and not kept, not among them.
func (s *liveStream) behind() int64 {
	if !s.began {
		return s.size
	}
	return max(s.size-s.pos-int64(s.unended), 0)
}

// eventReading is an event stream decoded from its first byte, a line at a
// time, through one whole decoder ([Harness.Events]): a collection's read
// ([Runner.decodeLines]), or a live reading's checkpoint, which a collection
// resumes from. lines.taken is how far into the stream it stands; last marks
// the stream's last line where a collection may read it again
// ([Output.keepsLast]); account is the stream's, once it was read to its end.
type eventReading struct {
	dec     Decoder
	bound   int
	lines   streamLines
	last    *streamLast
	account *decodedStream
	// records is what the stream's own lines say of the run's records.
	records recordMarks
	// own is the transcript of a decoder with none of its own (a suite's).
	own transcriptLines
	// turn is whether the harness's turn began.
	turn turnWatch
}

// newEventReading is a reading of r's harness's event stream from its first
// byte, marking its last line where keepLast says to.
func (r *Runner) newEventReading(keepLast bool) eventReading {
	e := eventReading{dec: r.harness.Events(), bound: r.lineBound,
		lines: streamLines{bound: r.lineBound, ends: true}, turn: newTurnWatch(r.harness)}
	if keepLast {
		e.last = &streamLast{seed: maphash.MakeSeed()}
	}
	return e
}

// transcript is the decoder's transcript ([transcribed]); a decoder with
// none (a suite's) has a transcript of its own that nothing feeds.
func (e *eventReading) transcript() *transcriptLines {
	if t, ok := e.dec.(transcribed); ok {
		return t.transcriptOf()
	}
	return &e.own
}

// feed hands the decoder every line br completes, the last unended one
// handed on only with end, the stream whole ([streamLines.read]).
func (e *eventReading) feed(br *bufio.Reader, end bool) error {
	return e.lines.read(br, end,
		func(line []byte) error {
			// A mark is never the harness's last line, so never its result.
			if e.records.take(line) {
				return nil
			}
			if e.last != nil && len(bytes.TrimSpace(line)) > 0 {
				// The line is what of held its break left, from held's start.
				e.last.mark(e.lines.taken-int64(len(e.lines.held)), line)
			}
			e.turn.line(line)
			e.dec.Line(line)
			if p, ok := e.dec.(endPasser); ok && e.last != nil {
				e.last.settle(p.atEnd())
			}
			return nil
		},
		func(n int64, head, tail []byte) error {
			if e.last != nil {
				e.last.skip(n, e.bound)
			}
			e.turn.skipped()
			e.dec.Skipped(LongLine{Size: n, Bound: e.bound, Head: head, Tail: tail})
			return nil
		})
}

// unkeep lets go of a line within the bound left unended, to be read again
// from its start, and answers its length; a line past the bound keeps its
// ends ([streamLines]), which is all it holds of one.
func (e *eventReading) unkeep() int {
	n := len(e.lines.held)
	if n == 0 {
		return 0
	}
	e.lines.taken -= int64(n)
	e.lines.held = nil
	return n
}

// end hands on the stream's unended last line, its reading whole, and takes
// the stream's account ([decodedOf]), which ends the decoder.
func (e *eventReading) end() {
	_ = e.feed(bufio.NewReader(eofReader{}), true)
	account := e.decodedOf(true)
	e.account = &account
}

// decodedOf is what the stream said as far as it was read, whole where it
// was read to its end as one version: the decoder's Result, which ends it,
// and what else it read off the lines.
func (e *eventReading) decodedOf(whole bool) decodedStream {
	if !whole {
		e.transcript().unended = true
	}
	events := e.dec
	out := decodedStream{result: events.Result(), ended: events.Ended(), begun: e.turn.begun,
		requests: events.Requests(), main: mainRequests(events), inFlight: events.InFlight(), undecided: events.Undecided()}
	if spender, ok := events.(runSpender); ok {
		if spent, stated := spender.runSpend(); stated {
			out.spent = &spent
		}
	}
	if gapper, ok := events.(spendGapper); ok {
		out.gap, out.gapWhy = gapper.spendGap()
	}
	if s, ok := events.(straggler); ok {
		out.straggling = s.straggling()
	}
	if spender, ok := events.(unheardSpender); ok {
		out.unheard, out.unheardSpent, out.storeBehind = spender.unheardSpend()
	}
	out.subagents = out.result.SubagentGap
	if agents, ok := events.(subagentGapper); ok {
		if out.subagents = agents.subagentGap(); out.subagents == "" && !whole {
			out.subagents = types.SubagentUnknown
		}
	}
	out.told = e.transcript().opening
	out.shells, out.shellsMore = out.result.ShellsStopped, out.result.ShellsStoppedMore
	if shells, ok := events.(shellsStopper); ok {
		out.shells, out.shellsMore = sandbox.BoundShells(shells.shellsStopped())
	}
	if teller, ok := events.(reviewTeller); ok {
		out.review = teller.reviewed()
	}
	if unread, why := e.records.short(); unread != "" {
		if agents, ok := events.(subagentsOnRecord); ok && agents.subagentsOnRecord() && out.subagents == "" {
			out.subagents = types.SubagentUnknown
		}
		out.unread = unread
		out.gap, out.gapWhy = unreadGap(out.spent, why)
	}
	out.lost = lostSignsOf(events, e.records)
	if none, ok := events.(noneAnswerer); ok {
		out.noneAnswered = none.noneAnswered()
	}
	if reader, ok := events.(contextReader); ok {
		out.request = reader.request()
	}
	if reporter, ok := events.(windowReporter); ok {
		out.window = reporter.reportedWindow()
	}
	if asked, ok := events.(repliesAsked); ok {
		out.replies = asked.askedReplies()
	}
	if reporter, ok := events.(limitReporter); ok {
		out.limits = reporter.limitReport()
	}
	if reporter, ok := events.(enforcerReporter); ok {
		out.unheld = reporter.unheld()
	}
	if e.last != nil {
		out.last = *e.last
	}
	return out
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
	// shown, and a note says why.
	declined bool
}

// liveRedaction is a live [redact.Stream] read as it is written, lent a set
// of stage buffers for each advance ([liveStream.redacting]): a failure
// tail's stream ([tailStream]) that resumes and parks.
type liveRedaction interface {
	tailStream
	Resume(set *redact.StageSet)
	Park()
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
