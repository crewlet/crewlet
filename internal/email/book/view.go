package book

import (
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// View is the book as it stands, which every decision reads and none changes. All its
// answers in one decision are of one moment. An error of any of them ends the decision.
type View interface {
	// Key is the keyed hash of a text, by which rows are found without the text standing
	// in them. One text has one key for as long as the book lasts, and nobody can make a
	// key without the secret: the return address of an email of ours is made from one.
	Key(text string) string
	// Rows are the rows p asks for, the newest first: by At, and by id where that is equal,
	// both falling.
	Rows(p Pick) ([]Row, error)
	// Due are the rows s asks for, the longest due first: by Due, and by id where that is
	// equal, both rising.
	Due(s Span) ([]Row, error)
	// Held is the places that are held: one [Places] for all of them that are alike.
	Held() ([]Places, error)
	// Counts are the numbers of one counter of one scope, as changes left them. One that
	// no change has written is left out.
	Counts(scope, counter string) ([]Count, error)
	// Blocked is why nobody writes first to the address with this key, and empty where
	// anybody may.
	Blocked(address string) (why string, err error)
}

// Places are how many rows hold a place for an answer ([Row.Holds]) that have the same agent in
// [Keys] and say the same of who wrote: [Row.New], and the Who of [Row.Party].
type Places struct {
	Agent string
	New   bool
	Who   email.Who
	Count int
}

// Pick is which rows a decision asks for: those with Key in Column, and none where Key is
// empty. What else is not set leaves nothing out.
type Pick struct {
	Column Column
	Key    string
	// Since leaves out what came or was written before.
	Since  time.Time
	Kinds  []email.Kind
	States []email.State
	Whos   []email.Who
	// Most is how many at most, the newest.
	Most int
}

// Span is which rows with something to do a decision asks for: those in one of States
// whose Due is after After and not after Until. Skip leaves out the first ones, and Most is
// how many come behind them.
type Span struct {
	States       []email.State
	After, Until time.Time
	Skip, Most   int
}

// Limits is what one decision is held to. It is made anew for each, so a changed setting
// counts at once. An [End] says what has happened, whatever the settings are by then: it needs
// Now alone, and for the fixed sentence Windows and Domain too.
type Limits struct {
	// Now is the log's clock, and Windows the company's day, week and month.
	Now     time.Time
	Windows coord.Windows
	// Domain is what stands behind the @ of the company's addresses, as [mailtext.ParseDomain] writes
	// it, since it is compared with an address's letter for letter. A company that has taken email out of
	// its settings has none. Then no email of ours is written, tried or answered, and everything else goes
	// on, the end of a try too.
	Domain string
	// Received and Sent are the ceilings of the whole company, nil where there is none.
	Received, Sent coord.Caps
	// Agent is the ceilings of one agent, on top of those.
	Agent func(handle string) (received, sent coord.Caps)
	// Agents are the handles of all agents there are. Only [Used] asks.
	Agents func() []string
	// Space is how many bytes the files of all emails may take.
	Space int64
}

// Validate says what is missing of l for any decision but an [End]. Each asks it first, since a limit
// that was not given must not read as none. What only some of them need, the domain and the space,
// each of those asks for itself.
func (l Limits) Validate() error {
	switch {
	case l.Now.IsZero():
		return errors.New("book: Limits.Now is not set: a decision needs the clock of the log")
	case l.Agent == nil || l.Agents == nil:
		return errors.New("book: Limits.Agent or Limits.Agents is not set: every agent has ceilings of its own")
	}
	if err := l.hasDomain(); l.Domain != "" && err != nil {
		return err
	}
	if err := l.Windows.Validate(); err != nil {
		return err
	}
	if err := l.Received.Validate(); err != nil {
		return err
	}
	return l.Sent.Validate()
}

// hasDomain says what keeps Domain from standing in an address.
func (l Limits) hasDomain() error {
	switch domain, err := mailtext.ParseDomain(l.Domain); {
	case l.Domain == "":
		return errors.New("book: Limits.Domain is not set: an email of ours needs what stands behind the @")
	case err != nil || domain != l.Domain:
		return fmt.Errorf("book: Limits.Domain is %q, which is not what mailtext.ParseDomain gives back for it: "+
			"small letters, and no dot at the end", l.Domain)
	}
	return nil
}
