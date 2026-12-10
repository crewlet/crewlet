package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// failureReadPiece is how much of the error stream one read hands its
// redaction: redact's own piece (pieceBytes, 32 KiB), so the clock is read
// once a piece and a box that trickles is stopped within one.
const failureReadPiece = 32 << 10

// failureTail is what a run's failure and transcript show of its error stream:
// the end of the WHOLE stream's redaction, read from its first byte through one
// [redact.Stream], at most a bound of whole lines ([sandbox.KeepEnd]); or, where
// that redaction did not end within [sandbox.FailureReadWait] or the stream
// refused the text ([declinedTail]), none of it, and why.
type failureTail struct {
	// shown is the end; before how many redacted bytes came before it.
	shown  string
	before int64
	// size is the stream's size at the collection's open.
	size int64
	// withheld is why none is shown where the read could not show any.
	withheld string
	// unended says the stream was still being written when the read ended:
	// shown ends where its redaction had settled.
	unended bool
}

// note is the line that stands for a stream of which nothing is shown, its
// size and why: withheld, or an end of blank lines alone after text it leaves
// out. "" where something is shown, or the stream is blank and whole.
func (f failureTail) note() string {
	why := f.withheld
	if why == "" && f.before > 0 && strings.TrimSpace(f.shown) == "" {
		why = "the end a run's failure shows of it holds only blank lines"
	}
	switch {
	case why == "" && f.unended:
		return fmt.Sprintf("(the error stream, %s, was still being written when the collection read it: "+
			"its end shown is where its redaction had settled)", humanSize(f.size))
	case why == "":
		return ""
	}
	return fmt.Sprintf("(the error stream, %s, is not shown: %s)", humanSize(f.size), why)
}

// transcript is the tail as a transcript with no events shows it: the end,
// after the note naming the start it leaves out, or the note alone.
func (f failureTail) transcript() string {
	shown := strings.TrimSpace(f.shown)
	switch {
	case f.withheld != "" || shown == "":
		return f.note()
	case f.before > 0:
		shown = unreadNote(f.before, false) + "\n" + shown
	}
	if f.unended {
		return f.note() + "\n" + shown
	}
	return shown
}

