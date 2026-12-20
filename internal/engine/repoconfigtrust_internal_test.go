package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// trustBase is coord.Fleet under a name an embedding can take: embedded as
// coord.Fleet, its field would hide the interface's own Fleet method.
type trustBase = coord.Fleet

// trustsDown is a coordination store whose trusts cannot be reached.
type trustsDown struct{ trustBase }

func (trustsDown) PutRepoConfigTrust(context.Context, coord.RepoConfigTrust, uint64) (coord.RepoConfigTrust,
	bool, error) {
	return coord.RepoConfigTrust{}, false, fmt.Errorf("%w: the trusts did not answer", coord.ErrUnavailable)
}

func (trustsDown) DeleteRepoConfigTrust(context.Context, coord.RepoConfigTrustRef, uint64) (bool, error) {
	return false, fmt.Errorf("%w: the trusts did not answer", coord.ErrUnavailable)
}

func (trustsDown) RepoConfigTrustsOf(context.Context, uuid.UUID) ([]coord.RepoConfigTrust, error) {
	return nil, fmt.Errorf("%w: the trusts did not answer", coord.ErrUnavailable)
}

// trustsContended is a coordination store where another writer keeps
// changing the seat's trust: every create finds a record, gone again by the
// read after it, and every withdrawal finds its version moved.
type trustsContended struct{ trustBase }

func (trustsContended) PutRepoConfigTrust(context.Context, coord.RepoConfigTrust, uint64) (coord.RepoConfigTrust,
	bool, error) {
	return coord.RepoConfigTrust{}, false, nil
}

func (trustsContended) DeleteRepoConfigTrust(context.Context, coord.RepoConfigTrustRef, uint64) (bool, error) {
	return false, nil
}

// trustRig is an engine with a sandbox runtime holding one Antigravity run of
// seat swe, granted Gitlet's web, whose trusts are kept in fleet and whose
// audits are kept in sent.
type trustRig struct {
	e      *Engine
	fleet  *coordmemory.Fleet
	sent   *publishedQueue
	turn   *turnctx.Turn
	launch string
	webID  uuid.UUID
}

// boxGitBase is the rig's Gitlet base a box dials.
const boxGitBase = "https://git.example.com/box/git"

func newTrustRig(t *testing.T) *trustRig {
	t.Helper()
	return newTrustRigOn(t, executor.AntigravityCLIName)
}

// newTrustRigOn is [newTrustRig] with its run on agent, the harness the
// launch picked.
func newTrustRigOn(t *testing.T, agent string) *trustRig {
	t.Helper()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	sent := &publishedQueue{}
	e := &Engine{backends: &Backends{Queue: sent, Fleet: fleet}, boxGitURL: boxGitBase}
	pending := sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
	e.useSandbox(pending, nil)
	seat := &org.Role{Name: "SWE"}
	tc := &turnctx.Turn{RunID: statelog.NewOpID(time.Now(), ""), Seat: seat,
		Org: &org.Organization{Name: "Acme", Roles: []*org.Role{seat}}}
	webID := uuid.New()
	row, err := pending.BeginLaunch(ctx, sandbox.PendingRun{TurnID: tc.RunID, AgentHandle: tc.Handle(),
		AgentID: tc.AgentID(), Role: "SWE", Harness: agent,
		Placement: string(sandbox.Direct), Reply: "tool", CreatedAt: time.Now().UTC(),
		Repos: []sandbox.RunRepo{{Repo: "web", RepoID: webID.String(), Branch: "seats/swe/x",
			Access: sandbox.RepoWrite}}}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("begin the launch: %v", err)
	}
	return &trustRig{e: e, fleet: fleet, sent: sent, turn: tc, launch: row.LaunchID, webID: webID}
}

