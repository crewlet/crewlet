package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tokenPath is a file the launch hands its job the absolute path of, under the
// box's home, and ownPath one whose variable the launch's own environment sets.
const tokenPath, ownPath = ".config/crewlet/token", ".config/crewlet/own"

// homePathsReq is launchReq handing its job tokenPath under CLI_TOKEN_FILE,
// and ownPath under CLI_OWN_FILE, which its own environment also sets, as it
// does the workspace's variable, which it may not.
func homePathsReq(turnID string) LaunchRequest {
	req := launchReq(turnID)
	req.Given = gives(Given{Env: map[string]string{"CLI_OWN_FILE": "/srv/own", WorkspaceVar: "/srv/elsewhere"},
		HomePaths: map[string][]string{"CLI_TOKEN_FILE": {"", "/" + tokenPath}, "CLI_OWN_FILE": {"", "/" + ownPath}}})
	return req
}

// A JOB IS HANDED EACH PATH JOINED ONTO ITS OWN BOX'S HOME, which differs by
// backend: a direct box's is a directory minted for it on the engine host,
// where the box's own write of the file lands, and a container box's is its
// mount inside the container. A variable the launch's environment sets wins;
// its workspace's path wins over one it sets.
// Mutation: join onto the default home, lay the paths over the launch's
// environment, or the workspace's path beneath it, and this goes red.
func TestAJobIsHandedEachPathJoinedOntoItsOwnBoxsHome(t *testing.T) {
	t.Parallel()
	m, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{Direct: NewFakeProvider()},
		Runners:   map[string]Runner{"claude-code": NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	req := homePathsReq("t1")
	req.given, err = req.Given(t.Context())
	if err != nil {
		t.Fatalf("Given: %v", err)
	}
	req.Spec.Env = req.given.Env

	direct := mustCreate(t, newDirect(t), Spec{})
	if err := direct.WriteFile(t.Context(), tokenPath, []byte("the token")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	env, err := jobEnvFor(m, req, direct, nil)
	if err != nil {
		t.Fatalf("jobEnvFor: %v", err)
	}
	if held, err := os.ReadFile(env["CLI_TOKEN_FILE"]); err != nil || string(held) != "the token" {
		t.Errorf("a direct box's job was handed %q, which reads %q (%v): want the file the box wrote",
			env["CLI_TOKEN_FILE"], held, err)
	}
	if info, err := os.Stat(env[WorkspaceVar]); err != nil || !info.IsDir() ||
		env[WorkspaceVar] != direct.Home()+"/"+WorkspaceSubdir {
		t.Errorf("a direct box's job was handed %s=%q (%v), want its workspace", WorkspaceVar, env[WorkspaceVar], err)
	}
	if env["CLI_OWN_FILE"] != "/srv/own" {
		t.Errorf("a direct box's job was handed CLI_OWN_FILE=%q, want the launch's own", env["CLI_OWN_FILE"])
	}

	container, _ := NewContainerBoxAt(t.TempDir())
	if env, err = jobEnvFor(m, req, container, nil); err != nil {
		t.Fatalf("jobEnvFor: %v", err)
	}
	if env[WorkspaceVar] != "/home/user/workspace" {
		t.Errorf("a container box's job was handed %s=%q, want its workspace", WorkspaceVar, env[WorkspaceVar])
	}
	if want := "/home/user/" + tokenPath; env["CLI_TOKEN_FILE"] != want {
		t.Errorf("a container box's job was handed %q, want %q", env["CLI_TOKEN_FILE"], want)
	}
	if env["CLI_OWN_FILE"] != "/srv/own" {
		t.Errorf("a container box's job was handed CLI_OWN_FILE=%q, want the launch's own", env["CLI_OWN_FILE"])
	}
	if req.Spec.Env["CLI_TOKEN_FILE"] != "" {
		t.Error("the paths were written into the launch's own environment")
	}
}

// A LAUNCH HANDS ITS JOB THE PATHS IN THE BOX IT GOT, a fresh box and a kept
// one a job continues in alike, through the one construction of the job's
// environment. Mutation: start the job on the launch's environment with the
// telemetry alone, and this goes red.
func TestALaunchHandsItsJobThePathsInTheBoxItGot(t *testing.T) {
	t.Parallel()
	want := map[string]string{"CLI_TOKEN_FILE": DefaultHome + "/" + tokenPath, "CLI_OWN_FILE": "/srv/own",
		WorkspaceVar: DefaultHome + "/" + WorkspaceSubdir}
	handed := func(t *testing.T, env map[string]string) {
		t.Helper()
		for name, value := range want {
			if env[name] != value {
				t.Errorf("the job was handed %s=%q, want %q", name, env[name], value)
			}
		}
	}

	t.Run("fresh", func(t *testing.T) {
		t.Parallel()
		rig := newWaiterRig(t)
		if _, err := rig.launchVia(t.Context(), rig.manager, homePathsReq("t1")); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		started := rig.runner.Started()
		if len(started) != 1 {
			t.Fatalf("%d jobs started, want 1", len(started))
		}
		handed(t, started[0].Env)
	})

	t.Run("kept", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRig(t)
		var relaunched LaunchResult
		run := askAndAnswer(t, rig, false, func(ctx context.Context, _ PendingRun, asked *AskedRun) {
			req := continuing(asked)
			req.Given = homePathsReq("t1").Given
			res, err := rig.launchVia(ctx, rig.manager, req)
			if err != nil {
				t.Errorf("relaunch: %v", err)
			}
			relaunched = res
		})
		if !relaunched.Reused || relaunched.SandboxID != run.SandboxID {
			t.Fatalf("relaunch = %+v, want it continued in the asking run's box %q", relaunched, run.SandboxID)
		}
		started := rig.runner.Started()
		handed(t, started[len(started)-1].Env)
	})
}

// AN ABSOLUTE PATH LIES IN THE WORKSPACE HOWEVER ITS HOME IS SPELLED: as the box
// writes it and, on a direct box, as the links its home is reached through
// resolve, which is what a harness's own directory reads as. A sibling whose
// name the workspace's opens lies outside it, and so does a path above it.
//
// Mutations, each red: take a path by its prefix alone; read the home as
// written alone; resolve this host's links for another box.
func TestAnAbsolutePathLiesInTheWorkspaceHoweverItsHomeIsSpelled(t *testing.T) {
	t.Parallel()
	state, link := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "link")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	local, err := NewLocal(LocalOptions{Placement: Direct, StateDir: link})
	if err != nil {
		t.Fatal(err)
	}
	direct := mustCreate(t, local, Spec{})
	written := Workspace(direct.Home())
	resolved, err := filepath.EvalSymlinks(written)
	if err != nil {
		t.Fatal(err)
	}
	if resolved == written {
		t.Fatalf("the premise: the box's home %s is reached through a link", written)
	}
	for _, tc := range []struct {
		box     Sandbox
		p, want string
	}{
		{direct, written + "/web/dist", "web/dist"},
		{direct, resolved + "/web/../web/dist/", "web/dist"},
		{direct, resolved, "."},
		{direct, written + "-old/web", ""},
		{direct, resolved + "-old/web", ""},
		{direct, filepath.Dir(resolved), ""},
		{struct{ Sandbox }{direct}, written + "/web", "web"},
		{struct{ Sandbox }{direct}, resolved + "/web", ""},
	} {
		if got, inside := InWorkspace(tc.box, tc.p); got != tc.want || inside != (tc.want != "") {
			t.Errorf("%s lies in the workspace at %q (%t), want %q", tc.p, got, inside, tc.want)
		}
	}
}

