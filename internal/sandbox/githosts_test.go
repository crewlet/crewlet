package sandbox

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
)

// forgeUser is whom a box's git signs in to a host as, in these cases.
const forgeUser = "x-access-token"

// forge is the host at address that git in a box signs in to.
func forge(address string) GitHost {
	return GitHost{Address: address, SignIn: ".crewlet/apps/git-sign-in/forge", Name: `Ada "the bot" \o/`, Email: "ada@bots.example.com"}
}

// signIn is git's answer with password, as the file of a host holds it.
func signIn(password string) string { return "username=" + forgeUser + "\npassword=" + password + "\n" }

// keep writes content to the file name under home, as a setup step does.
func keep(t *testing.T, home, name, content string) {
	t.Helper()
	path := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// boxHome is a home as a box may have one, a direct box's being any path of its host's,
// that holds the identity of each of hosts and signs in to it with password.
func boxHome(t *testing.T, password string, hosts ...GitHost) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), `a box's "home"`)
	for _, h := range hosts {
		path, identity := h.Identity()
		keep(t, home, path, identity)
		keep(t, home, h.SignIn, signIn(password))
	}
	return home
}

// eachGit runs a case with the suite's git, and with the oldest one a box may have.
func eachGit(t *testing.T, of func(t *testing.T, client *gittest.Client)) {
	t.Parallel()
	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		of(t, gittest.NewClient(t))
	})
	t.Run("client floor", func(t *testing.T) {
		t.Parallel()
		of(t, gittest.NewClientWith(t, gittest.ClientFloor(t)))
	})
}

// under is client with the variables env hands git.
func under(client *gittest.Client, env map[string]string) *gittest.Client {
	var vars []string
	for name, value := range env {
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "CREWLET_") {
			vars = append(vars, name+"="+value)
		}
	}
	return client.Env(vars...)
}

// answered is what git signs in to url with, as "user:password", and what it says where
// it has nothing.
func answered(t *testing.T, git *gittest.Client, url string) (with, said string) {
	t.Helper()
	out, said, err := git.Try(t, "", strings.NewReader("url="+url+"\n\n"), "credential", "fill")
	if err != nil {
		return "", said
	}
	var user, password string
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		if v, is := strings.CutPrefix(line, "username="); is {
			user = v
		}
		if v, is := strings.CutPrefix(line, "password="); is {
			password = v
		}
	}
	return user + ":" + password, said
}

