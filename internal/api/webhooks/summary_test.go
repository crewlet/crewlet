package webhooks_test

import (
	"net/http"
	"strings"
	"testing"
)

// The summary is the line the activity feed shows, and it is the only part of
// a delivery an operator reads without opening it: what happened, in the module's
// words, and the thing's own title.

func summaryOf(t *testing.T, e *edge) string {
	t.Helper()
	rows := e.rows(t)
	if len(rows) != 1 {
		t.Fatalf("%d rows in the log, want 1", len(rows))
	}
	return rows[0].Summary
}

func TestASummarySaysWhatHappenedAndToWhat(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		trackerComment: "Somebody commented: Fix the login",
		// A webhook body is the one input here with no schema: a provider adds
		// a field, or leaves half of them out. That shortens the line, with no
		// gap and no artefact in it, and never fails the delivery.
		`{"type": "comment", "action": "created"}`:                                            "Somebody commented",
		`{"type": "comment", "action": "created", "issue": "a string where an object was"}`:   "Somebody commented",
		`{"type": "comment", "action": "created", "issue": {"title": null, "number": 7}}`:     "Somebody commented: Issue 7",
		`{"type": "comment", "action": "created", "issue": {"title": " Fix \n the  login "}}`: "Somebody commented: Fix the login",
		`{}`: "None of the events this module reads",
		`{"type": null, "action": ["an", "array"]}`: "None of the events this module reads",
	} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t)
			if got := e.post(t, "/webhooks/tracker", []byte(body), signed([]byte(body))).Code; got != http.StatusOK {
				t.Fatalf("got %d, want 200", got)
			}
			if got := summaryOf(t, e); got != want {
				t.Errorf("the feed says %q, want %q", got, want)
			}
		})
	}
}

// A TITLE IS A STRANGER'S WORDS, so a paragraph of them is cut to a line, and at a
// character rather than inside one.
func TestALongTitleIsCutToALine(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	body := []byte(`{"type": "comment", "action": "created", "issue": {"title": "x` + strings.Repeat("é", 400) + `"}}`)
	if got := e.post(t, "/webhooks/tracker", body, signed(body)).Code; got != http.StatusOK {
		t.Fatalf("got %d", got)
	}
	// Read off the LIVE envelope rather than the stored row: whether a
	// database preserves an invalid byte sequence in a TEXT column is its
	// business, and asserting through it would test that instead of this.
	e.stream.mu.Lock()
	summary := e.stream.seen[0].Summary
	e.stream.mu.Unlock()

	if want := "Somebody commented: x" + strings.Repeat("é", 118) + "…"; summary != want {
		t.Errorf("a long title reads %q, want %q", summary, want)
	}
}
