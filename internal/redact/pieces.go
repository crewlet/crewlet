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
	return NewMatchStream(pieceOnly{w})
}

// A MatchWriter takes a [NewMatchStream]'s redaction a piece at a time, as a
// [PieceWriter] does, and match beside each: where in the text as written the
// rule that wrote a marker began its match, at or before from (its key, for a
// rule that keeps its key and separator and marks the value), and from for any
// other piece. A reader that keeps a stretch of the text from the rules can so
// tell a marker decided by what lies before the stretch from one decided
// within it.
type MatchWriter interface {
	WriteMatch(text []byte, from, to, match int, marker bool) error
}

// NewMatchStream is a piece stream ([NewPieceStream]) that hands w, of each
// marker, where its rule's match began ([MatchWriter]). What it writes is a
// piece stream's: the match is bookkeeping its stages keep beside the edits.
func NewMatchStream(w MatchWriter) *Stream {
	s := newStreamHolding(nil, holdBytes())
	s.pieces = w
	return s
}

// NewTokenStream is a piece stream of the tokens alone: the rules whose match is
// the secret itself, its beginning and its alphabet fixed. A private key's block
// and a value its key names run on to an end of the text's own, so in bytes that
// are no one text, a database file's pages, they join what stands side by side;
// a token does not. The rules are the table's own, told apart by [rule.value].
func NewTokenStream(w PieceWriter) *Stream {
	s := NewPieceStream(w)
	s.tokens = true
	return s
}

// tokenRules are the table's rules that name no value, in its order.
func tokenRules() []rule {
	return slices.DeleteFunc(slices.Clone(rules()), func(r rule) bool { return r.value != nil })
}

// pieceOnly is a [PieceWriter] as a [MatchWriter] that drops each match.
type pieceOnly struct{ w PieceWriter }

func (p pieceOnly) WriteMatch(text []byte, from, to, _ int, marker bool) error {
	return p.w.WritePiece(text, from, to, marker)
}

// OpenMatch is, of a match stream ([NewMatchStream]), the marker its end holds
// open, its run still being read: where the stretch it stands for begins in
// the text as written, raw, and where its rule's match began, match; ok is
// false where its end holds none open, and in any other stream. Every piece
// after it waits for it to close, so a reader can learn what it stands in
// front of before it is handed.
func (s *Stream) OpenMatch() (raw, match int, ok bool) {
	if s.end == nil || s.end.pieces == nil {
		return 0, 0, false
	}
	es := s.end.pieces.raw.edits
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].rawEnd < 0 {
			return es[i].raw, es[i].match, true
		}
	}
	return 0, 0, false
}

// startPieces builds a piece stream's stages at its first write: it holds no
// head redacted whole, since [Secrets] says nothing of where its markers
// stand.
func (s *Stream) startPieces() {
	s.end = &endSink{pieces: &pieceMap{w: s.pieces}}
	if s.tokens {
		s.p = &pipeline{rules: stagesOf(tokenRules(), s.end)}
	} else {
		s.p = newPipeline(s.end, true, s.hold)
		s.p.keys.observe = s.observe
	}
	for _, f := range s.p.feeds() {
		f.poison = s.poison
	}
	if s.set != nil {
		s.p.lend(s.set)
	}
}

// pieceMap is a piece stream's end: THE ONE PLACE its offsets are read. It
// holds what the last stage put, from at, until the edits in it are handed
// (known, how much of buf they cover) and each edit in it is closed, then
// hands its writer the stretches between edits as written bytes and each edit
// as a marker.
type pieceMap struct {
	w     MatchWriter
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
			e.err = m.w.WriteMatch(m.buf[i:i+x.end-pos], x.raw, x.rawEnd, x.match, true)
			i += x.end - pos
			continue
		}
		next := m.at + m.known
		if k < len(m.raw.edits) {
			next = min(next, m.raw.edits[k].at)
		}
		from := m.raw.at(pos)
		e.err = m.w.WriteMatch(m.buf[i:next-m.at], from, from+next-pos, from, false)
		i = next - m.at
	}
	e.n += int64(i)
	m.buf = append(m.buf[:0], m.buf[i:]...)
	m.at += i
	m.known -= i
	m.raw.prune(m.at)
}
