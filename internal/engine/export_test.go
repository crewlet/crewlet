package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/gitlet"
	gitletcompact "github.com/crewlet/crewlet/internal/gitlet/compact"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	gitlethome "github.com/crewlet/crewlet/internal/gitlet/home"
	"github.com/crewlet/crewlet/internal/gitlet/mirror"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// Lounge is the made-up chat's name and LoungePrompt its prompt ([lounge], [loungePrompt]),
// for a test outside the package whose subject is a chat's message.
const Lounge = lounge

// FleetKeysOn and KeyMaterialOf are [fleetKeysOn] and [keyMaterialOf] for a test outside the package.
var (
	FleetKeysOn   = fleetKeysOn
	KeyMaterialOf = keyMaterialOf
)

func LoungePrompt() notify.Prompt { return loungePrompt() }

// ItsWiki connects a company to the made-up wiki as its knowledge base, and SkillPage is the
// head of a page there that is the tool skill deploy ([itsWiki], [skillPage]).
const (
	ItsWiki   = itsWiki
	SkillPage = skillPage
)

// WithShelf is opts for a node where that wiki holds pages, for a test outside the package
// whose subject is an apply that connects it.
func WithShelf(opts Options, pages ...ask.WikiPage) Options {
	at := &shelf{pages: map[string]ask.WikiPage{}}
	for _, p := range pages {
		at.put(p)
	}
	host := &standInHost{Program: at.program()}
	opts.programs = func() programHost { return host }
	return opts
}

// MailboxTurn hands e one inbox partition for handle's seat as the node's
// mailbox does once it has admitted the turn ([Engine.mailboxTurn]), for a test
// outside the package whose subject is the dispatcher behind it rather than the
// node's admission in front of it.
func MailboxTurn(ctx context.Context, e *Engine, handle string, evs []*events.Event) queue.Result {
	return e.mailboxTurn(ctx, handle, evs)
}

// TransferWindows are the windows e's bulk transfers take from: its queue's
// link window ([jetstream.Queue.LinkWindow]) and the object store's
// ([natsobj.Backend.Window]) where the store is the broker's bucket, for a test
// outside the package that holds the engine to handing the store the one
// window its queue owns.
func TransferWindows(e *Engine) (link, objects *jsapi.Window) {
	if q, ok := e.backends.Queue.(*jetstream.Queue); ok {
		link = q.LinkWindow()
	}
	if b, ok := e.backends.Objects.Kept().In.Backend.(*natsobj.Backend); ok {
		objects = b.Window()
	}
	return link, objects
}

// ControlOutcome is what a seat's control-topic delivery leaves with the broker,
// for a test outside the package that drives the coordinator behind it.
func ControlOutcome(ctx context.Context, err error) queue.Result { return controlOutcome(ctx, err) }

// BoxGitURLOf is Gitlet's base e hands every box it gives repositories
// (CREWLET_BOX_GIT_URL as its boot read it), for a case outside the package
// that holds what a boot keeps of the variable.
func BoxGitURLOf(e *Engine) string { return e.boxGitURL }

// GitReadForTest is a read of a repository by object id through e's own estate
// router — the repository's home Gitlet node first, this node at its place — for
// a test outside the package that drives the git walk through a running engine.
func GitReadForTest(ctx context.Context, e *Engine, q gitlet.GitQuery) (gitlet.GitAnswer, error) {
	return e.router.Code().GitRead(ctx, q)
}

// GitWriteForTest is an engine write through e's own estate router — the
// repository's home Gitlet node first, this node at its place — for a test
// outside the package that drives the git write's walk through a running
// engine.
func GitWriteForTest(ctx context.Context, e *Engine, w gitlet.EngineWrite) (gitlet.EngineWriteResult, error) {
	return e.router.Code().GitWrite(ctx, w)
}

// CodeReadingForTest is the code half of e's alarm reading now
// ([Engine.codeReading]) — its committer's, its git cache's and its
// compactor's, read the way every evaluation reads them — for a case outside
// the package that judges what a running node's committer or compactor found,
// apart from when the alarm table next evaluates it.
func CodeReadingForTest(ctx context.Context, e *Engine) statelog.Reading {
	var r statelog.Reading
	e.codeReading(ctx, time.Now().UTC(), &r)
	return r
}

