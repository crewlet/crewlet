package github

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
)

// pullWire is a pull request as GitHub's pull endpoint answers it. Its body is
// never decoded.
type pullWire struct {
	Title          string     `json:"title"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	Draft          bool       `json:"draft"`
	User           user       `json:"user"`
	Head           struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`

	// Mergeable is nil while GitHub is still computing it, which it does in the
	// background after a push or a first read.
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Labels         []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Reviewers []user `json:"requested_reviewers"`
	Teams     []struct {
		Slug string `json:"slug"`
	} `json:"requested_teams"`
	AutoMerge *struct{} `json:"auto_merge"`
}

// reviewWire is one review on a pull request.
type reviewWire struct {
	User     user   `json:"user"`
	State    string `json:"state"`
	CommitID string `json:"commit_id"`
}

// Change reads one pull request, with the reviews and the files that want asks for.
//
// EVERY FACT IS ABOUT ONE COMMIT: a push after the reviews were read would leave an
// approval of a commit nobody is merging, so the head is read once and the reviews
// against it, and the merge names it ([Client.MergePull]), which GitHub refuses if
// the head has moved.
//
// A PARTIAL ANSWER IS REFUSED, never returned: the reviews are read whole
// ([ErrListTooLong]), since a change request on page two would make it wrong.
func (c *Client) Change(ctx context.Context, owner, repo string, number int, want codehost.Want) (
	codehost.Facts, error) {

	if number <= 0 {
		return codehost.Facts{}, fmt.Errorf("github: %d is not a pull request number", number)
	}
	pull := repoPath(owner, repo) + "/pulls/" + strconv.Itoa(number)
	name := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	var wire pullWire
	if err := c.get(ctx, pull, nil, &wire); err != nil {
		return codehost.Facts{}, fmt.Errorf("github: read %s: %w", name, err)
	}
	out := wire.facts()
	if want.Reviews && out.State == codehost.Open {
		if !fullSHA(out.Head) {
			return codehost.Facts{}, fmt.Errorf("github: GitHub named no head commit for %s", name)
		}
		reviews, err := walk(ctx, c, pull+"/reviews", nil, func(rows []reviewWire) []reviewWire { return rows })
		if err != nil {
			return codehost.Facts{}, fmt.Errorf("github: read the reviews of %s: %w", name, err)
		}
		out.WaitsFor, out.MergesItself = wire.waitsFor(), wire.AutoMerge != nil
		out.Reviewed, out.Approved = reviewedAt(reviews, out.Author, out.Head), approvalsOf(reviews, out.Author, out.Head)
	}
	if want.Files {
		var err error
		if out.Paths, out.Whole, err = c.PullFiles(ctx, owner, repo, number); err != nil {
			return codehost.Facts{}, err
		}
	}
	return out, nil
}

// facts are what the pull endpoint alone says.
func (w pullWire) facts() codehost.Facts {
	out := codehost.Facts{Title: w.Title, State: codehost.State(w.State), Author: NormalizeLogin(w.User.Login),
		Draft: w.Draft, Head: strings.ToLower(w.Head.SHA), Base: w.Base.Ref, Labels: make([]string, 0, len(w.Labels)),
		Added: w.Additions, Removed: w.Deletions, Merges: w.merging(), Why: w.MergeableState}
	at := w.ClosedAt
	if w.Merged {
		// A MERGED PULL REQUEST IS ALSO CLOSED, as GitHub says it.
		out.State, out.MergedAs, at = codehost.Merged, strings.ToLower(w.MergeCommitSHA), w.MergedAt
	}
	if at != nil && out.State != codehost.Open {
		out.At = at.UTC()
	}
	for _, label := range w.Labels {
		out.Labels = append(out.Labels, label.Name)
	}
	return out
}

// merging is GitHub's `mergeable` and its word for the state, as the engine reads
// them.
func (w pullWire) merging() codehost.Merging {
	switch {
	case w.Mergeable == nil:
		return codehost.MergingUnknown
	case !*w.Mergeable || w.MergeableState == "dirty":
		return codehost.MergingConflict
	case w.MergeableState == "blocked" || w.MergeableState == "behind":
		return codehost.MergingHeld
	}
	return codehost.MergingClean
}

