package authz_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// AN ASKER COVERS A TURN ONLY HOLDING EVERY APP IT HOLDS (ADR-0109's amendment
// "another writer's request joins by the apps its writer holds"): an agent
// seat covers any turn; a person covers a turn worked for somebody holding no
// app they lack, and not one worked for a seat or for nobody, which hold every
// app; a stranger, a person who may not act and a ceiling of a kind this build
// does not know cover only what holds nothing, and an unknown turn nothing.
//
// Mutation: compare the other way round (the turn holding every app the asker
// holds), or read an unknown kind as nobody's — a row goes red.
func TestAnAskerCoversATurnOnlyHoldingEveryAppItHolds(t *testing.T) {
	t.Parallel()
	retired := person("ann", iam.Apps...)
	retired.Stage = iam.StageRetired
	var (
		agent    = requester(seat("cto", iam.Apps...))
		nobody   = authz.Ceiling{Kind: authz.CeilingNone}
		stranger = authz.Ceiling{Kind: authz.CeilingStranger}
		wide     = requester(person("ann", iam.GrantWorklet, iam.GrantDoclet))
		narrow   = requester(person("bob", iam.GrantWorklet))
		other    = requester(person("cy", iam.GrantChatlet))
		gone     = requester(retired)
		unknown  = authz.Ceiling{Kind: "colleague", Principal: seat("cto", iam.Apps...)}
	)
	for _, c := range []struct {
		name        string
		asker, turn authz.Ceiling
		covers      bool
	}{
		{"a seat, a person's turn", agent, wide, true},
		{"a seat, a seat's turn", agent, agent, true},
		{"a seat, nobody's turn", agent, nobody, true},
		{"a person, a narrower person's turn", wide, narrow, true},
		{"a person, their own apps' turn", wide, wide, true},
		{"a person, a wider person's turn", narrow, wide, false},
		{"a person, another app's turn", narrow, other, false},
		{"a person, a seat's turn", wide, agent, false},
		{"a person, nobody's turn", wide, nobody, false},
		{"a person, a stranger's turn", narrow, stranger, true},
		{"a stranger, a person's turn", stranger, narrow, false},
		{"a stranger, a stranger's turn", stranger, stranger, true},
		{"a person who may not act, a person's turn", gone, narrow, false},
		{"a person, the turn of one who may not act", narrow, gone, true},
		{"an unknown kind, a stranger's turn", unknown, stranger, false},
		{"a seat, an unknown kind's turn", agent, unknown, false},
	} {
		if got := authz.Covers(c.asker, c.turn); got != c.covers {
			t.Errorf("%s: covers %v, want %v", c.name, got, c.covers)
		}
	}
}

// DECIDEWITHINAPPS AND HOLDSAPP AGREE ON EVERY APP: over every verb whose row
// names an app that the agent itself may take, a ceiling's requester is
// admitted exactly where [authz.HoldsApp] says they hold that app, for nobody,
// a stranger, a seat, people holding some apps or none, and one who may not
// act. So the rule a request joins by is the gate's, never a second table.
//
// Mutation: hold a person to their grants regardless of their stage in
// HoldsApp, or let a stranger hold an app — the walk goes red.
func TestDecideWithinAppsAndHoldsAppAgreeOnEveryApp(t *testing.T) {
	t.Parallel()
	agent := seat("cto", iam.Apps...)
	retired := personLeading("ann", iam.Apps...)
	retired.Stage = iam.StageRetired
	ceilings := []authz.Ceiling{
		{Kind: authz.CeilingNone}, {Kind: authz.CeilingStranger}, requester(seat("sre", iam.Apps...)),
		requester(personLeading("mallory")), requester(personLeading("mallory", iam.GrantWorklet)),
		requester(personLeading("mallory", iam.GrantDoclet, iam.GrantChatlet)), requester(retired),
	}
	for _, a := range authz.Actions() {
		apps := appsOf(a)
		if len(apps) == 0 {
			continue
		}
		object := objectFor(apps)
		if own := authz.Decide(t.Context(), agent, a, object, nimbus(), decidedOn); own.Unknown() || !own.Allowed {
			continue
		}
		for _, c := range ceilings {
			d := authz.DecideWithinApps(t.Context(), agent, c, a, object, nimbus(), decidedOn)
			if d.Unknown() || d.Allowed != authz.HoldsApp(c, apps[0]) {
				t.Errorf("%s under %s %v: decided %+v, HoldsApp %v", a, c.Kind, c.Principal.Grants, d,
					authz.HoldsApp(c, apps[0]))
			}
		}
	}
}
