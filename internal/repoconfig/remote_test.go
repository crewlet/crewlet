package repoconfig_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// EVERY SPELLING OF ONE REPOSITORY'S REMOTE IS ONE KEY: https and ssh, the
// scp form, a user or credential, a default port written out, a trailing
// ".git" or "/", and the host's case, since the engine keys the URL a seat
// hands it and the box keys the checkout's origin, and the two must meet.
// What does tell repositories apart stays: a port that is not the default,
// and the path's case. Mutation, red: keep ".git".
func TestEverySpellingOfARemoteIsOneKey(t *testing.T) {
	t.Parallel()
	const want = "git:github.com/Org/Repo"
	for _, raw := range []string{
		"https://github.com/Org/Repo",
		"https://github.com/Org/Repo.git",
		"https://github.com/Org/Repo/",
		"https://GitHub.com/Org/Repo.git/",
		"https://user:secret@github.com/Org/Repo.git",
		"https://github.com:443/Org/Repo",
		"http://github.com/Org/Repo",
		"ssh://git@github.com/Org/Repo.git",
		"ssh://git@github.com:22/Org/Repo",
		"git://github.com/Org/Repo",
		"git@github.com:Org/Repo.git",
		"git@github.com:/Org/Repo",
		"github.com:Org/Repo",
	} {
		got, err := repoconfig.RemoteKey(raw)
		if err != nil || got != want {
			t.Errorf("RemoteKey(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for raw, want := range map[string]string{
		"ssh://git@gitlab.example.com:2222/a/b.git": "git:gitlab.example.com:2222/a/b",
		"https://example.com:8443/a/b":              "git:example.com:8443/a/b",
		"https://github.com/org/repo":               "git:github.com/org/repo",
		"git@[2001:DB8::1]:a/b.git":                 "git:[2001:db8::1]/a/b",
		"https://[2001:db8::1]:8443/a/b":            "git:[2001:db8::1]:8443/a/b",
		"https://example.com/group/sub/project.git": "git:example.com/group/sub/project",
	} {
		got, err := repoconfig.RemoteKey(raw)
		if err != nil || got != want {
			t.Errorf("RemoteKey(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
}

// WHAT NAMES NO REPOSITORY ANOTHER MACHINE SHARES IS REFUSED, and the
// refusal never repeats the remote, which may carry a credential: a local
// path, file://, a scheme git does not fetch over the network, no host or no
// path, a query, and a path walking out of itself.
func TestARemoteThatNamesNoSharedRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"",
		"/srv/git/repo.git",
		"./repo",
		"../repo",
		"repo",
		"file:///srv/git/repo.git",
		"ftp://example.com/repo",
		"https:///repo",
		"https://example.com",
		"https://example.com/.git",
		"https://example.com/a/b?ref=main",
		"https://example.com/a/b#main",
		"https://example.com/a/../b",
		"https://example.com/a//b",
		"https://example.com/a%20b",
		"https://example.com/a b",
		"git@exa mple.com:a/b",
		"git@exa$mple.com:a/b",
		"git@[2001:db8::1]a/b",
		`C:\repo`,
		"https://user:hunter2@example.com/a?x",
	} {
		got, err := repoconfig.RemoteKey(raw)
		if !errors.Is(err, repoconfig.ErrRemote) {
			t.Errorf("RemoteKey(%q) = %q, %v; want %v", raw, got, err, repoconfig.ErrRemote)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("RemoteKey(%q)'s refusal repeats its credential: %v", raw, err)
		}
	}
}
