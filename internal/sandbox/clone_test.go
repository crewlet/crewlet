package sandbox_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// cloneBase is the commit the cases' repositories are given at.
const cloneBase = "0123456789abcdef0123456789abcdef01234567"

// cloned is a repository an executor is given, valid by its grammar.
func cloned() sandbox.RunRepo {
	return sandbox.RunRepo{
		Repo: "web", RepoID: "0190d8f0-0000-7000-8000-00000000000a", Base: cloneBase,
		Branch: "seats/swe/ENG-7", Access: sandbox.RepoWrite, Paths: []string{"src", "docs"},
	}
}

// checked is the repository a check's box is given: its one commit, on no
// branch, to read.
func checked() sandbox.RunRepo {
	r := cloned()
	r.Branch, r.Access = "", sandbox.RepoRead
	return r
}

// THE BOX'S GIT IS HELD TO THE CLIENT FLOOR: sandbox spells it as text, since
// it imports nothing of Gitlet, and this holds it to gitproc's.
//
// Mutation: spell the floor 2.39.0 — red.
func TestTheSandboxClientFloorIsGitprocs(t *testing.T) {
	t.Parallel()
	if got, want := sandbox.ClientGitFloor, gitproc.ClientMinVersion.String(); got != want {
		t.Fatalf("sandbox.ClientGitFloor is %s and gitproc.ClientMinVersion %s: a box would be held to "+
			"another floor than every other client of Gitlet", got, want)
	}
}