// StandInLeaseForTest is how long a case outside the package holds a lease that
// nobody renews.
const StandInLeaseForTest = standInLease

// KeepsStandInsForTest has b's node keep a lease for as long as that.
func KeepsStandInsForTest(b *config.Bootstrap) { keepsStandIns(b) }

// LiveForTest has e's node stand live among its fleet's, holding roles, as a
// started one claims it does: for a case outside the package that never starts
// e, and whose subject asks the live nodes. Its bootstrap goes through
// [KeepsStandInsForTest].
func LiveForTest(t testing.TB, e *Engine, roles ...string) {
	t.Helper()
	claimPresences(t, e.backends.Coord, map[string][]string{e.selfNode(): roles})
}

// PollHomeForTest runs one backstop pass of e's Gitlet home loop now, read at
// a stale floor ([gitlethome.Loop.Poll]), for a case outside the package whose
// subject is what a running node's home work raises — a mirror dialed, a
// train priced — rather than the [gitlethome.Backstop] its ticker waits
// between passes, which a case waiting on it sat out two or three times. The
// loop keeps its own ticker and nudges beside it; a pass is the same pass
// either way. A node with no home loop (no Gitlet role, or not started) is
// the case's mistake, and says so.
func PollHomeForTest(ctx context.Context, e *Engine) error {
	n := e.native.Load()
	if n == nil || n.home == nil {
		return errors.New("engine: PollHomeForTest: this engine runs no Gitlet home loop; start a Gitlet node first")
	}
	_, err := n.home.Poll(ctx, statelog.Position{})
	return err
}

// WithCommitterPublisher is opts with wrap standing between a data node's
// committer and the code log's write authority it publishes through
// ([gitlet.CommitterOptions.Publisher]), for a case outside the package whose
// subject is what a running node's committer raises — a repository's queue
// filled behind a batch held at its publish, rather than by a burst raced
// against batches a healthy committer lands in milliseconds.
func WithCommitterPublisher(opts Options, wrap func(gitlet.Publisher) gitlet.Publisher) Options {
	opts.committerPublisher = wrap
	return opts
}

// CommitterOf is the committer e's runtime decides pushes with, nil where it
// built none, for a case outside the package that proposes to it directly.
func CommitterOf(e *Engine) *gitlet.Committer {
	if n := e.native.Load(); n != nil {
		return n.committer
	}
	return nil
}

// ItemRanker is the ranker the tracker's item search is built with, so the
// serving-seams audit outside the package reflects over the fields it reads
// rather than over a description of them a new field would leave behind.
type ItemRanker = itemRanker

// WithUsageFlushEvery is opts with this node's usage publisher ticking every
// every rather than every [usage.FlushInterval], for a test outside the
// package that must see the engine keep a LIVE loop running.
func WithUsageFlushEvery(opts Options, every time.Duration) Options {
	opts.usageEvery = every
	return opts
}

// WithUsageSettled is opts with settled told of each tick of this node's usage
// publisher that settled today and yesterday ([usage.PublisherDeps.Settled]).
func WithUsageSettled(opts Options, settled func()) Options {
	opts.usageSettled = settled
	return opts
}

// The helper tool server's environment, named once for both halves of the
// suite: mcpserver_test.go runs the server (its TestMain re-executes the test
// binary as one) and says what each variable does, and a case inside the
// package launches the same server, which it could not if the names were
// declared outside it.
const (
	ToolServerModeEnv          = "CREWLET_ENGINE_TEST_MCP"
	ToolServerToolEnv          = "CREWLET_ENGINE_TEST_TOOL"
	ToolServerEchoEnv          = "CREWLET_ENGINE_TEST_ECHO"
	ToolServerRequireEnv       = "CREWLET_ENGINE_TEST_REQUIRE"
	ToolServerHoldEnv          = "CREWLET_ENGINE_TEST_HOLD"
	ToolServerReadyEnv         = "CREWLET_ENGINE_TEST_READY"
	ToolServerLaunchesEnv      = "CREWLET_ENGINE_TEST_LAUNCHES"
	ToolServerFailLaunchesEnv  = "CREWLET_ENGINE_TEST_FAIL_LAUNCHES"
	ToolServerCrashLaunchesEnv = "CREWLET_ENGINE_TEST_CRASH_LAUNCHES"
	ToolServerDescribeEnv      = "CREWLET_ENGINE_TEST_DESCRIBE"
	ToolServerDescribedEnv     = "CREWLET_ENGINE_TEST_DESCRIBED"
	ToolServerTTLEnv           = "CREWLET_ENGINE_TEST_TTL_MS"
	ToolServerCrashCode        = 3
	ToolServerLaunchToken      = "{launch}"
)

