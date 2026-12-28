package mailout

import (
	"bytes"
	"errors"
	"io"
	"sync"
)

// gate is a signed email as a [Carrier] reads it. THE END OF IT STAYS HERE until ahead said
// yes: the last sign that anybody can see, and what is behind it. So a talk that breaks off
// before, or is told no, leaves a text without an end, which reaches nobody. It is no lock. A
// process that somebody else has taken over can try one sign after the other until the body is
// the one whose digest stands in the signature, and has the email that it was handed to send.
type gate struct {
	mu    sync.Mutex // a Carrier may still read while it comes back
	rest  []byte     // what was not read yet
	last  int        // how many bytes of it are the end
	ahead func() error

	asked, over bool
	refused     error
}

func newGate(message []byte, ahead func() error) *gate {
	seen := len(bytes.TrimRight(message, " \t\r\n"))
	return &gate{rest: message, last: len(message) - max(seen-1, 0), ahead: ahead}
}

func (g *gate) Read(into []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.over {
		return 0, errors.New("mailout: the talk is over")
	}
	if len(g.rest) == g.last && !g.asked {
		g.asked = true
		g.refused = g.ahead()
	}
	switch {
	case g.refused != nil:
		return 0, g.refused
	case len(g.rest) == 0:
		return 0, io.EOF
	}
	next := g.rest
	if !g.asked {
		next = next[:len(next)-g.last]
	}
	n := copy(into, next)
	g.rest = g.rest[n:]
	return n, nil
}

// shut ends the reading, and says whether ahead was asked, whether the whole email was read,
// and what ahead said where that was no yes.
func (g *gate) shut() (asked, whole bool, refused error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.over = true
	return g.asked, len(g.rest) == 0, g.refused
}
