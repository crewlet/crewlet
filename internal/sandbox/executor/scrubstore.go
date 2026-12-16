package executor

import (
	"bufio"
	"bytes"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/redact"
)

// extStore and extSQLite are the extensions of a member a take keeps as a
// database file ([rewriteStore]): Antigravity CLI's conversation
// (`conversations/<id>.db`) and Grok Build's session store
// (`session.sqlite`), each a SQLite file.
const (
	extStore  = ".db"
	extSQLite = ".sqlite"
)

// rewriteStore is a database member's scrub: every value taken out and every
// shape of a secret redacted, as a text's are ([rewriteText]), BUT EACH MARKER
// WRITTEN AT THE LENGTH OF WHAT IT REPLACES ([fitMarker]). A database file's
// pages place each record by offset and length, so a marker of another length
// breaks every page after it; one of the same length leaves a SQLite file
// whole, since its pages carry no checksum (measured on Antigravity CLI 1.5.30:
// a conversation so scrubbed resumed with its history, the marker in it). A
// rewrite that wrote another length than it read refuses the member.
func rewriteStore(dst io.Writer, src io.Reader, s scrubber, gate pieceGate) error {
	src, done := gate.pieces(src, false)
	defer done()
	w := bufio.NewWriterSize(dst, 64<<10)
	out := &fittedPieces{w: w}
	shapes := redact.NewPieceStream(out)
	values := &valueStream{w: shapes, values: s.values, fitted: true}
	in, err := io.Copy(values, src)
	if err == nil {
		err = values.Close()
	}
	if cerr := shapes.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = out.err
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRedaction, err)
	}
	if err = w.Flush(); err != nil {
		return err
	}
	if out.n != in {
		return fmt.Errorf("%w: a database member's scrub wrote %d bytes of its %d", errRedaction, out.n, in)
	}
	return nil
}

// fittedPieces writes a piece stream's redaction ([redact.PieceWriter]) with
// each marker at the length of the stretch it stands for ([fitMarker]),
// counting what it wrote.
type fittedPieces struct {
	w   io.Writer
	n   int64
	err error
}

// WritePiece writes text, or, for a marker, the marker fitted to to-from.
func (f *fittedPieces) WritePiece(text []byte, from, to int, marker bool) error {
	if f.err != nil {
		return f.err
	}
	if marker {
		text = fitMarker(text, to-from)
	}
	n, err := f.w.Write(text)
	f.n += int64(n)
	f.err = err
	return err
}

// fitMarker is marker at length n: cut where it is longer, so a reader still
// sees redact's opening, and padded with `*` where it is shorter.
func fitMarker(marker []byte, n int) []byte {
	if len(marker) >= n {
		return marker[:n:n]
	}
	return append(marker[:len(marker):len(marker)], bytes.Repeat([]byte{'*'}, n-len(marker))...)
}