// A RUN REPOSITORY IS HELD TO ITS GRAMMAR, the one every reader of a run's
// grants takes: a repository name of either form, a canonical id, a base empty
// or a whole commit, a branch git and Gitlet both take, a known access, and a
// cone of clean directories inside the repository — relative, no "." or ".."
// component, no control character, no space at either end (git trims one),
// valid UTF-8, at most MaxConePathBytes each and MaxConePaths in all.
//
// Mutation: drop the space rule — " src" is taken, red.
func TestARunRepoIsHeldToItsGrammar(t *testing.T) {
	t.Parallel()
	with := func(edit func(*sandbox.RunRepo)) sandbox.RunRepo {
		r := cloned()
		edit(&r)
		return r
	}
	for _, r := range []sandbox.RunRepo{
		cloned(),
		with(func(r *sandbox.RunRepo) { r.Repo = "swe.notes" }),
		with(func(r *sandbox.RunRepo) { r.Base = "" }),
		with(func(r *sandbox.RunRepo) { r.Access = sandbox.RepoRead }),
		with(func(r *sandbox.RunRepo) { r.Paths = nil }),
		with(func(r *sandbox.RunRepo) {
			r.Paths = []string{"a/b/c", "dir with 'quote'", "[odd]", "!bang", "über", "a b",
				strings.Repeat("x", sandbox.MaxConePathBytes)}
		}),
		with(func(r *sandbox.RunRepo) { r.Paths = make([]string, sandbox.MaxConePaths); fill(r.Paths) }),
	} {
		if err := r.ValidateFor(sandbox.CloneCoding); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for name, r := range map[string]sandbox.RunRepo{
		"a name in upper case":       with(func(r *sandbox.RunRepo) { r.Repo = "Web" }),
		"a name ending .git":         with(func(r *sandbox.RunRepo) { r.Repo = "web.git" }),
		"an id in upper case":        with(func(r *sandbox.RunRepo) { r.RepoID = strings.ToUpper(r.RepoID) }),
		"an id with no hyphens":      with(func(r *sandbox.RunRepo) { r.RepoID = strings.ReplaceAll(r.RepoID, "-", "") }),
		"the nil id":                 with(func(r *sandbox.RunRepo) { r.RepoID = "00000000-0000-0000-0000-000000000000" }),
		"an abbreviated base":        with(func(r *sandbox.RunRepo) { r.Base = cloneBase[:12] }),
		"a base in upper case":       with(func(r *sandbox.RunRepo) { r.Base = strings.ToUpper(cloneBase) }),
		"the zero base":              with(func(r *sandbox.RunRepo) { r.Base = strings.Repeat("0", 40) }),
		"a branch git refuses":       with(func(r *sandbox.RunRepo) { r.Branch = "a..b" }),
		"a branch that is an option": with(func(r *sandbox.RunRepo) { r.Branch = "-b" }),
		"no branch":                  with(func(r *sandbox.RunRepo) { r.Branch = "" }),
		"an unknown access":          with(func(r *sandbox.RunRepo) { r.Access = "admin" }),
		"an empty path":              with(func(r *sandbox.RunRepo) { r.Paths = []string{""} }),
		"an absolute path":           with(func(r *sandbox.RunRepo) { r.Paths = []string{"/src"} }),
		"a trailing slash":           with(func(r *sandbox.RunRepo) { r.Paths = []string{"src/"} }),
		"a doubled slash":            with(func(r *sandbox.RunRepo) { r.Paths = []string{"a//b"} }),
		"a dot component":            with(func(r *sandbox.RunRepo) { r.Paths = []string{"a/./b"} }),
		"the root":                   with(func(r *sandbox.RunRepo) { r.Paths = []string{"."} }),
		"a parent":                   with(func(r *sandbox.RunRepo) { r.Paths = []string{".."} }),
		"a path out":                 with(func(r *sandbox.RunRepo) { r.Paths = []string{"../up"} }),
		"a path out halfway":         with(func(r *sandbox.RunRepo) { r.Paths = []string{"a/../../up"} }),
		"a newline":                  with(func(r *sandbox.RunRepo) { r.Paths = []string{"a\nb"} }),
		"a NUL":                      with(func(r *sandbox.RunRepo) { r.Paths = []string{"a\x00b"} }),
		"a tab":                      with(func(r *sandbox.RunRepo) { r.Paths = []string{"a\tb"} }),
		"a DEL":                      with(func(r *sandbox.RunRepo) { r.Paths = []string{"a\x7fb"} }),
		"a leading space":            with(func(r *sandbox.RunRepo) { r.Paths = []string{" src"} }),
		"a trailing space":           with(func(r *sandbox.RunRepo) { r.Paths = []string{"src "} }),
		"invalid UTF-8":              with(func(r *sandbox.RunRepo) { r.Paths = []string{"a\xffb"} }),
		"a path past its bound": with(func(r *sandbox.RunRepo) {
			r.Paths = []string{strings.Repeat("x", sandbox.MaxConePathBytes+1)}
		}),
		"a cone past its bound": with(func(r *sandbox.RunRepo) { r.Paths = make([]string, sandbox.MaxConePaths+1); fill(r.Paths) }),
	} {
		if err := r.ValidateFor(sandbox.CloneCoding); err == nil {
			t.Errorf("%s was taken: %+v", name, r)
		}
	}
}

// A RUN REPOSITORY IS HELD TO ITS PURPOSE: an executor's works on a branch;
// a check's is one commit — a base, no branch, read access, since its box's
// credential never pushes. A value a purpose does not read is refused, never
// ignored, and so is a purpose this build does not know.
//
// Mutation: take a check's repository with a branch — "a check on a branch"
// is taken, red.
func TestARunRepoIsHeldToItsPurpose(t *testing.T) {
	t.Parallel()
	with := func(r sandbox.RunRepo, edit func(*sandbox.RunRepo)) sandbox.RunRepo {
		edit(&r)
		return r
	}
	for _, tc := range []struct {
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
	}{
		{cloned(), sandbox.CloneCoding},
		{checked(), sandbox.CloneSingleSHA},
		{with(checked(), func(r *sandbox.RunRepo) { r.Paths = nil }), sandbox.CloneSingleSHA},
	} {
		if err := tc.r.ValidateFor(tc.purpose); err != nil {
			t.Errorf("%s: %+v: %v", tc.purpose, tc.r, err)
		}
	}
	for name, tc := range map[string]struct {
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
	}{
		"an executor with no branch":         {with(cloned(), func(r *sandbox.RunRepo) { r.Branch = "" }), sandbox.CloneCoding},
		"a check with no commit":             {with(checked(), func(r *sandbox.RunRepo) { r.Base = "" }), sandbox.CloneSingleSHA},
		"a check on a branch":                {with(checked(), func(r *sandbox.RunRepo) { r.Branch = "main" }), sandbox.CloneSingleSHA},
		"a check that may push":              {with(checked(), func(r *sandbox.RunRepo) { r.Access = sandbox.RepoWrite }), sandbox.CloneSingleSHA},
		"a purpose this build does not know": {checked(), sandbox.ClonePurpose("treeless")},
	} {
		if err := tc.r.ValidateFor(tc.purpose); err == nil {
			t.Errorf("%s was taken for %s: %+v", name, tc.purpose, tc.r)
		}
	}
}

// A CHANGE'S TITLE IS HELD TO ITS BOUND ON THE ROW: an executor's ask to open a
// change rides its run's row, whose budget counts the title at
// [sandbox.MaxChangeTitleBytes] (rowbytes.go), so the grammar every writer
// holds it to takes a title at the bound, in the bytes that escape the most,
// and refuses one a byte past it, naming the bound.
//
// Mutation: drop the title's bound from the grammar — the long title is taken,
// red.
func TestAChangeTitleIsHeldToItsBoundOnTheRow(t *testing.T) {
	t.Parallel()
	asking := func(title string) sandbox.RunRepo {
		r := cloned()
		r.Open = &sandbox.OpenChange{Target: "refs/heads/main", Title: title}
		return r
	}
	if err := asking(strings.Repeat("<", sandbox.MaxChangeTitleBytes)).ValidateFor(sandbox.CloneCoding); err != nil {
		t.Errorf("a title at its bound was refused: %v", err)
	}
	err := asking(strings.Repeat("<", sandbox.MaxChangeTitleBytes+1)).ValidateFor(sandbox.CloneCoding)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(sandbox.MaxChangeTitleBytes)) {
		t.Errorf("a title a byte past its bound = %v, want it refused naming the bound", err)
	}
}

