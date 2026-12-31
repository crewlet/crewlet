package executorkeep

import (
	"slices"
	"unicode/utf8"
)

// WorkedForKind is the kind of whom a turn worked for.
type WorkedForKind string

const (
	// WorkedForOwn is the seat's own work: a schedule's fire, a follow-up it
	// set itself.
	WorkedForOwn WorkedForKind = "own"
	// WorkedForSeat is another seat, a person's or an agent's, by its handle.
	WorkedForSeat WorkedForKind = "seat"
	// WorkedForCredential is a credential acting as no seat, by its login.
	WorkedForCredential WorkedForKind = "credential"
	// WorkedForOutsider is somebody outside the company who wrote the seat an
	// email, who has no name here: a name of theirs is theirs to choose.
	WorkedForOutsider WorkedForKind = "outsider"
	// WorkedForStranger is somebody the company does not know, who has no name.
	WorkedForStranger WorkedForKind = "stranger"
)

// WorkedForKinds is the closed set.
var WorkedForKinds = []WorkedForKind{WorkedForOwn, WorkedForSeat, WorkedForCredential, WorkedForOutsider,
	WorkedForStranger}

// Valid reports whether k is one of [WorkedForKinds].
func (k WorkedForKind) Valid() bool { return slices.Contains(WorkedForKinds, k) }

// WorkedFor is whom a turn worked for, as its end records it, said to the seat's other runs.
// It decides who goes on with a turn that wrote an email, or is told of it while waiting: the
// same requester's; in which of a colleague's sessions a meet goes on (both by
// executordomain.HeadSight); and whether a colleague's run worked for the asking one's
// requester (internal/sandbox's SameRequesterAs).
type WorkedFor struct {
	Kind WorkedForKind `json:"kind"`

	// Name is the seat's handle or the credential's login, "" for the seat's
	// own work, an outsider and a stranger.
	Name string `json:"name,omitempty" untrusted:"name"`

	// WordsOf is the outsider whose words came with the work, their own work among it, by
	// the email thread they wrote in, or a word where that can't be told
	// (internal/events/types' WorkingFor.OutsidersWords): "" for none. A turn that a meet starts
	// in another conversation than its own goes on with the session only where the meet's work
	// has the same (docs/concepts/meets.md).
	WordsOf string `json:"words_of,omitempty"`
}

// WorkItemWithin reports whether ref is a work item's reference an end records,
// "" for none included: at most [WorkItemMaxBytes] of UTF-8, each byte one JSON
// writes as itself, as the ending's own words are ([plainWord]) and for their
// reason.
func WorkItemWithin(ref string) bool {
	return len(ref) <= WorkItemMaxBytes && utf8.ValidString(ref) && jsonPlain(ref)
}

// Within reports whether w is one an end records, nil included: a kind a word
// JSON writes as itself, a newer build's too, a name within [ActorMaxBytes], and
// whose words came with the work within a thread's key ([EmailHeldMaxBytes]).
func (w *WorkedFor) Within() bool {
	return w == nil || (w.Kind != "" && len(w.Kind) <= WordMaxBytes && plainWord(string(w.Kind)) &&
		len(w.Name) <= ActorMaxBytes && len(w.WordsOf) <= EmailHeldMaxBytes && jsonPlain(w.WordsOf))
}