// chain makes the live company hold the rig's seat on the executor chain
// keys, drawn from zulu (Claude Code) and agy (Antigravity), both with an
// in-box runner.
func (r *trustRig) chain(t *testing.T, keys org.ProviderKeys) {
	t.Helper()
	agy := harnessProvider(t, chainMember{key: "agy", agent: executor.AntigravityCLIName, model: "gemini-golden"})
	zulu := harnessProvider(t, chainMember{key: "zulu", agent: "claude-code", model: "claude-golden"})
	models, err := phase.NewRegistry([]phase.Entry{{Key: "zulu", Provider: zulu}, {Key: "agy", Provider: agy}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		DefaultPlacement: sandbox.Direct,
		Runners: map[string]sandbox.Runner{
			executor.AntigravityCLIName: sandbox.NewFakeRunner(executor.AntigravityCLIName),
			"claude-code":               sandbox.NewFakeRunner("claude-code"),
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	r.turn.Seat.LLM = keys
	r.e.epoch.current.Store(&Company{Org: r.turn.Org, Models: models, catalogue: manager})
}

// alias makes the rig's cell a container one whose boxes reach the engine host
// as name.
func (r *trustRig) alias(t *testing.T, name string) {
	t.Helper()
	c := r.e.Company()
	cell := sandbox.NewFakeProvider()
	cell.HostAlias = name
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: cell},
		DefaultPlacement: sandbox.Direct,
		Runners: map[string]sandbox.Runner{
			executor.AntigravityCLIName: sandbox.NewFakeRunner(executor.AntigravityCLIName),
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	c.catalogue = manager
}

// digestOf is a distinct digest per n.
func digestOf(n int) string { return fmt.Sprintf("%064x", n+1) }

// request is a trust of repo at digest n.
func (r *trustRig) request(repo builtin.RepoConfigRepo, n int) builtin.RepoConfigTrustRequest {
	return builtin.RepoConfigTrustRequest{Repo: repo, Harness: repoconfig.AntigravityCLI, Digest: digestOf(n),
		Roots: []coord.RepoConfigRoot{{Path: ".agents", Files: 1, Bytes: 10}}, Reason: "read every hook"}
}

// held is every trust the store holds for the rig's seat.
func (r *trustRig) held(t *testing.T) []coord.RepoConfigTrust {
	t.Helper()
	got, err := r.fleet.RepoConfigTrustsOf(t.Context(), uuid.MustParse(r.turn.AgentID()))
	if err != nil {
		t.Fatalf("reading the seat's trusts: %v", err)
	}
	return got
}

// audits is every `repo_config_trust_acted` the rig published, in order.
func (r *trustRig) audits() []types.RepoConfigTrustActed {
	r.sent.mu.Lock()
	defer r.sent.mu.Unlock()
	var out []types.RepoConfigTrustActed
	for _, ev := range r.sent.sent {
		if rec, ok := ev.Data.(*types.RepoConfigTrustActed); ok {
			out = append(out, *rec)
		}
	}
	return out
}

// A TRUST OF A GITLET REPOSITORY IS KEYED BY THE ID ITS RUN WAS GRANTED, never
// its name, so a rename moves nothing: the record names the seat, gitlet:<id>
// and the digest, and is audited as the seat's own act. The same trust again
// is held, not written twice.
//
// Mutation: key by the repository's name → the record's key is not the id's.
func TestATrustOfAGitletRepositoryIsKeyedByTheIdItsRunWasGranted(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	desk := runTrusts{engine: rig.e}
	got, err := desk.Trust(t.Context(), rig.turn, rig.launch, rig.request(builtin.RepoConfigRepo{Name: "web"}, 0))
	want := coord.RepoConfigGitletKey(rig.webID)
	if err != nil || got.Held || got.Trust.RepoKey != want || got.Trust.Repo != "web" ||
		got.Trust.By != rig.turn.Handle() {
		t.Fatalf("the trust answered %+v, %v; want it written under %s by %s", got, err, want, rig.turn.Handle())
	}
	if held := rig.held(t); len(held) != 1 || held[0].RepoKey != want || held[0].Digest != digestOf(0) {
		t.Fatalf("the store holds %+v, want the one trust of %s", held, want)
	}
	again, err := desk.Trust(t.Context(), rig.turn, rig.launch, rig.request(builtin.RepoConfigRepo{Name: "web"}, 0))
	if err != nil || !again.Held || len(rig.held(t)) != 1 {
		t.Fatalf("the same trust again answered %+v, %v with %d held; want it held once", again, err,
			len(rig.held(t)))
	}
	audits := rig.audits()
	if len(audits) != 2 || audits[0].RepoKey != want || audits[0].Action != types.RepoConfigTrust ||
		audits[0].ActorKind != "agent" || audits[0].Agent != rig.turn.AgentID() ||
		audits[0].Outcome != types.AuditApplied || audits[0].Reason != "read every hook" {
		t.Fatalf("the trusts were audited as %+v, want two applied trusts of %s by the seat", audits, want)
	}
}

// A TRUST NAMES ONLY A REPOSITORY ITS RUN CAN LOAD, FOR ITS OWN HARNESS: a
// Gitlet name the run did not check out is not found, a URL of this company's
// own Gitlet is refused (the box keys those checkouts by id), and another
// harness's config is refused, each with nothing written and the refusal
// audited; a remote on another host is keyed by its remote key.
//
// Mutation: keep a remote by the URL as spelt → its credential is kept, red.
//
// Mutations, each red: skip the harness check; skip the Gitlet URL check.
func TestATrustNamesOnlyARepositoryItsRunCanLoadForItsOwnHarness(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		repo    string
		harness repoconfig.Harness
		err     error
		refusal tools.Refusal
	}{
		{"a Gitlet repository the run did not check out", "api", repoconfig.AntigravityCLI,
			builtin.ErrRepoNotCheckedOut, tools.RefusalNotFound},
		{"this company's Gitlet by its URL", "https://x-access-token:sk-not-real@git.example.com/box/git/web.git",
			repoconfig.AntigravityCLI,
			builtin.ErrRepoConfigRepoRefused, tools.RefusalInvalid},
		{"another harness's config", "web", "claude-code", builtin.ErrRepoConfigOtherHarness,
			tools.RefusalInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTrustRig(t)
			repo := builtin.RepoConfigRepo{Name: tc.repo}
			if key, err := repoconfig.RemoteKey(tc.repo); err == nil {
				repo.Remote = key
			}
			req := rig.request(repo, 0)
			req.Harness = tc.harness
			_, err := runTrusts{engine: rig.e}.Trust(t.Context(), rig.turn, rig.launch, req)
			if !errors.Is(err, tc.err) {
				t.Fatalf("the trust answered %v, want %v", err, tc.err)
			}
			if held := rig.held(t); len(held) != 0 {
				t.Errorf("a refused trust left %+v", held)
			}
			if a := rig.audits(); len(a) != 1 || a[0].Outcome != types.AuditRefused ||
				a[0].Refusal != string(tc.refusal) {
				t.Errorf("the refusal was audited as %+v, want one refused %s", a, tc.refusal)
			}
		})
	}
	// A REMOTE IS KEPT BY ITS HOST AND PATH, the URL's user part, which may
	// carry a credential, in neither the record nor the audit.
	rig := newTrustRig(t)
	const url = "https://x-access-token:sk-not-real@github.com/acme/tools.git"
	key, err := repoconfig.RemoteKey(url)
	if err != nil {
		t.Fatalf("RemoteKey: %v", err)
	}
	got, err := runTrusts{engine: rig.e}.Trust(t.Context(), rig.turn, rig.launch,
		rig.request(builtin.RepoConfigRepo{Name: url, Remote: key}, 0))
	if err != nil || got.Trust.RepoKey != key || got.Trust.Repo != "github.com/acme/tools" {
		t.Fatalf("a remote's trust answered %+v, %v; want it keyed %s and named by host and path", got, err, key)
	}
	if a := rig.audits(); len(a) != 1 || strings.Contains(fmt.Sprintf("%+v", a[0]), "sk-not-real") {
		t.Errorf("the remote's trust was audited as %+v, its URL's credential included", a)
	}
}

// A TRUST MAY NAME ANY HARNESS A LAUNCH OF ITS SEAT RUNS: a fallover launch
// runs another member of the seat's executor chain and loads that member's
// trusts, so a run on Claude Code may trust Antigravity's config where
// Antigravity is in its seat's chain, and is refused it, naming the harnesses
// the seat's runs do run, where it is not.
//
// Mutation: hold the harness to the run's own → the chain case is refused, red.
func TestATrustMayNameAnyHarnessOfItsSeatsExecutorChain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		chain org.ProviderKeys
		ok    bool
	}{
		{"Antigravity later in the chain", org.ProviderKeys{"zulu", "agy"}, true},
		{"a chain without Antigravity", org.ProviderKeys{"zulu"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTrustRigOn(t, "claude-code")
			rig.chain(t, tc.chain)
			got, err := runTrusts{engine: rig.e}.Trust(t.Context(), rig.turn, rig.launch,
				rig.request(builtin.RepoConfigRepo{Name: "web"}, 0))
			switch {
			case tc.ok && (err != nil || got.Trust.Harness != repoconfig.AntigravityCLI || len(rig.held(t)) != 1):
				t.Fatalf("a trust of a chain member's config answered %+v, %v; want it written", got, err)
			case !tc.ok && (!errors.Is(err, builtin.ErrRepoConfigOtherHarness) ||
				!strings.Contains(err.Error(), `your seat's runs run "claude-code", not "antigravity-cli"`)):
				t.Fatalf("a trust of a harness outside the chain answered %v, want it refused naming claude-code", err)
			case !tc.ok && len(rig.held(t)) != 0:
				t.Fatalf("a refused trust left %+v", rig.held(t))
			}
		})
	}
}

