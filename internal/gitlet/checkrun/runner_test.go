package checkrun_test

import (
	"errors"
	"go/build"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	"github.com/crewlet/crewlet/internal/gitlet/gitletfault"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A CHECK ENDS BY ITS COMMAND'S EXIT: the runner claims the queued attempt,
// makes its box in a container, names it on the row, runs the command
// in its checkout, records it passed for status 0 (its summary alone) and
// failed for any other (with the last of its output), and closes the box
// either way.
//
// Mutation: record every exit passed — the failing command's row says
// passed, red.
func TestACheckEndsByItsCommandsExit(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.runner(f.options("git-a", 2, &order{nodes: []string{"git-a"}}))

	pass := f.queue(oidOf("a"), def("unit", time.Minute))
	box := f.container.box(t)
	running := f.await(pass, "named its box", func(r gitlet.CheckRow) bool { return r.Box != "" })
	if running.Runner != "git-a" || running.Placement != gitlet.PlacementContainer || running.Box != box.ID() {
		t.Fatalf("the running row = %+v, want git-a's container box %s", running, box.ID())
	}
	f.container.end(box, 0, "ok\n")
	if row := f.ended(pass); row.State != gitlet.CheckStatePassed || row.Reason != gitlet.CheckReasonExit ||
		row.ExitCode == nil || *row.ExitCode != 0 || !strings.Contains(row.Summary, "exited 0") {
		t.Fatalf("a command exiting 0 = %+v, want passed by its exit, its summary saying so", row)
	}
	if bg := box.Background(); len(bg) != 1 || !strings.Contains(bg[0], "cd 'web' && sh -c 'make unit'") {
		t.Fatalf("the box ran %q, want the check's command in its checkout", bg)
	}

	fail := f.queue(oidOf("b"), def("unit", time.Minute))
	box = f.container.box(t)
	f.await(fail, "named its box", func(r gitlet.CheckRow) bool { return r.Box == box.ID() })
	f.container.end(box, 2, "building\nFAIL: TestAThing\n")
	row := f.ended(fail)
	if row.State != gitlet.CheckStateFailed || row.ExitCode == nil || *row.ExitCode != 2 {
		t.Fatalf("a command exiting 2 = %+v, want failed by its exit", row)
	}
	if tail := f.detail(fail).Tail; !strings.Contains(tail, "FAIL: TestAThing") {
		t.Errorf("the failed run's tail = %q, want its output's end", tail)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !box.Closed() && time.Now().Before(deadline) { //fixedwait:measure a poll's own deadline: whether the box closed is asserted after it
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
	if !box.Closed() {
		t.Error("the box of an ended check was never closed")
	}
}

// A CHECK'S BOX HOLDS NO MODEL'S CREDENTIAL: its environment is EXACTLY the
// company's check secrets its definition names — resolved — what the check is,
// and Gitlet's base and the path of the file holding the check's own token,
// with git's configuration for them; no secret it did not name, no harness's
// sign-in, no login's files, no commit identity, and the token itself in no
// variable, only in that file.
//
// Mutation: hand the box every code.checks.env entry, or the process's own
// model keys — the unnamed secret or ANTHROPIC_API_KEY reaches it, red; run
// the check's command with ANTHROPIC_API_KEY — the command was run with it,
// red; put the token in a variable, red; let the company's value of a variable
// the engine sets stand, red.
func TestACheckBoxHoldsNoModelCredential(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-the-engine's-own")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "the-engine's-plan")
	f := newFleet(t)
	f.company.Code.Checks.Env = map[string]string{"NPM_TOKEN": "${NPM_SECRET}", "DEPLOY_KEY": "never-named",
		sandbox.WorkspaceVar: "/srv/elsewhere"}
	f.runner(f.options("git-a", 1, &order{nodes: []string{"git-a"}}))

	d := def("unit", time.Minute)
	d.Env = []string{"NPM_TOKEN", sandbox.WorkspaceVar}
	key := f.queue(oidOf("c"), d)
	box := f.container.box(t)
	spec := f.container.spec(0)
	if spec.Placement != sandbox.Container {
		t.Errorf("a check's box was made in %q, want a container: a check runs a change's own code", spec.Placement)
	}
	if spec.Harness != "" || len(spec.CredentialFiles) > 0 || len(spec.Repos) > 0 {
		t.Fatalf("a check's box was made with an agent %q, %d login files, %d run grants",
			spec.Harness, len(spec.CredentialFiles), len(spec.Repos))
	}
	allowed := append([]string{"NPM_TOKEN", sandbox.GitURLVar, sandbox.GitAccessFileVar, sandbox.WorkspaceVar, "GIT_CONFIG_COUNT",
		sandbox.GitConfigParametersVar},
		config.ReservedCheckEnv()...)
	for name, value := range spec.Env {
		switch {
		case strings.HasPrefix(name, "GIT_CONFIG_KEY_"):
			if value == "user.name" || value == "user.email" {
				t.Errorf("a check's box is given a commit identity (%s): it acts as nobody", value)
			}
		case strings.HasPrefix(name, "GIT_CONFIG_VALUE_"):
		case !slices.Contains(allowed, name):
			t.Errorf("a check's box holds %s, which nothing gives it", name)
		}
	}
	if got := spec.Env["NPM_TOKEN"]; got != "npm-from-the-environment" {
		t.Errorf("NPM_TOKEN = %q, want the named secret resolved", got)
	}
	for name, want := range map[string]string{"CREWLET_CHECK_REPO": "web", "CREWLET_CHECK_SHA": key.OID,
		"CREWLET_CHECK_NAME": "unit", "CREWLET_CHECK_ATTEMPT": "1",
		"CREWLET_CHECK_API": codeBase + "/web", sandbox.GitURLVar: gitBase,
		sandbox.GitAccessFileVar: sandbox.DefaultHome + "/" + sandbox.GitAccessFile,
		sandbox.WorkspaceVar:     sandbox.DefaultHome + "/workspace"} {
		if got := spec.Env[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	f.container.end(box, 0, "")
	f.ended(key)
	token, err := box.ReadFile(t.Context(), sandbox.GitAccessFile)
	if err != nil || !strings.Contains(string(token), ".chk-web-unit-1-") {
		t.Errorf("the box's token file holds %q (%v), want its check's token", token, err)
	}
	for name, value := range spec.Env {
		if len(token) > 0 && strings.Contains(value, string(token)) {
			t.Errorf("the box's variable %s holds its token, which only its file holds", name)
		}
	}
	// Read once the attempt has ENDED, never once its box is made: the box
	// is handed to the case before the runner sets it up and long before it
	// starts the command, so a read between sees only what ran by then.
	if bg := box.Background(); len(bg) != 1 {
		t.Fatalf("the premise: the box ran the check's command once, it ran %q", bg)
	}
	for _, exec := range box.Execs() {
		for name := range exec.Env {
			if strings.Contains(name, "ANTHROPIC") || strings.Contains(name, "CLAUDE") {
				t.Errorf("a command of the check's box was run with %s", name)
			}
		}
	}
}

// A CHECK'S BOX REACHES GITLET AS ITS CONTAINER DIALS IT: a node's bases at the
// documented single-host value name the engine host's loopback, which inside a
// container is the container itself, so the box is handed Gitlet's base and
// its commit's reads (CREWLET_CHECK_API) under the runtime's name for the
// engine host, the credential helper scoped to the URL its git dials; a base
// naming any other host reaches the box as written.
//
// Mutations, each red: hand the box the node's bases as written (the loopback
// case's box dials itself); rewrite CREWLET_CHECK_API alone, or the git base
// alone.
func TestACheckBoxReachesGitletAsItsContainerDialsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, git, code   string
		wantGit, wantCode string
	}{
		{"loopback bases", "http://127.0.0.1:8000/box/git", "http://127.0.0.1:8000/box/gitlet",
			"http://host.docker.internal:8000/box/git", "http://host.docker.internal:8000/box/gitlet/web"},
		{"public bases", gitBase, codeBase, gitBase, codeBase + "/web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			f.container.HostAlias = "host.docker.internal"
			o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
			o.Bases = basesOf(tc.git, tc.code)
			f.runner(o)

			key := f.queue(oidOf("c"), def("unit", time.Minute))
			box := f.container.box(t)
			env := f.container.spec(0).Env
			if env["CREWLET_CHECK_API"] != tc.wantCode || env[sandbox.GitURLVar] != tc.wantGit {
				t.Errorf("the box reads its commit at %q and clones from %q, want %q and %q",
					env["CREWLET_CHECK_API"], env[sandbox.GitURLVar], tc.wantCode, tc.wantGit)
			}
			scope := sandbox.GitConfigParameter("credential."+tc.wantGit+"/.helper", "")
			if got := env[sandbox.GitConfigParametersVar]; !strings.Contains(got, scope) {
				t.Errorf("%s=%q, want the helper scoped to %s, the URL the box's git dials",
					sandbox.GitConfigParametersVar, got, tc.wantGit)
			}
			f.container.end(box, 0, "")
			f.ended(key)
		})
	}
}

// A CHECK SPENDS NO TOKENS: the runner imports none of the packages an LLM's
// spend or a budget is charged through, and an ended attempt records its cost
// as its duration alone.
//
// THE RUNNER'S CLOCK IS THE CASE'S, frozen an hour into tomorrow (past the
// attempt's queuing, so it falls due at once) and moved 1.5 s by the case
// while the command runs: the duration spans the runner's own readings at
// claim and ending, so it is exactly what the case moved.
//
// Mutation: import the LLM provider layer or the spend ledger into the runner,
// red; record no duration, or read it off the wall clock rather than the
// runner's, red.
func TestACheckSpendsNoTokens(t *testing.T) {
	t.Parallel()
	p, err := build.Default.ImportDir(filepath.Join(sourcetree.Root(t), "internal", "gitlet", "checkrun"), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range p.Imports {
		for _, charged := range []string{"/internal/providers/llm", "/internal/auxspend", "/internal/costlimit",
			"/internal/usage", "/internal/agent/"} {
			if strings.Contains(imp, charged) {
				t.Errorf("the check runner imports %s: a check charges no model's spend", imp)
			}
		}
	}
	f := newFleet(t)
	clock := &clock{at: time.Now().UTC().Truncate(24 * time.Hour).Add(25 * time.Hour)}
	o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
	o.Now = clock.now
	f.runner(o)
	key := f.queue(oidOf("d"), def("unit", time.Minute))
	box := f.container.box(t)
	f.await(key, "named its box", func(r gitlet.CheckRow) bool { return r.Box != "" })
	const took = 1500 * time.Millisecond
	clock.advance(took)
	f.container.end(box, 0, "")
	if row := f.ended(key); row.DurationMs != took.Milliseconds() {
		t.Errorf("an ended check's duration = %d ms, want the %d ms its run took on the runner's clock",
			row.DurationMs, took.Milliseconds())
	}
}

// A LOSING CLAIM STARTS NO BOX: two runners that each take themselves for the
// attempt's first rank claim it at once, the repository's checks writer
// refuses the second `claimed`, and only the holder makes a box — one box for
// the attempt, whichever node wins.
//
// Mutation: make the box before the claim (create-then-claim) — two boxes,
// red.
func TestALosingClaimStartsNoBox(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	other := newCell()
	m, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Container: other},
		DefaultPlacement: sandbox.Container,
		Runners:          map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.runner(f.options("git-a", 1, &order{nodes: []string{"git-a", "git-b"}}))
	b := f.options("git-b", 1, &order{nodes: []string{"git-b", "git-a"}})
	b.Boxes = func() (checkrun.Boxes, bool) { return m, true }
	f.runner(b)
	for i, oid := range []string{oidOf("1"), oidOf("2"), oidOf("3"), oidOf("4")} {
		key := f.queue(oid, def("unit", time.Minute))
		row := f.await(key, "named its box", func(r gitlet.CheckRow) bool { return r.Box != "" })
		if made := f.container.count() + other.count(); made != i+1 {
			t.Fatalf("after %d checks %d boxes were made (git-a %d, git-b %d): a lost claim made one", i+1, made,
				f.container.count(), other.count())
		}
		winner := f.container
		if row.Runner == "git-b" {
			winner = other
		}
		winner.end(winner.box(t), 0, "")
		f.ended(key)
	}
}

// A DEAD RUNNER'S CHECK RUNS AT MOST THREE ATTEMPTS: a runner that dies
// holding its claim — a crash at CheckAfterClaim, no box made and no ending
// recorded — and leaves the repository's git order has its attempt ended
// `errored runner_lost` by the repository's home; the case queues it again,
// standing in for the home's checks worker, a runner dies on it again, and
// past the third attempt a requeue is refused attempts_exhausted.
//
// Mutation: sweep only rows past their timeout — the lost runner's attempt is
// never ended, red.
func TestADeadRunnersCheckRunsAtMostThreeAttempts(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.faults.Arm(gitletfault.CheckAfterClaim, gitletfault.Action{Err: errors.New("the runner died")})
	f.runner(f.options("git-dead", 1, &order{nodes: []string{"git-dead"}}))
	gone := &order{nodes: []string{"git-home"}}
	sweep, err := checkrun.NewSweeper(checkrun.SweeperOptions{Clock: fleettime.New(nil, nil), Estate: estate{f.d}, Order: gone, Poll: fast.Poll})
	if err != nil {
		t.Fatal(err)
	}
	d := def("unit", time.Minute)
	key := f.queue(oidOf("e"), d)
	for attempt := 1; ; attempt++ {
		key.Attempt = attempt
		f.await(key, "claimed by the runner that dies", func(r gitlet.CheckRow) bool {
			return r.State == gitlet.CheckStateRunning && r.Runner == "git-dead"
		})
		repos, _, err := sweep.Due(t.Context(), statelogZero, "")
		if err != nil || !slices.Contains(repos, f.repo) {
			t.Fatalf("the home's listing = (%v, %v), want web, which holds a running check", repos, err)
		}
		if err := sweep.Work(t.Context(), f.repo, statelogZero); err != nil {
			t.Fatalf("the home's sweep: %v", err)
		}
		row := f.ended(key)
		if row.State != gitlet.CheckStateErrored || row.Reason != gitlet.CheckReasonRunnerLost {
			t.Fatalf("attempt %d of a dead runner's check = %+v, want errored runner_lost", attempt, row)
		}
		next := key
		next.Attempt++
		res, err := f.queueAs(next, d, gitlet.QueueRequeue)
		if attempt < gitlet.AutoRequeueAttempts {
			if err != nil || res.Refusal != "" {
				t.Fatalf("the requeue of attempt %d = (%+v, %v)", attempt, res, err)
			}
			continue
		}
		if err != nil || res.Refusal != gitlet.CheckRefusalAttemptsExhausted {
			t.Fatalf("a requeue past attempt %d = (%+v, %v), want attempts_exhausted", attempt, res, err)
		}
		break
	}
	if n := f.container.count(); n != 0 {
		t.Errorf("a runner that died at its claim made %d boxes", n)
	}
}

// A CANCELLED ROW STOPS ITS BOX: an attempt ended by somebody else while it
// runs — its head moved on — is found ended at the runner's next poll, its box
// closed, and nothing more recorded: the row keeps the cancellation.
//
// The runner's clock is the case's, frozen an hour into tomorrow: past the
// attempt's queuing, so it falls due at once, and never past its one-minute
// timeout, so its run ends by the cancellation or not at all. The run has
// returned once its container is free (its goroutine gives it back last), so
// whatever it records is recorded by then.
//
// Mutation: poll the box alone, never the row — the box runs on, red; record
// the run's own ending, a measurement, over the cancellation — red.
func TestACancelledRowStopsItsBox(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	clock := &clock{at: time.Now().UTC().Truncate(24 * time.Hour).Add(25 * time.Hour)}
	o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
	o.Now = clock.now
	r := f.runner(o)
	key := f.queue(oidOf("f"), def("unit", time.Minute))
	box := f.container.box(t)
	f.await(key, "named its box", func(r gitlet.CheckRow) bool { return r.Box == box.ID() })
	res, err := f.d.Served().PublishChecks(t.Context(), gitlet.ChecksRequest{OpID: newOpID("code_check_cancel"),
		Finished: &gitlet.CheckFinished{CheckKey: key, State: gitlet.CheckStateCancelled,
			Reason: gitlet.CheckReasonSuperseded, FinishedAt: clock.now()}})
	if err != nil || res.Refusal != "" {
		t.Fatalf("cancel the running attempt: (%+v, %v)", res, err)
	}
	eventually(t, "the cancelled attempt's run returned", func() bool {
		return r.Held() == 0
	})
	if !box.Closed() {
		t.Error("the run of a cancelled attempt returned with its box open")
	}
	if row, _ := f.row(key); row.State != gitlet.CheckStateCancelled || row.Reason != gitlet.CheckReasonSuperseded {
		t.Errorf("the cancelled attempt's row = %+v, want its cancellation kept", row)
	}
}

// GITLET.MAX_CHECKS BOUNDS A NODE'S CONTAINERS: a runner of two runs two of
// five queued checks and leaves three queued, and each that ends frees a
// container the next takes. The three are read as queued once a walk begun
// after both boxes were made has ended (walks.walked): the walk that claimed
// the two had ended by then, a runner walking one walk at a time, and so had
// considered every attempt it would.
//
// Mutation: claim whatever is queued, containers or not — five claims at once,
// red; take a container past max_checks on the walks after the first — the
// walk after the claims takes a third, red.
func TestMaxChecksBoundsANodesContainers(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	o := f.options("git-a", 2, &order{nodes: []string{"git-a"}})
	var w walks
	w.counting(&o)
	r := f.runner(o)
	var keys []gitlet.CheckKey
	for _, s := range []string{"1", "2", "3", "4", "5"} {
		keys = append(keys, f.queue(oidOf(s), def("unit", time.Minute)))
	}
	first, second := f.container.box(t), f.container.box(t)
	w.walked(t, r, 1)
	if r.Held() != 2 {
		t.Fatalf("a runner of two containers holds %d checks", r.Held())
	}
	queued := 0
	for _, key := range keys {
		if row, _ := f.row(key); row.State == gitlet.CheckStateQueued {
			queued++
		}
	}
	if queued != 3 {
		t.Fatalf("%d of five checks wait queued, want three", queued)
	}
	f.container.end(first, 0, "")
	third := f.container.box(t)
	if n := f.container.count(); n != 3 {
		t.Fatalf("a container freed made %d boxes in all, want three", n)
	}
	f.container.end(second, 0, "")
	f.container.end(third, 0, "")
}

// A TIMED OUT CHECK FAILS: a command still running past its check's own
// timeout is stopped — its box closed — and its attempt FAILED `timed_out`,
// a measurement of the commit, with the last of its output.
//
// Mutation: end it errored — infrastructure's — and the row says errored, red.
func TestATimedOutCheckFails(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.runner(f.options("git-a", 1, &order{nodes: []string{"git-a"}}))
	key := f.queue(oidOf("7"), def("slow", time.Second))
	box := f.container.box(t)
	box.Put(box.Home()+"/.crewlet-check/output", "still going\n")
	row := f.ended(key)
	if row.State != gitlet.CheckStateFailed || row.Reason != gitlet.CheckReasonTimedOut || row.ExitCode != nil {
		t.Fatalf("a command past its timeout = %+v, want failed timed_out", row)
	}
	if tail := f.detail(key).Tail; !strings.Contains(tail, "still going") {
		t.Errorf("the timed out run's tail = %q, want its output's end", tail)
	}
	if !box.Closed() {
		t.Error("a timed out check's box was left open")
	}
}

// A CHECK OF A COMPANY THAT RUNS NONE ENDS UNRUN: a company that sets no
// providers.sandbox.local.image runs no check, so the node whose turn it is
// ends each `errored defs_invalid`, naming the image, and makes no box — on a
// node with a sandbox catalogue and on one with none alike, since a company
// may configure no providers.sandbox at all.
//
// Mutation: walk nothing on a node with no catalogue — that case's attempt
// waits queued, red; claim the attempt rather than end it — a box is made or
// the row ends box_failed, red.
func TestACheckOfACompanyThatRunsNoneEndsUnrun(t *testing.T) {
	t.Parallel()
	for name, catalogue := range map[string]bool{"with a catalogue": true, "with none": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			f.company.Providers.Sandbox = &config.SandboxProvider{Local: &config.LocalSandbox{}}
			o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
			if !catalogue {
				f.company.Providers.Sandbox = nil
				o.Boxes = func() (checkrun.Boxes, bool) { return nil, false }
			}
			f.runner(o)
			key := f.queue(oidOf("8"), def("unit", time.Minute))
			row := f.ended(key)
			if row.State != gitlet.CheckStateErrored || row.Reason != gitlet.CheckReasonDefsInvalid ||
				!strings.Contains(row.Summary, "providers.sandbox.local.image") {
				t.Fatalf("a check of a company that runs none = %+v, want errored defs_invalid naming the image",
					row)
			}
			if n := f.container.count(); n != 0 {
				t.Errorf("%d boxes were made for a check no node runs", n)
			}
		})
	}
}

