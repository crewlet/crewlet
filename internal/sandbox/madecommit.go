package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/shellword"
)

const (
	// madeCommitWait bounds one box's search, in the box as well: a walk of a
	// large workspace takes well under a second, and the events it is asked for
	// wait on it.
	madeCommitWait = 5 * time.Second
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
// builtin/history.c, builtin/replay.c, git-filter-branch.sh). A move to a commit
// made elsewhere is worded otherwise: a checkout, a reset, a rebase's start and
// finish, any fast-forward.
var (
	createdLog = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:commit(?: \((?:initial|amend|merge|cherry-pick|rebase)\))?|am|` +
			`(?:rebase|pull(?: .*?)?) \((?:pick|reword|edit|squash|fixup|merge|continue)\)):(?: |$)`)
	})
	// pickedLog is a cherry-pick or a revert, whose fast-forward is logged with
	// that word WHOLE in its subject's place: a subject holding it is a commit's.
	pickedLog = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:cherry-pick|revert):(?: (.*))?$`)
	})
	mergedLog = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:merge|pull)(?: .*)?: (?:Merge made by the '[^']*' strategy\.|In-index merge)$`)
	})
	rewroteLog = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:(?:reword|split|fixup): updating .|replay --(?:onto|advance|revert)\b|` +
			`filter-branch: rewrite$)`)
	})
)

// createdHere reports whether text, a log entry's, is one git writes for a
// commit it created.
func createdHere(text string) bool {
	if picked := pickedLog().FindStringSubmatch(text); picked != nil {
		return picked[1] != "fast-forward"
	}
	return createdLog().MatchString(text) || mergedLog().MatchString(text) || rewroteLog().MatchString(text)
}

// MadeCommits is those of ids, whole commit ids, created in a checkout under
// box's workspace, by git's own log of what each ref was moved to. An error says
// that of the rest it could not be told.
//
// THE LOG, NEVER A REMOTE-TRACKING BRANCH: a shallow or a single-branch clone
// records none for a branch it pushes, and a run that only checked the branch
// out holds one. No git runs in the box, so no repository's configuration is
// honoured and a partial clone fetches nothing. NOTHING THIS CAN TELL was made in a
// checkout removed since, one that keeps no text log (core.logAllRefUpdates off, a
// reftable repository), or one whose repository is outside the workspace or not in
// a .git (a bare clone's worktrees). The box's words are a run's, and decide only
// which of its own seat's runs hears of a commit.
func MadeCommits(ctx context.Context, box Sandbox, ids []string) ([]string, error) {
	for _, id := range ids {
		if !gitref.ValidOID(id) {
			return nil, errors.New("sandbox: a commit is asked about by its whole id")
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	res, err := box.Exec(ctx, BoundedInBox(madeCommitSearch(Workspace(box.Home()), ids), madeCommitWait),
		ExecOptions{TimeoutSec: madeCommitWait.Seconds()})
	switch {
	case err != nil:
		return nil, fmt.Errorf("sandbox: search the box's checkouts for a commit: %w", err)
	case res.ExitCode == madeCommitNoWorkspace:
		return nil, nil
	case res.ExitCode != 0:
		return nil, fmt.Errorf("sandbox: the search of the box's checkouts for a commit exited %d", res.ExitCode)
	}
	var made []string
	partial := len(res.Stdout) >= madeCommitBytes // cut, so what follows is not known
	for line := range strings.Lines(res.Stdout) {
		partial = partial || line == madeCommitPartial+"\n"
		moved, text, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if to := strings.Fields(moved); ok && len(to) > 1 && slices.Contains(ids, to[1]) && createdHere(text) &&
			!slices.Contains(made, to[1]) {
			made = append(made, to[1])
		}
	}
	if partial && len(made) < len(ids) {
		return made, errors.New("sandbox: the search of the box's checkouts for a commit could not look everywhere")
	}
	return made, nil
}

// madeCommitSearch prints every log line of the checkouts under workspace that
// moves a ref to one of ids: in each repository's own logs, its worktrees' and,
// however deep, its submodules'. Dependency stores are passed over, a checkout's
// files are never entered below its git directory, nor its objects, told from a
// submodule of that name by their pack directory. `find` picks the files, plain
// ones alone, so a pipe among them holds no grep up, and -a has a log with a NUL
// read as the text it is. Each script reaches its shell by the environment, since
// one is quoted inside another; a batch that could not run is said, never read as no
// match ([shellword.OverFound]).
func madeCommitSearch(workspace string, ids []string) string {
	var named strings.Builder
	for _, id := range ids {
		named.WriteString(` -e " ` + id + ` "`)
	}
	return `cd ` + shellword.Quote(workspace) + ` 2>/dev/null || exit ` + fmt.Sprint(madeCommitNoWorkspace) + `
command -v find >/dev/null && command -v grep >/dev/null && command -v xargs >/dev/null || exit 127
LC_ALL=C; export LC_ALL
crlines='grep -haF` + named.String() + ` -- "$@" || [ $? = 1 ]'; export crlines
crlogs='` + shellword.OverFound(`find "$@" -type d -name objects -exec test -d {}/pack \; -prune -o -type f \( -path "*/logs/HEAD" -o -path "*/logs/refs/*" \) -print0`,
		`sh -c "$crlines" _`) + `'; export crlogs
{ ` + shellword.OverFound(`find . -maxdepth `+fmt.Sprint(madeCommitDepth)+` -type d \( -name node_modules -o -name .venv -o -name venv -o -name .cache -o -name __pycache__ \) -prune -o -type d -name .git -prune -print0`,
		`sh -c 'eval "$crlogs"' _`) + ` 2>/dev/null || echo ` + madeCommitPartial + `; } | head -c ` + fmt.Sprint(madeCommitBytes)
}
