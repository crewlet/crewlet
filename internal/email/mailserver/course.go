package mailserver

import (
	"crypto/tls"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// course is how far a talk has come, by what the engine's own door said to it. IT KNOWS WHAT A
// TALK CAN ASK NEXT ([smtptalk.Server.Serve]), and anything else is a lie: it comes from a
// process that does something else than it was started for.
//
// The process is asked for nothing that the engine knows itself. So the envelope is the
// engine's: the client that it took the connection from, and the recipients that its door
// said yes to.
type course struct {
	mu       sync.Mutex
	last     asked             // the last question, and none before the first
	address  mailtext.Address  // that this one is about
	waits    bool              // it has no answer yet
	left     bool              // nobody waits for that any more
	over     bool              // the door has said its last word
	open     bool              // the door took the return address of the message under way
	mails    int               // how many messages were begun
	rcpts    int               // how many recipients this one named
	envelope smtptalk.Envelope // of this one
}

// asks takes in what the process says, and is a [lie] where no talk says that at this point.
// The envelope is for the door, which may keep it.
func (c *course) asks(q talking) (smtptalk.Envelope, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	bare := q == talking{What: q.What} // with nothing else in it
	can := false
	switch q.What {
	case notWaiting:
		// Also for a question that has its answer by now: the two may have met on the way.
		if can = bare && c.last != "" && !c.left; can {
			c.left = true
			return smtptalk.Envelope{}, nil
		}
	case askedConnect:
		can = bare && c.last == ""
	case askedMail:
		can = c.last != "" && !c.over && c.mails < smtptalk.MaxMails && isHelo(q.Helo) && isEncryption(q.Encryption) &&
			(c.envelope.Encryption == "" || c.envelope.Encryption == q.Encryption) // which never ends again
	case askedRcpt:
		can = q == talking{What: q.What, Address: q.Address} && c.open && !c.over && c.rcpts < smtptalk.MaxRecipients &&
			!slices.ContainsFunc(c.envelope.To, func(to mailtext.Address) bool { return to.Key() == q.Address.Key() })
	case askedMessage:
		can = bare && c.open && !c.over && len(c.envelope.To) > 0
	case askedUnheard:
		can = bare && c.last == askedMessage
	}
	switch {
	case !can:
		return smtptalk.Envelope{}, lie("it asked what no talk asks at that point")
	case c.waits:
		return smtptalk.Envelope{}, lie("it asked before it had its last answer")
	}
	c.last, c.address, c.waits, c.left = q.What, q.Address, true, false
	switch q.What {
	case askedMail:
		c.mails, c.rcpts, c.open = c.mails+1, 0, false
		// With a new list of recipients, since the door may keep the last one.
		c.envelope = smtptalk.Envelope{Client: c.envelope.Client, Helo: q.Helo, Encryption: q.Encryption, From: q.Address}
	case askedRcpt:
		c.rcpts++
	}
	return c.envelope, nil
}

// hears takes in what the door said to the last question, before the process has it.
func (c *course) hears(a smtptalk.Answer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = false
	yes := a.Code == 250
	switch c.last {
	case askedConnect:
		c.over = !yes
	case askedMail:
		c.open = yes
	case askedRcpt:
		if yes {
			c.envelope.To = append(c.envelope.To, c.address)
		}
	case askedMessage:
		c.open = false
	case askedUnheard:
		return
	}
	c.over = c.over || a.End || a.Code == 421 // as [smtptalk.Answer] has it
}

// ends is a [lie] where no talk leaves at this point: it asks at least one thing, and waits for
// the answer to each.
func (c *course) ends() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == "" || c.waits {
		return lie("it left without its answer")
	}
	return nil
}

// late is whose doing it is that the talk goes on for longer than there is one.
func (c *course) late() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waits {
		return errDoorIs
	}
	return errLate
}

// isHelo is whether name is one that a client can have given itself ([smtptalk.Envelope]).
func isHelo(name string) bool {
	return name != "" && len(name) <= smtptalk.MaxHelo && !strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r > '~' })
}

// isEncryption is whether what is one that there is, or that there is none.
func isEncryption(what string) bool {
	if what == "" {
		return true
	}
	for _, version := range []uint16{tls.VersionTLS10, tls.VersionTLS11, tls.VersionTLS12, tls.VersionTLS13} {
		suite, is := strings.CutPrefix(what, tls.VersionName(version)+" ")
		if is && slices.ContainsFunc(slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()),
			func(s *tls.CipherSuite) bool { return s.Name == suite }) {
			return true
		}
	}
	return false
}
