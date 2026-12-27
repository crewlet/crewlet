package github_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/github"
)

// The head and an earlier commit of the pull request every case reads.
const (
	factsHead  = "1111111111111111111111111111111111111111"
	factsOlder = "2222222222222222222222222222222222222222"
)

// The paths a merge decision on acme/web#41 reads.
const (
	factsPull     = "/repos/acme/web/pulls/41"
	factsReviews  = factsPull + "/reviews"
	factsBranch   = "/repos/acme/web/branches/main"
	factsRules    = "/repos/acme/web/rules/branches/main"
	factsRuns     = "/repos/acme/web/commits/" + factsHead + "/check-runs"
	factsStatuses = "/repos/acme/web/commits/" + factsHead + "/statuses"
)

// factsAPI stands in for the GitHub API a merge decision reads: each route
// answers what the case gave it, any other path answers 404, and every path
// asked is counted.
type factsAPI struct {
	mu    sync.Mutex
	asked map[string]int
}

func newFactsAPI(t *testing.T, routes map[string]http.HandlerFunc) (*github.Client, *factsAPI) {
	t.Helper()
	api := &factsAPI{asked: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.asked[r.URL.Path]++
		api.mu.Unlock()
		handler, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := github.NewClient(github.ClientOptions{APIBase: server.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return client, api
}

func (a *factsAPI) count(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[path]
}

// total is every request asked, on any path.
func (a *factsAPI) total() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, count := range a.asked {
		n += count
	}
	return n
}

// answer serves body as JSON on every page.
func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// refuse answers status with GitHub's error envelope, and any headers given
// as name, value pairs.
func refuse(status int, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"message":"refused with %d"}`, status)
	}
}

func jsonList(items ...string) string { return "[" + strings.Join(items, ",") + "]" }

// pullJSON is acme/web#41 at factsHead, opened by author, with mergeable as
// GitHub spells it (true, false or null).
func pullJSON(author, mergeable string) string {
	return `{"number":41,"title":"Add a ceiling","state":"open","merged":false,` +
		`"draft":false,"user":{"login":"` + author + `"},` +
		`"head":{"sha":"` + factsHead + `","ref":"ceiling"},"base":{"ref":"main"},` +
		`"mergeable":` + mergeable + `,"mergeable_state":"unknown",` +
		`"labels":[{"name":"security"},{"name":"ui"}],` +
		`"additions":3,"deletions":1,"changed_files":2,"body":"not read"}`
}

func reviewJSON(login, state, commit string) string {
	return fmt.Sprintf(`{"user":{"login":%q},"state":%q,"commit_id":%q}`, login, state, commit)
}

// runJSON is one check run; an empty conclusion is GitHub's null.
func runJSON(id int64, name, status, conclusion string, app int64) string {
	return runOnJSON(id, name, status, conclusion, app, factsHead)
}

// runOnJSON is runJSON on the commit head.
func runOnJSON(id int64, name, status, conclusion string, app int64, head string) string {
	concl := "null"
	if conclusion != "" {
		concl = strconv.Quote(conclusion)
	}
	return fmt.Sprintf(`{"id":%d,"name":%q,"head_sha":%q,"status":%q,"conclusion":%s,"app":{"id":%d}}`,
		id, name, head, status, concl, app)
}

func runsJSON(runs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"check_runs":%s}`, len(runs), jsonList(runs...))
}

// statusesJSON is a commit's statuses, newest first, from context, state
// pairs, each posted by CI's own account.
func statusesJSON(pairs ...string) string {
	var rows []string
	for i := 0; i+1 < len(pairs); i += 2 {
		rows = append(rows, fmt.Sprintf(`{"context":%q,"state":%q,"creator":{"login":"ci-bot"}}`, pairs[i],
			pairs[i+1]))
	}
	return jsonList(rows...)
}

// The base branch's classic protection: one required check from any source,
// and a branch that requires none.
const (
	protectedMain = `{"name":"main","protected":true,"protection":{"enabled":true,` +
		`"required_status_checks":{"enforcement_level":"non_admins","contexts":["ci"],` +
		`"checks":[{"context":"ci","app_id":null}]}}}`
	unprotectedMain = `{"name":"main","protected":false,"protection":{"enabled":false,` +
		`"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}`
)

// pullRoutes is a pull request whose base requires nothing and that nobody
// has reviewed, with over laid on top.
func pullRoutes(over map[string]http.HandlerFunc) map[string]http.HandlerFunc {
	routes := map[string]http.HandlerFunc{
		factsPull:     answer(pullJSON("Writer", "true")),
		factsReviews:  answer(`[]`),
		factsBranch:   answer(unprotectedMain),
		factsRules:    answer(`[]`),
		factsRuns:     answer(runsJSON()),
		factsStatuses: answer(statusesJSON()),
	}
	maps.Copy(routes, over)
	return routes
}

// approvalsFor reads the facts over reviews and returns the approvals.
func approvalsFor(t *testing.T, reviews ...string) []string {
	t.Helper()
	client, _ := newFactsAPI(t, pullRoutes(map[string]http.HandlerFunc{
		factsReviews: answer(jsonList(reviews...)),
	}))
	facts, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{Reviews: true})
	if err != nil {
		t.Fatalf("Change: %v", err)
	}
	return facts.Approved
}

