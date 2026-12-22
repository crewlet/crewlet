package builtin

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// PushMirrorOf is the URL repo's push mirror pushes to, "" for a repository
// with none, READ AS THE TURN'S SEAT reads it and for whom the turn works, as
// `code_get_repo` shows it: an address the seat may not read is an error
// here, never an answer. An error too where the name is another repository's
// now, whose mirror is not the granted one's.
//
// The first page of the repository's refs, which carries its detail, so it is
// the turn's resolution of the name where the turn has none yet
// ([CodeDeps.repoRead]), and read again where it has.
func (d CodeDeps) PushMirrorOf(ctx context.Context, turn *turnctx.Turn, repo sandbox.RunRepo) (string, error) {
	const tool = CodeCheckoutTool
	if !d.serves() {
		return "", errors.New("builtin: this node reads no repository on Gitlet")
	}
	c, refusal := d.callerOn(ctx, turn, tool, authz.ActionCodeRead)
	if refusal != nil {
		return "", &RefusedCheckout{Result: *refusal}
	}
	q := gitlet.ReadQuery{Kind: gitlet.ReadRefs, Limit: 1}
	resolved, answer, refusal := d.repoRead(ctx, turn, tool, c, repo.Repo, &q)
	if refusal != nil {
		return "", &RefusedCheckout{Result: *refusal}
	}
	if answer == nil {
		q.Repo, q.Fresh = resolved.Name, seatRead
		read, err := d.read(ctx, c, q)
		if err != nil {
			return "", &RefusedCheckout{Result: d.failed(ctx, turn, tool, c.asker, resolved, err)}
		}
		answer = &read
	}
	switch {
	case answer.Repo == nil:
		return "", fmt.Errorf("builtin: Gitlet answered repository %s with no detail", repo.Repo)
	case answer.Repo.ID != repo.RepoID:
		return "", fmt.Errorf("builtin: %s names another repository now than the one the run was given", repo.Repo)
	case answer.Repo.Remotes.MirrorTo == nil:
		return "", nil
	}
	return answer.Repo.Remotes.MirrorTo.URL, nil
}