// waitsFor is every reviewer asked for and not yet heard from: users by their
// folded login, teams as `team:<slug>`, sorted.
func (w pullWire) waitsFor() []string {
	out := []string{}
	for _, reviewer := range w.Reviewers {
		if login := NormalizeLogin(reviewer.Login); login != "" {
			out = append(out, login)
		}
	}
	for _, team := range w.Teams {
		if slug := strings.ToLower(strings.TrimSpace(team.Slug)); slug != "" {
			out = append(out, "team:"+slug)
		}
	}
	slices.Sort(out)
	return out
}

// approvalsOf is the logins whose latest deciding review approved head,
// author excluded, folded and sorted.
//
// LATEST BY SUBMISSION ORDER, which is the order GitHub lists reviews in. A
// change request or a dismissal after an approval withdraws it; a comment
// decides nothing and leaves it standing, and so does a pending review, which
// only its author can see. An approval of an earlier commit approved code
// that is no longer the head, so it does not count. The author's own approval
// is excluded because it is nobody else's judgment.
func approvalsOf(reviews []reviewWire, author, head string) []string {
	latest := map[string]reviewWire{}
	for _, review := range reviews {
		login := NormalizeLogin(review.User.Login)
		if login != "" && slices.Contains(deciding, strings.ToUpper(review.State)) {
			latest[login] = review
		}
	}
	out := []string{}
	for login, review := range latest {
		if login != author && strings.EqualFold(review.State, "APPROVED") &&
			strings.EqualFold(review.CommitID, head) {
			out = append(out, login)
		}
	}
	slices.Sort(out)
	return out
}

// deciding is the review states that set where a reviewer stands.
var deciding = []string{"APPROVED", "CHANGES_REQUESTED", "DISMISSED"}

// submitted is the review states a reviewer has spoken in; a pending review
// is seen by its author alone, and a dismissed one was taken back.
var submitted = []string{"APPROVED", "CHANGES_REQUESTED", "COMMENTED"}

// reviewedAt is the logins that submitted a review of head, author excluded,
// folded, sorted and each once.
func reviewedAt(reviews []reviewWire, author, head string) []string {
	out := []string{}
	for _, review := range reviews {
		login := NormalizeLogin(review.User.Login)
		if login == "" || login == author || !strings.EqualFold(review.CommitID, head) ||
			!slices.Contains(submitted, strings.ToUpper(review.State)) {
			continue
		}
		out = append(out, login)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// pullFilesPageLimit is how far GitHub lists a pull request's files: 3000
// files, thirty pages of a hundred. Past it GitHub lists nothing more, so the
// cap is GitHub's rather than a bound this engine chose.
const pullFilesPageLimit = 30

// PullFiles is every path the pull request number touches, a rename's old
// path beside its new one, in GitHub's order.
//
// complete is false when GitHub's cap was reached: GitHub lists at most 3000
// files, so a pull request that fills the cap may touch paths no read can
// learn, and a caller judging the paths must not read the list as all of
// them.
func (c *Client) PullFiles(ctx context.Context, owner, repo string, number int) (paths []string, complete bool, err error) {
	if number <= 0 {
		return nil, false, fmt.Errorf("github: %d is not a pull request number", number)
	}
	path := repoPath(owner, repo) + "/pulls/" + strconv.Itoa(number) + "/files"
	type fileWire struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
	}
	paths = []string{}
	for page := 1; page <= pullFilesPageLimit; page++ {
		var rows []fileWire
		params := url.Values{
			"per_page": {strconv.Itoa(factPageSize)}, "page": {strconv.Itoa(page)},
		}
		if err = c.get(ctx, path, params, &rows); err != nil {
			return nil, false, fmt.Errorf("github: read the files of %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, row := range rows {
			// BOTH PATHS OF A RENAME: the change removes the old one as
			// surely as it adds the new one.
			if row.PreviousFilename != "" {
				paths = append(paths, row.PreviousFilename)
			}
			paths = append(paths, row.Filename)
		}
		if len(rows) < factPageSize {
			return paths, true, nil
		}
	}
	return paths, false, nil
}