// A PULL REQUEST IS READ AS ONE COMMIT: its head and the reviews of that head,
// with everything a decision words read off the same answer.
func TestAPullRequestIsReadAgainstItsHead(t *testing.T) {
	t.Parallel()
	client, api := newFactsAPI(t, pullRoutes(map[string]http.HandlerFunc{
		factsPull:            answer(pullJSON("Writer", "null")),
		factsReviews:         answer(jsonList(reviewJSON("Reviewer", "APPROVED", factsHead))),
		factsPull + "/files": answer(`[{"filename":"main.go"}]`),
	}))
	f, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{Reviews: true, Files: true})
	if err != nil {
		t.Fatalf("Change: %v", err)
	}
	// NOT KNOWN WHILE GITHUB COMPUTES IT, never a conflict.
	want := codehost.Facts{Title: "Add a ceiling", State: codehost.Open, Author: "writer", Head: factsHead, Base: "main",
		Labels: []string{"security", "ui"}, Added: 3, Removed: 1, Merges: codehost.MergingUnknown, Why: "unknown",
		WaitsFor: []string{}, Reviewed: []string{"reviewer"}, Approved: []string{"reviewer"},
		Paths: []string{"main.go"}, Whole: true}
	if !reflect.DeepEqual(f, want) {
		t.Errorf("the pull request read as\n%+v, want\n%+v", f, want)
	}
	if n := api.total(); n != 3 {
		t.Errorf("%d requests, want the pull request's, its reviews' and its files'", n)
	}
	// AND NO MORE THAN WAS ASKED FOR.
	if _, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{}); err != nil || api.total() != 4 {
		t.Errorf("the pull request alone took %d requests (%v), want one", api.total()-3, err)
	}
}

// WHETHER GITHUB WOULD MERGE IT is its own answer and its word for the state: a
// conflict however it is said, a branch's rules, and everything else as clean.
func TestWhetherAPullRequestMergesIsGitHubsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mergeable, state string
		want             codehost.Merging
	}{
		{"null", "unknown", codehost.MergingUnknown}, {"true", "clean", codehost.MergingClean},
		{"true", "unstable", codehost.MergingClean}, {"false", "dirty", codehost.MergingConflict},
		{"true", "dirty", codehost.MergingConflict}, {"false", "blocked", codehost.MergingConflict},
		{"true", "blocked", codehost.MergingHeld}, {"true", "behind", codehost.MergingHeld},
	} {
		body := strings.Replace(pullJSON("writer", tc.mergeable), `"mergeable_state":"unknown"`,
			`"mergeable_state":"`+tc.state+`"`, 1)
		client, _ := newFactsAPI(t, map[string]http.HandlerFunc{factsPull: answer(body)})
		f, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{})
		if err != nil || f.Merges != tc.want || f.Why != tc.state {
			t.Errorf("mergeable %s (%s) read as %q (%s), %v; want %q", tc.mergeable, tc.state, f.Merges, f.Why, err, tc.want)
		}
	}
}

// HOW A PULL REQUEST ENDED is merged or closed, never both: GitHub calls a merged
// one closed too. The commit that an open one would merge as is not one it did.
func TestAPullRequestsEndIsMergedOrClosed(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	ends := `"head":{"sha":"` + factsHead + `"},"merge_commit_sha":"` + strings.Repeat("AB", 20) + `"}`
	for _, tc := range []struct {
		body string
		want codehost.Facts
	}{
		{`{"state":"closed","merged":true,"merged_at":"2026-03-06T09:00:00Z","closed_at":"2026-03-06T09:00:01Z",` + ends,
			codehost.Facts{State: codehost.Merged, At: at, MergedAs: strings.Repeat("ab", 20)}},
		{`{"state":"closed","merged":false,"closed_at":"2026-03-06T10:00:00+01:00",` + ends,
			codehost.Facts{State: codehost.Closed, At: at}},
		{`{"state":"open","merged":false,` + ends, codehost.Facts{State: codehost.Open}},
	} {
		client, _ := newFactsAPI(t, map[string]http.HandlerFunc{factsPull: answer(tc.body)})
		tc.want.Head, tc.want.Labels = factsHead, []string{}
		if f, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{}); err != nil || !reflect.DeepEqual(f, tc.want) {
			t.Errorf("read as %+v (%v), want %+v", f, err, tc.want)
		}
	}
}

// AN APPROVAL OF AN EARLIER COMMIT DOES NOT COUNT. It approved code that is
// no longer the head, and a push after it is exactly what nobody reviewed.
func TestAnApprovalOfAnEarlierCommitDoesNotCount(t *testing.T) {
	t.Parallel()
	got := approvalsFor(t,
		reviewJSON("early", "APPROVED", factsOlder),
		reviewJSON("current", "APPROVED", factsHead))
	if !slices.Equal(got, []string{"current"}) {
		t.Errorf("approvals %v, want only the head's", got)
	}
}

