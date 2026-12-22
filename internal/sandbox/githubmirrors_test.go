package sandbox

import (
	"maps"
	"testing"
)

// A LAUNCH HANDS ITS RUNNER THE GITHUB MIRRORS IT WAS GIVEN, by the directory
// each repository is given in.
//
// Mutation: drop them on the way to the runner.
func TestARunIsHandedItsRepositoriesGitHubMirrors(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	req := withRepos(t, launchReq("t-mirrors"), granted("web", webRepoID))
	req.GitHubMirrors = map[string]string{"web": "https://github.com/acme/web.git"}
	if _, err := rig.launchVia(t.Context(), rig.manager, req); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if started := rig.runner.Started(); len(started) != 1 || !maps.Equal(started[0].GitHubMirrors, req.GitHubMirrors) {
		t.Fatalf("the runner was handed %+v, want the mirrors %v", started, req.GitHubMirrors)
	}
}
