package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/seat"
)

// sandboxCompanyDoc is a one-seat company whose seat runs code on the in-process
// double, one run at a time, so the run it starts holds it: what these cases'
// holds and waits are about (ADR-0169). The %s is the rest of the
// providers.sandbox block, so a case can change the catalogue without changing
// the company.
const sandboxCompanyDoc = `
name: Nimbus
providers:
  sandbox:
    fake: true
%s
roles:
  - name: SWE
    handle: swe
    sandbox: {max_concurrent_runs: 1}
`

// companyWithoutSandboxDoc is the same company with nothing that runs code.
const companyWithoutSandboxDoc = `
name: Nimbus
roles:
  - name: SWE
    handle: swe
    sandbox: {max_concurrent_runs: 1}
`

// A NODE THAT BOOTED WITH NO COMPANY BRINGS THE CODE SANDBOX UP WITH THE FIRST
// ONE THAT CONFIGURES IT — the coordinator, the completion poll, and the seat's
// own preparation — with no restart, so a run left on one of its seats is
// polled, collected and resumed here.
func TestAFirstCompanyWithASandboxBringsTheCoordinatorUpWithoutARestart(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	if e.sandbox.Load() != nil {
		t.Fatal("the premise: a node with no company runs no sandbox")
	}
	// A run still going on the seat before this node has a company: its own,
	// from before a restart, since a direct-cell box is polled by the node that
	// launched it. Recovering it is part of what the apply brings.
	seedRunningRun(t, e, "wk-before", "box-1")

	status, applied, err := e.Apply(t.Context(), parseCompany(t, sandboxDoc("")), time.Now())
	if err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, applied, err)
	}
	for _, stage := range []string{"sandbox_runtime", "sandbox"} {
		if !slices.Contains(applied, stage) {
			t.Errorf("the apply got through %v, which does not name %q", applied, stage)
		}
	}
	rt := e.sandbox.Load()
	if rt == nil {
		t.Fatal("the first sandbox company's apply left the node with no coordinator")
	}
	if e.sandboxWaiter.Load() == nil {
		t.Error("the apply started no completion poll, so no detached run ever finishes")
	}

	// THE SEAT, once this node takes it: its control topic attached and
	// the running job recovered, so the seat is held by it and the
	// dispatcher's own screening says so.
	waitHeld(t, e, "swe")
	eventually(t, "the seat's running job to hold it", func() bool {
		return e.SeatHeldBySandbox("swe")
	})
	if !e.sandboxSeatAttached("swe") {
		t.Error("the seat took no control topic, so its runs' completions reach nobody here")
	}
	if !e.dispatch.Conditions("swe").SeatHeldBySandbox {
		t.Error("the inbox screening does not see the coordinator the apply brought up, " +
			"so a seat with a job still running takes new turns beside it")
	}

	// THE POLL: the job's box, reached through the catalogue the apply
	// built, is kept alive on every tick.
	box := createFakeBox(t, rt)
	if box.ID() != "box-1" {
		t.Fatalf("the double minted %q, want the id the run names", box.ID())
	}
	eventually(t, "the poll to keep the job's box alive", func() bool {
		return box.Keepalives() > 0
	})
}

// A LATER REVISION THAT CHANGES providers.sandbox RECONFIGURES THE RUNTIME IN
// PLACE: the same coordinator, so the busy set survives, and a manager the
// completion poll reaches on its next tick, so a job launched after the reload
// is polled on its new backend.
func TestALaterSandboxRevisionReconfiguresTheRunningRuntime(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	seedRunningRun(t, e, "wk-before", "box-1")
	applyOK(t, e, sandboxDoc(""))
	waitHeld(t, e, "swe")
	eventually(t, "the seat's running job to hold it", func() bool {
		return e.SeatHeldBySandbox("swe")
	})
	first := e.sandbox.Load()
	if first == nil {
		t.Fatal("the first sandbox revision brought no runtime up")
	}
	before := first.coordinator.Manager()

	applied := applyOK(t, e, sandboxDoc("    host_grace_seconds: 7200"))
	if slices.Contains(applied, "sandbox_runtime") || !slices.Contains(applied, "sandbox") {
		t.Errorf("a second sandbox revision got through %v, want the swap and no second start",
			applied)
	}
	if e.sandbox.Load() != first {
		t.Fatal("a revision rebuilt the runtime, forgetting which seats are mid-run")
	}
	after := first.coordinator.Manager()
	if after == before || after.HostGrace() != 2*time.Hour {
		t.Fatalf("the coordinator serves a manager with host grace %v, want the "+
			"revision's 2h", after.HostGrace())
	}
	if !e.SeatHeldBySandbox("swe") {
		t.Error("the reload forgot the job still holding the seat")
	}

	// A JOB LAUNCHED AFTER THE RELOAD, on the reloaded backend.
	box := createFakeBox(t, first)
	seedRunningRun(t, e, "wk-after", box.ID())
	eventually(t, "the poll to reach a box on the reloaded backend", func() bool {
		return box.Keepalives() > 0
	})
}