// fill names every path of paths a directory of its own.
func fill(paths []string) {
	for i := range paths {
		paths[i] = fmt.Sprintf("services/dir%02d", i)
	}
}

// THE CLONE RECIPES ARE THEIR SHAPES: the command each purpose writes, byte for
// byte, so a change to what a box's git is asked to do is a change this case
// is changed with.
func TestTheCloneRecipesAreTheirShapes(t *testing.T) {
	t.Parallel()
	coding := `( cd "${CREWLET_WORKSPACE:?}" || exit 1
if [ ! -e 'web'/.git ]; then
  git -c gc.autoDetach=false -c maintenance.autoDetach=false clone --quiet --single-branch --filter=blob:none --no-checkout -- "${CREWLET_GIT_URL:?this run started with no access to Gitlet, and a new one has it}"/'web.git' 'web' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' sparse-checkout set --cone --skip-checks -- 'src' 'docs' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' fetch --quiet --no-tags --filter=blob:none origin '` + cloneBase + `' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' checkout --quiet -B 'seats/swe/ENG-7' '` + cloneBase + `'
fi )`
	empty := `( cd "${CREWLET_WORKSPACE:?}" || exit 1
if [ ! -e 'web'/.git ]; then
  git -c gc.autoDetach=false -c maintenance.autoDetach=false clone --quiet --single-branch --filter=blob:none --no-checkout -- "${CREWLET_GIT_URL:?this run started with no access to Gitlet, and a new one has it}"/'web.git' 'web' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' symbolic-ref HEAD 'refs/heads/seats/swe/ENG-7'
fi )`
	single := `( cd "${CREWLET_WORKSPACE:?}" || exit 1
if [ ! -e 'web'/.git ]; then
  git -c gc.autoDetach=false -c maintenance.autoDetach=false init --quiet 'web' && git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' remote add origin "${CREWLET_GIT_URL:?this run started with no access to Gitlet, and a new one has it}"/'web.git' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' fetch --quiet --no-tags --depth=1 --filter=blob:none origin '` + cloneBase + `' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' sparse-checkout set --cone --skip-checks -- 'src' 'docs' &&
  git -c gc.autoDetach=false -c maintenance.autoDetach=false -C 'web' checkout --quiet --detach '` + cloneBase + `'
fi )`
	noCone := cloned()
	noCone.Paths, noCone.Base = nil, ""
	for _, tc := range []struct {
		name    string
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
		step    string
		want    string
	}{
		{"coding", cloned(), sandbox.CloneCoding, "clone web", coding},
		{"coding an empty repository", noCone, sandbox.CloneCoding, "clone web", empty},
		{"single-sha", checked(), sandbox.CloneSingleSHA, "checkout web", single},
	} {
		step, err := sandbox.CloneRecipe(tc.r, tc.purpose)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if step.Name != tc.step || len(step.Commands) != 1 || len(step.Files) != 0 || len(step.Env) != 0 {
			t.Fatalf("%s: the step is %q with %d commands, %d files and %d variables; want %q with one "+
				"command and nothing else", tc.name, step.Name, len(step.Commands), len(step.Files), len(step.Env), tc.step)
		}
		if step.Commands[0] != tc.want {
			t.Errorf("%s: the command is\n%s\nwant\n%s", tc.name, step.Commands[0], tc.want)
		}
		syntax(t, tc.name, step.Commands[0])
	}
	syntax(t, "the version step", sandbox.GitVersionStep().Commands[0])
}

