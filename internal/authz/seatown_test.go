package authz_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// A SEAT CANCELS ITS OWN FOLLOW-UP AND NO OTHER SEAT'S, AND A PERSON ONE THAT
// WORKS FOR THEM (ADR-0212).
//
// The cto seat leads sre in [nimbus], so the class alone would admit it on
// sre's follow-up as its lead: the seat's own arm ([authz.SeatOwnOf]) is what
// refuses it, even on one that works for it. The person who leads sre, an
// admin and the person a follow-up works for ([authz.Object.Named]) keep
// their arms; a person who leads nobody is still refused, as not the seat's.
//
// Mutation: drop the seatOwn bar from Decide, refuse an unread owner in it,
// drop the named arm, or mark the row human-only again, and this goes red.
func TestASeatCancelsItsOwnFollowUpAndNoOtherSeats(t *testing.T) {
	t.Parallel()
	of := func(handle string) authz.Object { return authz.Object{Kind: authz.KindPerson, Owner: handle} }
	// forOf is handle's follow-up working for the seat requester named.
	forOf := func(handle, named string) authz.Object {
		return authz.Object{Kind: authz.KindPerson, Owner: handle, Named: []string{named}}
	}
	jane := person("jane.doe")
	jane.Seat = "jane"
	for _, c := range []struct {
		name    string
		p       iam.Principal
		object  authz.Object
		allowed bool
		reason  authz.Reason
	}{
		{"a seat on its own follow-up", seat("sre"), of("sre"), true, authz.ReasonSelf},
		{"a seat on the follow-up of a seat it leads", seat("cto"), of("sre"), false, authz.ReasonNotSelf},
		{"a seat on a follow-up naming no seat", seat("sre"), of(""), false, authz.ReasonNotSelf},
		{"an admin seat on another seat's", seat("cto", iam.GrantAdmin), of("sre"), false, authz.ReasonNotSelf},
		{"the person leading the seat", personLeading("cto"), of("sre"), true, authz.ReasonLead},
		{"an admin person", person("jane.doe", iam.GrantAdmin), of("sre"), true, authz.ReasonGrant},
		{"a person leading nobody", person("jane.doe"), of("sre"), false, authz.ReasonNotSelf},
		{"the person it works for", jane, forOf("sre", "jane"), true, authz.ReasonAsked},
		{"a person another works for", jane, forOf("sre", "sam"), false, authz.ReasonNotSelf},
		{"a seat it works for", seat("cto"), forOf("sre", "cto"), false, authz.ReasonNotSelf},
	} {
		d := authz.Decide(t.Context(), c.p, authz.ActionFollowUpCancel, c.object, nimbus(), decidedOn)
		if d.Unknown() || d.Allowed != c.allowed || d.Reason != c.reason {
			t.Errorf("%s: decided %+v, want allowed=%v as %s", c.name, d, c.allowed, c.reason)
		}
	}
	// AN OWNER NOBODY HAS READ YET IS TO BE RESOLVED, never refused: the
	// listing of a seat's tools decides on one, and a refusal there would hide
	// the cancel from every seat.
	unread := authz.Object{Kind: authz.KindPerson, Owner: authz.UnresolvedOwner, Unresolved: true}
	d := authz.Decide(t.Context(), seat("sre"), authz.ActionFollowUpCancel, unread, nimbus(), decidedOn)
	if !errors.Is(d.Err, authz.ErrUnresolved) {
		t.Errorf("a seat on an unread owner: decided %+v, want it told to resolve", d)
	}
}

// AN OWN-SEAT ROW IS A RELATION ON AN OWNER AND NO OTHER BAR: beside
// human-only it admits no seat at all, beside seat-only no person, beside a
// seat grant two answers for one seat, and on a class naming no owner it
// admits no seat either.
//
// Mutation: mark cancel_followup human-only beside seatOwn and this goes red.
func TestAnOwnSeatRowIsARelationOnAnOwner(t *testing.T) {
	t.Parallel()
	rows := 0
	for _, a := range authz.Actions() {
		own, _ := authz.SeatOwnOf(a)
		if !own {
			continue
		}
		rows++
		human, _ := authz.HumanOnlyOf(a)
		seatOnly, _ := authz.SeatOnlyOf(a)
		grant, _ := authz.SeatGrantOf(a)
		class, _ := authz.ClassOf(a)
		switch {
		case human, seatOnly, grant != "":
			t.Errorf("%s is own-seat beside human-only, seat-only or a seat grant", a)
		case class != authz.ClassOwnOrLead && class != authz.ClassOwnRecord:
			t.Errorf("%s is own-seat on %s, a class that names no owner", a, class)
		}
	}
	if rows == 0 {
		t.Fatal("no row is own-seat, so this walk certifies nothing")
	}
	if _, known := authz.SeatOwnOf("no.such.verb"); known {
		t.Error("SeatOwnOf knows a verb the table has no row for")
	}
}