// WithMCPRetryBase is opts with the MCP restart schedule's first wait at base
// rather than [mcp.RestartBase], the rest of it scaled to match, for a test
// outside the package that must watch a retry or a restart bring a server up —
// a shared server's or a seat's per-role child's — without waiting fifteen
// seconds for it.
func WithMCPRetryBase(opts Options, base time.Duration) Options {
	opts.mcpRetryBase = base
	return opts
}

// WithMCPRelistBase is opts with every running MCP session listed again no
// sooner than base rather than [mcp.RelistFloor], the rest of that schedule
// scaled to match, for a test outside the package that watches a server change
// its tools under a running engine.
func WithMCPRelistBase(opts Options, base time.Duration) Options {
	opts.mcpRelistBase = base
	return opts
}

// MCPStatus is this node's MCP servers as its status record would carry them
// now, for a test outside the package that reads what an operator is told.
func MCPStatus(e *Engine) []coord.MCPServerStatus { return e.mcpStatus(context.Background()) }

// WithSweepEvery is opts with this node's seat host sweeping placement every
// every rather than every [seat.SweepInterval], for a test outside the package
// that must tell a claim the sweep's tick made from one something else asked
// for.
func WithSweepEvery(opts Options, every time.Duration) Options {
	opts.sweepEvery = every
	return opts
}

// WithCacheDisk is opts with the code cache sized as though its volume had free
// bytes free and an embedded broker storing its streams there could still
// write broker bytes — one volume holding every tenant, as the single-volume
// layout does — for a case outside the package whose subject is the budget a
// disk derives, which the machine running it would otherwise decide.
func WithCacheDisk(opts Options, free, broker int64) Options {
	opts.cacheDisk = &cacheVolume{
		free: func(string) (int64, error) { return free, nil },
		same: func(string, string) bool { return true },
		broker: func() (jetstream.VolumeClaim, bool, error) {
			return jetstream.VolumeClaim{Dir: "stream", Limit: broker}, true, nil
		},
	}
	return opts
}

// WithCompactorEstate is opts with wrap standing between a Gitlet node's
// compactor and the router's code seam it lists and proposes through
// ([gitletcompact.Options.Estate]), for a case outside the package whose subject
// is what a running node's compactor raises — a repository shown at the pack
// bound without two thousand packs pushed into it.
func WithCompactorEstate(opts Options, wrap func(gitletcompact.Estate) gitletcompact.Estate) Options {
	opts.compactorEstate = wrap
	return opts
}

// WithHomeSeams is opts with wrap standing between a Gitlet node's home change
// work and the router's code seam and Gitlet's chain builder it works
// through ([gitlethome.Options.Estate], [gitlethome.Options.Chains]), for a case
// outside the package whose subject is what a running node's queue worker
// raises — a queue asked past its capacity, shown it without the changes, the
// passed checks and the hour of rounds a real queue needs to fall behind.
func WithHomeSeams(opts Options,
	wrap func(gitlethome.Estate, gitlethome.Chains) (gitlethome.Estate, gitlethome.Chains)) Options {
	opts.homeSeams = wrap
	return opts
}

// WithMirrorSeams is opts with wrap standing between a Gitlet node's mirrors and
// the options they are built with ([mirror.Options]), for a case outside the
// package whose subject is the mirror alarm a running node raises — a push
// mirror's every dial refused, on a clock the case moves past the mirror's
// refresh rather than the half hour a real one takes.
func WithMirrorSeams(opts Options, wrap func(mirror.Options) mirror.Options) Options {
	opts.mirrorSeams = wrap
	return opts
}

// TestGitTransfers is the transfer lane [PinGitLanes] gives a case's node:
// [brokertest.GitTransfers], the one figure every node fixture's lane is.
const TestGitTransfers = brokertest.GitTransfers

