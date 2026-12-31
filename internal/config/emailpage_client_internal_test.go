package config

import (
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE PAGE OF EMAIL COUNTS A TEXT AGAINST THE SETTINGS' OWN LIMIT, and says of a budget with no figure
// what its default lets through, and of a relay without a port which one it is.
//
// Mutation: change one of them in the settings alone.
func TestTheEmailPageKnowsTheLimitsOfTheSettings(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for name, want := range map[string]int{"EMAIL_FOOTER_MAX_RUNES": maxFooter, "EMAIL_NEVER_SEND_MAX_RUNES": maxNeverSend,
		"EMAIL_RELAY_PORT": defaultRelayPort, "EMAIL_RECEIVED_A_DAY": defaultCompanyReceived, "EMAIL_SENT_A_DAY": defaultCompanySent,
		"EMAIL_AGENT_SENT_A_DAY": defaultSeatSent} {
		if got, err := clientsource.Scalar(tree, name); err != nil || got != strconv.Itoa(want) {
			t.Errorf("contract/email.ts has %s as %q (%v), want the settings' %d", name, got, err, want)
		}
	}
}