// A SEAT HOLDS AT MOST coord.MaxRepoConfigTrustsPerRepo TRUSTS OF ONE
// REPOSITORY'S CONFIG: the trust past it drops the oldest by the store's
// version, never the one just written, and names the digest dropped, in its
// answer and its audit. Another repository's trusts are untouched.
//
// Mutations, each red: drop none; drop the newest; count every repository.
func TestATrustPastTheCapDropsTheOldestOfThatRepository(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	desk := runTrusts{engine: rig.e}
	ctx := t.Context()
	other, err := repoconfig.RemoteKey("https://github.com/acme/other")
	if err != nil {
		t.Fatalf("RemoteKey: %v", err)
	}
	if _, err := desk.Trust(ctx, rig.turn, rig.launch,
		rig.request(builtin.RepoConfigRepo{Name: "https://github.com/acme/other", Remote: other}, 99)); err != nil {
		t.Fatalf("trusting another repository: %v", err)
	}
	web := builtin.RepoConfigRepo{Name: "web"}
	for n := range coord.MaxRepoConfigTrustsPerRepo {
		got, err := desk.Trust(ctx, rig.turn, rig.launch, rig.request(web, n))
		if err != nil || len(got.Dropped) != 0 {
			t.Fatalf("trust %d answered %+v, %v; want it written with nothing dropped", n, got, err)
		}
	}
	got, err := desk.Trust(ctx, rig.turn, rig.launch, rig.request(web, coord.MaxRepoConfigTrustsPerRepo))
	if err != nil || !slices.Equal(got.Dropped, []string{digestOf(0)}) {
		t.Fatalf("the trust past the cap answered %+v, %v; want %s dropped", got, err, digestOf(0))
	}
	var webHeld, otherHeld int
	for _, h := range rig.held(t) {
		switch {
		case h.RepoKey == other:
			otherHeld++
		case h.Digest == digestOf(0):
			t.Errorf("the oldest trust %s is still held", h.Digest)
		default:
			webHeld++
		}
	}
	if webHeld != coord.MaxRepoConfigTrustsPerRepo || otherHeld != 1 {
		t.Errorf("the store holds %d of web and %d of the other repository, want %d and 1", webHeld, otherHeld,
			coord.MaxRepoConfigTrustsPerRepo)
	}
	audits := rig.audits()
	if last := audits[len(audits)-1]; !slices.Equal(last.Dropped, []string{digestOf(0)}) {
		t.Errorf("the trust past the cap was audited dropping %v", last.Dropped)
	}
}

