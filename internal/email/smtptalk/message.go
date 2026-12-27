package smtptalk

import (
	"errors"
	"io"
	"time"
)

// Why the door gets no more of a message.
var (
	errBroken  = errors.New("smtptalk: the message begins with a space or a tab, or has a bare CR, a bare LF or a NUL in it")
	errTooBig  = errors.New("smtptalk: the message is larger than the limit")
	errEndless = errors.New("smtptalk: the message went on far over the limit")
)

// place is where a reader stands in a line of a message.
type place int

const (
	lineStart  place = iota // behind a CRLF, or behind the one of DATA
	inLine                  // behind anything else
	afterCR                 // behind a CR that may begin a line end
	afterDot                // behind a dot at the start of a line
	afterDotCR              // behind such a dot and a CR: one LF from the end
)

// ending follows a message byte by byte to where it ends. ONLY A CR AND AN LF
// TOGETHER END A LINE (RFC 5321 section 2.3.8). Whatever else some program would take
// for a line end makes the message broken, and is read on over as a part of its line.
type ending struct {
	at     place
	broken bool
}

// next takes one byte. It says whether the byte is one of the message, which a dot at
// the start of a line is not (section 4.5.2), and whether the message ended with it.
func (e *ending) next(char byte) (keep, end bool) {
	switch char {
	case '\n':
		switch e.at {
		case afterDotCR:
			return false, true
		case afterCR:
			e.at = lineStart
			return true, false
		}
		e.broken = true
	case '\r':
		if e.at == afterDot {
			e.at = afterDotCR
			return false, false
		}
		e.broken = e.broken || e.at == afterCR || e.at == afterDotCR
		e.at = afterCR
		return true, false
	default:
		if char == '.' && e.at == lineStart {
			e.at = afterDot
			return false, false
		}
		e.broken = e.broken || char == 0 || e.at == afterCR || e.at == afterDotCR
	}
	e.at = inLine
	return true, false
}

// mailData is what comes between DATA and the line that ends it, as a stream.
type mailData struct {
	wire  *wire
	top   string // what this server puts on top of it
	whole func() // called at every read once the last byte has come and nothing is wrong

	ending   ending
	ended    bool          // the line that ends it has come
	err      error         // why it will not end: the connection, the time or its size
	patience time.Duration // how long the next piece may take
	came     int           // bytes read, dots and end included
	given    int           // bytes of the message itself
}

// Read is the door's view. IT GIVES [io.EOF] ONLY WHERE THE MESSAGE ENDED WITH NOTHING
// WRONG IN IT, and never because the connection did. At the first thing that is wrong
// it is over, and nothing of the piece that has it is handed over.
func (m *mailData) Read(into []byte) (int, error) {
	if m.top != "" {
		count := copy(into, m.top)
		m.top = m.top[count:]
		return count, nil
	}
	count := m.read(into)
	if fault := m.fault(); fault != nil {
		return 0, fault
	}
	if m.ended {
		m.whole()
	}
	switch {
	case count > 0 || len(into) == 0:
		return count, nil
	case m.ended:
		return 0, io.EOF
	case errors.Is(m.err, io.EOF):
		return 0, io.ErrUnexpectedEOF
	}
	return 0, m.err
}

// fault is what is wrong with the message so far.
func (m *mailData) fault() error {
	switch {
	case m.ending.broken:
		return errBroken
	case m.given > MaxMessage:
		return errTooBig
	}
	return nil
}

// skip reads what is left, for nobody, and says why it has no end if it has none. A
// client hears its answer behind the end, and nothing before the end is a command.
func (m *mailData) skip() error {
	var nowhere [maxLine]byte // as much as is read ahead
	for !m.ended && m.err == nil {
		m.read(nowhere[:])
	}
	return m.err
}

// read takes the next bytes, whatever is wrong with them, until the message has ended
// or will not.
func (m *mailData) read(into []byte) (count int) {
	for count == 0 && len(into) > 0 && !m.ended && m.err == nil {
		if m.wire.in.Buffered() == 0 {
			if m.err = m.wait(); m.err != nil {
				return 0
			}
		}
		ahead, _ := m.wire.in.Peek(m.wire.in.Buffered())
		taken := 0
		for taken < len(ahead) && count < len(into) && !m.ended {
			char, keep := ahead[taken], true
			// Inside a line, next has nothing to decide about any other byte.
			if m.ending.at != inLine || char == '\r' || char == '\n' || char == 0 {
				keep, m.ended = m.ending.next(char)
			}
			if keep {
				into[count] = char
				count++
			}
			taken++
		}
		// A line that begins with a space or a tab is a part of the one before it, and before
		// the first one stands the line that this server puts on top.
		if m.given == 0 && count > 0 && (into[0] == ' ' || into[0] == '\t') {
			m.ending.broken = true
		}
		_, _ = m.wire.in.Discard(taken)
		m.came += taken
		m.given += count
		if m.came >= 2*MaxMessage {
			m.err = errEndless
		}
	}
	return count
}

// wait has the next piece come, for as long as the pace so far has earned: a message
// begins with messageTime, a second of waiting costs a second, and minRate bytes earn
// one back. So a client may fall silent for a while, but not trickle.
func (m *mailData) wait() error {
	start := time.Now()
	m.wire.readUntil(start.Add(m.patience))
	if _, err := m.wire.in.Peek(1); err != nil {
		return err
	}
	earned := time.Duration(m.wire.in.Buffered()) * time.Second / minRate
	m.patience = min(m.patience-time.Since(start)+earned, messageTime)
	return nil
}
