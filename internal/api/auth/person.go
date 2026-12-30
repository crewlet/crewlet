package auth

import (
	"context"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/logging"
)

// WHO A PERSON IS ON THIS NODE, from their own rows and whichever credential
// they came by, or none.

// personPrincipal is a person as this node's requests know them. Which
// credential they act through, and whether they proved themselves lately, is
// their session's to add ([Sessions.principal]).
func personPrincipal(id uuid.UUID, person session.PersonRow, binding session.Binding,
	admin iam.AdminPosture) iam.Principal {

	return iam.Principal{
		ID: id, Login: person.Login, Kind: iam.KindPerson,
		// THE SEAT COMES FROM THE BINDING AND NEVER FROM THE ROW, because the
		// binding is the row's seat as the running organisation holds it —
		// present and human — and the row alone says neither.
		Seat: binding.Handle(), Position: binding.Seat.Unit,
		// WHAT THE PERSON WAS GIVEN, under this node's admin posture: admin
		// expanded into every app and then served or clamped away, and a name
		// this build does not know dropped.
		Grants: admin.Effective(person.Grants), Stage: person.Stage,
	}
}

// Person is who a person is on this node now, for work the engine does for them
// while they are signed in nowhere: what waits on them is read as they would
// read it, by the duty that notifies their devices.
//
// [iam.Anonymous] is somebody who may not act: suspended, unknown here, or
// holding a seat the chart no longer lets them act as, each of whom every
// request is refused to. [iam.Unknown] is a node that cannot tell.
//
// IT ACTS THROUGH NO CREDENTIAL AND HAS PROVED NOTHING, so it is refused
// whatever asks for either, and passes for no session of theirs.
func (g *Guard) Person(ctx context.Context, id uuid.UUID) (iam.Principal, iam.Resolution) {
	s := g.sessions
	if s == nil {
		// A NODE THAT SIGNS NOBODY IN reads no directory.
		return iam.Principal{}, iam.Unknown
	}
	identity, err := s.directory.Resolve(ctx, "", id.String())
	v := session.StandingOf(id.String(), 0, identity, err)
	switch v.Row {
	case session.RowValid:
	case session.RowStalled, session.RowBehind:
		// BEHIND SERVES A READ on a bearer's own proof, and here is none.
		log.Log(ctx, logging.UnreadLevel(ctx), "api_person_unavailable", "person", id,
			"row", string(v.Row), "detail", v.Detail, "error", errText(v.Err))
		return iam.Principal{}, iam.Unknown
	default:
		return iam.Principal{}, iam.Anonymous
	}
	binding := session.ResolveSeat(ctx, s.chart, v.Person)
	switch binding.Answer() {
	case session.AnswerServe:
		return personPrincipal(id, v.Person, binding, g.admin), iam.Resolved
	case session.AnswerUnavailable:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_person_seat_unavailable", "person", id,
			"seat", v.Person.Seat, "detail", binding.Detail, "error", errText(binding.Err))
		return iam.Principal{}, iam.Unknown
	}
	return iam.Principal{}, iam.Anonymous
}