// A STORE THAT CANNOT BE REACHED TRUSTS NOTHING, AND THE RUN IS TOLD SO: the
// tool answers unavailable, the store holds nothing, and the audit says the
// write's outcome is unknown. A run that ended is told so before anything is
// asked of the store.
func TestATrustTheStoreCannotTakeIsAnsweredUnavailable(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	rig.e.backends.Fleet = trustsDown{trustBase: rig.fleet}
	tool := builtin.NewTrustRepositoryConfig(runTrusts{engine: rig.e})
	got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), rig.launch), rig.turn, map[string]any{
		"repo": "web", "harness": string(repoconfig.AntigravityCLI), "digest": digestOf(0),
		"roots": []any{map[string]any{"path": ".agents", "files": 1, "bytes": 10}}, "reason": "read every hook",
	})
	if err != nil || tools.RefusalOf(got) != tools.RefusalUnavailable ||
		!strings.Contains(got.Output, "Nothing was trusted") {
		t.Fatalf("a trust the store could not take answered %v %v %q, want unavailable", err, tools.RefusalOf(got),
			got.Output)
	}
	if held := rig.held(t); len(held) != 0 {
		t.Errorf("the store holds %+v", held)
	}
	if a := rig.audits(); len(a) != 1 || a[0].Outcome != types.AuditUnknown {
		t.Errorf("the call was audited as %+v, want one unknown outcome", a)
	}
	_, err = runTrusts{engine: rig.e}.Trust(t.Context(), rig.turn, "another-job",
		rig.request(builtin.RepoConfigRepo{Name: "web"}, 0))
	if !errors.Is(err, builtin.ErrRepoConfigRunEnded) {
		t.Errorf("a job the row no longer holds answered %v, want it ended", err)
	}
}