// PinGitLanes sets b's gitlet.max_transfers to [TestGitTransfers] and its
// gitlet.max_processes to [brokertest.GitProcesses], for every case booting a
// node that may build Gitlet beside a broker that derives its own limit.
// Unset, the lanes follow the machine's cores: the transfer lane sizes the
// request spools the cache's room is taken out of (host.SpoolAllowance), so a
// sixteen-core machine's 4.5 GiB of spools leave no room under 18 GiB free beside
// a broker claiming three quarters of it. Pinned, the room is a quarter of the
// free space less 768 MiB (256 MiB request spools, 512 MiB patch spools,
// query.PatchSpoolAllowance), which every volume has. A node whose broker
// [brokertest.StoreIn] sized declares its cache with [brokertest.GitletCacheIn]
// instead, which pins these lanes and a budget.
func PinGitLanes(b *config.Bootstrap) {
	b.Gitlet.MaxTransfers, b.Gitlet.MaxProcesses = TestGitTransfers, brokertest.GitProcesses
}

// RequireNodeGit holds the git the suite runs to the node floor
// ([gittest.RequireNode]) where a boot over b for company builds Gitlet —
// the company hosts code and b's node has the gitlet role, which is
// [Engine.hostsGit] read off the two documents — so a machine below the floor
// reads the contributor's sentence rather than the node's refusal, and a boot
// that builds no pool asks nothing of the machine's git. A case whose company
// hosts code only from a later activation calls [gittest.RequireNode] itself.
func RequireNodeGit(t testing.TB, b *config.Bootstrap, company *config.Company) {
	t.Helper()
	if company.NeedsRole(placement.RoleGitlet) && b.Profile("").Roles.Has(placement.RoleGitlet) {
		gittest.RequireNode(t)
	}
}

// RelistFleetView asks this node's view of the fleet's presence leases for a
// listing now ([coord.LeaseView.Invalidate]) rather than at its cadence — a
// third of the lease TTL — for a test outside the package that opens an input
// the view reads and must not tie how soon the view sees it to a lease TTL.
func RelistFleetView(e *Engine) { e.dataView.Invalidate() }

// SettleSeatServers waits until no seat this node holds has a pass over its
// per-role children in flight, for a test outside the package that reads what
// an apply's reconcile of those children did: the apply hands each seat's
// pass to the seat's runner and returns without waiting for it, so a read
// straight after the apply sees the children as the apply found them. A
// runner is chosen before the apply returns, so every pass it asked for has
// ended — its surface filed — when this does.
func SettleSeatServers(e *Engine) {
	e.mcpMu.Lock()
	held := make([]*seatChildren, 0, len(e.seatMCP))
	for _, s := range e.seatMCP {
		held = append(held, s)
	}
	e.mcpMu.Unlock()
	for _, s := range held {
		s.mu.Lock()
		for s.running {
			s.idle.Wait()
		}
		s.mu.Unlock()
	}
}

// SeedStore writes the migrated store image ([storetest.Seed]) where b's store
// opens, for a case booting a node on a path of its own: the node's file
// unless the store is scratch — discarded at open, so a seed would only be
// deleted — and the replicated file beside it only when the node holds the
// estate ([HoldsEstate]), since a fresh node without `data` has no such file
// and a backup or an estate check would find one. A file already there is
// left as it is, so a case booting twice on one path reopens its own.
//
// Call it once b is final — its roles and paths set — and before the first
// open. NOT for a case whose subject is the fresh file itself: the boot that
// creates and migrates the estates, or a store that cannot open.
func SeedStore(t testing.TB, b *config.Bootstrap) {
	t.Helper()
	if b.Store.Scratch {
		return
	}
	storetest.Seed(t, store.EstateNode, b.Store.Path)
	if HoldsEstate(b) {
		storetest.Seed(t, store.EstateReplicated,
			store.ReplicatedPath(b.Store.Path, b.Store.ReplicatedPath))
	}
}

// SeatBoxSetupForTest is the provisioning a seat's box is given at launch, as
// this node would hand it over: the provider-wide steps passed in, then the
// seat's own from the running company, every file's body read through this
// node's resolver.
//
// EXPORTED FOR A TEST ONLY: in production it is one step of a launch that
// needs a manager, a pending-run store and a budget, none of which is what a
// case about how a file reaches the box is about.
func SeatBoxSetupForTest(e *Engine, defaults []sandbox.SetupStep, handle string) []sandbox.SetupStep {
	c := e.Company()
	return launchEnvironment(context.Background(), e, c, c.Org.AgentSeatByHandle(handle), seatSandbox(c, handle), defaults, nil).setup
}

