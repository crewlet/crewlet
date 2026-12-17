package browserapi_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// clientList reads one of the dashboard's lists, sorted.
func clientList(t *testing.T, name string) []string {
	t.Helper()
	body, err := clientsource.Literal(clientsource.Tree(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(slices.Values(clientsource.Strings(body)))
}

// clientScalar reads one of the dashboard's single values as written.
func clientScalar(t *testing.T, name string) string {
	t.Helper()
	raw, err := clientsource.Scalar(clientsource.Tree(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// clientNumber reads one of the dashboard's whole numbers.
func clientNumber(t *testing.T, name string) int64 {
	t.Helper()
	raw := clientScalar(t, name)
	n, err := strconv.ParseInt(strings.ReplaceAll(raw, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("contract/browser.ts's %s = %q is not a whole number: %v", name, raw, err)
	}
	return n
}

// sortedStrings is a list of the engine's values as strings, sorted.
func sortedStrings[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, string(v))
	}
	return slices.Sorted(slices.Values(out))
}

// THE DASHBOARD READS EVERY RECORD AND END THE STREAM WRITES, both ways: a
// kind it does not name is skipped by its length and an end it does not name
// is read as a body that closed, so a copy short of the engine's drops what
// the stream says, and one naming more reads a record nothing writes.
//
// Mutation: add a kind `pause` to contract/browser.ts's BROWSER_STREAM_KINDS,
// or drop `superseded` from BROWSER_STREAM_ENDS, and this names it.
func TestTheDashboardReadsEveryRecordAndEndTheStreamWrites(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine []string
	}{
		{"BROWSER_STREAM_KINDS", sortedStrings(browserapi.StreamKinds())},
		{"BROWSER_STREAM_ENDS", sortedStrings(browserapi.StreamEnds())},
	} {
		if client := clientList(t, c.name); !slices.Equal(client, c.engine) {
			t.Errorf("the dashboard's %s are %v and the stream writes %v: change contract/browser.ts to the "+
				"engine's set", c.name, client, c.engine)
		}
	}
}

// THE DASHBOARD READS THE STREAM AT THE ENGINE'S BOUNDS: it asks for and
// takes only the stream's type, refuses a hello of a later version, and fails
// a head past the bound as soon as its length is read, so a copy that drifted
// refuses every stream this build writes, or reads one it cannot.
//
// Mutation: put 81_920 in contract/browser.ts's BROWSER_STREAM_HEAD_MAX_BYTES,
// 2 in BROWSER_STREAM_VERSION, or `; charset=binary` after
// BROWSER_STREAM_TYPE, and this names it.
func TestTheDashboardReadsTheStreamAtTheEnginesBounds(t *testing.T) {
	t.Parallel()
	if client := clientScalar(t, "BROWSER_STREAM_TYPE"); client != browserapi.StreamType {
		t.Errorf("contract/browser.ts's BROWSER_STREAM_TYPE is %q and the stream's type %q: change it to the "+
			"engine's", client, browserapi.StreamType)
	}
	for _, c := range []struct {
		name   string
		engine int64
	}{
		{"BROWSER_STREAM_VERSION", browserapi.StreamVersion},
		{"BROWSER_STREAM_HEAD_MAX_BYTES", browserapi.MaxStreamHeadBytes},
	} {
		if client := clientNumber(t, c.name); client != c.engine {
			t.Errorf("contract/browser.ts's %s is %d and the stream's %d: change it to the engine's", c.name,
				client, c.engine)
		}
	}
}

// THE DASHBOARD COUNTS A STALL FROM THE ENGINE'S KEEPALIVE: a stream silent
// for two keepalives is cut and opened again, so a copy below the engine's
// would cut a quiet stream that is well, and one above would wait on one a
// proxy dropped.
//
// Mutation: put 20 in contract/browser.ts's BROWSER_STREAM_KEEPALIVE_SECONDS,
// and this names it.
func TestTheDashboardCountsAStallFromTheEnginesKeepalive(t *testing.T) {
	t.Parallel()
	client := time.Duration(clientNumber(t, "BROWSER_STREAM_KEEPALIVE_SECONDS")) * time.Second
	if client != browserapi.Keepalive {
		t.Errorf("contract/browser.ts's BROWSER_STREAM_KEEPALIVE_SECONDS is %v and the stream's keepalive %v: "+
			"change it to the engine's", client, browserapi.Keepalive)
	}
}

// THE DASHBOARD KNOWS WHAT BECAME OF A HAND-BACK'S NOTE, both ways: a
// person is told whether the note they handed a browser back with reached the
// agent from the hand-back's 200, and a value the dashboard does not know is
// said as a fate nobody can tell, so a copy short of the engine's hides a
// note's fate the engine knows, and one naming more words a fate nothing says.
//
// Mutation: drop `undelivered` from contract/browser.ts's
// BROWSER_NOTE_DELIVERIES, or add a delivery to browserapi.NoteDeliveries,
// and this names it.
func TestTheDashboardKnowsWhatBecameOfAHandBacksNote(t *testing.T) {
	t.Parallel()
	client, engine := clientList(t, "BROWSER_NOTE_DELIVERIES"), sortedStrings(browserapi.NoteDeliveries())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows a note %v and a hand-back says %v: change contract/browser.ts's "+
			"BROWSER_NOTE_DELIVERIES to the engine's set", client, engine)
	}
}