// A TRUST OTHER WRITERS KEEP BEATING IS ANSWERED AS CONTENTION, never as a
// store that could not be reached: nothing was written, so the run is told to
// call again, and the audit records the conflict it was told.
//
// Mutation: answer it as the node's failure → "could not reach", red.
func TestATrustOtherWritersKeepBeatingIsAnsweredAsContention(t *testing.T) {
	t.Parallel()
	for _, args := range []map[string]any{
		{"repo": "web", "harness": string(repoconfig.AntigravityCLI), "digest": digestOf(0), "reason": "read it",
			"roots": []any{map[string]any{"path": ".agents", "files": 1, "bytes": 10}}},
		{"repo": "web", "harness": string(repoconfig.AntigravityCLI), "digest": digestOf(0), "revoke": true},
	} {
		rig := newTrustRig(t)
		if args["revoke"] == true {
			putTrust(t, rig.fleet, uuid.MustParse(rig.turn.AgentID()), coord.RepoConfigGitletKey(rig.webID), 0)
		}
		rig.e.backends.Fleet = trustsContended{trustBase: rig.fleet}
		tool := builtin.NewTrustRepositoryConfig(runTrusts{engine: rig.e})
		got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), rig.launch), rig.turn, args)
		if err != nil || tools.RefusalOf(got) != tools.RefusalConflict || !strings.Contains(got.Output, "Call it again") ||
			strings.Contains(got.Output, "could not reach") {
			t.Fatalf("a call other writers kept beating answered %v %v %q, want a conflict saying to call again",
				err, tools.RefusalOf(got), got.Output)
		}
		if a := rig.audits(); len(a) != 1 || a[0].Outcome != types.AuditRefused ||
			a[0].Refusal != string(tools.RefusalConflict) {
			t.Errorf("the call was audited as %+v, want one refused conflict", a)
		}
	}
}

// A SEAT WITHDRAWS ONE TRUST: the digest it names goes, its other digests
// stay, the act is audited, and a digest it no longer trusts withdraws nothing.
func TestARevokeWithdrawsOnlyTheDigestItNames(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	desk := runTrusts{engine: rig.e}
	ctx := t.Context()
	web := builtin.RepoConfigRepo{Name: "web"}
	for n := range 2 {
		if _, err := desk.Trust(ctx, rig.turn, rig.launch, rig.request(web, n)); err != nil {
			t.Fatalf("trust %d: %v", n, err)
		}
	}
	revoke := builtin.RepoConfigRevokeRequest{Repo: web, Harness: repoconfig.AntigravityCLI, Digest: digestOf(0)}
	got, err := desk.Revoke(ctx, rig.turn, rig.launch, revoke)
	if err != nil || !got.Removed || got.RepoKey != coord.RepoConfigGitletKey(rig.webID) {
		t.Fatalf("the withdrawal answered %+v, %v", got, err)
	}
	if held := rig.held(t); len(held) != 1 || held[0].Digest != digestOf(1) {
		t.Fatalf("the store holds %+v, want the other digest alone", held)
	}
	if again, err := desk.Revoke(ctx, rig.turn, rig.launch, revoke); err != nil || again.Removed {
		t.Fatalf("withdrawing it again answered %+v, %v; want nothing removed", again, err)
	}
	audits := rig.audits()
	if last := audits[len(audits)-1]; last.Action != types.RepoConfigRevoke || last.Outcome != types.AuditApplied {
		t.Errorf("the withdrawal was audited as %+v", last)
	}
}

