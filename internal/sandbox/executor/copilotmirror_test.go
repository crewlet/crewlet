package executor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// mirrorOf is where the case's app repository is push mirrored.
const mirrorOf = "https://github.com/acme/app.git"

// copilotMirrorStandIn is a Copilot that records each launch's arguments,
// session and GIT_CONFIG_GLOBAL, runs $HOME/probe.sh as its own process would
// run git, and prints a run that answered, failing after it where $HOME/fails
// is. Where $HOME/leaky is, it ends as the run's extension ends a launch whose
// configuration leaked, which it can only where the extension it was given
// knows the mark; where $HOME/stays is, it takes no signal and goes on.
const copilotMirrorStandIn = `#!/bin/sh
case " $* " in *" config --list --json"*) while [ "$1" != config ]; do shift; done;; esac
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; config)
  if [ -z "$4" ] && [ -f "$HOME/answer.settings" ]; then cat "$HOME/answer.settings"; else echo '{}'; fi; exit 0;; esac
s="$HOME/seen"; mkdir -p "$s"; id=; prev=; for a in "$@"; do [ "$prev" = --session-id ] && id=$a; prev=$a; done
printf '%s|%s\n' "$id" "${GIT_CONFIG_GLOBAL-unset}" >> "$s/launches"
printf ' %s ' "$*" >> "$s/args"; cat > /dev/null
: > "$HOME/.crewlet/copilot-armed"
if [ -e "$HOME/leaky" ] && [ -n "${GIT_CONFIG_GLOBAL-}" ] &&
  grep -qF "\"mapping\":\"GIT_CONFIG_GLOBAL\",\"mapSeen\":\"$HOME/.crewlet/copilot-map-seen\"" "$COPILOT_HOME/extensions/crewlet-notes/extension.mjs"; then
  : > "$HOME/.crewlet/copilot-map-seen"; [ -e "$HOME/stays" ] || kill -TERM $$
fi
d="$COPILOT_HOME/session-state/$id"; mkdir -p "$d"; printf '{"type":"user.message","data":{"content":"brief"}}\n' >> "$d/events.jsonl"
[ ! -f "$HOME/probe.sh" ] || sh "$HOME/probe.sh" > "$s/probe" 2>&1
printf '%s\n' '{"type":"assistant.message","data":{"content":"done"}}'
[ ! -e "$HOME/fails" ] || { printf '%s\n' '{"type":"result","exitCode":1}'; exit 1; }
printf '%s\n' '{"type":"result","exitCode":0}'
`

// mirrorRig is a real box a Copilot stand-in runs in, holding the checkouts
// app (its first, which the run starts in) and lib, each cloned from the
// repository of its name under gitlet, the base its git dials.
type mirrorRig struct {
	t      *testing.T
	git    string
	gitlet string
	runner *executor.Runner
	box    sandbox.Sandbox
}

func newMirrorRig(t *testing.T) *mirrorRig {
	t.Helper()
	r := &mirrorRig{t: t, git: gittest.Require(t), gitlet: "file://" + t.TempDir()}
	r.runner, r.box = standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotMirrorStandIn,
		"git": "#!/bin/sh\nexec '" + r.git + "' \"$@\"\n"})
	withBoxNode(t, r.box)
	plantFile(t, r.box.Home()+"/.gitconfig", "[user]\n\tname = Box Person\n\temail = box@example.com\n")
	for _, name := range []string{"app", "lib"} {
		r.run("", "init", "-q", "--bare", strings.TrimPrefix(r.url(name), "file://"))
		dir := r.checkout(name)
		r.run("", "init", "-q", "-b", "main", dir)
		plantFile(t, dir+"/README.md", name+"\n")
		r.run(dir, "add", "README.md")
		r.run(dir, "commit", "-q", "-m", "first")
		r.run(dir, "remote", "add", "origin", r.url(name))
	}
	return r
}

func (r *mirrorRig) url(name string) string      { return r.gitlet + "/" + name + ".git" }
func (r *mirrorRig) checkout(name string) string { return r.box.Home() + "/workspace/" + name }

// run runs git in dir under the box's home.
func (r *mirrorRig) run(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command(r.git, args...) //nolint:gosec // the suite's own git
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+r.box.Home(), "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// request is a run with app mirrored.
func (r *mirrorRig) request() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "go", Env: map[string]string{sandbox.GitURLVar: r.gitlet},
		GitHubMirrors: map[string]string{"app": mirrorOf}}
}