// A BOX'S GIT SHOWS THE SEAT'S CREDENTIAL TO ITS HOST ALONE, and whatever the company set
// up answers for every other: another scheme, port or name, one above or below it, and
// a path that only begins as the host's does. It reads the file at each ask, and without
// a credential there git stops, where it would go on to an answer that is not the
// seat's. A harness that empties git's helpers in its commands takes none of it.
//
// Mutations, each red: scope the helper to the name alone, or to nothing; leave the list
// as the company's configuration has it; hand git the credential itself; read it once; go
// on without one, or stop and say nothing.
func TestABoxsGitShowsItsCredentialToItsHostAlone(t *testing.T) {
	eachGit(t, func(t *testing.T, client *gittest.Client) {
		// Where nothing answers, git asks a program, which here answers anything.
		client = client.Env("GIT_ASKPASS=echo")
		client.Run(t, "", "config", "--global", "credential.helper", "!f() { echo username=company; echo password=own; }; f")
		for name, tc := range map[string]struct {
			host         GitHost
			its, another []string
		}{
			"a name": {forge("https://git.example.com"),
				[]string{"https://git.example.com/org/app.git", "https://git.example.com", "https://GIT.example.com/org/app",
					"https://git.example.com:443/org/app", "https://me@git.example.com/org/app"},
				[]string{"https://gitlab.example.com/org/app", "http://git.example.com/org/app", "https://git.example.com:8443/org/app",
					"https://a.git.example.com/org/app", "https://git.example.com.evil.example/org/app", "https://example.com/org/app"}},
			"a path": {forge("https://Git.example.com/forge"),
				[]string{"https://git.example.com/forge/org/app.git"},
				[]string{"https://git.example.com/org/app.git", "https://git.example.com/forges/org/app.git",
					"https://git.example.com/forge/../org/app.git"}},
			"a port, without TLS": {forge("http://git.example.com:3000"),
				[]string{"http://git.example.com:3000/org/app.git"},
				[]string{"http://git.example.com/org/app.git", "https://git.example.com:3000/org/app.git"}},
			"an IPv6 host": {forge("http://[fd00::1]:3000"),
				[]string{"http://[fd00::1]:3000/org/app.git"}, []string{"http://[fd00::1]/org/app.git", "http://[fd00::2]:3000/org/app.git"}},
		} {
			home := boxHome(t, "first-token", tc.host)
			env := gitHosts{hosts: []GitHost{tc.host}}.over(map[string]string{
				GitConfigCountVar: "1", gitConfigKey + "0": "credential.helper", gitConfigValue + "0": ""}, home)
			git := under(client, env)
			if strings.Contains(env[GitConfigParametersVar], "first-token") {
				t.Errorf("%s: git's settings hold the credential: %s", name, env[GitConfigParametersVar])
			}
			for _, url := range tc.its {
				if with, said := answered(t, git, url); with != forgeUser+":first-token" {
					t.Errorf("%s: git signs in to %s with %q (%s), want the seat's credential", name, url, with, said)
				}
			}
			delete(env, GitConfigCountVar) // the company's own helper, as nobody emptied it
			git = under(client, env)
			for _, url := range tc.another {
				if with, said := answered(t, git, url); with != "company:own" {
					t.Errorf("%s: git signs in to %s with %q (%s), want what the company set up", name, url, with, said)
				}
			}
			keep(t, home, tc.host.SignIn, signIn("second-token"))
			if with, said := answered(t, git, tc.its[0]); with != forgeUser+":second-token" {
				t.Errorf("%s: a renewed credential is asked for as %q (%s)", name, with, said)
			}
			keep(t, home, tc.host.SignIn, "")
			// A line of its own, since git repeats the helper's text as it stops.
			if with, said := answered(t, git, tc.its[0]); with != "" || !strings.HasPrefix(said, "Crewlet has no sign-in of yours for "+tc.host.Said()+" at the moment\n") {
				t.Errorf("%s: without a credential git signs in with %q and says\n%s", name, with, said)
			}
		}
	})
}