// A BOX OUTLIVES AN APPLY ON THE DOUBLE, as it does on every real backend (a
// local box is a directory, a container or pod lives outside the process). A
// double minted per catalogue forgot every box a live run was in, so a revision
// applied mid-run made the run's box "gone" and the run was lost with it.
func TestAFakeBoxOutlivesAnApply(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, parseCompany(t, sandboxDoc("")))
	rt := e.sandbox.Load()
	if rt == nil {
		t.Fatal("the booted company brought no sandbox runtime up")
	}
	box := createFakeBox(t, rt)
	before := rt.coordinator.Manager()

	applyOK(t, e, sandboxDoc("    host_grace_seconds: 7200"))
	after := rt.coordinator.Manager()
	if after == before {
		t.Fatal("the revision swapped no catalogue in, so it decides nothing here")
	}
	provider, err := after.Provider(sandbox.Direct)
	if err != nil {
		t.Fatalf("the revision's direct cell: %v", err)
	}
	if _, err := provider.Connect(t.Context(), box.ID()); err != nil {
		t.Errorf("the revision's catalogue lost box %s, launched under the one before: %v", box.ID(), err)
	}
}

// A NODE ALREADY HOLDING SEATS WHEN A REVISION FIRST ADDS providers.sandbox
// PREPARES THOSE SEATS — their control topics, their runs — rather than only the
// seats it takes afterwards: otherwise a run launched under the new revision
// completes to a topic nothing here consumes, and its turn never resumes.
func TestASandboxAddedByALaterRevisionPreparesTheSeatsAlreadyHeld(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, parseCompany(t, companyWithoutSandboxDoc))
	waitHeld(t, e, "swe")
	if e.sandbox.Load() != nil || e.sandboxSeatAttached("swe") {
		t.Fatal("the premise: a company with no providers.sandbox runs no sandbox")
	}
	seedRunningRun(t, e, "wk-before", "box-1")

	applied := applyOK(t, e, sandboxDoc(""))
	if !slices.Contains(applied, "sandbox_runtime") {
		t.Fatalf("the revision that added providers.sandbox got through %v", applied)
	}
	if !slices.Contains(e.node.Host().Held(), "swe") {
		t.Fatal("the seat was handed back rather than prepared")
	}
	if !e.sandboxSeatAttached("swe") {
		t.Error("a seat held before the sandbox arrived has no control topic")
	}
	if !e.SeatHeldBySandbox("swe") {
		t.Error("a seat held before the sandbox arrived never recovered the job running on it")
	}
}

// A SEAT HANDED ON AND TAKEN BACK ATTACHES ITS CONTROL TOPIC AGAIN: a release
// forgets what it detached, so the next acquisition does not read an attach
// that no longer exists and skip its own.
func TestASeatTakenBackAttachesItsControlTopicAgain(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxDoc(""))
	waitHeld(t, e, "swe")
	eventually(t, "the seat's control topic to attach", func() bool {
		return e.sandboxSeatAttached("swe")
	})

	if !e.node.Host().Release(t.Context(), "swe", seat.ReasonDrain) {
		t.Fatal("the premise: the seat is handed back")
	}
	if e.sandboxSeatAttached("swe") {
		t.Error("a released seat still reads as attached, so taking it back attaches nothing")
	}
	// TAKEN BACK BY A PASS RUN HERE rather than the sweep's next tick: the
	// release changed no seat set, so nothing asks for one, and what is
	// under test is the acquisition, not the sweep's cadence.
	e.node.Host().Sweep(t.Context())
	waitHeld(t, e, "swe")
	if !e.sandboxSeatAttached("swe") {
		t.Error("a seat taken back has no control topic")
	}
}

