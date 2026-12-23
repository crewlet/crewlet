package personpush

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD OFFERS EVERY GROUP, IN THE ENGINE'S ORDER: one it lacks is told
// to nobody, and one the engine dropped is refused with everything stated beside
// it, which turns nothing on.
//
// Mutation: drop a group from `contract/push.ts`, or add one.
func TestTheDashboardOffersEveryGroup(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "PUSH_GROUPS")
	if err != nil {
		t.Fatal(err)
	}
	var engine []string
	for _, group := range Groups() {
		engine = append(engine, string(group))
	}
	if offered := clientsource.Strings(body); !slices.Equal(offered, engine) {
		t.Errorf("the dashboard offers %v and the engine tells %v", offered, engine)
	}
}
