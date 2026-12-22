package sandbox_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// shellBox is a box whose commands this machine's own shell runs.
type shellBox struct {
	sandbox.Sandbox
	home string
}

func (b shellBox) Home() string { return b.home }

func (b shellBox) Exec(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", cmd).Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return sandbox.ExecResult{ExitCode: exit.ExitCode(), Stdout: string(out)}, nil
	}
	return sandbox.ExecResult{Stdout: string(out)}, err
}

// madeRig is a forge's repository, somebody else's clone of it holding a branch
// ahead of main, and a box's checkout.
type madeRig struct {
	git                   *gittest.Client
	box                   shellBox
	forge, theirs, repo   string
	base, ahead, diverged string // theirs: main's first commit, one on it, another on it
}

func newMadeRig(t *testing.T, git *gittest.Client) *madeRig {
	t.Helper()
	r := &madeRig{git: git, forge: t.TempDir(), box: shellBox{home: t.TempDir()}}
	r.theirs = git.Init(t)
	r.base = git.Commit(t, r.theirs, map[string]string{"a": "1\n"}, "base")
	git.Run(t, r.forge, "init", "-q", "--bare")
	git.Run(t, r.theirs, "remote", "add", "origin", "file://"+r.forge)
	git.Run(t, r.theirs, "checkout", "-q", "-b", "ahead")
	r.ahead = git.Commit(t, r.theirs, map[string]string{"b": "theirs\n"}, "theirs, ahead")
	git.Run(t, r.theirs, "checkout", "-q", "-b", "diverged", r.base)
	r.diverged = git.Commit(t, r.theirs, map[string]string{"c": "theirs\n"}, "feat: fast-forward the clock")
	git.Run(t, r.theirs, "push", "-q", "origin", "main", "ahead", "diverged")
	r.repo = r.clone(t, "repo")
	return r
}

// clone is a checkout of the forge's main under the box's workspace at name.
func (r *madeRig) clone(t *testing.T, name string, args ...string) string {
	t.Helper()
	at := filepath.Join(sandbox.Workspace(r.box.home), name)
	r.git.Run(t, "", append(append([]string{"clone", "-q"}, args...), "file://"+r.forge, at)...)
	return at
}

func (r *madeRig) run(t *testing.T, args ...string) { t.Helper(); r.git.Run(t, r.repo, args...) }

func (r *madeRig) head(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(r.git.Run(t, r.repo, "rev-parse", "HEAD"))
}

// own commits content of the box's own to path.
func (r *madeRig) own(t *testing.T, path, subject string) string {
	t.Helper()
	return r.git.Commit(t, r.repo, map[string]string{path: "mine\n"}, subject)
}

// todo rebases onto the diverged branch, each pick after the first made verb.
func (r *madeRig) todo(t *testing.T, verb string) string {
	t.Helper()
	r.own(t, "d", "one")
	r.own(t, "e", "two")
	r.git = r.git.Env("GIT_SEQUENCE_EDITOR=sed -i '2s/^pick/"+verb+"/'", "GIT_EDITOR=true")
	r.run(t, "rebase", "-q", "-i", "origin/diverged")
	return r.head(t)
}

