package builtin_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PINNED REQUESTER NEVER HOLDS MORE THAN THE TURN THAT PINNED IT: a person
// who gained an app or admin since, or a seat now held by somebody wider, is
// narrowed to the grants the handing turn held for them; an empty set holds
// none, never every app; a grant revoked since stays revoked; who the
// principal is stays current. Mutation: skip the intersection, compare the
// sets unexpanded, or read an empty set as no pin, and a case is red.
func TestAPinnedRequesterNeverHoldsMoreThanTheTurnThatPinnedIt(t *testing.T) {
	t.Parallel()
	pin := func(gs ...iam.Grant) *[]iam.Grant {
		held := append([]iam.Grant{}, gs...)
		return &held
	}
	newHolder := iam.Principal{Kind: iam.KindPerson, Login: "new@example.com", Seat: "founder",
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
	for name, tc := range map[string]struct {
		now  iam.Principal
		held *[]iam.Grant
		want []iam.Grant
	}{
		"a person who gained an app since": {founderPrincipal(iam.GrantWorklet, iam.GrantDoclet),
			pin(iam.GrantWorklet), []iam.Grant{iam.GrantWorklet}},
		"a person who became admin since": {founderPrincipal(iam.GrantAdmin), pin(iam.GrantWorklet),
			[]iam.Grant{iam.GrantWorklet}},
		"a seat now held by somebody wider": {newHolder, pin(iam.GrantDoclet), []iam.Grant{iam.GrantDoclet}},
		"an empty set holds none":           {founderPrincipal(iam.GrantWorklet, iam.GrantAdmin), pin(), nil},
		"a grant revoked since stays revoked": {founderPrincipal(iam.GrantWorklet),
			pin(iam.GrantWorklet, iam.GrantDoclet), []iam.Grant{iam.GrantWorklet}},
		// Expanded, as every writer states a pin (types.WorkingFor.PinFault).
		"an admin then and now keeps admin": {founderPrincipal(iam.GrantAdmin),
			pin(iam.Expand([]iam.Grant{iam.GrantAdmin})...), []iam.Grant{iam.GrantAdmin}},
		"no pin reads the directory as it is": {founderPrincipal(iam.GrantWorklet, iam.GrantDoclet), nil,
			[]iam.Grant{iam.GrantWorklet, iam.GrantDoclet}},
	} {
		c, err := builtin.WorkingForCeiling(t.Context(), types.WorkingFor{Kind: types.WorkingForSeat,
			Seat: "founder", Grants: tc.held}, "swe", requesters{"founder": tc.now})
		if err != nil || c.Kind != authz.CeilingRequester {
			t.Errorf("%s: the ceiling is %+v (%v), want the requester's", name, c, err)
			continue
		}
		if got := iam.Expand(c.Principal.Grants); !slices.Equal(got, iam.Expand(tc.want)) {
			t.Errorf("%s: the turn holds %v, want %v", name, got, iam.Expand(tc.want))
		}
		if c.Principal.Login != tc.now.Login {
			t.Errorf("%s: the turn works for %q, want the seat's holder now, %q", name, c.Principal.Login,
				tc.now.Login)
		}
	}
}