// A RUN STANDING IN A CHECKOUT CLONES BESIDE IT: a harness may start in one, so
// the repository it stands in is found and not cloned again inside itself, and
// a second one is the first's sibling, where a later launch looks for it. A
// workspace that is gone fails the step rather than cloning where it stands.
//
// Mutations, each red: drop the recipes' step into the workspace; leave its path
// unquoted; go on where the variable is empty.
func TestARunInACheckoutClonesBesideIt(t *testing.T) {
	t.Parallel()
	stub := gittest.Fake(t, "git version 2.56.0", `while [ "$1" = -c ]; do shift 2; done
case "$1" in clone) for dir in "$@"; do :; done; mkdir -p "$dir/.git" ;; esac
exit 0`)
	// A direct box's home may be any path of its host's.
	work := filepath.Join(t.TempDir(), `a "home" of o'brien's $HOME`)
	web := filepath.Join(work, "web")
	if err := os.MkdirAll(filepath.Join(web, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	clone := func(repo, workspace string) error {
		r := cloned()
		r.Repo = repo
		step, err := sandbox.CloneRecipe(r, sandbox.CloneCoding)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step.Commands[0])
		cmd.Dir = web
		cmd.Env = []string{"PATH=" + filepath.Dir(stub) + string(os.PathListSeparator) + os.Getenv("PATH"),
			"CREWLET_GIT_URL=https://git.example.com/box/git", sandbox.WorkspaceVar + "=" + workspace}
		return cmd.Run()
	}
	for _, repo := range []string{"web", "api"} {
		if err := clone(repo, work); err != nil {
			t.Fatalf("cloning %s: %v", repo, err)
		}
	}
	for _, none := range []string{filepath.Join(work, "gone"), ""} {
		if err := clone("api", none); err == nil {
			t.Errorf("a clone with the workspace %q succeeded", none)
		}
	}
	for dir, want := range map[string][]string{work: {"api", "web"}, web: {".git"}} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s holds %q, want %q", dir, names, want)
		}
	}
}

// A CLONE IN A RUN THAT WAS GIVEN NO GIT SAYS SO: its launch knew no address of
// Gitlet's, which a later checkout may, so the shell ends the step with those
// words rather than git with a URL that has no host.
//
// Mutation: expand the base unguarded → git is asked for "/web.git", red.
func TestACloneInARunWithNoGitSaysSo(t *testing.T) {
	t.Parallel()
	stub := gittest.Fake(t, "git version 2.56.0", `echo "$@" >> "$CREWLET_WORKSPACE/asked"`)
	for _, tc := range []struct {
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
	}{{cloned(), sandbox.CloneCoding}, {checked(), sandbox.CloneSingleSHA}} {
		step, err := sandbox.CloneRecipe(tc.r, tc.purpose)
		if err != nil {
			t.Fatal(err)
		}
		work := t.TempDir()
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step.Commands[0])
		cmd.Env = []string{"PATH=" + filepath.Dir(stub) + string(os.PathListSeparator) + os.Getenv("PATH"),
			sandbox.WorkspaceVar + "=" + work}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "this run started with no access to Gitlet") {
			t.Errorf("%s: %v\n%s\nwant it failed, saying that the run has no access to Gitlet", step.Name, err, out)
		}
		asked, err := os.ReadFile(filepath.Join(work, "asked"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if strings.Contains(string(asked), "web.git") {
			t.Errorf("%s: git was asked for a URL all the same:\n%s", step.Name, asked)
		}
	}
}

