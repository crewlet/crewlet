package personpush

import (
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
)

// A PERSON IS TOLD A SEAT BY ITS NAME, a machine as its holder knows it, and
// nobody of the engine. A login may spell a seat's handle and is not that seat.
//
// Mutation: look an operator's login up among the seats, and Eve is said to have
// done what somebody signed in as "eve" did.
func TestWhoARecordIsBy(t *testing.T) {
	t.Parallel()
	names := Names(company)
	for _, tc := range []struct {
		author string
		kind   iam.ActorKind
		want   string
	}{
		{"eve", iam.ActorAgent, "Eve"},
		{"cy", iam.ActorHuman, "Cy"},
		{"eve", "", "Eve"},
		{"eve", iam.ActorOperator, "eve"},
		{"token:ci", iam.ActorOperator, "ci (API token)"},
		{"gone", iam.ActorAgent, "gone"},
		{"engine", iam.ActorSystem, ""},
		{"", "", ""},
	} {
		if got := names.who(tc.author, tc.kind); got != tc.want {
			t.Errorf("%q as %q is said %q, want %q", tc.author, tc.kind, got, tc.want)
		}
	}
}

// THE ENGINE'S OWN SENTENCE NAMES A SEAT BY ITS NAME, wherever its handle stands
// alone in it and nowhere it is part of another word or handle.
//
// Mutation: replace the handle wherever its letters are, and "dev-2" is said to
// be Developer's second.
func TestASentencesHandleIsSaidAsItsName(t *testing.T) {
	t.Parallel()
	names := Names(company)
	for _, tc := range []struct{ said, handle, want string }{
		{"May dev call run on the deploy MCP server?", "dev", "May Developer call run on the deploy MCP server?"},
		{"Dev asks, and dev waits.", "dev", "Developer asks, and Developer waits."},
		{"May dev-2 call run on dev_tools for devs, dev?", "dev", "May dev-2 call run on dev_tools for devs, Developer?"},
		{"May dev-2 call run?", "dev-2", "May Developer 2 call run?"},
		{"Nobody has it.", "", "Nobody has it."},
		{"gone has it.", "gone", "gone has it."},
		{"dev", "dev", "Developer"},
		{"", "dev", ""},
	} {
		if got := names.named(tc.said, tc.handle); got != tc.want {
			t.Errorf("%q with %q named is %q, want %q", tc.said, tc.handle, got, tc.want)
		}
	}
}
