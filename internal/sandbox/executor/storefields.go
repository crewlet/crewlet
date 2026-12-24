package executor

import (
	"context"
	"encoding/binary"
	"fmt"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact"
)

// maxFieldDepth is how deep [framingWalk] follows messages within messages,
// protobuf's own readers refusing more than a hundred. A deeper one is one
// field.
const maxFieldDepth = 100

// scrubStoreBlob is [scrubStoreValue] for a blob, whose own framing a marker
// must leave as it is: a harness keeps its messages there as protobuf, and one
// whose frames were written over is dropped without a word. So a marker covers
// all its match does BUT THE MESSAGE'S FRAMING ([framingWalk]), and each text of a
// message is also read on its own, a marker covering what either reading matched.
// A blob that is no message is redacted as a text is, key before it.
func scrubStoreBlob(ctx context.Context, v []byte, key string, s scrubber, marks *storeMarkers,
	buffers *redact.StageBuffers) ([]byte, error) {
	takeStoreValues(v, s, marks)
	return redactStoreValue(ctx, v, key, framingOf(v), marks, buffers)
}

// redactStoreValue is v with every shape of a secret redacted at its own length,
// framing left as it is. Every reading is of v as it stands, never of another's
// markers. A text is read once more with key before it where one is given, the key
// the value beside it ends in ([redact.KeyAtEnd]), and a marker covers what that
// adds. It reads through a set of buffers lent by buffers and given back: a
// stream's own are sized to its stages' bounds, whose allocation took most of a
// small row's rebuild.
func redactStoreValue(ctx context.Context, v []byte, key string, framing *framingWalk, marks *storeMarkers,
	buffers *redact.StageBuffers) ([]byte, error) {
	found := &storeMatches{in: v, by: make([]byte, len(v))}
	if err := found.read(ctx, 0, len(v), buffers); err != nil {
		return nil, err
	}
	if framing == nil && key != "" {
		found.alone, found.key = true, key
		if err := found.read(ctx, 0, len(v), buffers); err != nil {
			return nil, err
		}
	}
	if framing != nil {
		found.alone = true
		texts, at := walkOf(v), 0
		for more := true; more; {
			var frame span
			if frame, more = texts.next(); !more {
				frame.from = len(v)
			}
			if err := found.read(ctx, at, frame.from, buffers); err != nil {
				return nil, err
			}
			at = frame.to
		}
	}
	return found.marked(framing, marks), nil
}

// shortTextBytes is the longest text of a message asked whether it holds a secret
// before a stream is made for it, which costs some hundred times the asking: a
// message can hold a text in every three of its bytes. A longer one's stream is
// little beside its text, whose copy the asking would take.
const shortTextBytes = 4 << 10

// storeMatches are the bytes of in a redaction's markers stand for, by reading: 0
// in by is a byte no match covers, and matches side by side in the first reading,
// which stay two markers, are 1 and 2 in turn. A text read on its own adds what
// that reading left (alone), as 3.
type storeMatches struct {
	in, by   []byte
	alone    bool
	key      string // what is read before the text, no part of in
	base, at int    // where the text being read begins in in, and how far it is read
}

// read finds the matches of in[from:to], read as one text.
func (m *storeMatches) read(ctx context.Context, from, to int, buffers *redact.StageBuffers) error {
	text := m.in[from:to]
	if m.alone && len(text) <= shortTextBytes && !redact.Contains(m.key+string(text)) {
		return nil
	}
	set, err := buffers.Take(ctx)
	if err != nil {
		return err
	}
	m.base, m.at = from-len(m.key), 0
	stream := redact.NewPieceStream(m)
	stream.Resume(set)
	defer stream.Park()
	_, err = stream.Write([]byte(m.key))
	if err == nil {
		_, err = stream.Write(text)
	}
	if cerr := stream.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRedaction, err)
	}
	if n := len(m.key) + len(text); m.at != n {
		return fmt.Errorf("%w: a redaction read %d bytes of a store's %d", errRedaction, m.at, n)
	}
	return nil
}

// WritePiece notes a marker's stretch ([redact.PieceWriter]). The pieces are the
// text's own, one after another.
func (m *storeMatches) WritePiece(_ []byte, from, to int, marker bool) error {
	if from != m.at || to < from || m.base+to > len(m.in) {
		return fmt.Errorf("executor: a redaction wrote %d..%d of a store's value after its first %d bytes", from, to, m.at)
	}
	m.at = to
	from = max(from, len(m.key))
	if !marker || from >= to {
		return nil
	}
	by, first := m.by[m.base+from:m.base+to], byte(1)
	if m.alone {
		for i := range by {
			if by[i] == 0 {
				by[i] = 3
			}
		}
		return nil
	}
	if at := m.base + from; at > 0 && m.by[at-1] == first {
		first = 2
	}
	for i := range by {
		by[i] = first
	}
	return nil
}

