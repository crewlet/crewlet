package worklet

import (
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A HISTORY ROW KEEPS A FAULTY PIN AS A STRANGER'S (ADR-0109): the pickup reads
// whom an item works for off the row, so a pin no turn holds
// (types.WorkingFor.PinFault) is kept as nobody the company knows, and a good
// one as it came. Mutation: keep the record's carrier as it came, and the
// faulty pin reaches the row.
func TestAHistoryRowKeepsAFaultyPinAsAStrangers(t *testing.T) {
	t.Parallel()
	faulty := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantAdmin}}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantWorklet}}
	for _, c := range []struct {
		carrier *types.WorkingFor
		want    string
	}{
		{faulty, `{"kind":"stranger"}`},
		{pinned, `{"kind":"seat","seat":"ada","grants":["worklet"]}`},
	} {
		if got := workingForColumn(MutationRecord{V: RecordVersion, WorkingFor: c.carrier}); got != c.want {
			t.Errorf("a record carrying %+v keeps %v, want %s", c.carrier, got, c.want)
		}
	}
}
