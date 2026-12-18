package gitlet

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A CODE ROW KEEPS A FAULTY PIN AS A STRANGER'S (ADR-0109): the engine reads
// whom a push, a change or an enqueue was made for back off its row, so a pin
// no turn holds (types.WorkingFor.PinFault) is kept as nobody the company
// knows, and a good one as it came. Mutation: keep the record's carrier as it
// came, and the faulty pin reaches the row.
func TestACodeRowKeepsAFaultyPinAsAStrangers(t *testing.T) {
	t.Parallel()
	faulty := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantAdmin}}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantGitlet}}
	at := applyContext{record: MutationRecord{V: RecordVersion}}
	for _, c := range []struct{ carrier, want *types.WorkingFor }{
		{faulty, &types.WorkingFor{Kind: types.WorkingForStranger}},
		{pinned, pinned},
	} {
		if got := keptCarrier(at, c.carrier); !reflect.DeepEqual(got, c.want) {
			t.Errorf("a record carrying %+v keeps %+v, want %+v", c.carrier, got, c.want)
		}
	}
}
