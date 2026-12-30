package types

import (
	"slices"

	"github.com/crewlet/crewlet/internal/iam"
)

// WorkingFor is who a turn works for when it hands its work on, carried on
// what it hands it on with (a meet's start, a follow-up, a written record) so
// the turn each wakes works for them too (ADR-0109): a seat requester (a
// person's seat, or a colleague seat's), a credential acting as no seat with
// the apps the handing turn was held to, an outsider who wrote an agent an
// email (outsider.go), or somebody the company does not know.
//
// THE ENGINE'S, NEVER THE MODEL'S: composed once, from the handing turn's own
// bound ceiling, where the engine builds the carrier. Nothing a
// tool's arguments carry reaches it, and the woken turn re-composes a seat on
// its own node and narrows a credential again, never widens.
type WorkingFor struct {
	Kind WorkingForKind `json:"kind"`
	// Seat is the requester's seat handle, for kind seat.
	Seat string `json:"seat,omitempty"`
	// Login is the credential's login, and Apps the apps the handing turn
	// was held to for it, for kind credential. For kind outsider, Login names
	// the email thread they wrote in ([OutsiderOf]).
	Login string      `json:"login,omitempty"`
	Apps  []iam.Grant `json:"apps,omitempty"`
	// Grants, for kind seat, is every grant the handing turn held for the
	// requester, expanded (iam.Expand), and nil where nothing pinned them:
	// the woken turn keeps only the requester's grants found here, so it
	// never holds more than the handing turn did, and an empty set keeps
	// none. A follow-up always pins them. Omitted only when nil (omitzero):
	// an empty pin encodes as [], never as unpinned.
	Grants *[]iam.Grant `json:"grants,omitzero"`
	// WordsOf is, beside whom the work is for, the email thread of the outsider
	// whose words it came with ([OutsiderOf]), or [WordsUntold], and "" for none. EMPTY
	// FOR THE OUTSIDER'S OWN WORK, so whether an outsider's words came with any is
	// [WorkingFor.OutsidersWords]' to answer.
	WordsOf string `json:"words_of,omitempty"`
}

// said is whom w names, and whose words the work came with, as a follow-up's
// brief tells the woken turn.
func (w *WorkingFor) said() string {
	if of, came := w.OutsidersWords(); came && w.Kind != WorkingForOutsider {
		return w.whom() + " " + wordsSaid(of)
	}
	return w.whom()
}

// whom is whom w names, as [WorkingFor.said] tells it.
func (w *WorkingFor) whom() string {
	switch {
	case w != nil && w.Kind == WorkingForNobody:
		return "That turn worked for nobody but this seat, so this one works for nobody either."
	case w == nil:
	case w.Kind == WorkingForSeat && w.Seat != "":
		return "That turn worked for " + w.Seat + ", and this one works for them as the company holds them " +
			"now, within what that turn held for them."
	case w.Kind == WorkingForCredential && w.Login != "":
		return "That turn worked for the credential " + w.Login + ", and this one works for it within " +
			"the apps that turn was held to."
	case w.IsOutsiders():
		return "That turn worked for " + OutsiderSaid + ", and this one works for them too."
	}
	return "That turn worked for somebody the company does not know, so this one is held as a stranger's."
}

// WorkingForKind is which of the five a [WorkingFor] is.
type WorkingForKind string

const (
	// WorkingForSeat is a seat requester: a person's seat, or a colleague
	// seat's.
	WorkingForSeat WorkingForKind = "seat"
	// WorkingForCredential is a credential acting as no seat.
	WorkingForCredential WorkingForKind = "credential"
	// WorkingForOutsider is somebody outside the company who wrote an agent an
	// email (outsider.go).
	WorkingForOutsider WorkingForKind = "outsider"
	// WorkingForStranger is somebody the company does not know.
	WorkingForStranger WorkingForKind = "stranger"
	// WorkingForNobody is a follow-up whose scheduling turn worked for
	// nobody but its own seat. Only a follow-up's fire reads it so
	// (internal/engine's workingForIn); on any other carrier it is a
	// stranger's, as a kind no composer names is.
	WorkingForNobody WorkingForKind = "nobody"
)

// WorkingForKinds is every [WorkingForKind] this build knows, the set a
// client that words one is held to.
var WorkingForKinds = []WorkingForKind{WorkingForSeat, WorkingForCredential, WorkingForOutsider, WorkingForStranger,
	WorkingForNobody}

// Valid reports a kind this build knows. A kind it does not is read as a
// stranger's by whoever composes a ceiling from it, the closed end.
func (k WorkingForKind) Valid() bool {
	return slices.Contains(WorkingForKinds, k)
}