// conflicted leaves verb stopped on a conflict with theirs, resolved and staged.
func (r *madeRig) conflicted(t *testing.T, verb string) {
	t.Helper()
	r.own(t, "c", "mine, in the way")
	if _, _, err := r.git.Try(t, r.repo, nil, verb, "origin/diverged"); err == nil {
		t.Fatalf("git %s met no conflict", verb)
	}
	if err := os.WriteFile(filepath.Join(r.repo, "c"), []byte("both\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.run(t, "add", "-A")
}

// A COMMIT IS A RUN'S WHERE ITS BOX CREATED IT, however git came to create it, and
// NOT where the box only moved to it: cloned, fetched, checked out, reset or
// fast-forwarded to, which another run of the seat may have done to the very
// commit. Held on the git the suite pins and on the oldest a box may run, since
// the texts are git's own.
//
// Mutation: ask for the action alone, for a remote-tracking branch, or refuse
// every subject that holds "fast-forward", and a case goes red.
func TestACommitIsTheBoxsThatCreatedIt(t *testing.T) {
	t.Parallel()
	created := map[string]func(t *testing.T, r *madeRig) string{
		"a commit": func(t *testing.T, r *madeRig) string { return r.own(t, "d", "mine") },
		"a commit since amended": func(t *testing.T, r *madeRig) string {
			first := r.own(t, "d", "mine")
			r.run(t, "commit", "-q", "--amend", "-m", "again")
			return first
		},
		"an amend of theirs": func(t *testing.T, r *madeRig) string {
			r.run(t, "checkout", "-q", "ahead")
			r.run(t, "commit", "-q", "--amend", "-m", "again")
			return r.head(t)
		},
		"a repository's first": func(t *testing.T, r *madeRig) string {
			r.repo = filepath.Join(sandbox.Workspace(r.box.home), "group", "fresh")
			r.git.Run(t, "", "init", "-q", r.repo)
			return r.own(t, "d", "mine")
		},
		"a merge": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "merge", "-q", "--no-edit", "origin/ahead")
			return r.head(t)
		},
		"a merge that had to be none": func(t *testing.T, r *madeRig) string {
			r.run(t, "merge", "-q", "--no-ff", "--no-edit", "origin/ahead")
			return r.head(t)
		},
		"a merge concluded by hand": func(t *testing.T, r *madeRig) string {
			r.conflicted(t, "merge")
			r.run(t, "commit", "-q", "--no-edit")
			return r.head(t)
		},
		"a pull that merged": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "pull", "-q", "--no-rebase", "--no-edit", "origin", "ahead")
			return r.head(t)
		},
		"a pull that rebased": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "pull", "-q", "--rebase", "origin", "ahead")
			return r.head(t)
		},
		"a cherry-pick of a subject naming a fast-forward": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "cherry-pick", "origin/diverged")
			return r.head(t)
		},
		"a cherry-pick concluded by hand": func(t *testing.T, r *madeRig) string {
			r.conflicted(t, "cherry-pick")
			r.run(t, "commit", "-q", "--no-edit")
			return r.head(t)
		},
		"a revert": func(t *testing.T, r *madeRig) string {
			r.run(t, "checkout", "-q", "ahead")
			r.run(t, "revert", "--no-edit", "HEAD")
			return r.head(t)
		},
		"a patch applied": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			patch := r.git.Run(t, r.repo, "format-patch", "--stdout", "-1", "origin/diverged")
			if _, stderr, err := r.git.Try(t, r.repo, strings.NewReader(patch), "am", "-q"); err != nil {
				t.Fatalf("git am: %v\n%s", err, stderr)
			}
			return r.head(t)
		},
		"a rebase's pick":   func(t *testing.T, r *madeRig) string { return r.todo(t, "pick") },
		"a rebase's reword": func(t *testing.T, r *madeRig) string { return r.todo(t, "reword") },
		"a rebase's squash": func(t *testing.T, r *madeRig) string { return r.todo(t, "squash") },
		"a rebase's fixup":  func(t *testing.T, r *madeRig) string { return r.todo(t, "fixup") },
		"a rebase by patches": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "rebase", "-q", "--apply", "origin/diverged")
			return r.head(t)
		},
		"a rebase gone on with": func(t *testing.T, r *madeRig) string {
			r.conflicted(t, "rebase")
			r.git = r.git.Env("GIT_EDITOR=true")
			r.run(t, "rebase", "--continue")
			return r.head(t)
		},
		"a commit in a worktree outside the workspace": func(t *testing.T, r *madeRig) string {
			tree := filepath.Join(t.TempDir(), "tree")
			r.run(t, "worktree", "add", "-q", tree, "-b", "side")
			r.repo = tree
			return r.own(t, "d", "mine")
		},
		"a commit on no branch, in a worktree outside the workspace": func(t *testing.T, r *madeRig) string {
			tree := filepath.Join(t.TempDir(), "tree")
			r.run(t, "worktree", "add", "-q", "--detach", tree)
			r.repo = tree
			return r.own(t, "d", "mine")
		},
		"a commit pushed from a shallow clone": func(t *testing.T, r *madeRig) string {
			r.repo = r.clone(t, "shallow", "--depth=1")
			r.run(t, "checkout", "-q", "-b", "feat")
			sha := r.own(t, "d", "mine")
			r.run(t, "push", "-q", "origin", "feat")
			return sha
		},
	}
	moved := map[string]func(t *testing.T, r *madeRig) string{
		"a clone's tip": func(_ *testing.T, r *madeRig) string { return r.base },
		"a fetch": func(t *testing.T, r *madeRig) string {
			r.run(t, "fetch", "-q", "origin", "ahead:mirror")
			return r.ahead
		},
		"a checkout": func(t *testing.T, r *madeRig) string {
			r.run(t, "checkout", "-q", "ahead")
			return r.ahead
		},
		"a reset": func(t *testing.T, r *madeRig) string {
			r.run(t, "reset", "-q", "--hard", "origin/ahead")
			return r.ahead
		},
		"a merge that fast-forwarded": func(t *testing.T, r *madeRig) string {
			r.run(t, "merge", "-q", "--ff-only", "origin/ahead")
			return r.ahead
		},
		"a pull that fast-forwarded": func(t *testing.T, r *madeRig) string {
			r.run(t, "pull", "-q", "--ff-only", "origin", "ahead")
			return r.ahead
		},
		"a pull that rebased nothing": func(t *testing.T, r *madeRig) string {
			r.run(t, "pull", "-q", "--rebase", "origin", "ahead")
			return r.ahead
		},
		"a cherry-pick that fast-forwarded": func(t *testing.T, r *madeRig) string {
			r.run(t, "cherry-pick", "--ff", "origin/diverged")
			return r.diverged
		},
		"a rebase's start": func(t *testing.T, r *madeRig) string {
			r.own(t, "d", "mine")
			r.run(t, "rebase", "-q", "origin/ahead")
			return r.ahead
		},
		"a rebase that only fast-forwarded": func(t *testing.T, r *madeRig) string {
			r.run(t, "rebase", "-q", "origin/ahead")
			return r.ahead
		},
		"a rebase's step that fast-forwarded": func(t *testing.T, r *madeRig) string {
			r.run(t, "checkout", "-q", "ahead")
			r.git = r.git.Env("GIT_SEQUENCE_EDITOR=sed -i '1i exec true'", "GIT_EDITOR=true")
			r.run(t, "rebase", "-q", "-i", r.base)
			if got := r.head(t); got != r.ahead {
				t.Fatalf("the rebase made %s of %s", got, r.ahead)
			}
			return r.ahead
		},
	}
	// `git history` is newer than the oldest git a box may run.
	const pinned = "pinned"
	latest := map[string]func(t *testing.T, r *madeRig) string{
		"a reword of history": func(t *testing.T, r *madeRig) string {
			was := r.own(t, "d", "mine")
			r.git = r.git.Env("GIT_EDITOR=sed -i '1s/^/again: /'")
			r.run(t, "history", "reword", "HEAD")
			if r.head(t) == was {
				t.Fatal("the reword made no commit")
			}
			return r.head(t)
		},
	}
	gits := map[string]func(testing.TB) *gittest.Client{
		pinned:         func(t testing.TB) *gittest.Client { return gittest.NewClient(t) },
		"client floor": func(t testing.TB) *gittest.Client { return gittest.NewClientWith(t, gittest.ClientFloor(t)) },
	}
	for on, git := range gits {
		for want, cases := range map[bool]map[string]func(*testing.T, *madeRig) string{true: created, false: moved} {
			if want && on == pinned {
				cases = maps.Clone(cases)
				maps.Copy(cases, latest)
			}
			for name, act := range cases {
				t.Run(on+"/"+name, func(t *testing.T) {
					t.Parallel()
					r := newMadeRig(t, git(t))
					id := act(t, r)
					if got, err := sandbox.MadeCommit(t.Context(), r.box, id); err != nil || got != want {
						log, _, _ := r.git.Try(t, r.repo, nil, "reflog")
						t.Errorf("the box made it: %v, %v, want %v; its log:\n%s", got, err, want, log)
					}
				})
			}
		}
	}
}

