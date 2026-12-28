package api_test

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
)

// THE PAGE OF EMAIL READS EXACTLY WHAT THE ENGINE SAYS OF IT: each interface member for member, both
// ways, and the longest reason that a stop can have. A field the page doesn't know is one that nobody
// sees there, and one that the engine leaves out at times must not be declared as always there.
//
// Mutations, each red: rename a field on one side alone; declare one that can be missing as always there.
func TestTheDashboardReadsExactlyHowEmailStands(t *testing.T) {
	t.Parallel()
	heldBothWays(t, "EmailStatusAnswer", reflect.TypeFor[queries.EmailStatus](), 11)
	heldBothWays(t, "EmailOff", reflect.TypeFor[engine.EmailOff](), 3)
	heldBothWays(t, "EmailStop", reflect.TypeFor[queries.EmailStop](), 6)
	heldBothWays(t, "EmailEntry", reflect.TypeFor[engine.EmailEntry](), 7)
	heldBothWays(t, "EmailSystem", reflect.TypeFor[engine.EmailSystem](), 4)
	heldBothWays(t, "EmailWayIn", reflect.TypeFor[engine.EmailWayIn](), 4)
	heldBothWays(t, "EmailRoom", reflect.TypeFor[engine.EmailRoom](), 7)
	heldBothWays(t, "EmailBudget", reflect.TypeFor[engine.EmailBudget](), 13)
	heldBothWays(t, "EmailNode", reflect.TypeFor[queries.EmailNode](), 10)
	heldBothWays(t, "EmailTest", reflect.TypeFor[coord.MailTest](), 4)

	if got, err := clientsource.Scalar(clientsource.Tree(t), "EMAIL_STOP_REASON_MAX_RUNES"); err != nil ||
		got != strconv.Itoa(coord.MaxEmailStopReasonRunes) {
		t.Errorf("the page lets a stop's reason have %q characters (%v), want %d", got, err, coord.MaxEmailStopReasonRunes)
	}
}