// start runs a launch to its end with app mirrored, unless edit says otherwise.
func (r *mirrorRig) start(edit func(*sandbox.RunRequest)) sandbox.Result {
	r.t.Helper()
	req := r.request()
	if edit != nil {
		edit(&req)
	}
	_, res := runToEnd(r.t, r.runner, r.box, req)
	if !res.Success {
		r.t.Fatalf("the run failed: %s\n%s", res.Error, boxFile(r.t, r.box, executor.PathsFor(r.box).Err()))
	}
	return res
}

func (r *mirrorRig) seen(name string) string { return boxFile(r.t, r.box, r.box.Home()+"/seen/"+name) }

// A RUN STARTED IN A MIRRORED CHECKOUT READS ITS ORIGIN AT GITHUB AND PUSHES
// TO GITLET ALONE, with real git under the environment Copilot is handed:
// origin, a second remote, one whose own pushurl is Gitlet's and a bare URL all
// push to Gitlet, and so does the run's other checkout, which is not mapped.
// GIT_ALLOW_PROTOCOL admits files alone, so git naming GitHub is a failure that
// names https. The box's own git configuration still counts, the checkout is
// not written, no file of it is left, and its name is in nothing the run is
// told or prints.
//
// Mutation: map by url.insteadOf, drop the pushurl, map every checkout, leave
// out the home's file, or keep the directory.
func TestACopilotRunInAMirroredCheckoutPushesToGitletAlone(t *testing.T) {
	t.Parallel()
	r := newMirrorRig(t)
	app := r.checkout("app")
	r.run(app, "remote", "add", "second", r.url("app"))
	r.run(app, "remote", "add", "pinned", "https://example.com/elsewhere.git")
	r.run(app, "remote", "set-url", "--push", "pinned", r.url("app"))
	config := boxFile(t, r.box, app+"/.git/config")
	plantFile(t, r.box.Home()+"/probe.sh", `export GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0
echo "origin=$(git remote get-url origin)"
echo "name=$(git config user.name)"
git push -q origin HEAD:refs/heads/origin
git push -q second HEAD:refs/heads/second
git push -q pinned HEAD:refs/heads/pinned
git push -q "$CREWLET_GIT_URL/app.git" HEAD:refs/heads/bare
echo "fetch: $(git fetch origin 2>&1)"
cd ../lib && echo "lib=$(git remote get-url origin)" && git push -q origin HEAD:refs/heads/origin
`)
	res := r.start(nil)
	probe := r.seen("probe")
	for _, want := range []string{"origin=" + mirrorOf + "\n", "name=Box Person\n", "lib=" + r.url("lib") + "\n",
		"fetch: fatal: transport 'https' not allowed"} {
		if !strings.Contains(probe, want) {
			t.Errorf("Copilot's git printed\n%s\nwant %q in it", probe, want)
		}
	}
	for name, want := range map[string][]string{"app": {"bare", "origin", "pinned", "second"}, "lib": {"origin"}} {
		got := strings.Fields(r.run(strings.TrimPrefix(r.url(name), "file://"), "for-each-ref", "--format=%(refname:lstrip=2)"))
		if !slices.Equal(got, want) {
			t.Errorf("Gitlet's %s holds the branches %q, want %q\n%s", name, got, want, probe)
		}
	}
	if got := boxFile(t, r.box, app+"/.git/config"); got != config {
		t.Errorf("the checkout's git configuration is now\n%s\nwant\n%s", got, config)
	}
	id, file, _ := strings.Cut(strings.TrimSpace(r.seen("launches")), "|")
	if !strings.Contains(r.seen("args"), " --secret-env-vars GIT_CONFIG_GLOBAL ") {
		t.Errorf("Copilot was started %s, which leaves the variable to its shell", r.seen("args"))
	}
	p := executor.PathsFor(r.box)
	if !strings.HasPrefix(file, p.CopilotMirror()+"/") {
		t.Fatalf("Copilot was handed %q, want a file under %s", file, p.CopilotMirror())
	}
	drawn := filepath.Base(filepath.Dir(file))
	for what, text := range map[string]string{"its arguments": r.seen("args"), "its session's id": id,
		"its stream": boxFile(t, r.box, p.Result()), "its answer": res.Text,
		"its instructions": boxFileIfAny(p.CopilotRunInstructions())} {
		if strings.Contains(text, drawn) {
			t.Errorf("the configuration's name is in %s", what)
		}
	}
	if _, err := os.Stat(p.CopilotMirror()); !os.IsNotExist(err) {
		t.Errorf("the run left %s (%v)", p.CopilotMirror(), err)
	}
}

