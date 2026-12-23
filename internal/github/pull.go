package github

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// A pull request read for its preview: what a link to one in chat is drawn
// with (its number, title, state, whether it is a draft, and its size) and
// nothing else, its body, comments and author never decoded, read with the same
// credential a thread's participants are, scoped to what the company's own
// apps may read.

// PullRequest is one pull request as its preview draws it.
type PullRequest struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Merged    bool   `json:"merged"`
	Draft     bool   `json:"draft"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	// MergedAt and ClosedAt are when it settled, for the tracker's record.
	MergedAt *time.Time `json:"merged_at"`
	ClosedAt *time.Time `json:"closed_at"`
}

// PullRequest reads one pull request.
func (c *Client) PullRequest(ctx context.Context, owner, repo string, number int) (PullRequest, error) {
	var out PullRequest
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls/" +
		strconv.Itoa(number)
	if err := c.get(ctx, path, nil, &out); err != nil {
		return PullRequest{}, err
	}
	return out, nil
}

// PullRef is a pull request a web address names on a code host: its owner,
// its repository and its number.
type PullRef struct {
	Owner  string
	Repo   string
	Number int
}

// ParsePullURL reads a pull request's web address on the host at web
// (`https://github.com`, or an Enterprise Server's base): its own page or any
// tab of it (`/files`, `/commits`). False for any other address, an address
// on another host included.
func ParsePullURL(web, raw string) (PullRef, bool) {
	_, parts, ok := pathOn(web, raw)
	if !ok || len(parts) < 4 || parts[2] != "pull" || !isName(parts[0]) || !isName(parts[1]) {
		return PullRef{}, false
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil || number <= 0 {
		return PullRef{}, false
	}
	return PullRef{Owner: parts[0], Repo: parts[1], Number: number}, true
}

// ParseRepoURL reads a repository's own page on the host at web, with or
// without a trailing `.git`: its owner and its name. False for any other
// address.
func ParseRepoURL(web, raw string) (owner, repo string, ok bool) {
	link, parts, ok := pathOn(web, raw)
	if !ok || link.RawQuery != "" || link.Fragment != "" || len(parts) != 2 {
		return "", "", false
	}
	owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	if !isName(owner) || !isName(repo) {
		return "", "", false
	}
	return owner, repo, true
}

// pathOn is raw parsed, and the segments of its path below the host at web;
// false for an address elsewhere.
func pathOn(web, raw string) (*url.URL, []string, bool) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(web), "/"))
	if err != nil || base.Host == "" {
		return nil, nil, false
	}
	link, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(link.Scheme, base.Scheme) || !strings.EqualFold(link.Host, base.Host) {
		return nil, nil, false
	}
	rest, ok := strings.CutPrefix(link.Path, base.Path+"/")
	return link, strings.Split(strings.TrimRight(rest, "/"), "/"), ok
}

// isName reports whether segment can name an owner or a repository: never
// empty, nor `.` or `..`, which GitHub gives neither and a path reads as a step.
func isName(segment string) bool { return segment != "" && segment != "." && segment != ".." }

// ChangeRef is the one name the tracker keeps a pull request under: its own
// page on the host at web, with the owner and repository lower-cased, since
// GitHub reads them in any case and a webhook spells them its own way.
func ChangeRef(web, raw string) (PullRef, string, bool) {
	ref, ok := ParsePullURL(web, raw)
	if !ok {
		return PullRef{}, "", false
	}
	ref.Owner, ref.Repo = strings.ToLower(ref.Owner), strings.ToLower(ref.Repo)
	return ref, ref.Canonical(strings.ToLower(strings.TrimRight(strings.TrimSpace(web), "/"))), true
}

// Canonical is the pull request's own page on the host at web.
func (r PullRef) Canonical(web string) string {
	return strings.TrimRight(web, "/") + "/" + url.PathEscape(r.Owner) + "/" +
		url.PathEscape(r.Repo) + "/pull/" + strconv.Itoa(r.Number)
}

// PullRequest reads one pull request through the first agent's app that can,
// as [SeatLookup.Of] reads a thread's participants: an app the repository is
// not installed on answers 404, and the next is asked.
func (l *SeatLookup) PullRequest(ctx context.Context, ref PullRef) (PullRequest, error) {
	var out PullRequest
	err := l.read(ctx, func(client *Client) error {
		pr, err := client.PullRequest(ctx, ref.Owner, ref.Repo, ref.Number)
		if err == nil {
			out = pr
		}
		return err
	})
	if err != nil {
		return PullRequest{}, fmt.Errorf("github: read %s/%s#%d: %w", ref.Owner, ref.Repo,
			ref.Number, err)
	}
	return out, nil
}
