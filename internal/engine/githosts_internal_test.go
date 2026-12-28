package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// gitHostFile is where an app keeps what the builder's git signs in with.
const gitHostFile = ".crewlet/apps/git-sign-in/forge"

// gitAt is the address an app signs the builder's git in at.
const gitAt = "https://git.example.com/"

// signsGitIn is a run of the builder whose git an app signs in at address with a
// credential, its commits there by whom name and email say, nil for nobody.
func signsGitIn(t *testing.T, e *Engine, c *Company, address, with string, name, email seataccess.BoxValue) runEnv {
	t.Helper()
	file := seataccess.GitSignIn(gitHostFile, seataccess.GitHost{Address: seataccess.BoxRef(address), Name: name, Email: email},
		seataccess.BoxRef("x-access-token"), seataccess.BoxRef(with))
	file.Rewritten = with == "${"+builderFake+"}"
	e.boxSupply = func(_ *config.Company, handle string) []seataccess.BoxDefault {
		if handle != "builder" {
			return nil
		}
		return []seataccess.BoxDefault{{Kind: fakeCloud, File: &file}}
	}
	return launchEnvironment(t.Context(), e, c, c.Org.AgentSeatByHandle("builder"), nil, nil, e.boxDefaults(c.Config, "builder"))
}

// A RUN'S GIT SIGNS IN WHERE ITS SEAT'S APPS SAY, with the file they keep there and
// nowhere else in what the run is handed: written ahead of every step, scrubbed, and
// kept by the poll, with whom its commits are by beside it. The run is told of the host,
// and never of the credential.
//
// Mutations, each red: hand the credential over in the environment too; leave the
// identity's file or the brief out.
func TestARunsGitSignsInWhereItsAppsSay(t *testing.T) {
	t.Parallel()
	e, c, fake := twoIssuers(t)
	run := signsGitIn(t, e, c, gitAt, "${"+builderFake+"}", seataccess.BoxRef("forge-app[bot]"), seataccess.BoxRef("7+forge-app[bot]@users.example.com"))
	want := sandbox.GitHost{Address: "https://git.example.com", SignIn: gitHostFile, Name: "forge-app[bot]", Email: "7+forge-app[bot]@users.example.com"}
	if !slices.Equal(run.gitHosts, []sandbox.GitHost{want}) {
		t.Fatalf("git signs in to %+v, want %+v", run.gitHosts, want)
	}
	step := run.setup[0]
	answer := step.Files[gitHostFile]
	token := strings.TrimSuffix(strings.TrimPrefix(answer, "username=x-access-token\npassword="), "\n")
	if step.Name != integrationFilesStep || !step.Credentials || !strings.HasPrefix(token, "fake_issued_") {
		t.Fatalf("the first step is %q with %q, want git's whole answer in it", step.Name, answer)
	}
	path, identity := want.Identity()
	if step.Files[path] != identity || step.Brief != sandbox.GitHostsBrief(run.gitHosts) || !strings.Contains(step.Brief, "git.example.com") {
		t.Errorf("who commits is %q, and the run is told %q", step.Files[path], step.Brief)
	}
	if !slices.Equal(run.secrets, []string{token}) {
		t.Errorf("the run's output is scrubbed of %q, want the token", run.secrets)
	}
	for _, env := range []map[string]string{run.env, run.defaults, run.credentials, {"brief": step.Brief, "identity": identity}} {
		for name, value := range env {
			if strings.Contains(value, token) {
				t.Errorf("%s holds the credential", name)
			}
		}
	}

	box := sandbox.NewFakeSandbox("box-1")
	box.Put(gitHostFile, answer)
	fake.mu.Lock()
	held := fake.held["builder"]
	held.ExpiresAt = time.Now().Add(time.Minute)
	fake.held["builder"] = held
	fake.mu.Unlock()
	e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-1", AgentHandle: "builder"}, box, takesEveryToken)
	renewed, err := box.ReadFile(t.Context(), gitHostFile)
	if err != nil || !strings.HasPrefix(string(renewed), "username=x-access-token\npassword=fake_issued_") || string(renewed) == answer {
		t.Errorf("once the token renewed the poll left %q (%v), want git's answer with the new one", renewed, err)
	}
}