// syntax fails t unless a POSIX shell parses command.
func syntax(t *testing.T, name, command string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/bin/sh", "-n", "-c", command).CombinedOutput()
	if err != nil {
		t.Errorf("%s: the shell refuses the command: %v\n%s", name, err, out)
	}
}

// A CLONE STEP'S VALUES ARRIVE AS LITERAL ARGUMENTS: run under a shell against
// a stand-in git that records every call, a branch holding a command
// substitution and a quote, and cone directories holding a quote, glob
// characters and a leading '!', reach git as one argument each, and nothing in
// them runs. Neither recipe writes a commit hook (attribution is the run's:
// internal/sandbox/executor's attribution.go). A box that already holds the
// checkout runs nothing at all.
//
// Mutations: interpolate the branch unquoted — the stand-in's arguments and a
// file named x, red; write a hook in either recipe — red; drop the checkout's
// guard — the second run clones again, red.
func TestACloneStepsValuesArriveAsLiteralArguments(t *testing.T) {
	t.Parallel()
	const url = "https://git.example.com/box/git"
	stub := gittest.Fake(t, "git version 2.56.0", `{ for arg in "$@"; do printf '%s\037' "$arg"; done; printf '\n'; } >> "$STUB_CALLS"
while [ "$1" = -c ]; do shift 2; done
case "$1" in
clone|init)
  for dir in "$@"; do :; done
  mkdir -p "$dir/.git/hooks" "$dir/.git/objects/info" ;;
esac
exit 0`)
	r := cloned()
	r.Branch = `seats/swe/a$(touch${IFS}x)'b`
	r.Paths = []string{"src", "dir with 'quote'", "[odd]", "!bang"}
	cone := []string{"src", "dir with 'quote'", "[odd]", "!bang"}
	boxed := func(args ...string) []string {
		return append([]string{"-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false"}, args...)
	}

	run := func(t *testing.T, box string, step sandbox.SetupStep) [][]string {
		t.Helper()
		calls := filepath.Join(t.TempDir(), "calls")
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step.Commands[0])
		cmd.Dir = t.TempDir() // the workspace is named to it, never where it runs
		cmd.Env = []string{"PATH=" + filepath.Dir(stub) + string(os.PathListSeparator) + os.Getenv("PATH"),
			"CREWLET_GIT_URL=" + url, "CREWLET_WORKSPACE=" + box, "STUB_CALLS=" + calls, "HOME=" + t.TempDir()}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", step.Name, err, out)
		}
		body, err := os.ReadFile(calls)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out [][]string
		for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
			out = append(out, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
		}
		return out
	}

	t.Run("coding", func(t *testing.T) {
		t.Parallel()
		step, err := sandbox.CloneRecipe(r, sandbox.CloneCoding)
		if err != nil {
			t.Fatal(err)
		}
		box := t.TempDir()
		calls := run(t, box, step)
		want := [][]string{
			boxed("clone", "--quiet", "--single-branch", "--filter=blob:none", "--no-checkout", "--", url+"/web.git", "web"),
			boxed(append([]string{"-C", "web", "sparse-checkout", "set", "--cone", "--skip-checks", "--"}, cone...)...),
			boxed("-C", "web", "fetch", "--quiet", "--no-tags", "--filter=blob:none", "origin", cloneBase),
			boxed("-C", "web", "checkout", "--quiet", "-B", r.Branch, cloneBase),
		}
		sameCalls(t, calls, want)
		if _, err := os.Stat(filepath.Join(box, "x")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a value of the step ran as a command: x exists (%v)", err)
		}
		noHook(t, box, "the coding clone")
		if again := run(t, box, step); len(again) != 0 {
			t.Errorf("a box already holding the checkout ran %q", again)
		}
	})
	t.Run("an empty repository", func(t *testing.T) {
		t.Parallel()
		empty := r
		empty.Base = ""
		step, err := sandbox.CloneRecipe(empty, sandbox.CloneCoding)
		if err != nil {
			t.Fatal(err)
		}
		box := t.TempDir()
		sameCalls(t, run(t, box, step), [][]string{
			boxed("clone", "--quiet", "--single-branch", "--filter=blob:none", "--no-checkout", "--", url+"/web.git", "web"),
			boxed(append([]string{"-C", "web", "sparse-checkout", "set", "--cone", "--skip-checks", "--"}, cone...)...),
			boxed("-C", "web", "symbolic-ref", "HEAD", "refs/heads/"+r.Branch),
		})
		noHook(t, box, "the empty repository's clone")
	})
	check := r
	check.Branch, check.Access = "", sandbox.RepoRead
	t.Run("single-sha", func(t *testing.T) {
		t.Parallel()
		step, err := sandbox.CloneRecipe(check, sandbox.CloneSingleSHA)
		if err != nil {
			t.Fatal(err)
		}
		box := t.TempDir()
		sameCalls(t, run(t, box, step), [][]string{
			boxed("init", "--quiet", "web"),
			boxed("-C", "web", "remote", "add", "origin", url+"/web.git"),
			boxed("-C", "web", "fetch", "--quiet", "--no-tags", "--depth=1", "--filter=blob:none", "origin", cloneBase),
			boxed(append([]string{"-C", "web", "sparse-checkout", "set", "--cone", "--skip-checks", "--"}, cone...)...),
			boxed("-C", "web", "checkout", "--quiet", "--detach", cloneBase),
		})
		noHook(t, box, "a check's checkout")
	})
}

