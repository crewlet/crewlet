package redact

import (
	"errors"
	"slices"
)

// A PieceWriter takes a [NewPieceStream]'s redaction a piece at a time, in
// order: text, the bytes the piece writes, and [from, to), the stretch of the
// text as written it stands for. A marker's text is the marker, standing for
// all it replaced; any other piece's is the written bytes from..to as they
// stand. Put together, the pieces' texts are [Secrets] of the text.
type PieceWriter interface {
	WritePiece(text []byte, from, to int, marker bool) error
}

// NewPieceStream is a Stream that hands its redaction to w a piece at a time
// ([PieceWriter]), so a reader can tell, of every byte it writes, which
// written bytes it stands for. ADR-0073's amendment "a payload-like run is
// kept from the shape rules" has why and how.
//
// ITS OWN STAGES, never a plain stream's: each stage out writes through keeps
// where what it writes stands in the text as written, as the claims always
// have ([rawMap]), and the keys' stage hands each block's marker as an edit.
// What they decide, and so what they write, is a plain stream's: only the
// bookkeeping differs, and a plain stream builds none of it.
func NewPieceStream(w PieceWriter) *Stream {
	s := newStreamHolding(nil, holdBytes())
	s.pieces = w
	return s
}

// startPieces builds a piece stream's stages at its first write: it holds no
// head redacted whole, since [Secrets] says nothing of where its markers
// stand.
func (s *Stream) startPieces() {
	s.end = &endSink{pieces: &pieceMap{w: s.pieces}}
	s.p = newPipeline(s.end, true, s.hold)
	s.p.keys.observe = s.observe
	for _, f := range s.p.feeds() {
		f.poison = s.poison
	}
}

// pieceMap is a piece stream's end: THE ONE PLACE its offsets are read. It
// holds what the last stage put, from at, until the edits in it are handed
// (known, how much of buf they cover) and each edit in it is closed, then
// hands its writer the stretches between edits as written bytes and each edit
// as a marker.
type pieceMap struct {
	w     PieceWriter
	raw   rawMap
	buf   []byte
	at    int
	known int
}

// took is the last stage handing the edits in what it put since it last did.
func (m *pieceMap) took(e *endSink, edits []edit) {
	m.raw.add(edits)
	m.known = len(m.buf)
	m.hand(e)
}

// closeEdit closes the edit handed last, an open run's marker.
func (m *pieceMap) closeEdit(e *endSink, rawEnd int) {
	m.raw.edits[len(m.raw.edits)-1].rawEnd = rawEnd
	m.hand(e)
}

// close hands the rest: every edit in it is handed and closed by now, or the
// stages broke their own order, which ends the stream rather than write a
// marker for a stretch it cannot name.
func (m *pieceMap) close(e *endSink) {
	m.known = len(m.buf)
	m.hand(e)
	if len(m.buf) > 0 && e.err == nil {
		e.err = errPieceOpen
	}
}

// errPieceOpen is a piece stream's text that ended inside a marker whose end
// in the text as written was never set.
var errPieceOpen = errors.New("redact: a piece stream ended inside a marker of no known end")

// hand writes what it holds as pieces, as far as their edits are known and
// closed, and lets go of it.
func (m *pieceMap) hand(e *endSink) {
	i := 0
	for i < m.known && e.err == nil {
		pos := m.at + i
		k, _ := slices.BinarySearchFunc(m.raw.edits, pos+1, func(x edit, t int) int { return x.at - t })
		if k > 0 && m.raw.edits[k-1].end > pos {
			x := m.raw.edits[k-1]
			if x.rawEnd < 0 || x.end > m.at+m.known {
				break
			}
			e.err = m.w.WritePiece(m.buf[i:i+x.end-pos], x.raw, x.rawEnd, true)
			i += x.end - pos
			continue
		}
		next := m.at + m.known
		if k < len(m.raw.edits) {
			next = min(next, m.raw.edits[k].at)
		}
		from := m.raw.at(pos)
		e.err = m.w.WritePiece(m.buf[i:next-m.at], from, from+next-pos, false)
		i = next - m.at
	}
	e.n += int64(i)
	m.buf = append(m.buf[:0], m.buf[i:]...)
	m.at += i
	m.known -= i
	m.raw.prune(m.at)
}
