package github_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/github"
)

// A PULL REQUEST'S ADDRESS IS READ ONLY ON ITS OWN HOST: its page or any tab
// of it names the owner, the repository and the number, and an issue, a
// repository, another host, a malformed number or a path step (`..`) where a
// name belongs names nothing.
//
// Mutation: take a dot path as a repository, and this fails.
func TestAPullRequestAddressIsReadOnlyOnItsHost(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://github.com/acme/web/pull/41",
		"https://github.com/acme/web/pull/41/files",
		"https://GitHub.com/acme/web/pull/41?diff=split#discussion",
	} {
		if owner, repo, n, ok := github.ParsePullURL("https://github.com", raw); !ok || owner != "acme" || repo != "web" || n != 41 {
			t.Errorf("%s read as %s/%s#%d (%v), want acme/web#41", raw, owner, repo, n, ok)
		}
	}
	for _, raw := range []string{
		"https://github.com/acme/web/issues/41", "https://github.com/acme/web",
		"https://github.example.com/acme/web/pull/41", "http://github.com/acme/web/pull/41",
		"https://github.com/acme/web/pull/x", "https://github.com/acme/web/pull/0",
		"https://github.com/acme/../pull/5", "https://github.com/acme/%2e%2e/pull/5",
		"https://github.com/acme/./pull/5", "https://github.com/../web/pull/5", "https://github.com/acme//pull/5",
	} {
		if owner, repo, n, ok := github.ParsePullURL("https://github.com", raw); ok {
			t.Errorf("%s read as %s/%s#%d, want no pull request", raw, owner, repo, n)
		}
	}
}

// A REPOSITORY'S ADDRESS IS ITS OWN PAGE on its host, with or without `.git`:
// a page below it, another host, a query or a path step where a name belongs
// names no repository.
//
// Mutation: take a dot path as a repository, or check it before `.git` is
// dropped, and this fails.
func TestARepositoryAddressIsItsOwnPage(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://github.com/acme/web":          "acme/web",
		"https://GitHub.com/acme/web.git":      "acme/web",
		" https://github.com/acme/web/ ":       "acme/web",
		"https://github.com/acme/.github":      "acme/.github",
		"https://github.com/acme/web/pull/5":   "",
		"https://github.com/acme":              "",
		"https://github.com/acme/web?tab=code": "",
		"https://github.com/acme/web#readme":   "",
		"https://github.example.com/acme/web":  "",
		"https://github.com/acme/..":           "",
		"https://github.com/acme/%2e%2e":       "",
		"https://github.com/acme/...git":       "",
		"https://github.com/acme/.":            "",
		"https://github.com/acme/.git":         "",
		"https://github.com/../web":            "",
	} {
		owner, repo, ok := github.ParseRepoURL("https://github.com", raw)
		if got := owner + "/" + repo; ok != (want != "") || ok && got != want {
			t.Errorf("%s read as %s (%v), want %q", raw, got, ok, want)
		}
	}
}
