package types

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
)

// WHOM A TURN OR A WRITE ACTS AS IS READ CARRIER FIRST, then the requester
// seat, then the credential; a carrier naming the seat itself is its own work,
// and one naming nobody, a stranger or a kind this build does not know is a
// stranger, never the seat that wrote it. So is an outsider's that names no email
// thread, who would otherwise hold all that the agent holds.
//
// Mutation: read the requester before the carrier, fall back to the writing seat
// for a carrier that names nobody, or take an outsider's login as it stands, and a
// case goes red.
func TestWhomATurnActsAsIsReadCarrierFirst(t *testing.T) {
	t.Parallel()
	apps := []iam.Grant{iam.GrantWorklet}
	thread := uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77")
	outsider := func(login string) *WorkingFor { return &WorkingFor{Kind: WorkingForOutsider, Login: login} }
	for _, tc := range []struct {
		name             string
		requester, login string
		carrier          *WorkingFor
		want             ActsAs
	}{
		{"a seat's carrier over the seat", "ops", "", &WorkingFor{Kind: WorkingForSeat, Seat: " lena "},
			ActsAs{Kind: ActsAsSeat, Seat: "lena"}},
		{"a credential's carrier", "ops", "", &WorkingFor{Kind: WorkingForCredential, Login: "token:ci",
			Apps: apps}, ActsAs{Kind: ActsAsCredential, Login: "token:ci", Apps: apps}},
		{"the seat itself, carried back", "ops", "", &WorkingFor{Kind: WorkingForSeat, Seat: "swe"},
			ActsAs{Kind: ActsAsNobody}},
		{"a carrier naming no seat", "ops", "", &WorkingFor{Kind: WorkingForSeat}, ActsAs{Kind: ActsAsStranger}},
		{"a credential carrier with no login", "ops", "", &WorkingFor{Kind: WorkingForCredential, Apps: apps},
			ActsAs{Kind: ActsAsStranger}},
		{"a stranger's carrier", "ops", "", &WorkingFor{Kind: WorkingForStranger}, ActsAs{Kind: ActsAsStranger}},
		{"a kind this build lacks", "ops", "", &WorkingFor{Kind: "guild", Seat: "lena"},
			ActsAs{Kind: ActsAsStranger}},
		{"an outsider who wrote an email", "ops", "", OutsiderOf(thread),
			ActsAs{Kind: ActsAsOutsider, Login: "email:" + thread.String()}},
		{"an outsider's carrier with no login", "ops", "", outsider(""), ActsAs{Kind: ActsAsStranger}},
		{"an outsider named by an address", "ops", "", outsider("email:bob@example.com"),
			ActsAs{Kind: ActsAsStranger}},
		{"an outsider named by no thread", "ops", "", OutsiderOf(uuid.Nil), ActsAs{Kind: ActsAsStranger}},
		{"an outsider's thread of another source", "ops", "", outsider("chat:" + thread.String()),
			ActsAs{Kind: ActsAsStranger}},
		{"an outsider's thread spelled otherwise", "ops", "", outsider("email:" + strings.ToUpper(thread.String())),
			ActsAs{Kind: ActsAsStranger}},
		{"a seat, with the login it carried", "ops", "token:ci", nil,
			ActsAs{Kind: ActsAsSeat, Seat: "ops", Login: "token:ci"}},
		{"a credential acting as no seat", "", " token:ci ", nil,
			ActsAs{Kind: ActsAsCredential, Login: "token:ci", Apps: apps}},
		{"the seat's own work", "swe", "", nil, ActsAs{Kind: ActsAsNobody}},
		{"nobody", "", "", nil, ActsAs{Kind: ActsAsNobody}},
	} {
		if got := ActingAs("swe", tc.requester, tc.login, apps, tc.carrier); !got.Same(tc.want) {
			t.Errorf("%s: acts as %+v, want %+v", tc.name, got, tc.want)
		}
	}
	for _, k := range []ActsAsKind{ActsAsSeat, ActsAsCredential, ActsAsOutsider, ActsAsNobody, ActsAsStranger} {
		if !k.Valid() {
			t.Errorf("kind %q is not valid", k)
		}
	}
	if ActsAsKind("guild").Valid() {
		t.Error("a kind outside the set is valid")
	}
}
