package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE'S SNAPSHOT IS PUT BACK ON A SECOND CALL, the first having said what every log does then; and the answer says
// that nothing is re-anchored yet and how it is, or whoever ran it takes the node for whole while it answers nothing.
func TestAdoptSnapshotSaysWhatItDoesAndWhatIsStillToDo(t *testing.T) {
	t.Parallel()
	own := engine.OwnSnapshot{Read: statelog.HeldRecord{StreamCreatedAt: time.Unix(1700000000, 0), Seq: 41}, Decide: []string{"CREWLET_IDENTITY_LOG", "CREWLET_TRACKER_LOG"},
		Again: []engine.ReadAgain{{Stream: "CREWLET_PAGES_LOG", After: 7, To: 9}}}
	confirmed := ""
	mux := http.NewServeMux()
	answers := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			confirmed = r.URL.Query().Get("stream") + " " + r.URL.Query().Get("confirm")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"created_at": "2031-04-02T03:00:00Z", "own_snapshot": own})
	}
	mux.HandleFunc("GET /worklet/retention/adopt-snapshot", answers)
	mux.HandleFunc("POST /worklet/retention/adopt-snapshot", answers)
	node := httptest.NewServer(mux)
	t.Cleanup(node.Close)
	base := bootstrapForURL(t, node.URL)

	says := func(stdout string, want ...string) {
		t.Helper()
		for _, one := range want {
			if !strings.Contains(stdout, one) {
				t.Errorf("it never says %q:\n%s", one, stdout)
			}
		}
	}
	stdout, _, err := cli(t, "retention", "adopt-snapshot", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil || confirmed != "" {
		t.Fatalf("with no confirmation it answers %v and put %q back", err, confirmed)
	}
	says(stdout, "record 41", "CREWLET_PAGES_LOG goes back to record 7 and is read again up to 9",
		`"CREWLET_IDENTITY_LOG" and "CREWLET_TRACKER_LOG"`, "adopt-snapshot -stream CREWLET_TRACKER_LOG -confirm 2031-04-02T03:00:00Z")

	stdout, _, err = cli(t, "retention", "adopt-snapshot", base, "-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
	if err != nil || confirmed != "CREWLET_TRACKER_LOG 2031-04-02T03:00:00Z" {
		t.Fatalf("confirmed, it answers %v and put %q back", err, confirmed)
	}
	says(stdout, "NOTHING IS RE-ANCHORED YET", "retention reanchor -stream CREWLET_IDENTITY_LOG\n",
		"retention reanchor -stream CREWLET_TRACKER_LOG\n")
	if _, _, err = cli(t, "retention", "adopt-snapshot", base); err == nil {
		t.Fatal("it takes no name for a log")
	}
}

// A NODE OF AN OLDER BUILD ANSWERS THAT IT HAS NO SUCH ROUTE, which says nothing to whoever ran the command.
func TestAdoptSnapshotOnANodeThatDoesNotKnowItSaysSo(t *testing.T) {
	t.Parallel()
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNoRoute)
	}))
	t.Cleanup(node.Close)
	base := bootstrapForURL(t, node.URL)
	for _, more := range [][]string{nil, {"-confirm", "2031-04-02T03:00:00Z"}} {
		_, _, err := cli(t, append([]string{"retention", "adopt-snapshot", base, "-stream", "CREWLET_TRACKER_LOG"}, more...)...)
		if err == nil || !strings.Contains(err.Error(), "older build") || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("with %q it answers %v", more, err)
		}
	}
}

// A REANCHOR NAMES THE NODE'S OWN SNAPSHOT FIRST where that holds more than would be left, or why it can't be put back:
// run first, the reanchor gives out again the numbers of what the snapshot holds.
func TestAReanchorNamesTheSnapshotThatHoldsMore(t *testing.T) {
	t.Parallel()
	node := newFakeCapacityNode(t)
	node.reanchorCase, node.reanchorCursor = string(statelog.ReanchorLost), 40
	base := bootstrapForURL(t, node.server.URL)
	const way = "crewlet retention adopt-snapshot -stream CREWLET_TRACKER_LOG"
	for name, c := range map[string]struct {
		own        *engine.OwnSnapshot
		says, omit string
	}{
		"none":             {omit: "own snapshot"},
		"it can be":        {own: &engine.OwnSnapshot{Read: statelog.HeldRecord{Seq: 41}}, says: way},
		"another log lost": {own: &engine.OwnSnapshot{Refused: "CREWLET_PAGES_LOG begins at 9"}, says: "CREWLET_PAGES_LOG begins at 9.", omit: way},
	} {
		node.reanchorSnapshot = c.own
		stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
		if err == nil || !strings.Contains(stdout, "reanchor -stream CREWLET_TRACKER_LOG") || !strings.Contains(stdout, c.says) ||
			c.omit != "" && strings.Contains(stdout, c.omit) {
			t.Errorf("%s: it answers %v and says:\n%s", name, err, stdout)
		}
	}
}