// boxFileIfAny is path's text, "" where there is none.
func boxFileIfAny(path string) string {
	raw, _ := os.ReadFile(path) //nolint:gosec // the case's own box
	return string(raw)
}

// WHAT A SEAT'S CLONE LEFT OUT STILL COMES FROM GITLET in a mirrored checkout:
// a blobless clone holds an older commit's file contents only once git asks for
// them, and git asks Gitlet and never the mirror, which may be private or
// behind. Where Gitlet does not answer, the mirror is asked after it, and git
// fails as it does with no mirror.
//
// Mutation: leave out the promisor remote, and git asks the mirror first.
func TestACopilotRunInAMirroredCheckoutFetchesMissingFilesFromGitlet(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]bool{"Gitlet answers": false, "Gitlet does not answer": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMirrorRig(t)
			app, bare := r.checkout("app"), strings.TrimPrefix(r.url("app"), "file://")
			plantFile(t, app+"/README.md", "second\n")
			r.run(app, "commit", "-q", "-a", "-m", "second")
			r.run(app, "push", "-q", "origin", "main")
			r.run(bare, "symbolic-ref", "HEAD", "refs/heads/main")
			r.run(bare, "config", "uploadpack.allowFilter", "true")
			r.run(bare, "config", "uploadpack.allowAnySHA1InWant", "true")
			if err := os.RemoveAll(app); err != nil {
				t.Fatal(err)
			}
			r.run("", "clone", "-q", "--filter=blob:none", r.url("app"), app)
			if gone {
				if err := os.Rename(bare, bare+".away"); err != nil {
					t.Fatal(err)
				}
			}
			plantFile(t, r.box.Home()+"/probe.sh", `export GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0
echo "origin=$(git remote get-url origin)"
GIT_TRACE="$HOME/seen/trace" git diff HEAD~1 HEAD; echo "diff=$?"
`)
			r.start(nil)
			probe, trace := r.seen("probe"), r.seen("trace")
			if !strings.Contains(probe, "origin="+mirrorOf+"\n") {
				t.Fatalf("Copilot's git printed\n%s\nwant the checkout mapped", probe)
			}
			asked := strings.Contains(trace, " fetch crewlet-gitlet ")
			mirror := strings.Contains(trace, " fetch origin ")
			if got := strings.Contains(probe, "-app\n+second\n"); got == gone || !asked || mirror != gone {
				t.Errorf("git showed the change %v, asked Gitlet %v and the mirror %v, want %v, true and %v:\n%s%s",
					got, asked, mirror, !gone, gone, probe, trace)
			}
			if gone && strings.Contains(probe, "diff=0") {
				t.Errorf("git answered with Gitlet gone:\n%s", probe)
			}
		})
	}
}