// A REVISION THAT REMOVES providers.sandbox KEEPS THE RUNTIME AND ITS LAST
// MANAGER, for the runs still in flight: they cannot be launched any more and
// still have to be finished through the backends that made them.
func TestARevisionWithoutASandboxKeepsTheRuntimeForTheRunsInFlight(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxDoc(""))
	rt := e.sandbox.Load()
	if rt == nil {
		t.Fatal("the premise: the sandbox revision brought a runtime up")
	}
	manager := rt.coordinator.Manager()

	applyOK(t, e, companyWithoutSandboxDoc)
	if e.sandbox.Load() != rt || rt.coordinator.Manager() != manager {
		t.Error("removing providers.sandbox took down the runtime or the manager the " +
			"runs in flight are finished through")
	}
	// ...AND LAUNCHES NOTHING NEW on it: the runtime outlives the catalogue
	// only to finish what that catalogue started, so an executor pinned to
	// the revision without one is refused rather than given a box.
	current := e.Company()
	seat := current.Org.AgentSeatByHandle("swe")
	executor, _ := executorCompany(t)
	pinned := &Company{Config: current.Config, Org: current.Org, Models: executor.Models}
	seat.LLM = executor.Org.Roles[0].LLM
	l := launcherOn(e, pinned, seat, "t-after")
	if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil)); err == nil ||
		!strings.Contains(err.Error(), "providers.sandbox") {
		t.Errorf("an executor launched for a company with no providers.sandbox (err %v), "+
			"on a catalogue it no longer configures", err)
	}
}

// A CATALOGUE THAT CANNOT BE BUILT IS REFUSED ON A NODE THAT RUNS NO SANDBOX
// YET, as on one that does — before anything changes — so no revision whose
// providers.sandbox can never mint a box is published.
func TestABrokenSandboxCatalogueIsRefusedOnANodeWithoutOne(t *testing.T) {
	e := sandboxNode(t, nil)
	broken := unbuildable(e, parseCompany(t, containerExecutorDoc(t, "anthropic/claude-sonnet-5")))
	status, applied, err := e.Apply(t.Context(), broken, time.Now())
	if !isUnbuildable(err) || status != configplane.StatusError {
		t.Fatalf("Apply = (%s, %v, %v), want the catalogue refused", status, applied, err)
	}
	if e.Company() != nil || e.sandbox.Load() != nil {
		t.Error("the unbuildable catalogue was installed or started a runtime")
	}
	// THE TRAIL NAMES THE COMPANY IT BUILT and nothing past it, so a refusal
	// after the company is told from one of the company itself.
	if want := []string{"secrets", "company"}; !slices.Equal(applied, want) {
		t.Errorf("a refused catalogue reported %v, want %v", applied, want)
	}
}

// THE CHECK A WRITE ASKS BEFORE IT LANDS A REVISION IS THE APPLY'S OWN BUILD,
// over this node's own chain, and it changes nothing.
//
// `crewlet run` holds the Tier B file it imports to [Engine.Buildable] before
// storing or activating it, since nothing else builds it before the fleet is
// pointed at it. Building less than an apply (no sandbox catalogue) passes a
// file every apply refuses; resolving from the environment alone refuses a
// variable the node's secret store holds.
//
// Mutations: drop the catalogue from [buildRevision] and the broken one
// builds; resolve from the environment alone and the stored model does not.
func TestBuildableIsTheApplysBuildOverThisNodesChain(t *testing.T) {
	t.Parallel()
	company := parseCompany(t, containerExecutorDoc(t, "anthropic/${CREWLET_TEST_MODEL}"))
	// AN EMPTY ENVIRONMENT, so the process's own can answer nothing here.
	e := &Engine{environ: config.MapSource{}}
	e.installSecrets(map[string]string{})
	if err := e.Buildable(company); err == nil {
		t.Error("a revision whose model resolves to nothing on this node was buildable")
	}
	e.installSecrets(map[string]string{"CREWLET_TEST_MODEL": "claude-sonnet-5"})
	if err := e.Buildable(company); err != nil {
		t.Errorf("a revision whose model this node's secret store holds was refused: %v", err)
	}
	if err := e.Buildable(unbuildable(e, company)); !isUnbuildable(err) {
		t.Errorf("a revision whose sandbox catalogue cannot be built: %v, want the catalogue refused", err)
	}
	if e.Company() != nil || e.sandbox.Load() != nil {
		t.Error("checking a revision installed it or started a sandbox runtime")
	}
}

