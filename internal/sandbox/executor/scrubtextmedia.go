package executor

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"sync"
	"unsafe"

	"github.com/crewlet/crewlet/internal/redact"
)

// A UNIT KEPT AS TEXT KEEPS ITS PAYLOADS APART TOO: a line or a `.json` file
// read as text alone (a Python harness's NaN, a torn line, a missing comma) is
// lexed as it came for its string tokens ([rawTokens]), as a box's count reads
// every unit, and each that is a payload is kept apart as the JSON way keeps a
// string value ([payloadScrub]), whether or not its unit parses. The text goes
// through ONE value pass and ONE shape pass ([mediaTextScrub]), which names
// where each marker's match began ([redact.NewMatchStream]): a marker decided
// within a payload's run is left out of it, and one decided before it (a
// password's key, a value taken out across its quote) redacts it whole.
// ADR-0073's amendment "a unit kept as text keeps its payloads apart" has the
// argument and what is left.

// textTokenHeldBytes is the most a [mediaTextScrub] holds of a token as it
// came while its class is unknown: its run to [mediaMinBytes] and a data
// URI's head. A TOKEN IS HELD BEFORE ITS SCRUB UNTIL ITS CLASS IS KNOWN, as a
// string value is, in the same room ([mediaPlan.room]), so the scrub reads a
// token's text only knowing whether it is a payload: the hold ends at the
// byte that decides it, read a byte at a time where it falls
// ([rawTokens.class]), so no piece carries it past the figure.
const textTokenHeldBytes = mediaMinBytes + len(mediaRun{}.head)

// A token's hold fits the room a string value's does. A negative constant
// does not compile.
const _ = uint(payloadHeldBytes - textTokenHeldBytes)

// textCopyMaxBytes is the most a [mediaTextScrub] keeps of its runs' text that
// the shape pass has not handed back: the most text a redact.Stream's stages
// hold (redact.StreamTextBytes), 22.7 MiB at today's table. A STALLED STAGE
// COUNTS A MATCH IT STILL READS RATHER THAN HOLD IT (a GitHub token's run, an
// `sk-` key's to a run's end), so it hands back nothing of a run it reads as
// one, and a copy kept until it does would grow with the run. Bounded at what
// the stream itself may hold, the copy costs a stream's text again; past it
// every run held is cut where the shape pass had handed it
// ([mediaPieces.overflow]).
var textCopyMaxBytes = sync.OnceValue(func() int64 { return int64(redact.StreamTextBytes()) })

// textRunsMost is the most runs a unit of plain bytes kept as text holds: a
// run is placed only once it reached [mediaMinBytes] past its opening quote,
// and a unit is at most what a reading reads.
func textRunsMost(plain int64) int64 { return plain/(mediaMinBytes+1) + 1 }

// textRunsHeldBytes is the most a [mediaTextScrub] keeps of the runs of a
// unit of plain bytes, their copies apart: for each, a [mediaToken], its slot
// in the writer's queue, its three marks ([tapMark]), each queue's array twice
// what it holds (an append's growth), and its payload's SHA-256 state (a
// block, the sum and two counters). A text token keeps nothing.
func textRunsHeldBytes(plain int64) int64 {
	queued := unsafe.Sizeof(mediaToken{}) + unsafe.Sizeof((*mediaToken)(nil)) + 3*unsafe.Sizeof(tapMark{})
	return textRunsMost(plain) * (2*int64(queued) + sha256.BlockSize + sha256.Size + 16)
}

// copyChunkBytes is the piece a run's copy is kept in ([tokenCopy]): no
// copy is grown by reallocation, so what it holds is what its chunks count.
const copyChunkBytes = textWholeBytes

// unitText is the scrub of a unit's text that arrives in pieces: a
// [textScrub], or a [mediaTextScrub] for a unit kept as text alone.
type unitText interface {
	io.Writer
	Close() error
	took() int64
}

// alone is s's scrub of a unit it keeps as text alone, onto w: its payloads
// kept apart where s finds media.
func (s scrubber) alone(w io.Writer) unitText {
	if s.media == nil {
		return s.text(w)
	}
	return s.mediaText(w)
}

