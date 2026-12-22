package sandbox

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A RUN IS HANDED ITS SEAT'S TRUSTS WITH EACH GITLET REPOSITORY KEYED BY ITS
// GRANT'S ID: the box finds a checkout's trust under the key the tool files
// it by, gitlet:<id>, by the directory the run was given it in, never by a
// name a rename changes; the launch's read of the trusts reaches the runner
// as it was read, an unread one unread; and a launch carrying no trusts hands
// none.
//
// Mutations, each red: key a grant by its name; leave Gitlet unset; drop
// Unread on the way to the runner.
func TestARunIsHandedItsTrustsWithEachGrantKeyedByItsID(t *testing.T) {
	t.Parallel()
	trusts := &RepoConfigTrusts{Harness: repoconfig.AntigravityCLI, Trusted: []RepoConfigTrusted{
		{RepoKey: coord.RepoConfigGitletKey(uuid.MustParse(webRepoID)), Digest: "d0"},
		{RepoKey: "git:example.com/acme/lib", Digest: "d1"}}}
	read := granted("api", apiRepoID)
	read.Access = RepoRead
	for _, tc := range []struct {
		name   string
		trusts *RepoConfigTrusts
	}{
		{"read", trusts},
		{"unread", &RepoConfigTrusts{Harness: repoconfig.AntigravityCLI, Unread: true}},
	} {
		rig := newWaiterRig(t)
		req := withRepos(t, launchReq("t-"+tc.name), granted("web", webRepoID), read)
		req.RepoConfig = func(context.Context) *RepoConfigTrusts { return tc.trusts }
		if _, err := rig.launchVia(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("%s: Launch: %v", tc.name, err)
		}
		started := rig.runner.Started()
		if len(started) != 1 || started[0].RepoConfig == nil {
			t.Fatalf("%s: the runner was handed %+v, want the seat's trusts", tc.name, started)
		}
		got := started[0].RepoConfig
		wantGitlet := map[string]string{"web": "gitlet:" + webRepoID, "api": "gitlet:" + apiRepoID}
		if got.Harness != tc.trusts.Harness || got.Unread != tc.trusts.Unread ||
			!slices.Equal(got.Trusted, tc.trusts.Trusted) || !maps.Equal(got.Gitlet, wantGitlet) {
			t.Errorf("%s: the runner was handed %+v, want %+v with Gitlet %v", tc.name, got, tc.trusts, wantGitlet)
		}
	}

	plain := newWaiterRig(t)
	if _, err := plain.launchVia(t.Context(), plain.manager, withRepos(t, launchReq("t-none"),
		granted("web", webRepoID))); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if started := plain.runner.Started(); len(started) != 1 || started[0].RepoConfig != nil {
		t.Fatalf("a launch carrying no trusts handed its runner %+v", started)
	}
}