// marked is in with a marker, the store's own for the text it stands for, over
// each stretch of a match that is no framing. It is written over by, each stretch
// read before it is written.
func (m *storeMatches) marked(framing *framingWalk, marks *storeMarkers) []byte {
	for from := 0; from < len(m.by); {
		by, to := m.by[from], from+1
		for to < len(m.by) && m.by[to] == by {
			to++
		}
		if by == 0 {
			from += copy(m.by[from:to], m.in[from:to])
			continue
		}
		for from < to {
			frame, ok := framing.reaching(from)
			if ok && frame.from <= from {
				from += copy(m.by[from:min(frame.to, to)], m.in[from:])
				continue
			}
			end := to
			if ok {
				end = min(frame.from, to)
			}
			mark := m.in[from:end]
			if !ownMarker(mark) {
				mark = marks.fit(mark)
			}
			from += copy(m.by[from:end], mark)
		}
	}
	return m.by
}

// framingWalk reads a protobuf message's framing in order: each field's tag, and
// its length or its varint. A field that is a text as a whole holds none, though a
// text can read as a message too; one that is no text and reads as a message to
// its last byte is walked into. It holds only where it stands, never a list: a
// message can hold a field in every two of its bytes.
type framingWalk struct {
	b    []byte
	at   int
	ends []int // the end of each message at is in, the outermost first
	last span
}

// framingOf walks b's framing, or is nil, which holds none, where b is a text or
// does not read as a message to its last byte.
func framingOf(b []byte) *framingWalk {
	if plainText(b) || !readsAsMessage(b) {
		return nil
	}
	return walkOf(b)
}

// walkOf walks the framing of b, a message, from its first byte.
func walkOf(b []byte) *framingWalk { return &framingWalk{b: b, ends: []int{len(b)}} }

// reaching is the first stretch of framing that ends past at, ok false where none
// does. Its callers ask in the order of the bytes.
func (w *framingWalk) reaching(at int) (frame span, ok bool) {
	if w == nil {
		return span{}, false
	}
	for w.last.to <= at {
		if frame, ok = w.next(); !ok {
			return span{}, false
		}
		w.last = frame
	}
	return w.last, true
}

// next is the framing of the field after the last one read.
func (w *framingWalk) next() (frame span, ok bool) {
	for len(w.ends) > 0 {
		end := w.ends[len(w.ends)-1]
		if w.at >= end {
			w.ends = w.ends[:len(w.ends)-1]
			continue
		}
		framed, n := fieldAt(w.b[w.at:end])
		if n == 0 { // no message [readsAsMessage] let through holds one
			break
		}
		frame = span{w.at, w.at + framed}
		w.at += n
		if b := w.b[frame.to:w.at]; w.b[frame.from]&7 == 2 && len(b) > 0 && len(w.ends) < maxFieldDepth &&
			!plainText(b) && readsAsMessage(b) {
			w.ends = append(w.ends, w.at)
			w.at = frame.to
		}
		return frame, true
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
// field, and how many of them, its first, are its framing: the tag, with a
// varint's own bytes or a length-delimited field's length. A group is no field
// here: no store holds one, and `{` begins one.
func fieldAt(b []byte) (framed, n int) {
	tag, n := binary.Uvarint(b)
	if n <= 0 || tag>>3 == 0 || tag>>3 >= 1<<29 {
		return 0, 0
	}
	framed = n
	switch tag & 7 {
	case 0:
		_, m := binary.Uvarint(b[n:])
		if m <= 0 {
			return 0, 0
		}
		return n + m, n + m
	case 1:
		n += 8
	case 2:
		size, m := binary.Uvarint(b[n:])
		if m <= 0 || size > uint64(len(b)-n-m) {
			return 0, 0
		}
		return n + m, n + m + int(size)
	case 5:
		n += 4
	default:
		return 0, 0
	}
	if n > len(b) {
		return 0, 0
	}
	return framed, n
}

// plainText says whether b is UTF-8 with no control character but the ones
// texts carry: white space, and the escape a terminal's colours begin with. Any
// other is a byte a short message begins its fields with. This alone decides a
// blob's kind, anew at each save: a message whose one such byte stood in what a
// marker covers is a text at the next save, its framing no longer kept.
func plainText(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != 0x1b && (c < '\t' || c > '\r') {
			return false
		}
	}
	return utf8.Valid(b)
}