// mediaToken is one string token of a unit kept as text whose run reached a
// payload's least, as the scrub's stages place it in the shape pass's input
// (what the value pass writes).
type mediaToken struct {
	// rawFrom is where its text begins in the unit as it came.
	rawFrom int64
	// from, data and end are where its text, its payload past a data URI's
	// head, and its run begin and end; end is -1 until known.
	from, data, end int64
	// payload says it closed a payload, cut that its end is known,
	// straddled that a value was taken out across its opening quote, and
	// whole that the take redacts its text whole, past what was written of it
	// where truncated.
	payload, cut, straddled, whole, truncated bool
	// lead is the marker a run redacted whole is written as where no marker
	// of the shape pass's stands for it, and marked says its marker is
	// written.
	lead   []byte
	marked bool
	// copy is what the value pass wrote of its text that the shape pass has
	// not yet handed back ([valueTap]).
	copy tokenCopy
	// rel, n and sum measure its payload in what the scrub writes of the
	// unit: where it begins, its length and its SHA-256.
	rel, n int64
	relSet bool
	sum    hash.Hash
}

// mediaTextScrub is the scrub of a unit kept as text alone that keeps its
// payloads apart: a lexer over the text as it came ([rawTokens]); a token's
// text held as it came until its class is known ([textTokenHeldBytes]); the
// value pass ([valueStream]), whose writes a [valueTap] places in the text as
// it came and copies where a token's text is a payload's; the shape pass
// ([redact.NewMatchStream]); and its pieces written onto out, a payload's
// text from the copy ([mediaPieces]).
type mediaTextScrub struct {
	lex rawTokens
	// tok is the token being read where its run reached a payload's least,
	// else nil; rawFrom is where the token being read began.
	tok     *mediaToken
	rawFrom int64
	held    []byte
	room    *[]byte
	holding bool
	values  *valueStream
	tap     *valueTap
	shape   *redact.Stream
	w       *mediaPieces
	out     *textOut
	// in and taken are [textScrub]'s.
	in, taken int64
}

// mediaText is s's scrub of a unit kept as text alone, writing onto w and
// telling s's plan of each payload it keeps apart.
func (s scrubber) mediaText(w io.Writer) *mediaTextScrub {
	out := &textOut{w: w}
	if s.tally {
		out.own = newOwnCharge()
	}
	m := &mediaTextScrub{out: out, w: &mediaPieces{out: out, media: s.media}, room: &s.media.room}
	m.shape = redact.NewMatchStream(m.w)
	m.tap = &valueTap{shape: m.shape, w: m.w}
	m.values = s.stream(m.tap)
	m.values.edits = m.tap
	return m
}

// Write scrubs the next piece of the unit, lexed in pieces of at most
// [textWholeBytes]. Its errors are [textScrub.Write]'s.
func (m *mediaTextScrub) Write(p []byte) (int, error) {
	n := len(p)
	if m.out.own != nil {
		m.in += escCharge(p)
	}
	for len(p) > 0 {
		k := min(len(p), textWholeBytes)
		if err := m.write(p[:k]); err != nil {
			return 0, redactionRefusal(err, m.out.err)
		}
		p = p[k:]
	}
	return n, nil
}

// write lexes b and hands each stretch of it between two events on.
func (m *mediaTextScrub) write(b []byte) error {
	base, last := m.lex.at, 0
	err := m.lex.read(b, func(e tokenEvent) error {
		cut := int(e.at - base)
		if err := m.feed(b[last:cut]); err != nil {
			return err
		}
		last = cut
		return m.event(e)
	})
	if err != nil {
		return err
	}
	return m.feed(b[last:])
}

// feed hands b on: held while a token's class is unknown, else to the value
// pass.
func (m *mediaTextScrub) feed(b []byte) error {
	if !m.holding {
		_, err := m.values.Write(b)
		return err
	}
	// Unreached by the lexer, which ends a hold at the byte that decides it;
	// the refusal holds the figure against a caller that breaks that.
	if len(m.held) > textTokenHeldBytes || len(b) > textTokenHeldBytes-len(m.held) {
		return fmt.Errorf("sandbox: a token's scrub would hold %d bytes beside the %d it holds, past the %d "+
			"a token's class may hold", len(b), len(m.held), textTokenHeldBytes)
	}
	if need := len(m.held) + len(b); need > cap(m.held) {
		grown := make([]byte, len(m.held), max(need, min(2*cap(m.held), textTokenHeldBytes)))
		copy(grown, m.held)
		m.held = grown
	}
	m.held = append(m.held, b...)
	return nil
}