// A BOX THAT DID NOT ANSWER IS NO "NO": the run it is of may have made the commit,
// so the caller is told. A box with no workspace yet has made nothing.
//
// Mutation: read a search that failed as one that found nothing, a cut
// answer as a whole one, or ask for less than a whole id, and this goes red.
func TestABoxThatDidNotAnswerForACommitIsNoNo(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("a", 40)
	if made, err := sandbox.MadeCommit(t.Context(), shellBox{home: t.TempDir()}, id); made || err != nil {
		t.Errorf("a box with no workspace = %v, %v, want no", made, err)
	}
	for name, box := range map[string]answerBox{
		"timed out":                    {res: sandbox.ExecResult{ExitCode: 124}},
		"unreachable":                  {err: errors.New("the box is gone")},
		"that could look only in part": {res: sandbox.ExecResult{Stdout: "partial\n"}},
		"whose answer was cut": {res: sandbox.ExecResult{Stdout: strings.Repeat(
			strings.Repeat("0", 40)+" "+id+" a <a@example.com> 1 +0000\tcheckout: moving from main to feat\n", 1000)[:64<<10]}},
	} {
		if _, err := sandbox.MadeCommit(t.Context(), box, id); err == nil {
			t.Errorf("a box %s answered no", name)
		}
	}
	for _, short := range []string{"", id[:12], id + "; true", strings.ToUpper(id)} {
		if _, err := sandbox.MadeCommit(t.Context(), answerBox{}, short); err == nil {
			t.Errorf("%q was asked about as a commit", short)
		}
	}
}

// answerBox answers every command the same.
type answerBox struct {
	sandbox.Sandbox
	res sandbox.ExecResult
	err error
}

func (answerBox) Home() string { return "/home/box" }

func (b answerBox) Exec(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return b.res, b.err
}
