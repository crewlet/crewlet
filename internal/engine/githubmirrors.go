package engine

import (
	"context"
	"regexp"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// launchMirrors is the github.com repository each repository of repos is push
// mirrored to, by the directory the box is given it in
// ([sandbox.LaunchRequest.GitHubMirrors]), for a harness that keeps a memory
// on GitHub by its repository ([executor.RemembersByGitHubRepository]), read as
// the turn's seat reads it (deps, the seat's own code seams). ONE IT CANNOT
// READ IS ONE WITH NONE: the run then starts as it would with no mirror, and is
// told nothing of an address its seat may not see.
func (e *Engine) launchMirrors(ctx context.Context, deps builtin.CodeDeps, turn *turnctx.Turn, harness string,
	repos []sandbox.RunRepo) map[string]string {

	if !executor.RemembersByGitHubRepository(harness) {
		return nil
	}
	var out map[string]string
	for _, r := range repos {
		at, err := deps.PushMirrorOf(ctx, turn, r)
		if err != nil {
			log.WarnContext(ctx, "github_mirror_unread", "seat", turn.Handle(), "harness", harness, "repo", r.Repo,
				"error", err, "detail", "the run is offered no memory of the repository's GitHub mirror")
			continue
		}
		if url, ok := githubRepository(at); ok {
			if out == nil {
				out = make(map[string]string, len(repos))
			}
			out[r.Repo] = url
		}
	}
	return out
}

// githubPath is an owner and a repository's name as GitHub names them, a name
// of dots alone being none.
var githubPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/\.{0,2}[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// githubRepository is raw as `https://github.com/<owner>/<repository>.git`,
// false for a URL that is no repository there. Read as the mirror's own dial
// reads it ([gitref.ParseRemoteURL]), which refuses one naming a user, so no
// credential passes here.
func githubRepository(raw string) (string, bool) {
	r, err := gitref.ParseRemoteURL(raw)
	if err != nil || r.Host != "github.com" || r.Port != 443 {
		return "", false
	}
	path := strings.TrimSuffix(strings.Trim(r.Parsed().Path, "/"), ".git")
	if !githubPath.MatchString(path) {
		return "", false
	}
	return "https://github.com/" + path + ".git", true
}
