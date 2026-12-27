package github

import (
	"net/url"
	"strconv"
	"strings"
)

// Where a pull request and a repository are on the web.

// ParsePullURL reads a pull request's web address on the host at web
// (`https://github.com`, or an Enterprise Server's base): its own page or any
// tab of it (`/files`, `/commits`). False for any other address, an address
// on another host included.
func ParsePullURL(web, raw string) (owner, repo string, number int, ok bool) {
	_, parts, ok := pathOn(web, raw)
	if !ok || len(parts) < 4 || parts[2] != "pull" || !isName(parts[0]) || !isName(parts[1]) {
		return "", "", 0, false
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil || number <= 0 {
		return "", "", 0, false
	}
	return parts[0], parts[1], number, true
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

// pullPage is a pull request's own page on the host at web.
func pullPage(web, owner, repo string, number int) string {
	return strings.TrimRight(strings.TrimSpace(web), "/") + "/" + url.PathEscape(owner) + "/" +
		url.PathEscape(repo) + "/pull/" + strconv.Itoa(number)
}