// A URL OF THIS COMPANY'S OWN GITLET IS REDIRECTED TO THE NAME THAT LOADS, in
// every spelling a seat meets: the box base as this node reads it and as a
// container box dials it, the address a person clones from (its /git/), and
// the public listener's box path (its /box/git/). A launch keys a Gitlet
// checkout by its id, so a trust under such a URL would never load. The
// refusal names code_checkout, the repository by its host and path, and the
// name where the URL holds it; no credential in the URL reaches the answer,
// the audit or the node's log. Another path on those hosts is trusted as the
// remote it names. Not parallel: it captures the process's log.
//
// Mutations, each red: drop the code_checkout naming; name the repository by
// the URL as spelt; drop any one spelling; take a whole host as the Gitlet.
func TestEverySpellingOfThisCompanysGitletIsRedirectedToItsName(t *testing.T) {
	logs := captureEngineLogs(t)
	const secret = "sk-not-real"
	for _, tc := range []struct {
		name, url, says string
	}{
		{"the box base as this node reads it", "http://x-access-token:" + secret + "@127.0.0.1:8080/box/git/web.git",
			`pass repo as "web", the name you checked it out under with ` + builtin.CodeCheckoutTool},
		{"the box base as a container box dials it",
			"http://x-access-token:" + secret + "@host.docker.internal:8080/box/git/web.git", `"web"`},
		{"the address a person clones from", "https://x-access-token:" + secret + "@crewlet.example.com/git/web.git",
			`"web"`},
		{"the public listener's box path", "https://hooks.example.com/box/git/web", `"web"`},
		{"a Gitlet path naming no repository", "https://crewlet.example.com/git/a/b",
			"pass repo as the name you checked it out under with " + builtin.CodeCheckoutTool},
		{"another path on the address a person clones from", "https://crewlet.example.com/gitlet/repos/web", ""},
		{"another path on the public listener", "https://hooks.example.com/hooks/web", ""},
		{"a dashboard link", "https://x-access-token:" + secret + "@crewlet.example.com/#/gitlet/repos/web",
			"neither a Gitlet repository's name nor a remote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTrustRig(t)
			rig.e.boxGitURL = "http://127.0.0.1:8080/box/git"
			rig.e.externalBase, rig.e.webhookBase = "https://crewlet.example.com", "https://hooks.example.com"
			rig.chain(t, org.ProviderKeys{"agy"})
			rig.alias(t, "host.docker.internal")
			tool := builtin.NewTrustRepositoryConfig(runTrusts{engine: rig.e})
			got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), rig.launch), rig.turn, map[string]any{
				"repo": tc.url, "harness": string(repoconfig.AntigravityCLI), "digest": digestOf(0),
				"roots": []any{map[string]any{"path": ".agents", "files": 1, "bytes": 10}}, "reason": "read it",
			})
			if tc.says == "" {
				key, keyErr := repoconfig.RemoteKey(tc.url)
				held := rig.held(t)
				if err != nil || got.Failed || keyErr != nil || len(held) != 1 || held[0].RepoKey != key {
					t.Fatalf("a trust of %s answered %v %q and left %+v; want it trusted as the remote %q",
						tc.name, err, got.Output, held, key)
				}
				return
			}
			if err != nil || tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output, tc.says) {
				t.Fatalf("a trust of %s answered %v %v %q, want an invalid refusal saying %q", tc.name, err,
					tools.RefusalOf(got), got.Output, tc.says)
			}
			if key, err := repoconfig.RemoteKey(tc.url); err == nil {
				named := repoConfigName(builtin.RepoConfigRepo{Name: tc.url, Remote: key})
				if !strings.Contains(got.Output, named) || !strings.Contains(got.Output, builtin.CodeCheckoutTool) {
					t.Errorf("the redirect %q names neither %s nor %s", got.Output, named, builtin.CodeCheckoutTool)
				}
			}
			if held := rig.held(t); len(held) != 0 {
				t.Errorf("a refused trust left %+v", held)
			}
			if strings.Contains(got.Output, secret) || strings.Contains(fmt.Sprintf("%+v", rig.audits()), secret) {
				t.Errorf("the URL's credential reached the answer or the audit: %q", got.Output)
			}
		})
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if strings.Contains(logs.buf.String(), secret) {
		t.Errorf("a URL's credential reached the node's log:\n%s", logs.buf.String())
	}
}

// trustGateCompany is two seats on one model: web, whose case puts it on
// Antigravity, and dev, on Claude Code.
const trustGateCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: Web
    handle: web
    llm: zulu
  - name: Dev
    handle: dev
    llm: zulu
