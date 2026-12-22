package executor

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact"
)

// maxFieldPasses bounds the passes [scrubStoreBlob] makes over a blob whose
// markers were cut. Each takes out something the one before left, so a real
// record settles in two; one still changing after eight is redacted with
// nothing cut.
const maxFieldPasses = 8

// maxFieldDepth is how deep [fieldWalk] follows messages within messages,
// protobuf's own readers refusing more than a hundred. A deeper one is one
// field.
const maxFieldDepth = 100

// scrubStoreBlob is [scrubStoreValue] for a blob, whose own framing a marker
// must leave as it is: a harness keeps its messages there as protobuf, and one
// whose frames were written over is dropped without a word. So a marker ENDS
// WHERE THE FIELD IT BEGINS IN ENDS ([fieldWalk]), and the rest is redacted
// again: each field alone, then the blob whole, until a pass takes out nothing
// more. A blob that is no message is redacted as a text is.
func scrubStoreBlob(ctx context.Context, v []byte, s scrubber, marks *storeMarkers,
	buffers *redact.StageBuffers) ([]byte, error) {
	takeStoreValues(v, s, marks)
	pieces := &storePieces{in: v, out: make([]byte, 0, len(v)), marks: marks, fields: fieldsOf(v)}
	if err := pieces.redact(ctx, buffers); err != nil {
		return nil, err
	}
	out := pieces.out
	for pass := 1; len(pieces.uncovered) > 0; pass++ {
		fields := fieldsOf(out)
		for _, rest := range pieces.uncovered {
			for f, ok := fields.reaching(rest.from); ok && f.from < rest.to; f, ok = fields.next() {
				alone := &storePieces{in: out[f.from:f.to], marks: marks}
				if err := alone.redact(ctx, buffers); err != nil {
					return nil, err
				}
			}
		}
		pieces = &storePieces{in: out, marks: marks}
		if pass < maxFieldPasses {
			pieces.fields = fieldsOf(out)
		}
		if err := pieces.redact(ctx, buffers); err != nil {
			return nil, err
		}
		if !pieces.took {
			break
		}
	}
	return out, nil
}

// storePieces writes a redaction's pieces ([redact.PieceWriter]) of in, each
// marker the store's own for the text it stands for: into out, or over in
// itself where out is nil.
type storePieces struct {
	in, out []byte
	marks   *storeMarkers
	// fields are in's, a marker cut at the end of the one it begins in; nil
	// cuts none.
	fields *fieldWalk
	// uncovered is what the redaction marked and a cut marker leaves.
	uncovered []span
	// took says that a marker replaced anything but the store's own markers.
	took bool
}

// storeChunkBytes is how much of a value redacted over itself its stream is
// handed at a time, a copy, since the stream reads what the markers overwrite.
const storeChunkBytes = 32 << 10

// redact hands in to a piece stream through one of buffers' sets.
func (p *storePieces) redact(ctx context.Context, buffers *redact.StageBuffers) error {
	set, err := buffers.Take(ctx)
	if err != nil {
		return err
	}
	stream := redact.NewPieceStream(p)
	stream.Resume(set)
	defer stream.Park()
	if p.out != nil {
		_, err = stream.Write(p.in)
	} else {
		err = writeCopied(stream, p.in)
	}
	if cerr := stream.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRedaction, err)
	}
	if p.out != nil && len(p.out) != len(p.in) {
		return fmt.Errorf("%w: a store's value scrubbed to %d bytes of its %d", errRedaction, len(p.out), len(p.in))
	}
	return nil
}