// ForgetPersonBlinderForTest drops this node's resolved blinder, so the next
// use resolves the company's key again.
//
// EXPORTED FOR A TEST ONLY: in production the cache is right for the life of
// the process, because the key never changes while a company runs. What a
// test needs is the state a restarted node is in after somebody deleted the
// key — and an engine cannot be restarted over the same store in one process.
func ForgetPersonBlinderForTest(e *Engine) {
	e.personBlinds.mu.Lock()
	defer e.personBlinds.mu.Unlock()
	e.personBlinds.held = nil
}

// HandBack is two nodes on one memory broker and coordination store, each
// armed as New arms a node: B launched a browser seat's job, parked on its
// executor, holds the seat, and its box checked in playing a hold; A holds
// nothing, and follows a job from the fleet's run records, B's store. Run is
// the job's record, which Runs reads as any node of the fleet reads it, for a
// case outside the package whose subject is a route A serves, which this
// package cannot import.
type HandBack struct {
	A      *Engine
	Leases *coordmemory.Backend
	Run    sandbox.PendingRun
	Runs   sandbox.PendingStore
	job    screenedLaunch
}

// NewHandBack is [HandBack], B armed before it launches the job, as New arms a
// node before its host claims a seat, so the job's hub opens with its control.
// A's followers are built over B's store as a node with a fleet record builds
// its own over the fleet's ([Engine.armBrowserScreens]).
func NewHandBack(t *testing.T) HandBack {
	t.Helper()
	var leases *coordmemory.Backend
	job := launchScreened(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"),
		func(e *Engine) { leases = armScreenedNode(t, e) })
	run := holdScreenedSeat(t, job, leases)
	checkinScreen(t, job.client, job.endpoint, job.launch)
	broker := job.engine.backends.Queue.(*queuememory.Queue).Broker().Client()
	if err := broker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Stop(context.WithoutCancel(t.Context())) })
	a := &Engine{id: "node-a", incarnation: "node-a:" + uuid.NewString(),
		backends: &Backends{Queue: broker, Coord: leases}, screenWires: testScreenWires(), inputWires: testInputWires()}
	if err := a.armBrowserScreens(t.Context()); err != nil {
		t.Fatal(err)
	}
	pending := job.engine.sandbox.Load().pending
	followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: a.id, Broker: broker,
		Leases: leases, Wires: a.screenWires, Records: pending})
	if err != nil {
		t.Fatal(err)
	}
	a.browserFollowers = followers
	t.Cleanup(func() {
		a.stopBrowserScreens(context.WithoutCancel(t.Context()))
		a.stopBrowserControls(context.WithoutCancel(t.Context()))
	})
	return HandBack{A: a, Leases: leases, Run: run, Runs: pending, job: job}
}

// Held is the box's poll of B's job once its hub states the take at epoch.
func (h HandBack) Held(t *testing.T, epoch int64) browser.PollAnswer {
	t.Helper()
	opened, _ := h.job.engine.bridge.ScreenOf(uuid.MustParse(h.Run.AgentID), h.job.turn, h.job.launch)
	if opened == nil {
		t.Fatal("node B's bridge holds no browser of the job")
	}
	heldAt(t, opened, epoch)
	return pollScreen(t, h.job.client, h.job.endpoint, browser.PollQuery{})
}

// Next is the box's poll of B's job after told, as its relay asks it.
func (h HandBack) Next(t *testing.T, told browser.PollAnswer) browser.PollAnswer {
	t.Helper()
	return pollScreen(t, h.job.client, h.job.endpoint, browser.PollQuery{Hub: told.Hub, Level: told.Level,
		After: told.Cursor, NamesAfter: true})
}

// Shown is the next view s hands its reader that holds, waiting for it as a
// case of another node's follower does ([nextRecord]).
func (HandBack) Shown(t *testing.T, what string, s *screen.Stream,
	holds func(*screen.StreamView) bool) *screen.StreamView {

	t.Helper()
	return nextRecord(t, what, s, func(r screen.Record) bool { return r.View != nil && holds(r.View) }).View
}