// sameCalls fails t unless the stand-in saw exactly want, in order.
func sameCalls(t *testing.T, got, want [][]string) {
	t.Helper()
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("git was called\n%q\nwant\n%q", got, want)
	}
}

// A BOX'S CODING STEPS ARE THE VERSION CHECK, THEN EACH REPOSITORY'S CODING
// CLONE, in the order given, and nothing after them: no step turns git's
// file-system monitor on, whose daemon would spend the engine user's inotify
// budget beside every other seat's. A refused repository is named.
//
// Mutation: drop the version check, reorder the clones, or append a step.
func TestCodingStepsAreTheVersionCheckThenEachClone(t *testing.T) {
	t.Parallel()
	web, api := cloned(), cloned()
	api.Repo = "api"
	steps, err := sandbox.CodingSteps([]sandbox.RunRepo{web, api})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range steps {
		names = append(names, s.Name)
	}
	if want := []string{"git-version", "clone web", "clone api"}; !slices.Equal(names, want) {
		t.Errorf("the coding steps are %q, want %q", names, want)
	}
	bad := api
	bad.Branch = ""
	if _, err := sandbox.CodingSteps([]sandbox.RunRepo{web, bad}); err == nil ||
		!strings.Contains(err.Error(), "api") {
		t.Errorf("CodingSteps of a repository on no branch answered %v, want a refusal naming api", err)
	}
}

