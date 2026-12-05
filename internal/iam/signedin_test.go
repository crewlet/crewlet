package iam

import (
	"testing"

	"github.com/google/uuid"
)

// ONLY A PERSON SIGNED IN THROUGH THEIR OWN BROWSER IS A SIGNED-IN PERSON.
//
// Each credential is composed as internal/api/auth's arm composes it and must
// be refused with the reason of the first clause it breaks, so a clause that
// stops refusing shows even where a later one would refuse too (a service
// account is no person, holds no seat and acts through no session), and the
// reason a refused caller is shown stays the one its credential earns. Some
// case breaks each clause together with the next, so their order shows too.
// Mutation: drop the `token:` login clause and the session exchanged from a
// bound Tier A token is admitted; drop any other clause, or reorder them, and
// a case answers another reason or none.
func TestOnlyAPersonSignedInThroughTheirOwnBrowserIsASignedInPerson(t *testing.T) {
	t.Parallel()
	session := SessionName(uuid.Must(uuid.NewV7()).String())
	token := MachineTokenName(uuid.Must(uuid.NewV7()).String())
	tierA := TokenLogin("ci")
	person := func(edit func(*Principal)) Principal {
		p := Principal{ID: uuid.Must(uuid.NewV7()), Kind: KindPerson, Login: "sarah.chen",
			Seat: "reviewer", Stage: StageActive, Via: session}
		edit(&p)
		return p
	}
	if reason := SignedInPerson(person(func(*Principal) {})); reason != "" {
		t.Fatalf("a person's own session was refused: %s", reason)
	}
	const (
		notAPerson = "only a person may do this"
		notActive  = "the person is not active"
		noSeat     = "the person holds no seat this company serves"
		noSession  = "the request acts through no browser session"
		fromTierA  = "the session was exchanged from a Tier A token"
		noID       = "the person has no id"
	)
	type refusal struct {
		name string
		p    Principal
		want string
	}
	cases := []refusal{
		{"a machine token acting as its person", person(func(p *Principal) { p.Via = token }), noSession},
		{"a Tier A token bound to a human seat", person(func(p *Principal) {
			p.Login, p.Via = tierA, ""
		}), noSession},
		{"a session exchanged from a Tier A token bound to a human seat", person(func(p *Principal) {
			p.Login = tierA
		}), fromTierA},
		{"a Tier A token acting as itself", Principal{ID: uuid.Must(uuid.NewV7()), Kind: KindMachine,
			Login: tierA, Stage: StageActive}, notAPerson},
		{"a service account's machine token", Principal{ID: uuid.Must(uuid.NewV7()), Kind: KindMachine,
			Login: "ci:release", Stage: StageActive, Via: token}, notAPerson},
		{"an agent seat", Principal{ID: uuid.Must(uuid.NewV7()), Kind: KindSeat, Seat: "backend-dev",
			Stage: StageActive}, notAPerson},
		{"a request riding an assistant grant", person(func(p *Principal) {
			p.Via, p.AssistScope = AssistName(uuid.Must(uuid.NewV7())), AssistScopeRead
		}), noSession},
		{"a person the guard refused their seat", person(func(p *Principal) { p.Seat = "" }), noSeat},
		{"a person with no id", person(func(p *Principal) { p.ID = uuid.Nil }), noID},
		// Each clause broken with the next, the pair the bound Tier A token
		// above breaks (no session, a `token:` login) aside.
		{"a suspended service account's machine token", Principal{ID: uuid.Must(uuid.NewV7()),
			Kind: KindMachine, Login: "ci:release", Stage: StageSuspended, Via: token}, notAPerson},
		{"a suspended person the guard refused their seat", person(func(p *Principal) {
			p.Stage, p.Seat = StageSuspended, ""
		}), notActive},
		{"a machine token acting as a person the guard refused their seat", person(func(p *Principal) {
			p.Seat, p.Via = "", token
		}), noSeat},
		{"a session exchanged from a bound Tier A token, with no id", person(func(p *Principal) {
			p.Login, p.ID = tierA, uuid.Nil
		}), fromTierA},
	}
	for _, s := range Stages {
		if s != StageActive {
			cases = append(cases, refusal{"a person at stage " + string(s),
				person(func(p *Principal) { p.Stage = s }), notActive})
		}
	}
	for _, c := range cases {
		if got := SignedInPerson(c.p); got != c.want {
			t.Errorf("%s: refused with %q, want %q", c.name, got, c.want)
		}
	}
}
