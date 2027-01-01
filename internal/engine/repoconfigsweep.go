package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/maintenance"
)

// clearRemovedRepoConfigTrusts drops the repository config trusts of every
// seat next no longer has; only the fleet's company clears. A trust is
// removed at the version read, so one rewritten since is left to the next
// apply.
func (e *Engine) clearRemovedRepoConfigTrusts(ctx context.Context, pass *clearing) {
	next := pass.next
	if next == nil || next.Org == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if !pass.current(ctx) {
		return
	}
	trusts := e.backends.Fleet
	all, err := trusts.ListRepoConfigTrusts(ctx)
	if pass.unanswered(err) {
		return
	}
	if err != nil {
		log.WarnContext(ctx, "repo_config_trusts_not_swept", "error", err.Error(),
			"detail", "a removed seat's repository config trusts are dropped by the next apply")
		return
	}
	for _, t := range all {
		if next.Org.AgentSeatByID(t.Seat) != nil {
			continue
		}
		if _, err := trusts.DeleteRepoConfigTrust(ctx, t.Ref(), t.Version); pass.unanswered(err) {
			return
		} else if err != nil {
			log.WarnContext(ctx, "repo_config_trust_not_dropped", "seat", t.Seat.String(),
				"repo_key", t.RepoKey, "digest", t.Digest, "error", err.Error())
		}
	}
}

// repoStatuses is Gitlet as the trust sweep asks it: the estate's
// [estate.CodeSeam], which reaches a data node from any node.
type repoStatuses interface {
	RepoStatusesOf(ctx context.Context, q gitlet.RepoStatusQuery) (map[string]gitlet.RepoStatus, error)
}

// errNoCodeHosted is the sweep's answer where the company hosts no code: no
// repository is purged then, so nothing is due.
var errNoCodeHosted = errors.New("engine: the company hosts no code")

// repoConfigTrustJobs is the maintenance sweep of the trusts of Gitlet
// repositories gone for good (see [sweepPurgedRepoTrusts]).
func (e *Engine) repoConfigTrustJobs() []maintenance.Job {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	trusts := e.backends.Fleet
	return []maintenance.Job{{
		Name: "repo_config_trusts", Scope: maintenance.Fleet,
		Run: func(ctx context.Context, _, _ time.Time) (int64, error) {
			return sweepPurgedRepoTrusts(ctx, trusts, e.repoStatusReader)
		},
	}}
}

// repoStatusReader is the router's code seam, asked at each sweep: a node
// starts and stops serving Gitlet with the company's revision.
func (e *Engine) repoStatusReader() (repoStatuses, error) {
	if seam, ok := OperatorCode(e); ok {
		return seam, nil
	}
	if err := e.CodeUnserved(); !errors.Is(err, ErrCodeNotHosted) {
		return nil, fmt.Errorf("engine: this node does not serve Gitlet now (%w)", err)
	}
	return nil, errNoCodeHosted
}

// sweepPurgedRepoTrusts removes every trust of a Gitlet repository whose purge
// has begun or whose row is gone, reporting how many went. A deleted one keeps
// its trusts: a restore brings back the same id.
//
// GONE IS GITLET'S DEFINITE ANSWER, never a read that failed: the trusts are
// listed first and Gitlet is read linearizably after, so a repository a
// listed trust names was created before the read and is never missing from
// it; a read that fails drops nothing. Each trust goes at the version listed.
func sweepPurgedRepoTrusts(ctx context.Context, trusts coord.RepoConfigTrusts,
	code func() (repoStatuses, error)) (int64, error) {

	all, err := trusts.ListRepoConfigTrusts(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: list the repository config trusts: %w", err)
	}
	var ids []string
	named := map[string]bool{}
	for _, t := range all {
		if id, ok := gitletRepoOf(t.RepoKey); ok && !named[id] {
			named[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	reader, err := code()
	switch {
	case errors.Is(err, errNoCodeHosted):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("engine: no trust of a Gitlet repository is swept: %w", err)
	}
	held := make(map[string]gitlet.RepoStatus, len(ids))
	for page := range slices.Chunk(ids, gitlet.MaxRepoStatusIDs) {
		statuses, err := reader.RepoStatusesOf(ctx, gitlet.RepoStatusQuery{IDs: page})
		if err != nil {
			return 0, fmt.Errorf("engine: read which Gitlet repositories remain; no trust is swept: %w", err)
		}
		for id, s := range statuses {
			held[id] = s
		}
	}
	var removed int64
	var errs []error
	for _, t := range all {
		id, ok := gitletRepoOf(t.RepoKey)
		if !ok {
			continue
		}
		if s, found := held[id]; found && s != gitlet.RepoStatusPurging {
			continue
		}
		gone, err := trusts.DeleteRepoConfigTrust(ctx, t.Ref(), t.Version)
		if err != nil {
			errs = append(errs, fmt.Errorf("engine: drop seat %s's trust of %s: %w", t.Seat, t.RepoKey, err))
			continue
		}
		if gone {
			removed++
			log.InfoContext(ctx, "repo_config_trust_swept", "seat", t.Seat.String(), "repo_key", t.RepoKey,
				"harness", string(t.Harness), "digest", t.Digest, "detail", "its Gitlet repository is purged")
		}
	}
	return removed, errors.Join(errs...)
}

// gitletRepoOf is the Gitlet repository id a trust's key names, false for a
// remote's key.
func gitletRepoOf(repoKey string) (string, bool) {
	id, ok := strings.CutPrefix(repoKey, coord.RepoConfigGitletPrefix)
	if !ok {
		return "", false
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", false
	}
	return id, true
}
