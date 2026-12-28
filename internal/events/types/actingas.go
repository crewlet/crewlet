package types

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/iam"
)

// ActsAs is whom a turn works for, or a write reaching a seat is made as, by
// identity alone ([ActingAs]): who, never what they may do now, which a
// ceiling composes from it.
type ActsAs struct {
	Kind ActsAsKind
	// Seat is the seat's handle, for kind seat.
	Seat string
	// Login is the credential's login, for kind credential, the login a write
	// from the seat carried, for kind seat, and what an outsider is named by
	// ([OutsiderOf]), for kind outsider.
	Login string
	// Apps is the apps a credential's carrier or writes named, for kind
	// credential.
	Apps []iam.Grant
	// Within is the grants a seat's carrier pinned ([WorkingFor.Grants]), for
	// kind seat, nil where none did: no more than the ceiling may keep, and no
	// part of who it is, so [ActsAs.Same] leaves it out.
	Within *[]iam.Grant
}

// ActsAsKind is which of the five an [ActsAs] is.
type ActsAsKind string

const (
	// ActsAsSeat is a seat: a person's, or an agent's.
	ActsAsSeat ActsAsKind = "seat"
	// ActsAsCredential is a credential acting as no seat.
	ActsAsCredential ActsAsKind = "credential"
	// ActsAsOutsider is somebody outside the company who wrote an agent an email.
	ActsAsOutsider ActsAsKind = "outsider"
	// ActsAsNobody is the seat's own work, or nobody named.
	ActsAsNobody ActsAsKind = "nobody"
	// ActsAsStranger is somebody the company does not know.
	ActsAsStranger ActsAsKind = "stranger"
)

// Valid reports a kind this build knows.
func (k ActsAsKind) Valid() bool {
	switch k {
	case ActsAsSeat, ActsAsCredential, ActsAsOutsider, ActsAsNobody, ActsAsStranger:
		return true
	}
	return false
}

// Same reports whether a and b are one identity, carried apps included.
func (a ActsAs) Same(b ActsAs) bool {
	return a.Kind == b.Kind && a.Seat == b.Seat && a.Login == b.Login && slices.Equal(a.Apps, b.Apps)
}

// ActingAs is whom a turn of seat, or a write reaching it, acts as, in THE ONE
// ORDER every requester is read in (ADR-0109): the carrier first, since a
// hand-on or a write made for somebody works for whom it carried, never the
// seat that asked or wrote; then the requester seat, with any login it
// carried; then a credential acting as no seat, with apps. A carrier naming
// seat itself is its own work (nobody); one naming no seat, login or email
// thread, a stranger, nobody, a kind this build does not know, or a faulty pin
// ([WorkingFor.PinFault]) is a stranger. Pure:
// internal/agent/builtin composes a ceiling from it with a directory read, and
// internal/engine weighs a busy seat's wakes by it with none.
func ActingAs(seat, requester, login string, apps []iam.Grant, carrier *WorkingFor) ActsAs {
	if carrier.PinFault() != nil {
		return ActsAs{Kind: ActsAsStranger}
	}
	if carrier != nil {
		switch carrier.Kind {
		case WorkingForSeat:
			switch handle := strings.TrimSpace(carrier.Seat); {
			case handle == "":
				return ActsAs{Kind: ActsAsStranger}
			case handle == seat:
				return ActsAs{Kind: ActsAsNobody}
			default:
				return ActsAs{Kind: ActsAsSeat, Seat: handle, Within: carrier.Grants}
			}
		case WorkingForCredential:
			if carried := strings.TrimSpace(carrier.Login); carried != "" {
				return ActsAs{Kind: ActsAsCredential, Login: carried, Apps: carrier.Apps}
			}
		case WorkingForOutsider:
			if carrier.IsOutsiders() {
				return ActsAs{Kind: ActsAsOutsider, Login: carrier.Login}
			}
		}
		return ActsAs{Kind: ActsAsStranger}
	}
	login = strings.TrimSpace(login)
	if handle := strings.TrimSpace(requester); handle != "" && handle != seat {
		return ActsAs{Kind: ActsAsSeat, Seat: handle, Login: login}
	}
	if login != "" {
		return ActsAs{Kind: ActsAsCredential, Login: login, Apps: apps}
	}
	return ActsAs{Kind: ActsAsNobody}
}