// A HOME HAS A SECOND PATH ONLY WHERE A LINK LEADS TO IT, and has it too through what reads the home's
// files over its links, which is how a run's memory is read.
//
// Mutations, each red: ask the box alone; name the home's own path.
func TestAHomeHasASecondPathOnlyBehindALink(t *testing.T) {
	t.Parallel()
	at, err := filepath.EvalSymlinks(t.TempDir()) // macOS keeps those behind a link
	if err != nil {
		t.Fatal(err)
	}
	state, link := filepath.Join(at, "state"), filepath.Join(at, "link")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{state, link} {
		local, err := NewLocal(LocalOptions{Placement: Direct, StateDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		box := mustCreate(t, local, Spec{})
		want := ""
		if dir == link {
			want = strings.Replace(box.Home(), link, state, 1)
		}
		for name, b := range map[string]Sandbox{"the box": box, "its home's files": ThroughHomeFiles(box),
			"a home not reached": unreachedHome{box, errors.New("no")}} {
			if got := RealHome(b); got != want {
				t.Errorf("%s below %s: the home's second path is %q, want %q", name, dir, got, want)
			}
		}
	}
	if got := RealHome(NewFakeSandbox("box-1")); got != "" {
		t.Errorf("a box whose files are not this process's names a second path %q", got)
	}
}