// A POLL INTERVAL NO DUTY CAN BE GRANTED FOR IS REFUSED AT BOOT, on a node with
// no sandbox, as on one that has one: an apply can start the poll later, and
// would then refuse a revision that was itself fine, with the runtime already
// published and no poll behind it.
func TestAPollIntervalNoDutyAdmitsIsRefusedAtBootWithoutASandbox(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	dir := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(dir, "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(dir, "stream"))
	e, err := New(t.Context(), Options{
		Bootstrap:           &b,
		SandboxPollInterval: coord.MaxDutyTTL/dutyTTLTicks + time.Second,
	})
	if err == nil {
		e.Stop(context.Background())
		t.Fatal("New accepted a poll interval whose waiter duty no backend grants")
	}
	if !errors.Is(err, coord.ErrTTLTooLong) {
		t.Fatalf("New = %v, want an error wrapping coord.ErrTTLTooLong", err)
	}
}

// EVERY SEAT A NODE TAKES IS ANNOUNCED, on a node that runs no sandbox as on
// one that does: an unannounced seat stays on whatever state its last owner
// left (`terminated`, `offline`) until it happens to do some work. The
// announcement names the lease epoch the seat is held under, which the live
// projection keys a superseded holder's late steps by: without it a spawn
// takes the seat's running turns off it.
//
// Mutation: publish the spawn with no epoch, and this fails.
func TestASeatIsAnnouncedOnANodeThatRunsNoSandbox(t *testing.T) {
	t.Parallel()
	e := newSandboxNode(t, parseCompany(t, companyWithoutSandboxDoc))
	spawned := make(chan *events.Event, 8)
	if err := e.backends.Queue.Subscribe(t.Context(),
		topics.Event(types.AgentSpawned{}.EventType()), "spawn-probe",
		func(_ context.Context, ev *events.Event) queue.Result {
			spawned <- ev
			return queue.Ack()
		}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitHeld(t, e, "swe")
	if e.sandbox.Load() != nil {
		t.Fatal("the premise: this node runs no sandbox")
	}
	select {
	case ev := <-spawned:
		if ev.Source != "SWE" {
			t.Errorf("the announcement names role %q, want the seat's SWE", ev.Source)
		}
		epoch, held := e.node.Host().EpochFor("swe")
		p, ok := events.DataAs[*types.AgentSpawned](ev)
		if !ok || p == nil || !held || epoch == 0 || p.SeatEpoch != epoch {
			t.Errorf("the announcement's seat epoch = %+v, want the lease's %d (held %v)", p, epoch, held)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the seat was taken and never announced")
	}
}

// sandboxNode is a started engine over a fresh store, on company (nil for none),
// polling its runs quickly.
func sandboxNode(t *testing.T, company *config.Company) *Engine {
	t.Helper()
	e := newSandboxNode(t, company)
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return e
}

// newSandboxNode is [sandboxNode] before its Start, for a case that has to be
// listening before the node takes a seat.
func newSandboxNode(t testing.TB, company *config.Company) *Engine {
	t.Helper()
	return newSandboxNodeIn(t, company, nil)
}

// newSandboxNodeIn is [newSandboxNode] booted with environment, for a case
// whose subject is a variable the node reads at boot; nil is none.
func newSandboxNodeIn(t testing.TB, company *config.Company, environment config.Source) *Engine {
	t.Helper()
	return newSandboxNodeWith(t, company, func(o *Options) { o.Environment = environment })
}

// newSandboxNodeWith is [newSandboxNode] booted with what set makes of its
// options, for a case that reaches one of their seams.
func newSandboxNodeWith(t testing.TB, company *config.Company, set func(*Options)) *Engine {
	t.Helper()
	b := testBootstrap(t)
	dir := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(dir, "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(dir, "stream"))
	brokertest.GitletCacheIn(&b.Gitlet)
	SeedStore(t, &b)
	RequireNodeGit(t, &b, company)
	// Activated, as the revision `crewlet run` boots on always is: a company
	// no activation named reconciles nothing it declares (no project,
	// container or code.repos repository) until its first activation
	// ([Engine.applyCodeRepos]).
	opts := Options{
		Bootstrap: &b, Company: company,
		ActivatedAt:         time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC),
		SandboxPollInterval: 50 * time.Millisecond,
	}
	set(&opts)
	e, err := New(brokertest.GitletMemoryIn(t.Context()), opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	return e
}

// unbuildable is c with its boxes in pods, and e left without the name of its
// fleet's that it makes pods under: a valid document whose catalogue e cannot build.
func unbuildable(e *Engine, c *config.Company) *config.Company {
	e.boxOwner.fleet = ""
	size := config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024}
	c.Providers.Sandbox = &config.SandboxProvider{DefaultRunIn: config.PlacementKubernetes,
		Kubernetes: &config.KubernetesSandbox{Namespace: "acme-box", RuntimeClass: "gvisor", DefaultSize: size, Ceiling: size,
			Image: "registry.example/box@sha256:" + strings.Repeat("a", 64), MaxRunSeconds: 3600}}
	for key, entry := range c.Providers.LLM {
		if entry.RunIn == config.PlacementContainer {
			entry.RunIn, entry.Auth = "", config.HarnessAuth{Mode: config.AuthAPIKey, APIKey: "a-key"}
			c.Providers.LLM[key] = entry
		}
	}
	return c
}

// isUnbuildable reports whether err is e's refusal of the catalogue of [unbuildable].
func isUnbuildable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no name unique to its fleet")
}

// containerExecutorDoc is a one-seat company whose executor's entry, on
// model, runs its runs in the container cell. An OpenCode entry, which runs as
// root too, so the case reads the same under any user.
func containerExecutorDoc(t *testing.T, model string) string {
	t.Helper()
	return fmt.Sprintf(`
name: Nimbus
providers:
  llm:
    cc:
      harness: opencode
      model: %q
      run_in: container
      state_dir: %q
  sandbox:
    local: {image: example.invalid/box:1, runtime: docker}
roles:
  - name: SWE
    handle: swe
    llm: cc
`, model, t.TempDir())
}

// sandboxDoc is [sandboxCompanyDoc] with extra lines in its providers.sandbox
// block.
func sandboxDoc(extra string) string {
	return fmt.Sprintf(sandboxCompanyDoc, extra)
}

func parseCompany(t testing.TB, doc string) *config.Company {
	t.Helper()
	c, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}

// applyOK applies a revision that must be served, and returns the stages it
// went through.
func applyOK(t *testing.T, e *Engine, doc string) []string {
	t.Helper()
	status, applied, err := e.Apply(t.Context(), parseCompany(t, doc), time.Now())
	if err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, applied, err)
	}
	return applied
}