`

// TRUST_REPOSITORY_CONFIG IS OFFERED ONLY TO A RUN WHOSE HARNESS GATES A
// REPOSITORY'S CONFIG: the epoch's builtins build it outside every seat's
// registry, whatever hosts the code, and RunnerFor hands it to the executor
// run of a seat whose chain has such a harness, and to no other seat's.
//
// Mutations, each red: hand it to every seat's run; build it only where the
// code tools serve; register it with the builtins.
func TestTheTrustIsOfferedOnlyToARunWhoseHarnessGatesRepositoryConfig(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, trustGateCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	e := &Engine{backends: &Backends{}}
	e.epoch.current.Store(c)
	if err := e.equip(t.Context(), c); err != nil {
		t.Fatalf("equip: %v", err)
	}
	if c.TrustTool == nil {
		t.Fatal("a company hosting no code was built no trust tool")
	}
	if _, registered := c.Tools.Lookup(builtin.TrustRepositoryConfigTool); registered {
		t.Errorf("every seat's registry holds %s", builtin.TrustRepositoryConfigTool)
	}
	agy := harnessProvider(t, chainMember{key: "agy", agent: executor.AntigravityCLIName, model: "gemini-golden"})
	zulu := harnessProvider(t, chainMember{key: "zulu", agent: "claude-code", model: "claude-golden"})
	models, err := phase.NewRegistry([]phase.Entry{{Key: "zulu", Provider: zulu}, {Key: "agy", Provider: agy}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	c.Models = models
	c.Org.AgentSeatByHandle("web").LLM = org.ProviderKeys{"agy"}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		DefaultPlacement: sandbox.Direct,
		Runners: map[string]sandbox.Runner{
			executor.AntigravityCLIName: sandbox.NewFakeRunner(executor.AntigravityCLIName),
			"claude-code":               sandbox.NewFakeRunner("claude-code"),
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	c.catalogue = manager
	for handle, gates := range map[string]bool{"web": true, "dev": false} {
		sent := &surfaceRecorder{}
		r, err := c.RunnerFor(t.Context(), handle, c.Tools, RunnerInput{Fleet: fleettime.New(nil, nil),
			Task: "fix the build", Reply: turn.NoReply(), Launcher: sent, Sessions: testSessions(t)})
		if err != nil {
			t.Fatalf("RunnerFor(%s): %v", handle, err)
		}
		_, _, _ = r.Execute(t.Context(), 1, "", nil)
		shown, _ := sent.first()
		if !slices.Contains(shown, builtin.LookupColleagueTool) {
			t.Fatalf("%s's run was handed %v: the recorder saw no surface at all", handle, shown)
		}
		if slices.Contains(shown, builtin.TrustRepositoryConfigTool) != gates {
			t.Errorf("%s (its harness gates repository config: %v) was handed %s: %v", handle, gates,
				builtin.TrustRepositoryConfigTool, !gates)
		}
	}
}

// trustsBesideAnother is a store that also answers each seat's trust of a
// harness this build does not gate, as a newer node may have filed it.
type trustsBesideAnother struct{ trustBase }

func (s trustsBesideAnother) RepoConfigTrustsOf(ctx context.Context, seat uuid.UUID) ([]coord.RepoConfigTrust,
	error) {
	held, err := s.trustBase.RepoConfigTrustsOf(ctx, seat)
	return append(held, coord.RepoConfigTrust{Seat: seat, RepoKey: "git:example.com/acme/newer",
		Harness: "newer-harness", Digest: digestOf(9)}), err
}

// A LAUNCH CARRIES ITS SEAT'S TRUSTS FOR THE HARNESS IT RUNS AND NO OTHER: its
// seat's trusts of a Gitlet repository and a remote reach the box under the
// keys the tool files them by; another seat's trust and its own of another
// harness do not; and a harness that gates no repository's config is handed
// none at all.
//
// Mutations, each red: carry every harness's trust; read the trusts of no
// particular seat.
func TestALaunchCarriesOnlyItsSeatsTrustsForTheHarnessItRuns(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	seat := uuid.MustParse(rig.turn.AgentID())
	web, api := coord.RepoConfigGitletKey(rig.webID), "git:example.com/acme/api"
	putTrust(t, rig.fleet, seat, web, 0)
	putTrust(t, rig.fleet, seat, api, 1)
	putTrust(t, rig.fleet, uuid.New(), "git:example.com/acme/other", 2)
	rig.e.backends.Fleet = trustsBesideAnother{trustBase: rig.fleet}

	got := rig.e.launchRepoConfig(t.Context(), rig.turn, executor.AntigravityCLIName)
	want := []sandbox.RepoConfigTrusted{{RepoKey: api, Digest: digestOf(1)}, {RepoKey: web, Digest: digestOf(0)}}
	if got == nil || got.Unread || got.Harness != repoconfig.AntigravityCLI || !slices.Equal(got.Trusted, want) {
		t.Fatalf("the launch carries %+v, want the seat's Antigravity trusts %+v", got, want)
	}
	if got := rig.e.launchRepoConfig(t.Context(), rig.turn, "claude-code"); got != nil {
		t.Errorf("a Claude Code launch carries %+v, want none", got)
	}
}

// A LAUNCH WHOSE TRUSTS CANNOT BE READ CARRIES THEM UNREAD, NEVER EMPTY, and
// logs why: an empty list would tell the run its seat trusts nothing, where
// the store did not answer. A node holding no coordination store is the same.
//
// Mutation: answer an unread store with no trusts → Unread false, red.
func TestALaunchWhoseTrustsCannotBeReadCarriesThemUnread(t *testing.T) {
	logs := captureEngineLogs(t)
	rig := newTrustRig(t)
	for _, tc := range []struct {
		name  string
		fleet coord.Fleet
	}{
		{"a store that does not answer", trustsDown{trustBase: rig.fleet}},
		{"a node with no store", nil},
	} {
		rig.e.backends.Fleet = tc.fleet
		got := rig.e.launchRepoConfig(t.Context(), rig.turn, executor.AntigravityCLIName)
		if got == nil || !got.Unread || len(got.Trusted) != 0 || got.Harness != repoconfig.AntigravityCLI {
			t.Errorf("%s: the launch carries %+v, want its Antigravity trusts unread", tc.name, got)
		}
	}
	if warned := logs.records("repo_config_trusts_unread", rig.turn.Handle()); len(warned) != 2 ||
		warned[0]["level"] != "WARN" {
		t.Errorf("repo_config_trusts_unread = %v, want one WARN per launch", warned)
	}
}

// A TRUST LOADS UNDER THE KEY IT WAS FILED UNDER: what
// trust_repository_config files a seat's trust by is what its next launch hands the box and what the
// box looks a checkout up by, the grant's gitlet:<id> for a Gitlet checkout
// (the key the launch hands the run by its directory, from the grants a
// carried-on round keeps) and the remote key of the checkout's origin, in
// whatever spelling the box's clone holds it, for any other. A key that
// differs on either side files a trust that answers "trusted" and never loads.
//
// Mutations, each red: file a Gitlet trust by its name; file a remote by the
// URL as the seat spelled it; read another seat's trusts at launch.
func TestATrustLoadsUnderTheKeyItWasFiledUnder(t *testing.T) {
	t.Parallel()
	rig := newTrustRig(t)
	ctx := t.Context()
	tool := builtin.NewTrustRepositoryConfig(runTrusts{engine: rig.e})
	for i, repo := range []string{"web", "https://GitHub.com/acme/api.git"} {
		got, err := tool.CallForTurn(turnctx.WithJob(ctx, rig.launch), rig.turn, map[string]any{"repo": repo,
			"harness": string(repoconfig.AntigravityCLI), "digest": digestOf(i), "reason": "read every hook",
			"roots": []any{map[string]any{"path": ".agents", "files": 1, "bytes": 10}}})
		if err != nil || got.Failed {
			t.Fatalf("trusting %s answered %s, %v", repo, got.Output, err)
		}
	}

	launch := rig.e.launchRepoConfig(ctx, rig.turn, executor.AntigravityCLIName)
	if launch == nil || launch.Unread {
		t.Fatalf("the next launch carries %+v, want the seat's trusts read", launch)
	}
	grants, err := carriedGrants(ctx, rig.e.sandbox.Load().pending, rig.turn.RunID, true)
	if err != nil || len(grants.Repos) != 1 {
		t.Fatalf("the round carried on keeps %+v, %v; want the web grant", grants.Repos, err)
	}
	origin, err := repoconfig.RemoteKey("git@github.com:acme/api")
	if err != nil {
		t.Fatal(err)
	}
	lookups := map[string]string{
		coord.RepoConfigGitletKey(uuid.MustParse(grants.Repos[0].RepoID)): digestOf(0),
		origin: digestOf(1),
	}
	for key, digest := range lookups {
		if !slices.Contains(launch.Trusted, sandbox.RepoConfigTrusted{RepoKey: key, Digest: digest}) {
			t.Errorf("the box looks a checkout up as %s at %s and the launch carries %+v", key, digest,
				launch.Trusted)
		}
	}
}
