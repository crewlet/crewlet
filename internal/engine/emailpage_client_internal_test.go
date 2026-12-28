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
// the dashboard's type check until it has words. The states of a door and what a test can answer are
// held the same way, and so is which tests hold back sending: the page says from them whether what
// agents write waits. The reasons and the entries that it tells apart from the others are the engine's.
//
// Mutations, each red: add a test to the engine alone or to the page alone, change the order, have
// another test hold back sending, or rename a reason or a kind of entry on one side.
func TestTheEmailPageDrawsEveryTestAndState(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	var tests, sending []string
	for _, one := range (&Engine{}).emailTests() {
		tests = append(tests, one.name)
		if one.sends {
			sending = append(sending, one.name)
		}
	}
	for name, want := range map[string][]string{"EmailTestName": tests, "EmailDoor": texts(coord.MailStates),
		"EmailAnswer": texts(coord.MailAnswers), "EmailMay": texts(email.Mays)} {
		if got, err := clientsource.Union(tree, name); err != nil || !slices.Equal(got, want) {
			t.Errorf("contract/email.ts has %s as %q (%v), want the engine's %q", name, got, err, want)
		}
	}
	held, err := clientsource.Literal(tree, "EMAIL_SENDING_TESTS")
	if err != nil {
		t.Fatal(err)
	}
	if got := clientsource.Strings(held); len(sending) == 0 || !slices.Equal(got, sending) {
		t.Errorf("contract/email.ts says that %q hold back sending, want the engine's %q", got, sending)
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
