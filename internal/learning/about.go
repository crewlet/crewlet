package learning

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// About is what a memory note is about, a closed class the writer names. It is
// what lets a note that an upgrade or an access change may have made false be
// held back, rather than repeated to people as the truth.
type About string

// The classes of a note.
const (
	// AboutPlatform is how the engine itself works: its tools, its rules.
	AboutPlatform About = "platform"
	// AboutCapability is what the seat can reach or run: its access, its box.
	AboutCapability About = "capability"
	// AboutCompany is how the company works: its conventions, where things live.
	AboutCompany About = "company"
	// AboutPreference is how a person likes to work.
	AboutPreference About = "preference"
)

// Abouts is every class, in the order a writer is offered them.
var Abouts = []About{AboutCompany, AboutPreference, AboutCapability, AboutPlatform}

// Valid reports whether a is a class this build knows.
func (a About) Valid() bool { return slices.Contains(Abouts, a) }

// Currency is what a note is held to at a turn: the engine build running it,
// and where on the access log the seat's access last changed (its newest told
// change, however old, or the place this turn's own change will land); zero
// for never changed or unknown. Senders are who spoke to the turn: a
// preference note is shown only where its person is one of them
// ([DiaryEntry.ShownTo]), so a read with none shows no preference note.
type Currency struct {
	Build         string
	AccessChanged types.ToldPosition
	Senders       []Subject
}

// HeldBack reports whether d may be false at c: a platform note another build
// wrote, or a capability note whose turn was told through a position before
// the seat's access last changed. By the log's order alone: a note or a change
// not on one known stream holds nothing back. A note of any other class is
// never held back.
func (d DiaryEntry) HeldBack(c Currency) bool {
	switch d.About {
	case AboutPlatform:
		return c.Build != "" && d.EngineBuild != c.Build
	case AboutCapability:
		before, err := d.ToldThrough.Before(c.AccessChanged)
		return err == nil && before
	}
	return false
}

// heldWhere is [DiaryEntry.HeldBack] as a predicate over agent_diary's columns,
// with its arguments: what a read leaves out, so a held note never takes the
// place of one it would offer. TestTheHeldPredicateIsHeldBack holds the two to
// each other.
func heldWhere(c Currency) (string, []any) {
	changed := c.AccessChanged
	ordered := 0
	if changed.Ordered() {
		ordered = 1
	}
	return `((provenance = 'platform' AND ? <> '' AND engine_build <> ?)
		OR (provenance = 'capability' AND ? = 1 AND told_stream = ? AND told_keyed_to = ?
			AND told_through > 0 AND told_through < ?))`,
		[]any{c.Build, c.Build, ordered, changed.Stream, encodeKeyedTo(changed.KeyedTo), changed.Packed}
}

// HeldNoteLife is how long a note stays held back before the retention sweep
// retires it: thirty days of turns, each told how many notes it held back and
// how to keep one again. A fact not kept again in that time is one the seat
// does not need, and a held note no read offers is only a row every scan pays.
const HeldNoteLife = 30 * 24 * time.Hour