// A REVIEWER'S LATEST DECIDING REVIEW IS WHERE THEY STAND: a change request
// or a dismissal after an approval withdraws it, a comment does not, and an
// approval after a change request stands.
func TestALaterChangeRequestOrDismissalWithdrawsAnApproval(t *testing.T) {
	t.Parallel()
	got := approvalsFor(t,
		reviewJSON("withdrew", "APPROVED", factsHead),
		reviewJSON("commented", "APPROVED", factsHead),
		reviewJSON("dismissed", "APPROVED", factsHead),
		reviewJSON("relented", "CHANGES_REQUESTED", factsOlder),
		reviewJSON("withdrew", "CHANGES_REQUESTED", factsHead),
		reviewJSON("commented", "COMMENTED", factsHead),
		reviewJSON("dismissed", "DISMISSED", factsHead),
		reviewJSON("relented", "APPROVED", factsHead),
		reviewJSON("pending", "PENDING", factsHead))
	if !slices.Equal(got, []string{"commented", "relented"}) {
		t.Errorf("approvals %v, want commented and relented", got)
	}
}

// THE AUTHOR'S OWN APPROVAL IS NOBODY ELSE'S JUDGMENT, in whatever case the
// review spells the login.
func TestTheAuthorsOwnApprovalDoesNotCount(t *testing.T) {
	t.Parallel()
	got := approvalsFor(t, reviewJSON("writer", "APPROVED", factsHead))
	if len(got) != 0 {
		t.Errorf("approvals %v, want none: the author opened it as Writer", got)
	}
}

// REVIEWS ARE READ WHOLE OR NOT AT ALL. A list cut at the bound could miss a
// later change request, so one past it is refused; one that ends exactly at
// it is read whole, and its last page counts.
func TestReviewsPastTheBoundAreRefusedNotCut(t *testing.T) {
	t.Parallel()
	pages := func(full int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if r.URL.Query().Get("per_page") != "100" || page > full {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			rows := make([]string, 100)
			for i := range rows {
				rows[i] = reviewJSON(fmt.Sprintf("r%d-%d", page, i), "COMMENTED", factsHead)
			}
			if page == full {
				rows[99] = reviewJSON("last", "APPROVED", factsHead)
			}
			_, _ = w.Write([]byte(jsonList(rows...)))
		}
	}

	client, _ := newFactsAPI(t, pullRoutes(map[string]http.HandlerFunc{factsReviews: pages(11)}))
	if _, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{Reviews: true}); !errors.Is(err, github.ErrListTooLong) {
		t.Errorf("1100 reviews read as %v, want ErrListTooLong", err)
	}

	client, _ = newFactsAPI(t, pullRoutes(map[string]http.HandlerFunc{factsReviews: pages(10)}))
	facts, err := client.Change(t.Context(), "acme", "web", 41, codehost.Want{Reviews: true})
	if err != nil {
		t.Fatalf("exactly 1000 reviews were refused: %v", err)
	}
	if !slices.Equal(facts.Approved, []string{"last"}) {
		t.Errorf("approvals %v, want the one on the tenth page", facts.Approved)
	}
}

// A RENAME TOUCHES TWO PATHS: the change removes the old one as surely as it
// adds the new one.
func TestPullFilesCountBothPathsOfARename(t *testing.T) {
	t.Parallel()
	client, _ := newFactsAPI(t, map[string]http.HandlerFunc{
		factsPull + "/files": answer(`[{"filename":"docs/new.md","previous_filename":"docs/old.md",` +
			`"status":"renamed"},{"filename":"main.go","status":"modified"}]`),
	})
	paths, complete, err := client.PullFiles(t.Context(), "acme", "web", 41)
	if err != nil {
		t.Fatalf("PullFiles: %v", err)
	}
	if !complete || !slices.Equal(paths, []string{"docs/old.md", "docs/new.md", "main.go"}) {
		t.Errorf("paths %v (complete %v), want both of the rename's and main.go", paths, complete)
	}
}

// GITHUB LISTS AT MOST 3000 FILES, and a pull request that fills the list is
// said to be incomplete rather than read as touching only those.
func TestPullFilesSaysWhenGitHubsCapIsReached(t *testing.T) {
	t.Parallel()
	client, api := newFactsAPI(t, map[string]http.HandlerFunc{
		factsPull + "/files": func(w http.ResponseWriter, r *http.Request) {
			page := r.URL.Query().Get("page")
			rows := make([]string, 100)
			for i := range rows {
				rows[i] = fmt.Sprintf(`{"filename":"f/%s/%d.go"}`, page, i)
			}
			_, _ = w.Write([]byte(jsonList(rows...)))
		},
	})
	paths, complete, err := client.PullFiles(t.Context(), "acme", "web", 41)
	if err != nil {
		t.Fatalf("PullFiles: %v", err)
	}
	if complete || len(paths) != 3000 {
		t.Errorf("%d paths, complete %v; want GitHub's 3000 and incomplete", len(paths), complete)
	}
	if n := api.count(factsPull + "/files"); n != 30 {
		t.Errorf("read %d pages, want GitHub's 30", n)
	}
}
