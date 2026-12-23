package worklet_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

func (r *roundTrip) companyFeed(q worklet.FeedQuery) worklet.FeedPage {
	r.t.Helper()
	if q.Level == "" {
		q.Level = statelog.ReadStale
	}
	if q.Limit == 0 {
		q.Limit = worklet.MaxFeedPage
	}
	page, err := r.reader.CompanyFeed(r.t.Context(), q)
	if err != nil {
		r.t.Fatalf("CompanyFeed: %v", err)
	}
	return page
}

func feedKinds(page worklet.FeedPage) []string {
	out := make([]string, 0, len(page.Rows))
	for _, row := range page.Rows {
		out = append(out, string(row.Kind)+":"+row.Task)
	}
	return out
}

// ONE ROW PER COMMIT, UNDER ONE KIND, NEWEST FIRST. A title edit is not
// carried; a create that is also a delivery is filed as the create, and
// asking for completions alone finds it.
func TestTheFeedFilesEachCommitUnderOneKindNewestFirst(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	clock := &flowClock{r: r}
	base := time.Date(2031, 4, 14, 9, 0, 0, 0, time.UTC)
	assign(t, r, "a", "ana")
	clock.at(base)
	handed := "bo"
	if _, err := r.writer.UpdateTask(t.Context(), "op-hand", "a", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Assignee: &handed}, worklet.ChangeAssignee, nil); err != nil {
		t.Fatalf("hand a on: %v", err)
	}
	clock.at(base.Add(time.Hour))
	title := "renamed"
	if _, err := r.writer.UpdateTask(t.Context(), "op-title", "a", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err != nil {
		t.Fatalf("rename a: %v", err)
	}
	clock.at(base.Add(2 * time.Hour))
	r.setStatus("a", worklet.StatusDone)
	clock.at(base.Add(3 * time.Hour))
	done := newTask("d")
	done.Status = worklet.StatusDone
	if _, err := r.writer.CreateTask(t.Context(), "op-d", done, nil); err != nil {
		t.Fatalf("file d done: %v", err)
	}
	clock.at(base.Add(4 * time.Hour))

	got := fmt.Sprint(feedKinds(r.companyFeed(worklet.FeedQuery{})))
	want := fmt.Sprint([]string{"created:d", "completed:a", "handoff:a", "created:a"})
	if got != want {
		t.Errorf("the feed is %s, want %s", got, want)
	}
	got = fmt.Sprint(feedKinds(r.companyFeed(worklet.FeedQuery{
		Kinds: []worklet.FeedKind{worklet.FeedCompleted}})))
	if want = fmt.Sprint([]string{"completed:d", "completed:a"}); got != want {
		t.Errorf("completions alone are %s, want %s — a create that delivered "+
			"is still a completion to a reader asking only for those", got, want)
	}
	page := r.companyFeed(worklet.FeedQuery{Kinds: []worklet.FeedKind{worklet.FeedHandoff}})
	if len(page.Rows) != 1 {
		t.Fatalf("hand-offs are %v, want one", feedKinds(page))
	}
	if row := page.Rows[0]; row.From != "ana" || row.To != "bo" ||
		row.Reassignments == nil || row.ReassignmentBudget != worklet.ReassignmentBudget {
		t.Errorf("the hand-off is %+v, want ana to bo with its counter and budget", row)
	}
}

// A SCROLL NEITHER REPEATS NOR SKIPS, including across rows at one instant.
func TestTheFeedCursorContinuesWithoutRepeatOrGap(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	clock := &flowClock{r: r}
	base := time.Date(2031, 4, 14, 9, 0, 0, 0, time.UTC)
	for i := range 7 {
		r.file(fmt.Sprintf("t%d", i))
		// Two rows per instant, so the position has to break the tie.
		clock.at(base.Add(time.Duration(i/2) * time.Minute))
	}
	seen := map[string]bool{}
	var before *worklet.FeedCursor
	pages := 0
	for {
		page := r.companyFeed(worklet.FeedQuery{Limit: 3, Before: before})
		pages++
		for _, row := range page.Rows {
			if seen[row.Task] {
				t.Errorf("page %d repeats %s", pages, row.Task)
			}
			seen[row.Task] = true
		}
		if !page.More {
			break
		}
		cursor, err := worklet.ParseFeedCursor(page.Rows[len(page.Rows)-1].Cursor)
		if err != nil {
			t.Fatalf("the cursor does not parse: %v", err)
		}
		before = &cursor
		if pages > 5 {
			t.Fatal("the scroll does not end")
		}
	}
	if len(seen) != 7 || pages != 3 {
		t.Errorf("three pages of three saw %d tasks in %d pages, want 7 in 3", len(seen), pages)
	}
}

// A CURSOR PAST THE LARGEST POSITION A LOG HAS (2^63-1) IS NONE, and the one at
// it is read back as written. Mutation: parse it at 64 bits.
func TestAFeedCursorPastTheLargestPositionIsRefused(t *testing.T) {
	t.Parallel()
	if at, err := worklet.ParseFeedCursor("1:9223372036854775808"); !errors.Is(err, worklet.ErrInvalid) {
		t.Errorf("a position past the largest was read as %+v, %v", at, err)
	}
	const largest = "1:9223372036854775807"
	if at, err := worklet.ParseFeedCursor(largest); err != nil || at.String() != largest {
		t.Errorf("the largest position was read as %s, %v", at, err)
	}
}

// A TASK FILED FROM A CHAT THREAD SAYS WHERE; one filed from nowhere says
// nothing.
func TestACreateFromAChatThreadSaysWhere(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	seat := r.writer.As("pm", worklet.AuthorAgent, worklet.Provenance{
		WrittenFor: types.ForTurn(nil),
		Origin:     &worklet.Origin{Surface: "slack", Conversation: "slack:C1:171.2"},
	})
	task := newTask("from-slack")
	if _, err := seat.CreateTask(t.Context(), "op-slack", task, nil); err != nil {
		t.Fatalf("file from slack: %v", err)
	}
	r.drain()
	r.file("from-nowhere")

	origins := map[string]*worklet.Origin{}
	for _, row := range r.companyFeed(worklet.FeedQuery{}).Rows {
		origins[row.Task] = row.Origin
	}
	if got := origins["from-slack"]; got == nil || got.Surface != "slack" ||
		got.Conversation != "slack:C1:171.2" {
		t.Errorf("the Slack-woken create's origin is %+v", got)
	}
	if got := origins["from-nowhere"]; got != nil {
		t.Errorf("a create nothing on a chat surface caused carries origin %+v", got)
	}
}