// A BOX'S COMMITS ARE BY WHOM ITS HOST SAYS, WHERE A REMOTE IS THE HOST'S, however the
// remote's address is written, and by whom the box's own configuration names anywhere
// else, the entries that a harness or Gitlet's access count among it.
//
// Mutations, each red: say who for every repository; leave out one form of an address;
// leave a bracket or a quote as it is.
func TestABoxsCommitsAreByWhomItsHostSays(t *testing.T) {
	eachGit(t, func(t *testing.T, client *gittest.Client) {
		for address, remotes := range map[string][]string{
			"https://git.example.com": {"https://git.example.com/org/app.git", "https://git.example.com/org/sub/app", "https://git.example.com/app.git",
				"https://me@git.example.com/org/app.git", "git@git.example.com:org/app.git", "git@git.example.com:org/sub/app.git",
				"git@git.example.com:app.git", "ssh://git@git.example.com/org/app.git"},
			"https://Git.example.com:8443/forge": {"https://git.example.com:8443/forge/org/app.git", "git@git.example.com:org/app.git"},
			"http://[fd00::1]:3000":              {"http://[fd00::1]:3000/org/app.git", "git@[fd00::1]:org/app.git"},
			"https://[fd00::1]":                  {"https://[fd00::1]/org/app.git", "ssh://git@[fd00::1]/org/app.git"},
		} {
			host := forge(address)
			git := under(client, gitHosts{hosts: []GitHost{host}}.over(map[string]string{
				GitConfigCountVar: "2", gitConfigKey + "0": "user.name", gitConfigValue + "0": "Company",
				gitConfigKey + "1": "user.email", gitConfigValue + "1": "ada@company.example.com",
			}, boxHome(t, "token", host)))
			by := func(remote string) string {
				work := client.Init(t)
				if remote != "" {
					client.Run(t, work, "remote", "add", "origin", remote)
				}
				git.Commit(t, work, nil, "a commit")
				return strings.TrimSpace(git.Run(t, work, "log", "-1", "--format=%an <%ae> %cn <%ce>"))
			}
			who := host.Name + " <" + host.Email + ">"
			for _, remote := range remotes {
				if got := by(remote); got != who+" "+who {
					t.Errorf("%s: a commit where origin is %s is by %q, want %s", address, remote, got, who)
				}
			}
			const company = "Company <ada@company.example.com>"
			for _, remote := range []string{"", "https://gitlab.example.com/org/app.git", "git@gitlab.example.com:org/app.git",
				"https://git.example.com.evil.example/org/app.git"} {
				if got := by(remote); got != company+" "+company {
					t.Errorf("%s: a commit where origin is %q is by %q, want %s", address, remote, got, company)
				}
			}
		}
	})
}

// GIT CLONES, FETCHES AND PUSHES AT ITS HOST AS THE SEAT, over HTTP whichever way an
// address is written, a submodule's too, and goes on with a credential the moment its file
// holds a new one. A server that is not the host is shown nothing, though it asks. Neither
// what git prints, traced, nor its configuration holds the credential.
//
// Mutations, each red: leave out a rewrite of an ssh address; read the credential once;
// answer any host.
func TestABoxsGitWorksAtItsHostAsTheSeat(t *testing.T) {
	eachGit(t, func(t *testing.T, client *gittest.Client) {
		root := t.TempDir()
		for _, name := range []string{"org/app.git", "org/lib.git"} {
			client.Run(t, root, "init", "-q", "--bare", name)
		}
		backend := client.Env("REMOTE_USER=ada").HTTPBackend(root)
		var good atomic.Value
		good.Store("first-token")
		asks := func(w http.ResponseWriter) {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, password, ok := r.BasicAuth(); !ok || user != forgeUser || password != good.Load() {
				asks(w)
				return
			}
			backend.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		var shown, asked atomic.Int32
		stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			if r.Header.Get("Authorization") != "" {
				shown.Add(1)
			}
			asks(w)
		}))
		t.Cleanup(stranger.Close)

		host := forge(server.URL)
		home := boxHome(t, "first-token", host)
		git := under(client, gitHosts{hosts: []GitHost{host}}.over(nil, home)).Env("GIT_TRACE=1", "GIT_TRACE_CURL=1")
		run := func(dir string, args ...string) error {
			t.Helper()
			out, said, err := git.Try(t, dir, nil, args...)
			if said := out + said; strings.Contains(said, "first-token") || strings.Contains(said, "second-token") {
				t.Errorf("git %s prints the credential:\n%s%s", strings.Join(args, " "), out, said)
			}
			if err != nil {
				t.Logf("git %s: %v\n%s", strings.Join(args, " "), err, said)
			}
			return err
		}
		works := func(dir string, args ...string) {
			t.Helper()
			if err := run(dir, args...); err != nil {
				t.Fatalf("git %s: %v", strings.Join(args, " "), err)
			}
		}
		lib, app := client.Init(t), client.Init(t)
		client.Commit(t, lib, map[string]string{"lib.txt": "one"}, "a library")
		works(lib, "push", "-q", server.URL+"/org/lib.git", "HEAD:refs/heads/main")
		client.Commit(t, app, map[string]string{"app.txt": "one"}, "an app")
		works(app, "submodule", "--quiet", "add", "git@127.0.0.1:org/lib.git", "lib")
		works(app, "commit", "-q", "-m", "its library")
		works(app, "push", "-q", "ssh://git@127.0.0.1/org/app.git", "HEAD:refs/heads/main")

		good.Store("second-token")
		keep(t, home, host.SignIn, signIn("second-token"))
		clone := filepath.Join(t.TempDir(), "app")
		works("", "clone", "-q", "--recurse-submodules", "git@127.0.0.1:org/app.git", clone)
		if got, err := os.ReadFile(filepath.Join(clone, "lib", "lib.txt")); err != nil || string(got) != "one" {
			t.Errorf("the clone's submodule holds %q (%v)", got, err)
		}
		works(clone, "config", "--list", "--show-origin")
		works(filepath.Join(clone, "lib"), "commit", "-q", "--allow-empty", "-m", "a fix")
		if got := client.Run(t, filepath.Join(clone, "lib"), "log", "-1", "--format=%ae"); strings.TrimSpace(got) != host.Email {
			t.Errorf("a commit in the submodule is by %q, want %s", got, host.Email)
		}

		if err := run(clone, "fetch", "-q", stranger.URL+"/org/app.git"); err == nil {
			t.Error("a server that lets nobody in was fetched from")
		}
		if asked.Load() == 0 || shown.Load() != 0 {
			t.Errorf("a server that is not the host was asked %d times and shown a credential %d times", asked.Load(), shown.Load())
		}
	})
}