// A CHECK WHOSE BOX'S CREDENTIAL CANNOT BE MINTED RUNS NOWHERE: the node ends
// it `errored box_failed`, saying why the minter refused, and makes no box.
//
// Mutation: end the attempt without the minter's reason, and its summary
// names none.
func TestACheckWhoseCredentialIsRefusedEndsUnrun(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	opts := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
	opts.Tokens = refusing{}
	f.runner(opts)
	key := f.queue(oidOf("9"), def("unit", time.Minute))
	row := f.ended(key)
	if row.State != gitlet.CheckStateErrored || row.Reason != gitlet.CheckReasonBoxFailed ||
		!strings.Contains(row.Summary, "no credential for this check") {
		t.Fatalf("a check whose credential was refused = %+v, want errored box_failed saying why", row)
	}
	if n := f.container.count(); n != 0 {
		t.Errorf("%d boxes were made for a check no credential admits", n)
	}
}

// refusing mints no check's token, saying why.
type refusing struct{}

func (refusing) Mint(gitlet.CheckKey, string, time.Duration) (string, error) {
	return "", errors.New("no credential for this check")
}

// A RUNNER RANKS AN ATTEMPT BY ITS REPOSITORY'S GIT ORDER: the node at rank
// one claims only once the attempt has waited a stagger, so the home — rank
// zero — claims first wherever it can; and a home with no container free leaves
// the attempt to the runner-up a stagger later.
//
// THE RUNNERS' CLOCK IS THE CASE'S: a rank falls due by that clock alone, so
// a home too loaded to walk within a stagger of the wall clock never loses
// its turn to the runner-up, whose turn comes only when the case moves the
// clock a stagger on.
//
// Mutation: claim at every rank at once — the runner-up takes the attempt
// short of its stagger, red.
func TestTheHomeClaimsFirstAndItsRunnerUpAStaggerLater(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	other := newCell()
	m, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Container: other},
		DefaultPlacement: sandbox.Container,
		Runners:          map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{}
	nodes := []string{"git-home", "git-next"}
	home := f.options("git-home", 1, &order{nodes: nodes})
	home.Now = clk.now
	f.runner(home)
	ranked := &countedOrder{order: order{nodes: nodes}}
	next := f.options("git-next", 1, ranked)
	next.Boxes = func() (checkrun.Boxes, bool) { return m, true }
	next.Now = clk.now
	f.runner(next)

	first := f.queue(oidOf("9"), def("unit", time.Minute))
	clk.set(f.queuedAt(first))
	if row := f.await(first, "claimed", func(r gitlet.CheckRow) bool { return r.Runner != "" }); row.Runner !=
		"git-home" {
		t.Fatalf("the first attempt was claimed by %s, want its home", row.Runner)
	}
	// THE HOME'S ONE SLOT IS HELD: the next attempt is its runner-up's once
	// it has waited a stagger, and not at any walk before. A third walk
	// begins only once the second has ended, so by then two walks have
	// ranked it a millisecond short, the second wholly after the clock
	// moved, and a claim either made is on the row.
	second := f.queue(oidOf("b"), def("unit", time.Minute))
	queued := f.queuedAt(second)
	clk.set(queued.Add(fast.Stagger - time.Millisecond))
	walked := ranked.asked.Load()
	early := func() {
		if row, _ := f.row(second); row.Runner != "" {
			t.Fatalf("with the home full the attempt was claimed by %s a millisecond short of a stagger (%s)",
				row.Runner, fast.Stagger)
		}
	}
	eventually(t, "three walks of the runner-up ranking the attempt", func() bool {
		early()
		return ranked.asked.Load() >= walked+3
	})
	early()
	clk.set(queued.Add(fast.Stagger))
	if row := f.await(second, "claimed", func(r gitlet.CheckRow) bool { return r.Runner != "" }); row.Runner !=
		"git-next" {
		t.Fatalf("with the home full the attempt was claimed by %s once it had waited a stagger, want git-next",
			row.Runner)
	}
	f.container.end(f.container.box(t), 0, "")
	other.end(other.box(t), 0, "")
}