// NO MAPPING WHERE IT COULD SEND GIT ANYWHERE ELSE, or would do nothing: the
// run starts as it would with no mirror, and says nothing of it.
//
// Mutation: drop any one of the shell's conditions.
func TestACopilotRunIsHandedNoMirrorItCannotProve(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		plant func(*mirrorRig)
		edit  func(*sandbox.RunRequest)
		seen  string
	}{
		"the start checkout has none": {edit: func(req *sandbox.RunRequest) {
			req.GitHubMirrors = map[string]string{"lib": mirrorOf}
		}},
		"origin has two URLs": {plant: func(r *mirrorRig) {
			r.run(r.checkout("app"), "remote", "set-url", "--add", "origin", r.url("lib"))
		}},
		"origin has a pushurl": {plant: func(r *mirrorRig) {
			r.run(r.checkout("app"), "remote", "set-url", "--push", "origin", r.url("lib"))
		}},
		"origin is another host's": {plant: func(r *mirrorRig) {
			r.run(r.checkout("app"), "remote", "set-url", "origin", "https://git.example.com/app.git")
		}},
		"the home rewrites Gitlet's address": {plant: func(r *mirrorRig) {
			r.run("", "config", "--global", "url.file:///elsewhere.insteadOf", r.gitlet)
		}},
		"the home rewrites where Gitlet is pushed": {plant: func(r *mirrorRig) {
			r.run("", "config", "--global", "url.file:///elsewhere.pushInsteadOf", r.gitlet)
		}},
		"the home rewrites GitHub's address": {plant: func(r *mirrorRig) {
			r.run("", "config", "--global", "url.ssh://git@github.com/.insteadOf", "https://github.com/")
		}},
		"the seat names a git configuration of its own": {edit: func(req *sandbox.RunRequest) {
			req.Env["GIT_CONFIG_GLOBAL"] = "/seat/config"
		}, seen: "/seat/config"},
		"a provider of the box's own": {edit: func(req *sandbox.RunRequest) {
			req.Env["COPILOT_PROVIDER_BASE_URL"] = "https://models.example.com/v1"
		}},
		"the person's settings turn memory off": {plant: func(r *mirrorRig) {
			plantFile(r.t, r.box.Home()+"/answer.settings", `{"memory":false}`)
			plantFile(r.t, executor.PathsFor(r.box).CopilotSettings(), `{"memory":false}`)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMirrorRig(t)
			if tc.plant != nil {
				tc.plant(r)
			}
			r.start(tc.edit)
			want := tc.seen
			if want == "" {
				want = "unset"
			}
			if _, got, _ := strings.Cut(strings.TrimSpace(r.seen("launches")), "|"); got != want {
				t.Errorf("Copilot was started with GIT_CONFIG_GLOBAL %s, want %s", got, want)
			}
			if strings.Contains(r.seen("args"), "--secret-env-vars") {
				t.Errorf("Copilot was started %s, want no variable kept from its shell", r.seen("args"))
			}
			if said := boxFile(t, r.box, executor.PathsFor(r.box).Err()); strings.Contains(said, "mirror") {
				t.Errorf("the run says %q of a mirror it is not handed", said)
			}
		})
	}
}

// A RELEASE THAT LEAKS THE VARIABLE COSTS THE RUN ITS MIRROR AND NOTHING ELSE:
// ended by its extension before a model request, the launch is made once more,
// on the same session, without the mapping, and the run says once which release
// needed it.
//
// Mutation: start again with the mapping, take a new session, end the run, or
// say nothing.
func TestACopilotReleaseThatLeaksTheMirrorRunsWithoutIt(t *testing.T) {
	t.Parallel()
	r := newMirrorRig(t)
	plantFile(t, r.box.Home()+"/leaky", "")
	res := r.start(nil)
	launches := strings.Fields(r.seen("launches"))
	if len(launches) != 2 {
		t.Fatalf("the run made the launches %q, want two", launches)
	}
	first, mapped, _ := strings.Cut(launches[0], "|")
	second, after, _ := strings.Cut(launches[1], "|")
	if mapped == "unset" || after != "unset" || first != second {
		t.Errorf("the run made the launches %q, want the second on the same session without the mapping", launches)
	}
	said := boxFile(t, r.box, executor.PathsFor(r.box).Err())
	if strings.Count(said, "GitHub Copilot CLI 1.0.129 does not keep GIT_CONFIG_GLOBAL from what it starts") != 1 {
		t.Errorf("the run says %q, want the release named once", said)
	}
	if res.Text != "done" {
		t.Errorf("the run answered %q, want the second launch's answer", res.Text)
	}
}

// A RUN THAT WENT ON IS NEVER RUN AGAIN: a Copilot that ignores its
// extension's signal answers the brief, and the mark starts no second launch,
// whether the run then succeeds or fails for a reason of its own. The mark is
// gone once it is over.
//
// Mutation: start again on the mark alone, or on the mark and a failure.
func TestACopilotRunThatAnsweredPastALeakIsNotRunTwice(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]bool{"it succeeds": false, "it fails after its answer": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMirrorRig(t)
			for file, there := range map[string]bool{"leaky": true, "stays": true, "fails": fails} {
				if there {
					plantFile(t, r.box.Home()+"/"+file, "")
				}
			}
			_, res := runToEnd(t, r.runner, r.box, r.request())
			if res.Success == fails {
				t.Errorf("the run ended %v %q, want its own end", res.Success, res.Error)
			}
			if launches := strings.Fields(r.seen("launches")); len(launches) != 1 || strings.HasSuffix(launches[0], "|unset") {
				t.Errorf("the run made the launches %q, want the one mapped launch that answered", launches)
			}
			if _, err := os.Stat(executor.PathsFor(r.box).CopilotMapSeen()); !os.IsNotExist(err) {
				t.Errorf("the run left its mark (%v)", err)
			}
		})
	}
}
