package webhooks_test

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// The summary is the line the activity feed shows, and it is the only part of
// a delivery an operator reads without opening it. What these assert is not
// the exact wording — it is that the fields a reader scans for survive: who did
// it, what they did, and where.

func summaryOf(t *testing.T, e *edge) string {
	t.Helper()
	rows := e.rows(t)
	if len(rows) != 1 {
		t.Fatalf("%d rows in the log, want 1", len(rows))
	}
	return rows[0].Summary
}

func TestSummariesNameWhoWhatAndWhere(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		path    string
		body    string
		headers func(body []byte) map[string]string
		want    []string
	}{
		{
			name: "a Jira issue",
			path: "/webhooks/jira",
			body: `{"webhookEvent":"jira:issue_created","user":{"displayName":"Sam"},
			        "issue":{"key":"OPS-4","fields":{"summary":"Disk full"}}}`,
			headers: func(b []byte) map[string]string { return atlassianDelivery(b, "jira-secret") },
			want:    []string{"Jira", "Sam", "issue created", "OPS-4", "Disk full"},
		},
		{
			name: "a Confluence page",
			path: "/webhooks/confluence",
			body: `{"event":"page_updated","user":{"displayName":"Ada"},
			        "page":{"title":"Runbook","space":{"key":"OPS"}}}`,
			headers: func(b []byte) map[string]string { return atlassianDelivery(b, "conf-secret") },
			want:    []string{"Confluence", "Ada", "page updated", "[OPS]", "Runbook"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t)
			body := []byte(tc.body)
			if got := e.post(t, tc.path, body, tc.headers(body)).Code; got != http.StatusOK {
				t.Fatalf("got %d", got)
			}
			summary := summaryOf(t, e)
			for _, want := range tc.want {
				if !strings.Contains(summary, want) {
					t.Errorf("summary %q does not mention %q", summary, want)
				}
			}
		})
	}
}

func TestASlackMessagePreviewsItsText(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	body := []byte(`{"type":"event_callback","event_id":"E2",
	  "event":{"type":"message","user":"U1","text":"the build is broken","channel":"C9"}}`)
	if got := e.post(t, "/webhooks/slack/ceo", body, slackDelivery(body, "slack-secret", pinned)).Code; got != http.StatusOK {
		t.Fatalf("got %d", got)
	}
	summary := summaryOf(t, e)
	for _, want := range []string{"Slack → ceo", "U1", "the build is broken", "#C9"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q does not mention %q", summary, want)
		}
	}
}

func TestALongTitleIsQuotedWholeOnOneLine(t *testing.T) {
	t.Parallel()
	// WHOLE: the feed row elides a long line and shows all of it on hover,
	// so a cut to sixty characters only ever shortened the hover text. And
	// on ONE line, because a title's own newlines would break the row.
	e := newEdge(t)
	title := "x" + strings.Repeat("é", 100) + " the end"
	body := []byte(`{"webhookEvent":"jira:issue_created","issue":{"key":"OPS-1",
	  "fields":{"summary":"` + title + `\nsecond line"}}}`)
	if got := e.post(t, "/webhooks/jira", body, atlassianDelivery(body, "jira-secret")).Code; got != http.StatusOK {
		t.Fatalf("got %d", got)
	}
	// Read off the LIVE envelope rather than the stored row: whether a
	// database preserves an invalid byte sequence in a TEXT column is its
	// business, and asserting through it would test that instead of this.
	e.stream.mu.Lock()
	summary := e.stream.seen[0].Summary
	e.stream.mu.Unlock()

	if !strings.Contains(summary, `"`+title+` second line"`) {
		t.Errorf("a long title was not quoted whole on one line: %q", summary)
	}
	if !utf8.ValidString(summary) {
		t.Errorf("the summary broke a character: %q", summary)
	}
}

func TestASummaryOfAnUnfamiliarPayloadIsShortNotBroken(t *testing.T) {
	t.Parallel()
	// A webhook body is the one input here with no schema: a provider adds
	// a field, a self-hosted fork renames one. That must shorten the line,
	// never fail the delivery.
	e := newEdge(t)
	for _, body := range []string{
		`{}`,
		`{"webhookEvent":null,"user":"a string where an object was"}`,
		`{"issue":{"key":12},"user":[]}`,
		`{"issue":{"key":"OPS-1","fields":{"summary":3.5}}}`,
	} {
		raw := []byte(body)
		res := e.post(t, "/webhooks/jira", raw, jiraDelivery(raw, "jira-secret"))
		if res.Code != http.StatusOK {
			t.Errorf("body %s got %d, want 200", body, res.Code)
		}
	}
	rows := e.rows(t)
	for _, row := range rows {
		if row.Summary == "" {
			t.Errorf("row %s has no summary at all", row.ID)
		}
		if strings.Contains(row.Summary, "%!") || strings.Contains(row.Summary, "<nil>") {
			t.Errorf("summary leaked a formatting artefact: %q", row.Summary)
		}
	}
}

func TestASummaryHasNoGapsWhereAFieldWasAbsent(t *testing.T) {
	t.Parallel()
	// A webhook body routinely omits half of what a summary would like.
	// Joining blindly produces "Jira  issue created OPS-4" with a doubled
	// space, or a line that starts or ends with one — the reader sees it
	// on every row.
	e := newEdge(t)
	// Nobody did it and it has no title: two of the five parts absent.
	body := []byte(`{"webhookEvent":"jira:issue_created","issue":{"key":"OPS-3"}}`)
	if got := e.post(t, "/webhooks/jira", body, jiraDelivery(body, "jira-secret")).Code; got != http.StatusOK {
		t.Fatalf("got %d", got)
	}
	summary := summaryOf(t, e)
	if strings.Contains(summary, "  ") {
		t.Errorf("summary %q has a gap where an absent field was", summary)
	}
	if summary != strings.TrimSpace(summary) {
		t.Errorf("summary %q is padded at one end", summary)
	}
}
