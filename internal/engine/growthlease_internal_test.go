package engine

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A GROWTH ACT'S LEASE IS NAMED AT ONE WIDTH WHATEVER ITS ACCOUNT: one an app
// names by an address of ten kibibytes names a lease every backend takes, one
// per account, the same account the same lease.
//
// Mutation: name the lease growthActClass.Resource(resource), and the long
// accounts' leases are refused as past coord.MaxLeaseNameBytes.
func TestAGrowthActsLeaseIsNamedAtOneWidthWhateverItsAccount(t *testing.T) {
	t.Parallel()
	accounts := []string{"sc-domain:" + strings.Repeat("a", 253), "https://www.example.com/" + strings.Repeat("p/", 5<<10),
		"https://www.example.com/"}
	names := map[string]string{}
	for _, account := range accounts {
		name := growthActResource("write/ads/" + account)
		if err := coord.CheckResource(name); err != nil {
			t.Errorf("the lease of an account of %d bytes is refused: %v", len(account), err)
		}
		if other, ok := names[name]; ok {
			t.Errorf("two accounts share the lease %s: %q and %q", name, other, account)
		}
		names[name] = account
	}
	first := growthActResource("write/ads/" + accounts[2])
	if again := growthActResource("write/ads/" + accounts[2]); again != first {
		t.Errorf("one account names two leases, %s and %s", first, again)
	}
}
