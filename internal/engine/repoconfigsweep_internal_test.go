package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// putTrust files seat's trust of the repository repoKey at digest n.
func putTrust(t *testing.T, fleet coord.RepoConfigTrusts, seat uuid.UUID, repoKey string, n int) {
	t.Helper()
	_, ok, err := fleet.PutRepoConfigTrust(t.Context(), coord.RepoConfigTrust{Seat: seat, RepoKey: repoKey,
		Harness: repoconfig.AntigravityCLI, Digest: digestOf(n), Repo: "web", By: "swe",
		Roots: []coord.RepoConfigRoot{{Path: ".agents", Files: 1, Bytes: 10}}, At: time.Now().UTC()}, 0)
	if err != nil || !ok {
		t.Fatalf("PutRepoConfigTrust %s: %v, %v", repoKey, ok, err)
	}
}

// trustKeys is every trust's repository key the store holds, sorted.
func trustKeys(t *testing.T, fleet coord.RepoConfigTrusts) []string {
	t.Helper()
	all, err := fleet.ListRepoConfigTrusts(t.Context())
	if err != nil {
		t.Fatalf("ListRepoConfigTrusts: %v", err)
	}
	keys := make([]string, 0, len(all))
	for _, tr := range all {
		keys = append(keys, tr.RepoKey)
	}
	slices.Sort(keys)
	return keys
}

// gitletStatuses is Gitlet answering from statuses, or refusing with err, and
// noting every page it was asked; like Gitlet, it refuses a page past
// [gitlet.MaxRepoStatusIDs].
type gitletStatuses struct {
	statuses map[string]gitlet.RepoStatus
	err      error

	mu    sync.Mutex
	asked [][]string
}

func (g *gitletStatuses) RepoStatusesOf(_ context.Context, q gitlet.RepoStatusQuery) (map[string]gitlet.RepoStatus,
	error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, slices.Clone(q.IDs))
	switch {
	case g.err != nil:
		return nil, g.err
	case len(q.IDs) > gitlet.MaxRepoStatusIDs:
		return nil, fmt.Errorf("%w: ids: past the bound", gitlet.ErrInvalid)
	}
	out := map[string]gitlet.RepoStatus{}
	for _, id := range q.IDs {
		if s, ok := g.statuses[id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

func (g *gitletStatuses) reader() (repoStatuses, error) { return g, nil }

// A REMOVED SEAT'S REPOSITORY CONFIG TRUSTS GO WITH IT, a remote's and a
// Gitlet repository's alike, so a handle used again trusts nothing; another
// seat's stay.
//
// Mutation: skip the sweep, or sweep every seat, and this goes red.
func TestARemovedSeatLeavesNoRepoConfigTrust(t *testing.T) {
	t.Parallel()
	e, fleet := boxedEngine(t)
	ctx := t.Context()
	repo := coord.RepoConfigGitletKey(uuid.New())
	putTrust(t, fleet, ceoSeat, repo, 0)
	putTrust(t, fleet, seatOf("ghost"), repo, 1)
	putTrust(t, fleet, seatOf("ghost"), "git:git.example.com/acme/web", 2)
	origin := coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}
	activated, err := fleet.Activate(ctx, coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"),
		At: time.Now(), Origin: origin})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	next := companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n")
	next.ActivatedAt = activated.At
	e.clearRemovedRepoConfigTrusts(ctx, next)
	all, err := fleet.ListRepoConfigTrusts(ctx)
	if err != nil || len(all) != 1 || all[0].Seat != ceoSeat {
		t.Errorf("after the ghost seat left the trusts are %+v (%v), want ceo's alone", all, err)
	}
}

