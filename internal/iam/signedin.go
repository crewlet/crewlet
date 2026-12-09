package iam

import (
	"strings"

	"github.com/google/uuid"
)

// SignedInPerson is why p is not a person signed in through their own browser
// session, or "" when it is: one rule, named for whom it admits (package doc).
//
// ASKED AT EVERY END of a gesture only such a person makes, here in the leaf
// they all import: the Dashboard Assistant's grant is derived and re-composed
// by internal/api/auth and its Ask pill drawn by internal/assistant, so a
// person the pill invites is never refused a grant by the guard (decision D04).
//
// A PERSON, active, holding the human seat (ADR-0032), acting through a whole
// browser session: never a machine token, service account, Tier A token or
// session exchanged from one, and never a request riding an assistant grant,
// which is the assistant acting and could mint itself a fresher one.
func SignedInPerson(p Principal) string {
	switch {
	case p.Kind != KindPerson:
		return "only a person may do this"
	case p.Stage != StageActive:
		return "the person is not active"
	case p.Seat == "":
		// EVERY PERSON HOLDS A HUMAN SEAT (ADR-0032), so a person composed
		// with none is one the guard refused their seat: resolved for the
		// credential surface alone, and never for a gesture this admits.
		return "the person holds no seat this company serves"
	case !ValidSessionName(p.Via):
		return "the request acts through no browser session"
	case strings.HasPrefix(p.Login, TokenLoginPrefix):
		return "the session was exchanged from a Tier A token"
	case p.ID == uuid.Nil:
		return "the person has no id"
	}
	return ""
}
