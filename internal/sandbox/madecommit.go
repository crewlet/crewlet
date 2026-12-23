package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/shellword"
)

const (
	// madeCommitSeconds bounds one box's search: a walk of a large workspace
	// takes well under a second, and the event it is asked for waits on it.
	madeCommitSeconds = 5
	// madeCommitBytes bounds what a box answers: a commit is in a handful of
	// log lines, one per branch and worktree that came to it.
	madeCommitBytes = 64 << 10
	// madeCommitDepth is how deep below the workspace a checkout is found: a
	// repository, or one in a directory of repositories, and its nested ones.
	madeCommitDepth = 6
	// madeCommitNoWorkspace is the search's own exit for a box with no workspace.
	madeCommitNoWorkspace = 4
	// madeCommitPartial is the line of a search that could not look everywhere,
	// which answers for a commit it found and for no other.
	madeCommitPartial = "partial"
)

// The texts git logs for a ref moved to a commit it has just CREATED there
// (builtin/commit.c, sequencer.c, builtin/am.c, builtin/merge.c,
// builtin/history.c). A move to a commit made elsewhere is worded otherwise: a
// checkout, a reset, a rebase's start and finish, any fast-forward.
var (
	createdLog = regexp.MustCompile(`^(?:commit(?: \((?:initial|amend|merge|cherry-pick)\))?|am|` +
		`(?:rebase|pull(?: .*?)?) \((?:pick|reword|edit|squash|fixup|merge|continue)\)):(?: |$)`)
	// pickedLog is a cherry-pick or a revert, whose fast-forward is logged with
	// that word WHOLE in its subject's place: a subject holding it is a commit's.
	pickedLog  = regexp.MustCompile(`^(?:cherry-pick|revert):(?: (.*))?$`)
	mergedLog  = regexp.MustCompile(`^(?:merge|pull)(?: .*)?: (?:Merge made by the '[^']*' strategy\.|In-index merge)$`)
	rewroteLog = regexp.MustCompile(`^(?:reword|split): updating .`)
)

// createdHere reports whether text, a log entry's, is one git writes for a
// commit it created.
func createdHere(text string) bool {
	if picked := pickedLog.FindStringSubmatch(text); picked != nil {
		return picked[1] != "fast-forward"
	}
	return createdLog.MatchString(text) || mergedLog.MatchString(text) || rewroteLog.MatchString(text)
}

// MadeCommit reports whether commit id was created in a checkout under box's
// workspace, by git's own log of what each ref was moved to.
//
// THE LOG, NEVER A REMOTE-TRACKING BRANCH: a shallow or a single-branch clone
// records none for a branch it pushes, and a run that only checked the branch
// out holds one. No git runs in the box, so no repository's configuration is
// honoured and a partial clone fetches nothing. NOTHING THIS CAN TELL was made in a
// checkout that keeps no text log (core.logAllRefUpdates off, a reftable
// repository), or whose repository is outside the workspace or not in a .git (a
// bare clone's worktrees). The box prints the lines naming id and this process
// reads them: its words are a run's, and decide only which of its own seat's runs
// hears of the commit.
func MadeCommit(ctx context.Context, box Sandbox, id string) (bool, error) {
	if !gitref.ValidOID(id) {
		return false, errors.New("sandbox: a commit is asked about by its whole id")
	}
	res, err := box.Exec(ctx, madeCommitSearch(Workspace(box.Home()), id), ExecOptions{TimeoutSec: madeCommitSeconds})
	switch {
	case err != nil:
		return false, fmt.Errorf("sandbox: search the box's checkouts for a commit: %w", err)
	case res.ExitCode == madeCommitNoWorkspace:
		return false, nil
	case res.ExitCode != 0:
		return false, fmt.Errorf("sandbox: the search of the box's checkouts for a commit exited %d", res.ExitCode)
	}
	partial := len(res.Stdout) >= madeCommitBytes // cut, so what follows is not known
	for line := range strings.Lines(res.Stdout) {
		partial = partial || line == madeCommitPartial+"\n"
		moved, text, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if to := strings.Fields(moved); ok && len(to) > 1 && to[1] == id && createdHere(text) {
			return true, nil
		}
	}
	if partial {
		return false, errors.New("sandbox: the search of the box's checkouts for a commit could not look everywhere")
	}
	return false, nil
}

// madeCommitSearch prints every log line of the checkouts under workspace that
// moves a ref to id. Dependency stores are passed over, and a checkout's own
// files are never entered below its git directory. Its log names each worktree's
// and submodule's beside its own.
func madeCommitSearch(workspace, id string) string {
	return `cd ` + shellword.Quote(workspace) + ` 2>/dev/null || exit ` + fmt.Sprint(madeCommitNoWorkspace) + `
command -v find >/dev/null && command -v grep >/dev/null || exit 127
LC_ALL=C; export LC_ALL
{ find . -maxdepth ` + fmt.Sprint(madeCommitDepth) + ` -type d \( -name node_modules -o -name .venv -o -name venv -o -name .cache -o -name __pycache__ \) -prune -o -type d -name .git -prune -exec sh -c '
id=$1; shift
for at; do
  for logs in "$at"/logs "$at"/worktrees/*/logs "$at"/modules/*/logs "$at"/modules/*/*/logs; do
    if [ -d "$logs" ] && [ ! -L "$logs" ]; then grep -rhF -- " $id " "$logs"; fi
  done
done
:' sh ` + id + ` {} + 2>/dev/null || echo ` + madeCommitPartial + `; } | head -c ` + fmt.Sprint(madeCommitBytes)
}