// readFailureTail reads the error stream p from its first byte, no further
// than the size it was weighed at, through one redaction stream, keeping the
// last keep+1 bytes of what it writes ([endRing]): with the byte before them,
// [sandbox.KeepEnd] of those is KeepEnd of the whole redaction. ON THE
// RUNNER'S CLOCK, BY ITS BOUND: [sandbox.FailureReadWait], or the earlier of
// readBy ([sandbox.RunHandle.FailureReadBy]) and ctx's deadline where they come
// sooner; past it the read stops and withholds the end, since an end the
// redaction has not reached is not the stream's. A read its context ended
// fails.
func (r *Runner) readFailureTail(ctx context.Context, p *piece, keep int, readBy time.Time) (failureTail, error) {
	tail := failureTail{size: p.size}
	if p.body == nil || p.size == 0 {
		return tail, nil
	}
	defer p.close()
	end := &endRing{keep: 2*keep + 1}
	s := r.tailRedaction(end)
	// raw is the stream as read while it is no longer than keep+1 bytes: a
	// short stream's redaction writes nothing before its end, so where it
	// is still being written its settled end is read off raw ([settledTail]).
	raw := make([]byte, 0, min(p.size, int64(keep)+1))
	src := io.LimitReader(p.body, p.size)
	buf := make([]byte, failureReadPiece)
	began, read := r.now(), int64(0)
	by := began.Add(sandbox.FailureReadWait)
	for _, sooner := range []time.Time{readBy, deadlineOf(ctx)} {
		if !sooner.IsZero() && sooner.Before(by) {
			by = sooner
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			// THE READ'S OWN END is no bound reached: an error, so nothing a
			// read cut by it holds is taken for the stream.
			return failureTail{}, fmt.Errorf("executor: reading the error stream: %w", err)
		}
		if r.now().After(by) {
			tail.withheld = fmt.Sprintf("it ran past the collection's bound on its read, %v, within which its "+
				"redaction read %s of it from its first byte and did not reach its end, so its end is withheld: "+
				"an end the redaction has not reached may still change with what came before it",
				max(by.Sub(began), 0).Round(time.Second), humanSize(read))
			p.withhold(sandbox.WithheldPastBound, "")
			return tail, nil
		}
		n, err := src.Read(buf)
		read += int64(n)
		if raw != nil && len(raw)+n <= keep+1 {
			raw = append(raw, buf[:n]...)
		} else {
			raw = nil
		}
		if n > 0 {
			if _, werr := s.Write(buf[:n]); werr != nil {
				return declinedTail(p, tail, werr)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return failureTail{}, fmt.Errorf("executor: reading the error stream: %w", err)
		}
	}
	change, err := sandbox.ChangeOf(p.body)
	switch {
	case err != nil:
		return failureTail{}, fmt.Errorf("executor: telling whether the error stream changed while it was read: %w",
			err)
	case read < p.size || change == sandbox.FileChanged:
		tail.withheld = p.withhold(sandbox.WithheldChanged, fmt.Sprintf("it changed while the collection read it "+
			"(%s of the %s it held when opened were read, and it was cut or written over meanwhile), and a read "+
			"that may join two versions of it stands for neither", humanSize(read), humanSize(p.size)))
		return tail, nil
	case change == sandbox.FileAppended:
		return settledTail(p, tail, s, end, raw, keep)
	}
	if err := s.Close(); err != nil {
		return declinedTail(p, tail, err)
	}
	shown, at := sandbox.KeepEnd(end.String(), keep)
	tail.shown, tail.before = shown, end.dropped()+int64(at)
	return tail, nil
}

// settledTail is the tail of a stream still being written when its read
// reached the size its open found: never Close, which would take that size
// for the stream's end, but only what nothing written after can change, cut
// to its last whole line, then [sandbox.KeepEnd] of it. A short stream, held
// raw, is cut where [redact.Settled] settles it and redacted; a longer one is
// what its redaction stream says is final of what it wrote
// ([redact.Stream.Flush]), the ring holding 2*keep+1 bytes so a stretch of up
// to keep not yet final still leaves keep+1 that are. Past that, or where no
// whole line settled, the tail is withheld as unsettled.
func settledTail(p *piece, tail failureTail, s tailStream, end *endRing, raw []byte,
	keep int) (failureTail, error) {
	text, before := "", int64(0)
	if raw != nil {
		text = redact.Secrets(string(raw[:redact.Settled(string(raw))]))
	} else {
		final, _, err := s.Flush()
		if err != nil {
			return declinedTail(p, tail, err)
		}
		held, unfinal := end.String(), end.total-final
		if unfinal <= int64(len(held)) {
			text = held[:int64(len(held))-unfinal]
			text = text[:strings.LastIndexByte(text, '\n')+1]
			before = end.dropped()
			if before > 0 && len(text) < keep+1 {
				text = ""
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		tail.withheld = p.withhold(sandbox.WithheldUnsettled, "it was still being written when the collection "+
			"read it, and too little of what was read had a settled redaction to show its end")
		return tail, nil
	}
	shown, at := sandbox.KeepEnd(text, keep)
	tail.shown, tail.before, tail.unended = shown, before+int64(at), true
	return tail, nil
}

// tailStream is what a failure's tail is redacted through, a [redact.Stream]
// read as it is written: never lent a set of stage buffers, which only a live
// reading's advances take ([liveRedaction]).
type tailStream interface {
	io.Writer
	Flush() (final int64, held int, err error)
	Close() error
}

// tailRedaction is the stream a failure's tail is redacted through, writing
// to w: [redact.NewStream], or a case's own ([Runner.newTailRedaction]).
func (r *Runner) tailRedaction(w io.Writer) tailStream {
	if r.newTailRedaction != nil {
		return r.newTailRedaction(w)
	}
	return redact.NewStream(w)
}

// deadlineOf is ctx's deadline, or zero where it carries none.
func deadlineOf(ctx context.Context) time.Time {
	d, _ := ctx.Deadline()
	return d
}

// declinedTail is tail withheld because its redaction stream refused the text
// ([redact.ErrDecidedEarly], or [redact.ErrStageBound] where a stage of it
// broke its bound): what it wrote may hold what redaction takes out, and the
// run's result stands without it. The ring never fails a write, so any other
// error is the stream's own fault.
func declinedTail(p *piece, tail failureTail, err error) (failureTail, error) {
	switch {
	case errors.Is(err, redact.ErrDecidedEarly):
		tail.withheld = p.withhold(sandbox.WithheldRefused, redactionRefused)
	case errors.Is(err, redact.ErrStageBound):
		tail.withheld = p.withhold(sandbox.WithheldRefused, redactionStageRefused)
	default:
		return failureTail{}, fmt.Errorf("executor: redacting the error stream: %w", err)
	}
	return tail, nil
}

// redactionStageRefused says why a text a redaction stream refused at one of
// its stages' bounds ([redact.ErrStageBound]) is not shown, in its kind alone.
const redactionStageRefused = "the redaction stream refused it: one of its stages was handed more than it " +
	"holds, so what it wrote may not be the text redacted, and none of it is shown"

// redactionRefused says why a text a redaction stream refused
// ([redact.ErrDecidedEarly]) is not shown, in its kind alone: never a word of
// the text, whose redaction is what could not be trusted.
const redactionRefused = "the redaction stream refused it: a stretch it decided early was contradicted " +
	"by a credential's claim it read later (a key's block beside a password's key), so what it wrote may " +
	"hold what redaction takes out, and none of it is shown"

// endRing is the last keep bytes written to it, in a buffer of at most keep
// bytes however much is written, and how much was written in all.
type endRing struct {
	keep, at int
	buf      []byte
	total    int64
}

// Write keeps p's end; it never fails.
func (e *endRing) Write(p []byte) (int, error) {
	e.total += int64(len(p))
	q := p
	if len(q) > e.keep {
		q = q[len(q)-e.keep:]
	}
	if room := e.keep - len(e.buf); room > 0 {
		take := min(room, len(q))
		if len(e.buf)+take > cap(e.buf) {
			e.grow(len(e.buf) + take)
		}
		e.buf = append(e.buf, q[:take]...)
		q = q[take:]
	}
	for len(q) > 0 {
		k := copy(e.buf[e.at:], q)
		q, e.at = q[k:], (e.at+k)%e.keep
	}
	return len(p), nil
}

// grow makes the ring's buffer hold at least need bytes, need at most keep:
// the next of a sixty-fourth, a sixteenth, a quarter and the whole of keep,
// so a short stream holds little and none holds past the bound the collection
// weighs it at, as append's doubling would.
func (e *endRing) grow(need int) {
	size := e.keep
	for _, part := range [...]int{64, 16, 4} {
		if e.keep/part >= need {
			size = e.keep / part
			break
		}
	}
	grown := make([]byte, len(e.buf), size)
	e.buf = grown[:copy(grown, e.buf)]
}

// String is what the ring holds, oldest first.
func (e *endRing) String() string {
	return string(e.buf[e.at:]) + string(e.buf[:e.at])
}

// skip counts n bytes as written and lets go of what the ring holds, so what
// it holds next follows them: a text with a stretch nobody kept.
func (e *endRing) skip(n int64) {
	e.total += n
	e.buf, e.at = e.buf[:0], 0
}

// dropped is how many bytes were written before what the ring holds.
func (e *endRing) dropped() int64 { return e.total - int64(len(e.buf)) }
