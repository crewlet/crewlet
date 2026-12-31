package api_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/engine"
)

// THE PAGE OF EMAIL READS EXACTLY WHAT THE ENGINE SAYS OF IT: each interface member for member, both
// ways, each part that a budget has, and the longest reason that a stop can have. A field the page doesn't
// know is one that nobody sees there, and one that the engine leaves out at times must not be declared as
// always there.
//
// Mutations, each red: rename a field or a part on one side alone; declare a field that can be missing as
// always there.
func TestTheDashboardReadsExactlyHowEmailStands(t *testing.T) {
	t.Parallel()
	heldBothWays(t, "EmailStatusAnswer", reflect.TypeFor[queries.EmailStatus](), 12)
	heldBothWays(t, "EmailOff", reflect.TypeFor[engine.EmailOff](), 3)
	heldBothWays(t, "EmailStop", reflect.TypeFor[queries.EmailStop](), 6)
	heldBothWays(t, "EmailEntry", reflect.TypeFor[engine.EmailEntry](), 8)
	heldBothWays(t, "EmailSystem", reflect.TypeFor[engine.EmailSystem](), 4)
	heldBothWays(t, "EmailWayIn", reflect.TypeFor[engine.EmailWayIn](), 4)
	heldBothWays(t, "EmailRoom", reflect.TypeFor[engine.EmailRoom](), 7)
	heldBothWays(t, "EmailShare", reflect.TypeFor[engine.EmailShare](), 9)
	sameUnion(t, "EmailShareOf", namesOf(book.Parts()))
	heldBothWays(t, "EmailBudget", reflect.TypeFor[engine.EmailBudget](), 14)
	heldBothWays(t, "EmailNode", reflect.TypeFor[queries.EmailNode](), 10)
	heldBothWays(t, "EmailTest", reflect.TypeFor[coord.MailTest](), 4)

	if got, err := clientsource.Scalar(clientsource.Tree(t), "EMAIL_STOP_REASON_MAX_RUNES"); err != nil ||
		got != strconv.Itoa(coord.MaxEmailStopReasonRunes) {
		t.Errorf("the page lets a stop's reason have %q characters (%v), want %d", got, err, coord.MaxEmailStopReasonRunes)
	}
}

// AN AGENT'S PAGE READS EXACTLY WHAT THE ENGINE SAYS OF ITS EMAILS, and of an erase of them, and has
// words for every state, every kind and everybody who can write: a state it has no word for is an
// email that nobody can tell from another.
//
// Mutations, each red: rename a field on one side alone; take a state away from the dashboard's.
func TestTheDashboardReadsExactlyWhatEmailsAre(t *testing.T) {
	t.Parallel()
	heldBothWays(t, "EmailsAnswer", reflect.TypeFor[queries.EmailsAnswer](), 3)
	heldBothWays(t, "EmailRow", reflect.TypeFor[queries.EmailRow](), 20)
	heldBothWays(t, "EmailParty", reflect.TypeFor[queries.EmailParty](), 6)
	heldBothWays(t, "EmailMessageAnswer", reflect.TypeFor[queries.EmailAnswer](), 7)
	heldBothWays(t, "EmailEraseCheck", reflect.TypeFor[emailapi.EraseCheck](), 6)
	heldBothWays(t, "EmailEraseAnswer", reflect.TypeFor[emailapi.EraseAnswer](), 3)

	sameUnion(t, "EmailWho", namesOf(email.Whos))
	sameUnion(t, "EmailKind", namesOf(email.Kinds))
	sameUnion(t, "EmailRowState", namesOf(email.States))
	sameUnion(t, "EmailEncryption", namesOf(email.Encryptions))
}

// sameUnion holds a union of the dashboard's to the engine's closed set of the same.
func sameUnion(t *testing.T, union string, engine []string) {
	t.Helper()
	client, err := clientsource.Union(clientsource.Tree(t), union)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(client)
	if len(engine) == 0 || !slices.Equal(engine, client) {
		t.Errorf("the dashboard's %s is %v and the engine's %v", union, client, engine)
	}
}

// namesOf is every one of a closed set of the engine's, in order.
func namesOf[T ~string](set []T) []string {
	return slices.Sorted(slices.Values(backendNames(set)))
}
