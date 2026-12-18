package chatlet

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A MESSAGE KEEPS A FAULTY PIN AS A STRANGER'S (ADR-0109): a turn reads whom
// its waiting messages were written for off the document, so a pin no turn
// holds (types.WorkingFor.PinFault) is kept as nobody the company knows, and a
// good one as it came. Mutation: keep the record's carrier as it came, and the
// faulty pin reaches the message.
func TestAMessageKeepsAFaultyPinAsAStrangers(t *testing.T) {
	t.Parallel()
	faulty := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantAdmin}}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantChatlet}}
	for _, c := range []struct{ carrier, want *types.WorkingFor }{
		{faulty, &types.WorkingFor{Kind: types.WorkingForStranger}},
		{pinned, pinned},
	} {
		if got := workingForOf(MutationRecord{V: RecordVersion, WorkingFor: c.carrier}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("a record carrying %+v keeps %+v, want %+v", c.carrier, got, c.want)
		}
	}
}
