package executor

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// streamRead is a run's event stream read from its open, no further than the
// size it was weighed at: what the open found of a stream its job's writers
// may still add to, since a job ends when its harness exits and a child it
// left can go on writing. Nothing but the read's end or its context's ends
// it, and a context's end is an error, never the stream's end, so no short
// read is ever taken for the stream.
type streamRead struct {
	ctx  context.Context
	body io.Reader
	src  io.Reader
	// size is what the open held past where it began, read what was read.
	size, read int64
	// change is what became of the file once the read reached its end
	// ([sandbox.ChangeOf]), short of its size a change.
	change sandbox.FileChange
}

// readStream is p read as a [streamRead] under ctx, from where its open
// began ([piece.from]).
func readStream(ctx context.Context, p *piece) *streamRead {
	return &streamRead{ctx: ctx, body: p.body, src: io.LimitReader(p.body, p.size-p.from), size: p.size - p.from}
}

func (s *streamRead) Read(p []byte) (int, error) {
	if s.change != "" {
		return 0, io.EOF
	}
	if err := s.ctx.Err(); err != nil {
		// Wrapped where the read's error is ([Runner.decodeLines]).
		return 0, err
	}
	n, err := s.src.Read(p)
	s.read += int64(n)
	if errors.Is(err, io.EOF) {
		change, cerr := sandbox.ChangeOf(s.body)
		if cerr != nil {
			return n, fmt.Errorf("executor: telling whether the event stream changed while it was read: %w", cerr)
		}
		if s.read < s.size {
			change = sandbox.FileChanged
		}
		s.change = change
	}
	return n, err
}

// whole reports whether the read reached the stream's end as one version of
// it, so its last line, unended, is a line: not still being written.
func (s *streamRead) whole() bool { return s.change == sandbox.FileUnchanged }

// unendedNote says a transcript is of a stream still being written when its
// reading ended, cut where its redaction had settled.
func unendedNote() string {
	return activityline.Words(activityline.TagNote, "the run's event stream was still being written when the "+
		"collection read it: its transcript ends where the stream's redaction had settled")
}

// eofReader is a reader at its end.
type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.EOF }

// transcribed is a decoder whose transcript is a [transcriptLines]: every
// runner's event decoder, as a test holds. A collection ends the transcript
// of a stream still being written ([transcriptLines.unended]), and a reading
// a person may watch shows it as it is redacted ([transcriptLines.watch]).
type transcribed interface {
	transcriptOf() *transcriptLines
}

func (d *codexEvents) transcriptOf() *transcriptLines    { return &d.transcript }
func (d *claudeEvents) transcriptOf() *transcriptLines   { return &d.transcript }
func (d *geminiEvents) transcriptOf() *transcriptLines   { return &d.transcript }
func (d *grokEvents) transcriptOf() *transcriptLines     { return &d.transcript }
func (d *cursorEvents) transcriptOf() *transcriptLines   { return &d.transcript }
func (d *copilotEvents) transcriptOf() *transcriptLines  { return &d.transcript }
func (d *kimiEvents) transcriptOf() *transcriptLines     { return &d.transcript }
func (d *museEvents) transcriptOf() *transcriptLines     { return &d.transcript }
func (d *hermesEvents) transcriptOf() *transcriptLines   { return &d.transcript }
func (d *piEvents) transcriptOf() *transcriptLines       { return &d.transcript }
func (d *qwenEvents) transcriptOf() *transcriptLines     { return &d.transcript }
func (d *openCodeEvents) transcriptOf() *transcriptLines { return &d.transcript }