// countedOrder is a git order that counts the walks ranking an attempt by it:
// a runner asks its order once a walk for each repository it holds a queued
// attempt of (Runner.rank).
type countedOrder struct {
	order
	asked atomic.Int64
}

func (o *countedOrder) GitOrder(repo string) ([]string, error) {
	o.asked.Add(1)
	return o.order.GitOrder(repo)
}

// A NODE WHOSE BOXES REACH NO GITLET CLAIMS NO CHECK, since a box that can't
// clone its commit would end each attempt errored: it says why once, and
// nothing while it isn't known yet, and claims from the walk that finds an
// address on, its box told that one.
//
// Mutations, each red: claim with no bases (Runner.configured); say so of bases
// that aren't known yet; give the box none of the walk's (attempt.bases).
func TestANodeWhoseBoxesReachNoGitletClaimsNoCheck(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	key := f.queue(oidOf("7"), def("unit", time.Minute))
	reads := &queueReads{Estate: estate{f.d}}
	o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
	o.Estate = reads
	type answer struct {
		bases checkrun.Bases
		err   error
	}
	var now atomic.Pointer[answer]
	now.Store(&answer{}) // Not known yet.
	o.Bases = func(sandbox.Placement) (checkrun.Bases, error) { a := now.Load(); return a.bases, a.err }
	logged := logging(&o)
	var w walks
	w.counting(&o)
	r := f.runner(o)

	w.walked(t, r, 3)
	if n := logged.count("code_checks_cell_unconfigured"); n != 0 {
		t.Errorf("a node that doesn't know yet where its boxes reach Gitlet said so %d times, want none", n)
	}
	now.Store(&answer{err: errors.New("nothing answers at https://company.example.com")})
	w.walked(t, r, 3)
	if n := logged.count("code_checks_cell_unconfigured"); n != 1 {
		t.Errorf("a node whose boxes reach no Gitlet said so %d times, want once", n)
	}
	if n := reads.count(); n != 0 {
		t.Errorf("a node whose boxes reach no Gitlet read the queue %d times, want none", n)
	}
	if row, _ := f.row(key); row.State != gitlet.CheckStateQueued {
		t.Errorf("the attempt is %s, want it queued for a node whose boxes reach Gitlet", row.State)
	}

	now.Store(&answer{bases: checkrun.Bases{Git: gitBase, Code: codeBase}})
	r.Nudge()
	box := f.container.box(t)
	env := f.container.spec(0).Env
	if env[sandbox.GitURLVar] != gitBase || env["CREWLET_CHECK_API"] != codeBase+"/web" {
		t.Errorf("the box clones from %q and reads its commit at %q, want %q and %q", env[sandbox.GitURLVar],
			env["CREWLET_CHECK_API"], gitBase, codeBase+"/web")
	}
	f.container.end(box, 0, "")
	f.ended(key)
}