// seedRunningRun records a running executor on the swe seat as e launched it
// (before a restart, say) in the direct cell: e's own, since a direct box is
// polled only by its launching node (internal/sandbox, boxhost.go). No command
// id, so the job never reports done and every poll tick is a keepalive.
func seedRunningRun(t *testing.T, e *Engine, turnID, sandboxID string) {
	t.Helper()
	store := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
	ctx := t.Context()
	// The seat's ID, as every launch records it: it names the seat's inbox,
	// where a reply handed back is published (ADR-0013).
	agentID, _ := org.DeriveAgentID("Nimbus", "swe")
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: turnID, AgentID: agentID.String(), AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", CreatedAt: time.Now().UTC(), LaunchNode: e.id,
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := store.AttachSandbox(ctx, turnID, sandbox.BoxRef{
		SandboxID: sandboxID, Harness: "claude-code", Placement: string(sandbox.Direct),
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	suspended, err := store.MarkSuspended(ctx, turnID, sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, turnID),
		State: json.RawMessage(
			`{"version":4,"iteration":1}`)})
	if err != nil || !suspended {
		t.Fatalf("MarkSuspended = (%v, %v), want the run open to the poll", suspended, err)
	}
}

// createFakeBox mints a box on the runtime's current direct backend, which is
// the in-process double.
func createFakeBox(t *testing.T, rt *sandboxRuntime) *sandbox.FakeSandbox {
	t.Helper()
	provider, err := rt.coordinator.Manager().Provider(sandbox.Direct)
	if err != nil {
		t.Fatalf("the direct cell: %v", err)
	}
	fake, ok := provider.(*sandbox.FakeProvider)
	if !ok {
		t.Fatalf("the direct cell is %T, not the double", provider)
	}
	box, err := fake.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return fake.Box(box.ID())
}

// waitHeld waits for this node to take a seat and finish establishing it —
// not merely to win its lease, which [seat.Host.Held] reports while the
// acquisition hook is still running.
func waitHeld(t *testing.T, e *Engine, handle string) {
	t.Helper()
	eventually(t, "the seat "+handle+" to be established here", func() bool {
		_, ok := e.node.Host().MayStart(handle)
		return ok
	})
}

// eventually polls a condition for up to twenty seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