// event acts on what the lexer told of the unit.
func (m *mediaTextScrub) event(e tokenEvent) error {
	switch e.kind {
	case tokenOpened:
		m.tok, m.rawFrom = nil, e.at
		m.holding, m.held = true, (*m.room)[:0]
	case tokenReached:
		if e.head > 0 && headShaped(m.held[:e.head]) {
			return m.release()
		}
		// A TEXT TOKEN HOLDS NOTHING PAST ITS CLASS: only a run that reached
		// a payload's least is placed, so what is queued behind a run counts
		// runs of a mebibyte, never tokens ([textRunsHeldBytes]).
		m.tok = &mediaToken{rawFrom: m.rawFrom, end: -1}
		m.tap.mark(m.rawFrom, markOpen, m.tok)
		m.tap.mark(m.rawFrom+int64(e.head), markData, m.tok)
		return m.release()
	case tokenBroke:
		if m.holding {
			return m.release()
		}
		if m.tok != nil {
			m.tap.mark(e.at, markEnd, m.tok)
		}
	case tokenClosed:
		if m.holding {
			return m.release()
		}
		if m.tok != nil && !m.tok.cut {
			m.tok.payload = e.payload
			m.tap.mark(e.at, markEnd, m.tok)
		}
	}
	return nil
}

// release ends the hold of the token's text, its class known.
func (m *mediaTextScrub) release() error {
	m.holding = false
	held := m.held
	m.held, *m.room = nil, held[:0]
	_, err := m.values.Write(held)
	return err
}

// Close writes the rest of the unit. A token it ends inside is no token: one
// whose class is still unknown is text, and a payload's run is kept as the
// value pass wrote it to the end, never listed.
func (m *mediaTextScrub) Close() error {
	if m.holding {
		if err := m.release(); err != nil {
			return redactionRefusal(err, m.out.err)
		}
	}
	if err := m.values.Close(); err != nil {
		return redactionRefusal(err, m.out.err)
	}
	m.tap.finish()
	if err := redactionRefusal(m.shape.Close(), m.out.err); err != nil {
		return err
	}
	if err := m.w.close(); err != nil {
		return err
	}
	m.taken = m.out.own.taken(m.in)
	return nil
}

func (m *mediaTextScrub) took() int64 { return m.taken }

// tapKind is what a [tapMark] places.
type tapKind uint8

const (
	markOpen tapKind = iota
	markData
	markEnd
)

// tapMark is a place the lexer found in the unit as it came, raw, which the
// tap places in what the value pass writes.
type tapMark struct {
	raw  int64
	kind tapKind
	tok  *mediaToken
}

// valueTap is where the value pass of a [mediaTextScrub] writes: it places
// each of the lexer's marks in what the pass writes FROM THE PASS'S OWN RECORD
// of each value it takes out ([valueEdits]), never by reading its markers
// back, so a token's place cannot drift from the pass's edits; a mark inside a
// value taken out stands where its marker does, the token's opening quote
// inside one straddled. It copies what the pass writes of a payload's text,
// and hands every byte on to the shape pass.
type valueTap struct {
	shape *redact.Stream
	w     *mediaPieces
	marks []tapMark
	// raw and out are where the next byte written stands, in the unit as it
	// came and in what the pass writes; edit what of the text the next
	// write's marker stands for, 0 for none.
	raw, out, edit int64
	// cur is the token whose text the tap is writing, nil outside one.
	cur *mediaToken
}

// mark queues a place the lexer found, at raw.
func (t *valueTap) mark(raw int64, kind tapKind, tok *mediaToken) {
	if kind == markEnd {
		tok.cut = true
	}
	t.marks = append(t.marks, tapMark{raw: raw, kind: kind, tok: tok})
}

func (t *valueTap) took(n int64) { t.edit = n }