// A RUNNER NEEDS SOMEBODY TO ASK WHERE A BOX REACHES GITLET: one built without
// would claim no check and say nothing, or claim each and fail it.
func TestARunnerNeedsItsBoxesBases(t *testing.T) {
	t.Parallel()
	o := wholeOptions()
	o.Bases = nil
	if _, err := checkrun.New(o); !errors.Is(err, checkrun.ErrOptions) || !strings.Contains(err.Error(), "Bases") {
		t.Errorf("New with no Bases = %v, want ErrOptions naming Bases", err)
	}
	if _, err := checkrun.New(wholeOptions()); err != nil {
		t.Errorf("New with every option: %v", err)
	}
}

// A RUNNER AND A SWEEPER ARE NEVER BUILT OFF THE FLEET'S TIME: an unset Clock
// is refused by name, never read as this node's own, on which a claim another
// node stamped would be swept early (ADR-0203).
func TestARunnerAndASweeperNeedTheFleetsTime(t *testing.T) {
	t.Parallel()
	o := wholeOptions()
	o.Clock = fleettime.Clock{}
	if _, err := checkrun.New(o); !errors.Is(err, checkrun.ErrOptions) || !strings.Contains(err.Error(), "Clock") {
		t.Errorf("New with no Clock = %v, want ErrOptions naming Clock", err)
	}
	_, err := checkrun.NewSweeper(checkrun.SweeperOptions{Estate: estate{}, Order: &order{}, Poll: time.Second})
	if !errors.Is(err, checkrun.ErrOptions) || !strings.Contains(err.Error(), "Clock") {
		t.Errorf("NewSweeper with no Clock = %v, want ErrOptions naming Clock", err)
	}
}

