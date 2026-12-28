package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailready"
)

// THE PAGE OF EMAIL DRAWS EVERY TEST AND STATE. The dashboard's words for a mail server's tests are
// typed over the names it lists, so one that the engine begins to ask fails here until it is listed, and
// the dashboard's type check until it has words. The states of a door, what a test can answer and what a
// budget says to one more email are held the same way. The reasons and the entries that it tells apart
// from the others are the engine's.
//
// Mutations, each red: add a test or a state of a door to the engine alone or to the page alone, change
// the order, or rename a reason or a kind of entry on one side.
func TestTheEmailPageDrawsEveryTestAndState(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	var tests []string
	for _, one := range (&Engine{}).emailTests() {
		tests = append(tests, one.name)
	}
	for name, want := range map[string][]string{"EmailTestName": tests, "EmailDoor": texts(coord.MailStates),
		"EmailAnswer": texts(coord.MailAnswers), "EmailMay": texts(email.Mays)} {
		if got, err := clientsource.Union(tree, name); err != nil || !slices.Equal(got, want) {
			t.Errorf("contract/email.ts has %s as %q (%v), want the engine's %q", name, got, err, want)
		}
	}
	for name, want := range map[string]string{"EMAIL_ADDRESS_TEST": emailAddressTest, "EMAIL_OFF_SWITCH": string(EmailOffSwitch),
		"EMAIL_OFF_STOPPED": string(EmailOffStopped), "EMAIL_ADVICE_ENTRY": mailready.TestCAA, "EMAIL_REVERSE_ENTRY": mailready.TestReverse} {
		if got, err := clientsource.Scalar(tree, name); err != nil || got != want {
			t.Errorf("contract/email.ts has %s as %q (%v), want the engine's %q", name, got, err, want)
		}
	}
}

// texts is a closed set's values as plain strings.
func texts[S ~string](set []S) (out []string) {
	for _, one := range set {
		out = append(out, string(one))
	}
	return out
}
