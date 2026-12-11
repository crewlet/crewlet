package iam

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// AN UNKNOWN PERMISSION IS KEPT AND IGNORED, NEVER A REASON TO REFUSE.
//
// The rolling-upgrade arm, and the one an older estate's renamed names land on
// too: a row carrying a name this build has never heard of keeps it, the
// principal still validates (refusing it would log every person in the company
// out for the length of the deploy), the names this build knows go on working
// beside it — admin's apps through [Expand] included — and the unknown one
// opens nothing, asked for directly or not.
func TestAnUnknownGrantIsKeptAndIgnored(t *testing.T) {
	const fromTheFuture = Grant("swarm")

	p := Principal{
		ID:     uuid.New(),
		Login:  "jane.doe",
		Kind:   KindPerson,
		Stage:  StageActive,
		Grants: []Grant{GrantDoclet, fromTheFuture, GrantAdmin},
	}

	if err := p.Validate(); err != nil {
		t.Fatalf("Validate = %v; a name this build cannot read must not refuse the principal", err)
	}
	for _, g := range AllGrants {
		if !p.Can(g) {
			t.Errorf("%q stopped working next to a name this build does not know", g)
		}
	}
	if p.Can(fromTheFuture) {
		t.Fatalf("%q was granted — this build cannot open a door it has never heard of", fromTheFuture)
	}
	if !slices.Contains(p.Grants, fromTheFuture) {
		t.Error("the unknown name left the row; it is kept and ignored")
	}
	// AND AN APP IS ITS OWN, without admin: the knowledge holder reads
	// pages and files no work.
	app := Principal{Grants: []Grant{GrantDoclet}}
	if !app.Can(GrantDoclet) || app.Can(GrantWorklet) || app.Can(GrantAdmin) {
		t.Errorf("an app holder can %v / %v / %v, want Doclet alone",
			app.Can(GrantDoclet), app.Can(GrantWorklet), app.Can(GrantAdmin))
	}

	// THE CONTROL. Validate has to be able to refuse something, or the
	// assertion above is satisfied by a method that returns nil forever.
	for _, bad := range []struct {
		name string
		p    Principal
	}{
		{"no id", Principal{Login: "jane.doe", Kind: KindPerson, Stage: StageActive}},
		{"unknown kind", Principal{ID: uuid.New(), Kind: Kind("wraith"), Stage: StageActive}},
		{"unknown stage", Principal{ID: uuid.New(), Kind: KindPerson, Login: "jane.doe", Stage: Stage("pending")}},
	} {
		if err := bad.p.Validate(); err == nil {
			t.Errorf("Validate accepted a principal with %s", bad.name)
		} else if !errors.Is(err, ErrInvalidPrincipal) {
			t.Errorf("Validate(%s) = %v, which does not wrap ErrInvalidPrincipal", bad.name, err)
		}
	}
}

// TestValidateHoldsEachKindToItsOwnNamespace is the other half of the package
// doc's collision claim: the grammar is not advice, a principal is refused for
// carrying a name from the wrong space.
func TestValidateHoldsEachKindToItsOwnNamespace(t *testing.T) {
	cases := []struct {
		name string
		p    Principal
		ok   bool
	}{
		{"a dotted person login", Principal{Kind: KindPerson, Login: "jane.doe"}, true},
		{"a person login with no dot", Principal{Kind: KindPerson, Login: "jane"}, false},
		{"a person carrying a machine handle", Principal{Kind: KindPerson, Login: "ci:release"}, false},
		{"a coloned machine handle", Principal{Kind: KindMachine, Login: "ci:release"}, true},
		{"a machine carrying a person login", Principal{Kind: KindMachine, Login: "jane.doe"}, false},
		{"a seat naming its handle", Principal{Kind: KindSeat, Seat: "backend-lead"}, true},
		{"a seat naming nothing", Principal{Kind: KindSeat}, false},
		{"the engine naming its node", Principal{Kind: KindEngine, Login: "node-7"}, true},
		{"the engine naming nothing", Principal{Kind: KindEngine}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.p
			p.ID, p.Stage = uuid.New(), StageActive
			err := p.Validate()
			if tc.ok && err != nil {
				t.Fatalf("Validate = %v, want accepted", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("Validate accepted a name from the wrong namespace")
			}
		})
	}
}

// A RECENCY THIS BUILD CANNOT NAME IS NOT ONE IT KNOWS, and every declared one
// is: a newer peer's rule must not open a door here. Whether a proof meets a
// recency is judged on the fleet's time, in internal/authz's suite, since this
// leaf's own suite imports nothing of the module.
func TestOnlyADeclaredRecencyIsKnown(t *testing.T) {
	for _, r := range []Recency{"", "step_up_paranoid"} {
		if r.Valid() || r.Demands() {
			t.Errorf("%q reports itself a recency this build knows", r)
		}
	}
	for _, r := range Recencies {
		if !r.Valid() {
			t.Errorf("%q is declared and reports itself invalid", r)
		}
		if got, want := r.Demands(), r != RecencyAny; got != want {
			t.Errorf("%q.Demands() = %v, want %v", r, got, want)
		}
	}
}

// TestOnlyAnActiveStageMayAct pins the allowlist. A denylist would have
// admitted a stage a newer peer invented, which is the direction that cannot
// be walked back.
func TestOnlyAnActiveStageMayAct(t *testing.T) {
	for _, s := range Stages {
		if got, want := s.MayAct(), s == StageActive; got != want {
			t.Errorf("%q.MayAct() = %v, want %v", s, got, want)
		}
	}
	for _, s := range []Stage{"", "enrolled", "ACTIVE", "probation"} {
		if s.MayAct() {
			t.Errorf("%q may act, and this build has never heard of it", s)
		}
	}
}

// ONLY A MACHINE TOKEN'S NAME SAYS NOBODY IS PRESENT.
//
// A token acts as its owner and is stepped up by construction, so what it came
// through is the one fact internal/authz can refuse it on — and a browser
// session, a Tier A bearer (which is its own credential) and a class with no
// id must not read as one. Mutation: match any coloned credential name and the
// session reads as a token.
func TestOnlyAMachineTokensNameSaysNobodyIsPresent(t *testing.T) {
	id := uuid.Must(uuid.NewV7()).String()
	for _, c := range []struct {
		via   string
		want  string
		token bool
	}{
		{MachineTokenName(id), id, true},
		{SessionName(id), "", false},
		{"", "", false},
		{MachineTokenPrefix, "", false},
	} {
		got, token := Principal{Via: c.via}.MachineToken()
		if got != c.want || token != c.token {
			t.Errorf("via %q answered (%q, %v), want (%q, %v)", c.via, got,
				token, c.want, c.token)
		}
	}
}