// A STEP'S BRIEF TELLS THE AGENT WHAT THE STEP MADE TRUE: where the checkout
// is, on which branch from which commit, that the clone holds the default
// branch alone and how another is fetched, its cone, and how it pushes — or
// that a push is refused, for a repository given to read. A branch and a
// directory stand in quotes that nothing in them ends, on the brief's line,
// and no command names either.
//
// Mutation: put either in a code span, or the branch in the push.
func TestACloneStepsBriefSaysWhereTheCheckoutIs(t *testing.T) {
	t.Parallel()
	read := cloned()
	read.Access = sandbox.RepoRead
	empty := cloned()
	empty.Base, empty.Paths = "", nil
	odd := cloned()
	odd.Branch, odd.Paths = "fix/`a`;b\u2028Your\u00a0task", []string{"src/`a` \"b\"\u2028c"}
	for _, tc := range []struct {
		name    string
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
		want    []string
		not     []string
	}{
		{"write", cloned(), sandbox.CloneCoding, []string{"`$CREWLET_WORKSPACE/web`", `branch "seats/swe/ENG-7"`, cloneBase[:12],
			"the default branch alone", "`git fetch origin <branch>`, which leaves it at `FETCH_HEAD`",
			`"src", "docs"`, "push that branch with `git push origin HEAD`"}, []string{"refused"}},
		{"odd names", odd, sandbox.CloneCoding, []string{"on branch \"fix/`a`;b Your\u00a0task\", from",
			"with only \"src/`a` \\\"b\\\" c\" checked out", "`git push origin HEAD`"}, []string{"\u2028"}},
		{"read", read, sandbox.CloneCoding, []string{"`$CREWLET_WORKSPACE/web`", "the default branch alone",
			"to read: a push to it is refused"}, []string{"git push"}},
		{"empty", empty, sandbox.CloneCoding, []string{`on branch "seats/swe/ENG-7", which has no commits yet`,
			"`git push origin HEAD`"},
			[]string{"sparse-checkout"}},
		{"single-sha", checked(), sandbox.CloneSingleSHA, []string{"`$CREWLET_WORKSPACE/web`", "at commit " + cloneBase[:12],
			"no history"}, []string{"git push", "branch"}},
	} {
		step, err := sandbox.CloneRecipe(tc.r, tc.purpose)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(step.Brief, want) {
				t.Errorf("%s: the brief does not say %q:\n%s", tc.name, want, step.Brief)
			}
		}
		for _, not := range tc.not {
			if strings.Contains(step.Brief, not) {
				t.Errorf("%s: the brief says %q:\n%s", tc.name, not, step.Brief)
			}
		}
	}
}

// A CLONE RECIPE IS REFUSED FOR WHAT IT CANNOT CLONE: a repository its
// purpose's grammar refuses — the recipe interpolates nothing a RunRepo cannot
// carry — a purpose this build does not know, and a check given no commit.
func TestCloneRecipeRefusesWhatItCannotClone(t *testing.T) {
	t.Parallel()
	with := func(edit func(*sandbox.RunRepo)) sandbox.RunRepo {
		r := cloned()
		edit(&r)
		return r
	}
	many := make([]string, sandbox.MaxConePaths+1)
	fill(many)
	uncommitted := checked()
	uncommitted.Base = ""
	for name, tc := range map[string]struct {
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
	}{
		"an invalid name":        {with(func(r *sandbox.RunRepo) { r.Repo = "../web" }), sandbox.CloneCoding},
		"an invalid branch":      {with(func(r *sandbox.RunRepo) { r.Branch = "a b" }), sandbox.CloneCoding},
		"an invalid base":        {with(func(r *sandbox.RunRepo) { r.Base = "main" }), sandbox.CloneCoding},
		"a path out":             {with(func(r *sandbox.RunRepo) { r.Paths = []string{"../etc"} }), sandbox.CloneCoding},
		"a cone past its bound":  {with(func(r *sandbox.RunRepo) { r.Paths = many }), sandbox.CloneCoding},
		"a check with no commit": {uncommitted, sandbox.CloneSingleSHA},
		"a check on a branch":    {with(func(r *sandbox.RunRepo) { r.Access = sandbox.RepoRead }), sandbox.CloneSingleSHA},
		"a treeless clone":       {cloned(), sandbox.ClonePurpose("treeless")},
	} {
		if step, err := sandbox.CloneRecipe(tc.r, tc.purpose); err == nil {
			t.Errorf("%s: CloneRecipe wrote %q", name, step.Name)
		}
	}
	for _, purpose := range sandbox.ClonePurposes() {
		if !purpose.Valid() {
			t.Errorf("ClonePurpose.Valid refuses %s, one of ClonePurposes", purpose)
		}
	}
	if got := sandbox.ClonePurposes(); !slices.Equal(got, []sandbox.ClonePurpose{sandbox.CloneCoding,
		sandbox.CloneSingleSHA}) || sandbox.ClonePurpose("treeless").Valid() {
		t.Errorf("ClonePurposes() = %v: want the two purposes, and Valid to refuse any other", got)
	}
}