// HOSTS SIGN IN BESIDE EACH OTHER, one that stands below another's address too, in
// whichever order they are given, and Gitlet below both. The run's own settings hold
// beside them all.
//
// Mutations, each red: put a host's settings after Gitlet's; leave the hosts in the order
// they are given; drop the run's own items; drop Gitlet's.
func TestHostsSignInBesideEachOther(t *testing.T) {
	eachGit(t, func(t *testing.T, client *gittest.Client) {
		const address = "https://git.example.com"
		host, below := forge(address), forge(address+"/box")
		below.SignIn, below.Email = ".crewlet/apps/git-sign-in/below", "ada@below.example.com"
		home := boxHome(t, "host-token", host, below)
		keep(t, home, below.SignIn, signIn("below-token"))
		env := map[string]string{GitConfigParametersVar: "'case.listed=kept'"}
		launch, err := BoxGit{Base: address + "/box/git", User: "run", Token: "box-token", Name: "Ada", Email: "ada@company.example.com"}.Launch(env)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(env, launch.Env)
		keep(t, home, GitAccessFile, launch.GitAccess)
		env[GitAccessFileVar] = filepath.Join(home, GitAccessFile)
		given := maps.Clone(env)
		for _, hosts := range [][]GitHost{{host, below}, {below, host}} {
			git := under(client, gitHosts{hosts: hosts, gitlet: launch.GitOwn[GitConfigParametersVar]}.over(env, home))
			for url, want := range map[string]string{
				address + "/org/app.git": forgeUser + ":host-token", address + "/box/org/app.git": forgeUser + ":below-token",
				address + "/box/git/web.git": "run:box-token",
			} {
				if with, said := answered(t, git, url); with != want {
					t.Errorf("git signs in to %s with %q (%s), want %q", url, with, said, want)
				}
			}
			work := client.Init(t)
			client.Run(t, work, "remote", "add", "origin", address+"/box/org/app.git")
			if got := strings.TrimSpace(git.Run(t, work, "config", "user.email")); got != below.Email {
				t.Errorf("a commit at the host below is by %s, want %s", got, below.Email)
			}
			if got := strings.TrimSpace(git.Run(t, "", "config", "case.listed")); got != "kept" {
				t.Errorf("the run's own setting is %q, want it kept", got)
			}
		}
		if !maps.Equal(env, given) {
			t.Error("the environment that the run was given is changed")
		}
	})
}