func (t *valueTap) Write(p []byte) (int, error) {
	n := len(p)
	if t.edit > 0 {
		t.place(false)
		at := t.out
		t.raw, t.edit = t.raw+t.edit, 0
		for len(t.marks) > 0 && t.marks[0].raw < t.raw {
			t.apply(t.pop(), at, true)
		}
		return n, t.pass(p)
	}
	for {
		t.place(false)
		if len(p) == 0 {
			return n, nil
		}
		k := len(p)
		if len(t.marks) > 0 {
			k = int(min(int64(k), t.marks[0].raw-t.raw))
		}
		if err := t.pass(p[:k]); err != nil {
			return 0, err
		}
		t.raw += int64(k)
		p = p[k:]
	}
}

// place applies every mark at or before where the tap stands.
func (t *valueTap) place(straddled bool) {
	for len(t.marks) > 0 && t.marks[0].raw <= t.raw {
		t.apply(t.pop(), t.out, straddled)
	}
}

// pop takes the first mark off the queue. A SLOT LET GO IS CLEARED, here and
// wherever a queue is resliced from its front ([mediaPieces.finish],
// [tokenCopy.dropTo]): the array behind a slice keeps what its slots point at
// until an append moves it, so a slot left set would pin a token and its copy
// past their end.
func (t *valueTap) pop() tapMark {
	m := t.marks[0]
	t.marks[0] = tapMark{}
	t.marks = t.marks[1:]
	return m
}

// apply places m at out in what the pass writes.
func (t *valueTap) apply(m tapMark, out int64, straddled bool) {
	switch m.kind {
	case markOpen:
		m.tok.from, m.tok.data, m.tok.copy.at, m.tok.straddled = out, out, out, straddled
		if straddled {
			// A VALUE TAKEN OUT ACROSS ITS OPENING QUOTE was decided
			// before the run: it stands for the run's text whole.
			m.tok.whole, m.tok.lead = true, []byte(scrubMarker)
		}
		t.cur = m.tok
		t.w.tokens = append(t.w.tokens, m.tok)
	case markData:
		m.tok.data = out
	case markEnd:
		m.tok.end = out
		t.cur = nil
	}
}

// pass copies p where it is a payload's text and hands it to the shape pass,
// then lets the writer hand on what an open marker decided within the token
// stands in front of ([mediaPieces.poll]).
func (t *valueTap) pass(p []byte) error {
	if c := t.cur; c != nil && !c.whole && !t.w.keep(c, p) {
		t.w.overflow()
	}
	t.out += int64(len(p))
	if _, err := t.shape.Write(p); err != nil {
		return err
	}
	return t.w.poll(t.shape)
}

// finish places the marks left at the unit's end.
func (t *valueTap) finish() {
	for _, m := range t.marks {
		t.apply(m, t.out, false)
	}
	t.marks = nil
}

// mediaPieces writes what the shape pass of a [mediaTextScrub] hands back onto
// out: a piece outside a payload's run as it came, and a run's text from the
// value pass's copy, every marker decided within it (its match at or past the
// run's start) left out, and a marker decided before it standing for its text
// whole. A marker that crosses a run's end is written after the run's part,
// which stays as the value pass wrote it.
type mediaPieces struct {
	out    *textOut
	media  *mediaPlan
	tokens []*mediaToken
	// at is where the next piece begins in the shape pass's input, wrote how
	// far of it is written; n the bytes written onto out.
	at, wrote, n int64
	// chunks is how many of [copyChunkBytes] the runs' copies hold.
	chunks int64
}

// current is the first token whose run the writer has yet to pass.
func (w *mediaPieces) current() *mediaToken {
	if len(w.tokens) == 0 {
		return nil
	}
	return w.tokens[0]
}

// ended reports whether tok's run ends at or before at.
func ended(tok *mediaToken, at int64) bool { return tok.end >= 0 && at >= tok.end }

func (w *mediaPieces) WriteMatch(text []byte, from, to, match int, marker bool) error {
	f, end, m := int64(from), int64(to), int64(match)
	for {
		tok := w.current()
		if tok != nil && ended(tok, f) {
			if err := w.finish(tok); err != nil {
				return err
			}
			continue
		}
		if tok == nil || end <= tok.from {
			return w.piece(text, end)
		}
		if f < tok.from && !marker {
			if err := w.write(text[:tok.from-f]); err != nil {
				return err
			}
			text, f = text[tok.from-f:], tok.from
			continue
		}
		if marker && m < tok.from && !tok.marked {
			// DECIDED BEFORE THE RUN, by its key or across its quote: the
			// marker stands for the run's text whole.
			w.redactWhole(tok)
			tok.marked = true
			if err := w.write(text); err != nil {
				return err
			}
			return w.settle(tok, end)
		}
		if tok.whole {
			if err := w.lead(tok); err != nil {
				return err
			}
			return w.past(tok, text, f, end, marker)
		}
		hi := end
		if tok.end >= 0 {
			hi = min(hi, tok.end)
		}
		if err := w.content(tok, f, hi); err != nil {
			return err
		}
		return w.past(tok, text, f, end, marker)
	}
}