// A COMMIT IS BY SOMEBODY GIT CAN WRITE: whom the app says, and the seat as its company
// names it where the app says nobody, or has no value for it yet, or one git would cut.
//
// Mutations, each red: leave the app's words unjudged; take one of the two from it.
func TestACommitAtAnAppsHostIsBySomebodyGitCanWrite(t *testing.T) {
	t.Parallel()
	e, c, _ := twoIssuers(t)
	builder := c.Org.AgentSeatByHandle("builder")
	name, email := authorOf("builder", builder.Name, builder.Email, codeInForceAt(c).IdentityDomainResolved())
	theirs := seataccess.BoxRef("builder@bots.example.com")
	for why, tc := range map[string]struct {
		name, email seataccess.BoxValue
		left        string
	}{
		"the app says nobody":     {nil, nil, ""},
		"its name is not there":   {seataccess.BoxRef("${FORGE_NEVER_SET}"), theirs, "FORGE_NEVER_SET"},
		"its name has two lines":  {seataccess.BoxRef("forge\napp"), theirs, "holds a line feed"},
		"its address has a comma": {seataccess.BoxRef("forge-app"), seataccess.BoxRef("builder@bots.example.com,"), "begins or ends with"},
	} {
		run := signsGitIn(t, e, c, gitAt, "${"+builderFake+"}", tc.name, tc.email)
		if len(run.gitHosts) != 1 || run.gitHosts[0].Name != name || run.gitHosts[0].Email != email {
			t.Errorf("%s: a commit is by %+v, want %s <%s>", why, run.gitHosts, name, email)
		}
		if left := run.left[fakeCloud]; (left == "") != (tc.left == "") || !strings.Contains(left, tc.left) {
			t.Errorf("%s: the launch says %q, want %q", why, left, tc.left)
		}
	}
}

// GIT IS POINTED AT A FILE THE BOX HOLDS OR WILL: not at one whose credential nobody
// pasted, which no poll writes, and at one whose issued credential waits, which one does.
// And nowhere for a company that names no address.
//
// Mutations, each red: point git at every file; at none that is not written yet; at a file
// of no address.
func TestARunsGitIsPointedAtAFileTheBoxHoldsOrWill(t *testing.T) {
	t.Parallel()
	e, c, fake := twoIssuers(t)
	for why, of := range map[string][2]string{"credential": {gitAt, "${FORGE_NEVER_SET}"}, "address": {"", "${" + builderFake + "}"},
		"address's variable": {"https://${FORGE_NEVER_SET}/", "${" + builderFake + "}"}} {
		if run := signsGitIn(t, e, c, of[0], of[1], nil, nil); len(run.gitHosts)+len(run.setup) > 0 {
			t.Errorf("without its %s git signs in to %+v by %+v", why, run.gitHosts, run.setup)
		}
	}
	fake.mu.Lock()
	delete(fake.ready, "builder")
	fake.mu.Unlock()
	run := signsGitIn(t, e, c, gitAt, "${"+builderFake+"}", nil, nil)
	if len(run.gitHosts) != 1 || len(run.setup) != 1 {
		t.Fatalf("while its credential waits git signs in to %+v by %+v", run.gitHosts, run.setup)
	}
	if _, written := run.setup[0].Files[gitHostFile]; written {
		t.Error("a credential that waits was written")
	}
}

// A LAUNCH LEARNS THE VARIABLES THAT WHO COMMITS IS WRITTEN WITH, as of anything else in
// the box, so it reads them from where the company keeps them.
//
// Mutation: ask for what the credential needs alone.
func TestALaunchReadsWhoCommits(t *testing.T) {
	t.Parallel()
	e, c, _ := twoIssuers(t)
	signsGitIn(t, e, c, gitAt, "${"+builderFake+"}", seataccess.BoxRef("${FORGE_NAME}"), seataccess.BoxRef("${FORGE_EMAIL}"))
	names := launchNames(c, c.Org.AgentSeatByHandle("builder"), &org.RoleSandbox{}, nil, e.boxDefaults(c.Config, "builder"), nil)
	for _, want := range []string{builderFake, "FORGE_NAME", "FORGE_EMAIL"} {
		if !names[want] {
			t.Errorf("a launch reads %v, want %s among them", names, want)
		}
	}
}
