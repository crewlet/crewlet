package executor

import "bytes"

// rawTokens reads a unit kept as text AS IT CAME, before any redaction, for
// its complete JSON string tokens, as a box's count reads them: a quote opens
// a token outside one and closes it inside one unless an odd run of
// backslashes escapes it, a unit begins outside one, and a token the unit ends
// inside is none. Each token's text is classed as it came ([mediaRun]), so no
// redaction changes which tokens a unit holds, where they stand or what they
// are (D1009).
type rawTokens struct {
	// at is where in the unit the next byte read stands.
	at             int64
	inside, escape bool
	token          rawToken
}

// rawToken is the token being read: its class so far, and whether its run
// reached a payload's least or broke.
type rawToken struct {
	class          mediaRun
	reached, broke bool
}

// tokenEvent is what [rawTokens.read] tells of a unit, at at in it: a token's
// text begun past its opening quote, its run reached [mediaMinBytes] past a
// head of head bytes, its run broken at the first byte no payload's, or the
// token closed at its closing quote, a payload where payload says so
// ([mediaRun.payload]).
type tokenEvent struct {
	kind    tokenEventKind
	at      int64
	head    int
	payload bool
}

type tokenEventKind uint8

const (
	tokenOpened tokenEventKind = iota
	tokenReached
	tokenBroke
	tokenClosed
)

// read reads b, the unit's next bytes, telling each event in them in order.
func (r *rawTokens) read(b []byte, tell func(tokenEvent) error) error {
	base := r.at
	defer func() { r.at = base + int64(len(b)) }()
	for i := 0; i < len(b); {
		if !r.inside {
			q := bytes.IndexByte(b[i:], '"')
			if q < 0 {
				return nil
			}
			i += q + 1
			r.inside, r.escape = true, false
			r.token.reached, r.token.broke = false, false
			r.token.class.begin()
			if err := tell(tokenEvent{kind: tokenOpened, at: base + int64(i)}); err != nil {
				return err
			}
			continue
		}
		j := i
		if r.escape {
			r.escape, j = false, j+1
		}
		stop := len(b)
		if k := bytes.IndexAny(b[j:], `"\`); k >= 0 {
			stop = j + k
		}
		if err := r.class(b[i:stop], base+int64(i), tell); err != nil {
			return err
		}
		switch {
		case stop == len(b):
			return nil
		case b[stop] == '\\':
			r.escape = true
			if err := r.class(b[stop:stop+1], base+int64(stop), tell); err != nil {
				return err
			}
		default:
			r.inside = false
			t := &r.token
			ev := tokenEvent{kind: tokenClosed, at: base + int64(stop), payload: t.reached && !t.broke && t.class.payload()}
			if err := tell(ev); err != nil {
				return err
			}
		}
		i = stop + 1
	}
	return nil
}

// class reads seg, the token's text from at, into its class, telling where its
// run reaches a payload's least and where it breaks. Read whole, and again a
// byte at a time only where one of the two falls inside seg.
func (r *rawTokens) class(seg []byte, at int64, tell func(tokenEvent) error) error {
	t := &r.token
	if t.broke || len(seg) == 0 {
		return nil
	}
	before := t.class
	t.class.feed(seg)
	if _, reached := t.class.reached(); t.class.candidate() && (t.reached || !reached) {
		return nil
	}
	m := before
	for i := range seg {
		m.feed(seg[i : i+1])
		if !m.candidate() {
			t.broke = true
			return tell(tokenEvent{kind: tokenBroke, at: at + int64(i)})
		}
		if head, ok := m.reached(); ok && !t.reached {
			t.reached = true
			if err := tell(tokenEvent{kind: tokenReached, at: at + int64(i) + 1, head: len(head)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// torn reports whether the unit, ended, ended inside a token: none to the box
// or the take.
func (r *rawTokens) torn() bool { return r.inside }