// A TRUST OF A PURGED GITLET REPOSITORY GOES, AND A DELETED ONE'S STAYS: a
// purge begun or ended (no row) is Gitlet's last word on the id, where a
// restore brings a deleted repository back under the same one. A remote's
// trust is never Gitlet's to judge, so it is not asked about.
//
// Mutation: sweep a deleted repository's trusts, keep a purging one's, or
// ask Gitlet about a remote, and this goes red.
func TestATrustOfAPurgedRepositoryGoesAndADeletedOnesStays(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	id := func() string { return uuid.New().String() }
	active, deleted, purging, purged := id(), id(), id(), id()
	for i, repo := range []string{active, deleted, purging, purged} {
		putTrust(t, fleet, ceoSeat, coord.RepoConfigGitletPrefix+repo, i)
	}
	putTrust(t, fleet, seatOf("swe"), coord.RepoConfigGitletPrefix+purged, 4)
	remote := "git:git.example.com/acme/web"
	putTrust(t, fleet, ceoSeat, remote, 5)
	code := &gitletStatuses{statuses: map[string]gitlet.RepoStatus{active: gitlet.RepoStatusActive,
		deleted: gitlet.RepoStatusDeleted, purging: gitlet.RepoStatusPurging}}

	removed, err := sweepPurgedRepoTrusts(t.Context(), fleet, code.reader)
	if err != nil || removed != 3 {
		t.Errorf("the sweep removed %d (%v), want the purging repository's trust and the purged one's two", removed,
			err)
	}
	want := []string{coord.RepoConfigGitletPrefix + active, coord.RepoConfigGitletPrefix + deleted, remote}
	slices.Sort(want)
	if got := trustKeys(t, fleet); !slices.Equal(got, want) {
		t.Errorf("after the sweep the trusts name %v, want %v", got, want)
	}
	var asked []string
	for _, page := range code.asked {
		asked = append(asked, page...)
	}
	slices.Sort(asked)
	wantAsked := []string{active, deleted, purging, purged}
	slices.Sort(wantAsked)
	if !slices.Equal(asked, wantAsked) {
		t.Errorf("Gitlet was asked about %v, want each Gitlet repository a trust names once: %v", asked, wantAsked)
	}
}

// A READ OF GITLET THAT FAILS DROPS NO TRUST: "unknown" is Gitlet's definite
// answer, never a read that was refused, timed out or could not be routed.
// Only a company hosting no code, where nothing is purged, is nothing due.
//
// Mutation: read a failed answer as empty, or a node that does not serve
// Gitlet as one hosting none, and this goes red.
func TestAReadOfGitletThatFailsDropsNoTrust(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("gitlet: read: %w", context.DeadlineExceeded)
	for name, tc := range map[string]struct {
		code func() (repoStatuses, error)
		fail bool
	}{
		"a refused read":    {(&gitletStatuses{err: refused}).reader, true},
		"no Gitlet served":  {func() (repoStatuses, error) { return nil, ErrCodeNeedsRestart }, true},
		"no code is hosted": {func() (repoStatuses, error) { return nil, errNoCodeHosted }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmemory.NewFleet()
			repo := coord.RepoConfigGitletKey(uuid.New())
			putTrust(t, fleet, ceoSeat, repo, 0)
			removed, err := sweepPurgedRepoTrusts(t.Context(), fleet, tc.code)
			if (err != nil) != tc.fail || removed != 0 {
				t.Errorf("the sweep removed %d and answered %v, want none removed and failed=%v", removed, err,
					tc.fail)
			}
			if got := trustKeys(t, fleet); !slices.Equal(got, []string{repo}) {
				t.Errorf("the trusts left are %v, want %s kept", got, repo)
			}
		})
	}
}

// GITLET IS ASKED IN PAGES IT ANSWERS: a fleet whose trusts name more
// repositories than one read may is swept whole, each page within the bound.
//
// Mutation: ask for every repository at once, and this goes red.
func TestGitletIsAskedInPagesItAnswers(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	code := &gitletStatuses{statuses: map[string]gitlet.RepoStatus{}}
	for i := range gitlet.MaxRepoStatusIDs + 1 {
		id := uuid.New()
		code.statuses[id.String()] = gitlet.RepoStatusActive
		putTrust(t, fleet, ceoSeat, coord.RepoConfigGitletKey(id), i)
	}
	removed, err := sweepPurgedRepoTrusts(t.Context(), fleet, code.reader)
	if err != nil || removed != 0 {
		t.Fatalf("the sweep of %d live repositories removed %d (%v), want none", gitlet.MaxRepoStatusIDs+1,
			removed, err)
	}
	if len(code.asked) != 2 {
		t.Errorf("Gitlet was asked %d times, want two pages", len(code.asked))
	}
}