// piece writes a piece outside any run.
func (w *mediaPieces) piece(text []byte, end int64) error {
	if err := w.write(text); err != nil {
		return err
	}
	w.at, w.wrote = end, max(w.wrote, end)
	return nil
}

// past writes, of a piece from f to end within or past tok's run, what stands
// after the run: a marker whole (one decided within the run that crosses its
// end, the run's part written as the value pass wrote it), another piece from
// the run's end. Within the run it writes nothing more.
func (w *mediaPieces) past(tok *mediaToken, text []byte, f, end int64, marker bool) error {
	if tok.end >= 0 && end > tok.end {
		if !marker && f < tok.end {
			text = text[tok.end-f:]
		}
		if err := w.write(text); err != nil {
			return err
		}
	}
	return w.settle(tok, end)
}

// settle moves the writer past end, finishing tok where its run ends there.
func (w *mediaPieces) settle(tok *mediaToken, end int64) error {
	w.at, w.wrote = end, max(w.wrote, end)
	if ended(tok, end) {
		return w.finish(tok)
	}
	return nil
}

// lead writes, once, the marker a run redacted whole stands as where no
// marker of the shape pass's does: a value taken out across its opening quote.
func (w *mediaPieces) lead(tok *mediaToken) error {
	if tok.marked {
		return nil
	}
	tok.marked = true
	return w.write(tok.lead)
}

// redactWhole has tok's text stand for itself no longer: its copy let go, and
// none listed.
func (w *mediaPieces) redactWhole(tok *mediaToken) {
	tok.whole = true
	w.chunks -= tok.copy.free()
}

// keep copies p, what the value pass writes of tok's run, unless that would
// carry the copies past [textCopyMaxBytes].
func (w *mediaPieces) keep(tok *mediaToken, p []byte) bool {
	need := tok.copy.chunksFor(len(p))
	if (w.chunks+need)*copyChunkBytes > textCopyMaxBytes() {
		return false
	}
	w.chunks += need
	tok.copy.add(p)
	return true
}

// overflow cuts every run whose copy is held where the shape pass had handed
// it: what was written of a run's payload stays, listed as one, and the rest
// is one [undecidedMarker]; a run of which nothing was written is that marker
// alone. Nothing the shape pass has not handed is written, so a
// cut run holds no text the redaction had not decided.
func (w *mediaPieces) overflow() {
	for _, tok := range w.tokens {
		if tok.whole || ended(tok, w.wrote) {
			continue
		}
		tok.truncated = tok.from < w.wrote
		tok.lead = []byte(undecidedMarker)
		w.redactWhole(tok)
	}
}

// content writes tok's run from lo to hi from the value pass's copy, past
// what is written already, measuring its payload.
func (w *mediaPieces) content(tok *mediaToken, lo, hi int64) error {
	lo = max(lo, w.wrote)
	if hi <= lo {
		return nil
	}
	if !tok.relSet && tok.data >= lo && tok.data < hi {
		tok.rel, tok.relSet, tok.sum = w.n+(tok.data-lo), true, sha256.New()
	}
	err := tok.copy.each(lo, hi, func(at int64, b []byte) error {
		if tok.relSet && at+int64(len(b)) > tok.data {
			measured := b[max(0, tok.data-at):]
			_, _ = tok.sum.Write(measured)
			tok.n += int64(len(measured))
		}
		return w.write(b)
	})
	if err != nil {
		return err
	}
	w.wrote = hi
	w.chunks -= tok.copy.dropTo(hi)
	return nil
}