// writeCopied writes b to w a copied chunk at a time.
func writeCopied(w io.Writer, b []byte) error {
	chunk := make([]byte, min(len(b), storeChunkBytes))
	for len(b) > 0 {
		n := copy(chunk, b)
		if _, err := w.Write(chunk[:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// WritePiece writes text, or for a marker the store's marker for what it
// replaced, up to the end of the field it begins in, and the rest as it is.
func (p *storePieces) WritePiece(text []byte, from, to int, marker bool) error {
	if !marker {
		if p.out != nil {
			p.out = append(p.out, text...)
		}
		return nil
	}
	if from < 0 || to > len(p.in) || from > to {
		return fmt.Errorf("executor: a redaction marked %d..%d of a value of %d bytes", from, to, len(p.in))
	}
	end := to
	if f, ok := p.fields.reaching(from); ok && f.from <= from && f.to < to {
		end = f.to
		p.uncovered = append(p.uncovered, span{end, to})
	}
	mark := p.in[from:end]
	if !ownMarker(mark) {
		mark, p.took = p.marks.fit(mark), true
	}
	if p.out == nil {
		copy(p.in[from:], mark)
		return nil
	}
	p.out = append(append(p.out, mark...), p.in[end:to]...)
	return nil
}

// fieldWalk reads a protobuf message's length-delimited fields in order, each
// the OUTERMOST that is text as a whole: a text can read as a message too, and
// a marker cut inside one would leave the end of a secret standing. A field
// that is no text and reads as a message to its last byte is walked into; any
// other is one field. It holds only where it stands, never a list: a message
// can hold a field in every three of its bytes.
type fieldWalk struct {
	b    []byte
	at   int
	ends []int // the end of each message at is in, the outermost first
	last span
}

// fieldsOf walks b's fields, or is nil, which holds none, where b is a text or
// does not read as a message to its last byte.
func fieldsOf(b []byte) *fieldWalk {
	if plainText(b) || !readsAsMessage(b) {
		return nil
	}
	return &fieldWalk{b: b, ends: []int{len(b)}}
}

// reaching is the first field that ends past at, ok false where none does. Its
// callers ask in the order of the bytes.
func (w *fieldWalk) reaching(at int) (f span, ok bool) {
	if w == nil {
		return span{}, false
	}
	for ok = w.last.to > 0; !ok || w.last.to <= at; {
		if _, ok = w.next(); !ok {
			return span{}, false
		}
	}
	return w.last, true
}

// next is the field after the last one read.
func (w *fieldWalk) next() (f span, ok bool) {
	for w != nil && len(w.ends) > 0 {
		end := w.ends[len(w.ends)-1]
		if w.at >= end {
			w.ends = w.ends[:len(w.ends)-1]
			continue
		}
		held, n := fieldAt(w.b[w.at:end])
		if n == 0 { // no message [readsAsMessage] let through holds one
			w.at = end
			continue
		}
		from, to := w.at+n-held, w.at+n
		w.at = to
		if held == 0 {
			continue
		}
		if b := w.b[from:to]; len(w.ends) < maxFieldDepth && !plainText(b) && readsAsMessage(b) {
			w.at, w.ends = from, append(w.ends, to)
			continue
		}
		w.last = span{from, to}
		return w.last, true
	}
	return span{}, false
}

// readsAsMessage says whether b is one protobuf field after another to its
// last byte, what its fields hold unread.
func readsAsMessage(b []byte) bool {
	for len(b) > 0 {
		_, n := fieldAt(b)
		if n == 0 {
			return false
		}
		b = b[n:]
	}
	return true
}

// fieldAt is the protobuf field b begins with: how many bytes it is, 0 for no
// field, and how many of them, its last, are what a length-delimited one holds.
// A group is no field here: no store holds one, and `{` begins one.
func fieldAt(b []byte) (held, n int) {
	tag, n := binary.Uvarint(b)
	if n <= 0 || tag>>3 == 0 || tag>>3 >= 1<<29 {
		return 0, 0
	}
	switch tag & 7 {
	case 0:
		_, m := binary.Uvarint(b[n:])
		if m <= 0 {
			return 0, 0
		}
		return 0, n + m
	case 1:
		n += 8
	case 2:
		size, m := binary.Uvarint(b[n:])
		if m <= 0 || size > uint64(len(b)-n-m) {
			return 0, 0
		}
		return int(size), n + m + int(size)
	case 5:
		n += 4
	default:
		return 0, 0
	}
	if n > len(b) {
		return 0, 0
	}
	return 0, n
}

// plainText says whether b is UTF-8 with no control character but the ones
// texts carry: white space, and the escape a terminal's colours begin with. Any
// other is a byte a short message begins its fields with.
func plainText(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != 0x1b && (c < '\t' || c > '\r') {
			return false
		}
	}
	return utf8.Valid(b)
}
