package api

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A NODE TELLS PEOPLE WHERE ITS DASHBOARD HAS AN HTTPS ADDRESS, over its
// engine's own devices, people and records, and tells nobody anywhere else: a
// browser takes no push message for a page of another kind.
//
// Mutation: hand the duty over whatever the address, or over none.
func TestANodeTellsPeopleWhereItsDashboardIsHTTPS(t *testing.T) {
	t.Parallel()
	e, boot := bootNode(t, "", func(b *config.Bootstrap) { b.API.ExternalURL = "https://crewlet.example.com" })
	push := pushOf(boot, e)
	if push == nil {
		t.Fatal("a node with an https address tells nobody")
	}
	if push.Devices != e.PushDevices() || push.People != e.PeopleUsing() || push.Records == nil || push.Claim == nil ||
		push.External != "https://crewlet.example.com" {
		t.Errorf("the duty is handed %+v", push)
	}
	e, boot = bootNode(t, "", func(b *config.Bootstrap) { b.API.ExternalURL = "http://127.0.0.1:8080" })
	if push := pushOf(boot, e); push != nil {
		t.Errorf("a node with no https address tells people: %+v", push)
	}
}