// poll hands on, while the shape pass's end holds a marker open within the
// run it stands in and every piece before it is handed, the run's text the
// marker stands in front of: one decided within the run is left out however
// it ends, so the run stays as the value pass wrote it, and one decided
// before it (a password's key) redacts the run whole, its copy let go.
func (w *mediaPieces) poll(s *redact.Stream) error {
	raw, match, ok := s.OpenMatch()
	tok := w.current()
	if !ok || int64(raw) != w.at || tok == nil || tok.whole || int64(raw) < tok.from ||
		tok.end >= 0 && int64(raw) >= tok.end {
		return nil
	}
	if int64(match) < tok.from {
		w.redactWhole(tok)
		return nil
	}
	hi := tok.copy.end()
	if tok.end >= 0 {
		hi = min(hi, tok.end)
	}
	return w.content(tok, w.wrote, hi)
}

// finish ends tok, its run passed: a payload kept apart, listed in the plan;
// a run redacted whole, its marker written where none was.
func (w *mediaPieces) finish(tok *mediaToken) error {
	if (tok.payload && !tok.whole || tok.truncated) && tok.relSet && tok.n > 0 {
		var sum [sha256.Size]byte
		tok.sum.Sum(sum[:0])
		w.media.add(tok.rel, tok.n, sum)
	}
	w.chunks -= tok.copy.free()
	w.tokens[0] = nil
	w.tokens = w.tokens[1:]
	if tok.whole {
		return w.lead(tok)
	}
	return nil
}

// close finishes every token left, the unit ended.
func (w *mediaPieces) close() error {
	for w.current() != nil {
		if err := w.finish(w.tokens[0]); err != nil {
			return err
		}
	}
	return nil
}

// write writes p onto out, counting it.
func (w *mediaPieces) write(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	n, err := w.out.Write(p)
	w.n += int64(n)
	return err
}

// tokenCopy is what the value pass wrote of a run from at on, n bytes in
// chunks of [copyChunkBytes], the first skip of them already handed back.
type tokenCopy struct {
	chunks [][]byte
	at, n  int64
	skip   int
}

func (c *tokenCopy) end() int64 { return c.at + c.n }

// chunksFor is how many chunks adding n bytes takes beyond those held.
func (c *tokenCopy) chunksFor(n int) int64 {
	free := 0
	if k := len(c.chunks); k > 0 {
		free = copyChunkBytes - len(c.chunks[k-1])
	}
	return int64(max(0, n-free+copyChunkBytes-1) / copyChunkBytes)
}

// add appends p, in chunks of [copyChunkBytes].
func (c *tokenCopy) add(p []byte) {
	c.n += int64(len(p))
	for len(p) > 0 {
		k := len(c.chunks)
		if k == 0 || len(c.chunks[k-1]) == copyChunkBytes {
			c.chunks = append(c.chunks, make([]byte, 0, copyChunkBytes))
			k++
		}
		n := min(len(p), copyChunkBytes-len(c.chunks[k-1]))
		c.chunks[k-1] = append(c.chunks[k-1], p[:n]...)
		p = p[n:]
	}
}

// each hands fn the copy from lo to hi, each piece with where it begins.
func (c *tokenCopy) each(lo, hi int64, fn func(at int64, b []byte) error) error {
	at := c.at
	for i, b := range c.chunks {
		if i == 0 {
			b = b[c.skip:]
		}
		from, to := max(lo, at), min(hi, at+int64(len(b)))
		if from < to {
			if err := fn(from, b[from-at:to-at]); err != nil {
				return err
			}
		}
		if at += int64(len(b)); at >= hi {
			break
		}
	}
	return nil
}

// dropTo lets go of the copy before to, returning the chunks freed.
func (c *tokenCopy) dropTo(to int64) int64 {
	var freed int64
	for to > c.at && len(c.chunks) > 0 {
		b := c.chunks[0][c.skip:]
		n := min(int64(len(b)), to-c.at)
		c.at, c.n, c.skip = c.at+n, c.n-n, c.skip+int(n)
		if c.skip < copyChunkBytes {
			break
		}
		c.chunks[0] = nil
		c.chunks, c.skip, freed = c.chunks[1:], 0, freed+1
	}
	return freed
}

// free lets go of the whole copy, returning the chunks freed.
func (c *tokenCopy) free() int64 {
	freed := int64(len(c.chunks))
	c.chunks, c.n, c.skip = nil, 0, 0
	return freed
}