// THE VERSION STEP HOLDS A BOX'S GIT TO THE CLIENT FLOOR, read as gitproc
// reads a version: a git below it (Apple's 2.39.3 among them), no git, or one
// not saying its version fails the step with exit 3 and a sentence naming the
// git and the floor; the floor itself, a vendor's suffix, a wrapper's own line
// before git's, the pinned git and the client floor's build pass.
//
// Mutations: compare against 2.39.0 — Apple's git passes, red; read the first
// line whatever it is — the wrapped git fails, red.
func TestTheVersionStepHoldsABoxsGitToTheClientFloor(t *testing.T) {
	t.Parallel()
	command := sandbox.GitVersionStep().Commands[0]
	if name := sandbox.GitVersionStep().Name; name != "git-version" {
		t.Fatalf("the version step is named %q", name)
	}
	run := func(t *testing.T, path string) (int, string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		cmd.Env = []string{"PATH=" + path, "HOME=" + t.TempDir()}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, stderr.String()
		case errors.As(err, &exit):
			return exit.ExitCode(), stderr.String()
		}
		t.Fatalf("the version step did not run: %v", err)
		return 0, ""
	}
	withPath := func(dir string) string { return dir + string(os.PathListSeparator) + os.Getenv("PATH") }
	for _, tc := range []struct {
		version string
		exit    int
		says    string
	}{
		{"git version 2.39.3 (Apple Git-145)", 3, "git 2.39.3 in this box is below 2.40.0"},
		{"git version 2.30.9", 3, "git 2.30.9 in this box is below 2.40.0"},
		{"git version 1.99.9", 3, "below 2.40.0"},
		{"git version 2.40.0", 0, ""},
		{"git version 2.40.0.windows.1", 0, ""},
		{"git version 2.45.GIT", 0, ""},
		{"git version 3.0.0", 0, ""},
		{"hub version 2.14.2\ngit version 2.40.1", 0, ""},
		{"", 3, "did not say its version"},
	} {
		code, stderr := run(t, withPath(filepath.Dir(gittest.Fake(t, tc.version, "exit 0"))))
		if code != tc.exit || !strings.Contains(stderr, tc.says) {
			t.Errorf("a box whose git says %q: exit %d, %q; want exit %d saying %q", tc.version, code, stderr,
				tc.exit, tc.says)
		}
	}
	if code, stderr := run(t, t.TempDir()); code != 3 || !strings.Contains(stderr, "this box has no git") {
		t.Errorf("a box with no git: exit %d, %q", code, stderr)
	}
	for name, path := range map[string]string{"pinned": gittest.Require(t), "client floor": gittest.ClientFloor(t)} {
		if code, stderr := run(t, withPath(filepath.Dir(path))); code != 0 {
			t.Errorf("the %s git fails the version step: exit %d, %q", name, code, stderr)
		}
	}
}

// noHook fails t if the clone in box holds a prepare-commit-msg hook: a
// commit's attribution is its run's, never a checkout's.
func noHook(t *testing.T, box, what string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(box, "web", ".git", "hooks", "prepare-commit-msg")); !errors.Is(err,
		os.ErrNotExist) {
		t.Errorf("%s has a commit hook (%v): a commit's attribution is its run's, never a checkout's", what, err)
	}
}

// NO GIT THE ENGINE RUNS IN A BOX DETACHES ITS MAINTENANCE: a clone may run
// while the job does (`code_checkout`), and what detaches then is the job's to
// the sweep that ends it, so it would be ended half done.
//
// Mutation: drop either setting from a git the recipes run, and a recipe goes
// red.
func TestNoGitTheEngineRunsInABoxDetachesItsMaintenance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		r       sandbox.RunRepo
		purpose sandbox.ClonePurpose
	}{{cloned(), sandbox.CloneCoding}, {checked(), sandbox.CloneSingleSHA}} {
		step, err := sandbox.CloneRecipe(tc.r, tc.purpose)
		if err != nil {
			t.Fatal(err)
		}
		runs := strings.Count(step.Commands[0], "git ") - strings.Count(step.Commands[0], ".git ")
		held := strings.Count(step.Commands[0], "git -c gc.autoDetach=false -c maintenance.autoDetach=false ")
		if runs == 0 || held != runs {
			t.Errorf("%s: %d of its %d gits keep their maintenance from detaching:\n%s", tc.purpose, held, runs,
				step.Commands[0])
		}
	}
}