// wholeOptions are a runner's options with every one New requires.
func wholeOptions() checkrun.Options {
	return checkrun.Options{Clock: fleettime.New(nil, nil), NodeID: "git-a", Estate: estate{}, Order: &order{},
		Boxes:   func() (checkrun.Boxes, bool) { return nil, false },
		Company: func() (checkrun.Company, bool) { return checkrun.Company{}, false }, Tokens: tokens{},
		Bases: basesOf(gitBase, codeBase)}
}

// A RUNNER'S TIMING IS WHOLE OR UNSET: a cadence of zero is no cadence — a
// box polled every zero seconds panics its ticker — so New refuses a Timing
// with any cadence unset, and takes a whole one or none (Production).
func TestARunnerTakesAWholeTimingOrNone(t *testing.T) {
	t.Parallel()
	noEnd := fast
	noEnd.End = 0
	for name, timing := range map[string]checkrun.Timing{
		"a poll alone": {Poll: time.Second}, "every cadence but the ending's": noEnd,
	} {
		o := wholeOptions()
		o.Timing = timing
		if _, err := checkrun.New(o); !errors.Is(err, checkrun.ErrOptions) {
			t.Errorf("New with %s = %v, want ErrOptions", name, err)
		}
	}
	for name, timing := range map[string]checkrun.Timing{"none": {}, "a whole one": fast} {
		o := wholeOptions()
		o.Timing = timing
		if _, err := checkrun.New(o); err != nil {
			t.Errorf("New with %s: %v", name, err)
		}
	}
}

// A RUNNER STAMPS ITS CLAIM ON THE FLEET'S TIME: the running row's StartedAt is
// the latest its fleet time reads, which another node's sweep ages, never its
// own clock, here 40 minutes off; and the record naming its box repeats that
// claim, so the box is named.
//
// Mutation: stamp the claim, or the box's record, on the runner's own clock,
// and the row's StartedAt, or its box, is wrong, red.
func TestARunnerStampsItsClaimOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	stamp := time.Now().UTC().Add(-40 * time.Minute).Truncate(time.Second)
	o := f.options("git-a", 1, &order{nodes: []string{"git-a"}})
	o.Clock = fleetAt(stamp.Add(-time.Second), time.Second)
	f.runner(o)
	check := f.queue(oidOf("a"), def("unit", time.Minute))
	box := f.container.box(t)
	running := f.await(check, "named its box", func(r gitlet.CheckRow) bool { return r.Box == box.ID() })
	if !running.StartedAt.Shown().Equal(stamp) {
		t.Errorf("the running row's StartedAt = %s, want the fleet's latest %s", running.StartedAt.Shown(), stamp)
	}
	f.container.end(box, 0, "ok\n")
	f.ended(check)
}