// A LAUNCH SIGNS ITS BOX'S GIT IN FOR ITS SETUP AND FOR ITS JOB, by the files of the box it
// got: a fresh one, and one kept from the conversation's last turn. The runner is handed
// the same settings over none of the operator's own ([RunRequest.GitOwn]), and the hosts by
// name.
//
// Mutations, each red: sign in the setup alone, or the job alone; name the files under the
// default home; leave a taken box's setup without; hand the runner the operator's own.
func TestALaunchSignsItsBoxsGitInForItsSetupAndItsJob(t *testing.T) {
	t.Parallel()
	host, client := forge("https://git.example.com"), gittest.NewClient(t)
	path, identity := host.Identity()
	const ask = "echo url=https://git.example.com/org/app.git | git credential fill > answered"
	given := func(context.Context) (Given, error) {
		return Given{
			Env: map[string]string{"PATH": os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull,
				GitConfigParametersVar: "'case.listed=kept'"},
			GitHosts: []GitHost{host},
			Setup: []SetupStep{
				{Name: "files", Files: map[string]string{host.SignIn: signIn("a-token"), path: identity}, Credentials: true},
				{Name: "ask", Commands: []string{ask}},
			},
		}, nil
	}
	handed := func(t *testing.T, job RunRequest, home string) {
		t.Helper()
		if want := (gitHosts{hosts: []GitHost{host}}).over(map[string]string{GitConfigParametersVar: "'case.listed=kept'"},
			home)[GitConfigParametersVar]; job.Env[GitConfigParametersVar] != want {
			t.Errorf("the job's git is set up by\n%s\nwant\n%s", job.Env[GitConfigParametersVar], want)
		}
		if own := job.GitOwn[GitConfigParametersVar]; own == "" || strings.Contains(own, "case.listed") ||
			!slices.Equal(job.GitHosts, []string{"git.example.com"}) {
			t.Errorf("the runner is handed %q for %q, want the engine's own settings and the host's name", own, job.GitHosts)
		}
	}

	t.Run("fresh", func(t *testing.T) {
		t.Parallel()
		rig, local := newWaiterRig(t), newDirect(t)
		manager, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: local},
			Runners: map[string]Runner{"claude-code": rig.runner}})
		if err != nil {
			t.Fatal(err)
		}
		req := launchReq("t1")
		req.Given = given
		res, err := rig.launchVia(t.Context(), manager, req)
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		box, err := local.Attach(t.Context(), res.SandboxID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(box.Home(), WorkspaceSubdir, "answered"))
		if err != nil || !strings.Contains(string(got), "password=a-token\n") {
			t.Errorf("a setup step's git signs in with\n%s(%v), want the seat's credential", got, err)
		}
		job := rig.runner.Started()[0]
		handed(t, job, box.Home())
		if with, said := answered(t, under(client, job.Env), host.Address+"/org/app"); with != forgeUser+":a-token" {
			t.Errorf("the job's git signs in with %q (%s), want the seat's credential", with, said)
		}
	})

	t.Run("kept", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, _, _, m := keepingNode(t, 32<<30)
			kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
			req := nextTurn(t, rig, logbook, "t3", base)
			req.Given = given
			if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			if got := rig.get("t3").SandboxID; got != kept.Box {
				t.Fatalf("the turn runs in %s, want the kept box %s", got, kept.Box)
			}
			box, started := provider.Box(kept.Box), rig.runner.Started()
			job := started[len(started)-1]
			handed(t, job, box.Home())
			execs := box.Execs()
			ran := slices.IndexFunc(execs, func(e FakeExec) bool { return e.Command == ask })
			if ran < 0 || execs[ran].Env[GitConfigParametersVar] != job.Env[GitConfigParametersVar] {
				t.Errorf("the taken box's setup ran as %+v, want its git set up as the job's", execs)
			}
		})
	})
}
