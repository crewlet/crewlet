package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/repoconfigapi"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// engineRuntime is the [NodeRuntime] over a running engine and its reconciler.
//
// HERE, beside the seam it satisfies, rather than in the command that wires the
// node, so that `crewlet run` and the end-to-end suite answer health from the
// same code. A second copy in the suite would be a harness that agrees with
// itself about what the engine reports.
type engineRuntime struct {
	engine     *engine.Engine
	reconciler *engine.Reconciler
}

// NewEngineRuntime is the runtime a node's API asks, over the engine it runs
// beside and the reconciler that owns that engine's config posture.
//
// Both are required. The reconciler used to be optional here, which left the
// posture and the applied epoch blank: exactly the two facts an operator reads
// to learn why a node left rotation. Every node builds one before it serves.
func NewEngineRuntime(e *engine.Engine, reconciler *engine.Reconciler) (NodeRuntime, error) {
	runtime, err := newEngineRuntime(e, reconciler)
	if err != nil {
		return nil, err
	}
	return runtime, nil
}

func newEngineRuntime(e *engine.Engine, reconciler *engine.Reconciler) (engineRuntime, error) {
	switch {
	case e == nil:
		return engineRuntime{}, errors.New("api: the engine runtime needs the engine it reports on")
	case reconciler == nil:
		return engineRuntime{}, errors.New("api: the engine runtime needs the engine's reconciler: " +
			"it is the only source of the config posture and the applied epoch")
	}
	return engineRuntime{engine: e, reconciler: reconciler}, nil
}

// EngineProbeOptions is the [ProbeOptions] of a node without the ingress role
// that runs e: its runtime over the same engine and reconciler, under the same
// requirements, as [NewEngineRuntime] — so a node's /health says the same thing
// whichever surface serves it — its node id, the roles its presence lease
// advertises, and, where it runs seats, the engine's own bridge and telemetry
// receiver for the boxes it launches on this host.
//
// ONE WIRING, here rather than in the command that serves it, so that
// `crewlet run` and the end-to-end suite probe a node through the same code: a
// copy in the suite is a harness that agrees with itself, and a regression in
// which runtime or which roles the command hands the surface
// would pass every suite that probed the copy.
func EngineProbeOptions(boot *config.Bootstrap, e *engine.Engine,
	reconciler *engine.Reconciler,
) (ProbeOptions, error) {
	if boot == nil {
		return ProbeOptions{}, errors.New("api: the probe surface needs the node's Tier A")
	}
	runtime, err := newEngineRuntime(e, reconciler)
	if err != nil {
		return ProbeOptions{}, err
	}
	// THE NAME THE ENGINE RUNS UNDER, which is what its presence lease
	// carries, and the profile Tier A gives that name — the one the engine
	// itself placed seats by.
	nodeID := e.Node().ID()
	profile := boot.Profile(nodeID)
	opts := ProbeOptions{
		Bootstrap: boot, FleetTime: e.FleetTime(), Runtime: runtime, NodeID: nodeID,
		Roles: profile.Roles.Names(), QueueBackend: e.Backends().Queue.Backend(),
	}
	// ONLY WHERE THE NODE LAUNCHES BOXES: the seats role. A node without it
	// may still build a bridge — the fleet's variable is the same on every
	// node, and its relay verifies a token — but no box on this host dials
	// it, so its listener serves the network's probes and nothing beside.
	if profile.RunsSeats() {
		opts.Bridge, opts.OtelReceiver = e.Bridge(), e.OtelReceiver()
	}
	return opts, nil
}

// Configured reports whether a company revision is active: whether the
// engine's live epoch holds one, read on every call so an apply that brings
// this node its first revision flips it.
func (r engineRuntime) Configured() bool { return r.engine.Company() != nil }

// Work is what a node without the ingress role must hold to be doing its work,
// each fact read from what already tracks it — see the engine's readiness.go.
func (r engineRuntime) Work() WorkState {
	admission, admitted := r.engine.SeatAdmission()
	return WorkState{
		Broker:    r.engine.BrokerLink(),
		Presence:  r.engine.HoldsPresence(),
		Admission: admission,
		Admitted:  admitted,
	}
}

// Tools is the catalogue this node serves, for the dashboard's tool screen.
//
// THE EPOCH'S SHARED CATALOGUE, not a seat's. A per-role MCP server gives each
// seat its own child and its own registry, so there is no single "the tools" a
// company has, and picking one seat's would render a catalogue that is right
// for one row of the agent screen and wrong for the rest. The shared surface
// is the one every seat has, which is the honest answer to "what does this
// company run".
func (r engineRuntime) Tools() []queries.ToolRow {
	company := r.engine.Company()
	if company == nil || company.Tools == nil {
		return nil
	}
	// ONE SNAPSHOT for both reads: the epoch's shared MCP tools are refiled
	// when a server comes back with a different catalogue, and a list and a
	// delivery map read apart could each describe a different one.
	snapshot := company.Tools.Snapshot()
	entries := snapshot.Entries()
	out := catalogueRows(make([]queries.ToolRow, 0, len(entries)), snapshot, company.RunToolNames(), entries)
	// AND WHAT THE FLEET LISTS that no registry here holds: a per-agent
	// server's tools, whose children run on the nodes holding its seats
	// and on no other. From the engine's watched copy and the schemas it
	// has read, never the store, since a push builds this; a copy not yet
	// answered adds nothing, and the engine re-sends the catalogue when it
	// is.
	if live, ok := r.engine.LiveMCPListings(); ok {
		out = append(out, queries.ListedRows(out, live, r.engine.HeldMCPToolDefinitions())...)
	}
	return out
}

// catalogueRows appends entries, read off snapshot, to rows as the catalogue
// carries them, each described as a seat's executor run reads it: among
// snapshot's tools and run, the tools the epoch hands the run beside them
// ([engine.Company.RunToolNames], [queries.CatalogueRow]), since the run is
// where a seat does its work.
//
// THE REGISTRY'S OWN PREDICATE for where a tool delivers, never re-derived
// here: it is not "was this served by MCP" — a proven read-only MCP tool
// delivers nowhere, and Worklet's comment tool delivers although it is a
// builtin. A second derivation would show one answer on the screen and enforce
// another at the fence.
func catalogueRows(rows []queries.ToolRow, snapshot tools.Snapshot, run []string,
	entries []tools.Entry) []queries.ToolRow {
	delivers, offered := snapshot.Deliveries(), append(snapshot.Names(), run...)
	for _, entry := range entries {
		rows = append(rows, queries.CatalogueRow(entry, delivers[entry.Name()], offered))
	}
	return rows
}

// Listings is the engine's watched copy of the fleet's MCP listings.
func (r engineRuntime) Listings() queries.MCPListingReader { return r.engine }

// MCPInstances is the engine's read of one server's instances across the
// fleet ([engine.Engine.MCPInstances]).
func (r engineRuntime) MCPInstances() queries.MCPInstanceReader { return r.engine }

// MCPRestarter is the engine's restart of an MCP server, its refusals mapped
// onto the route's ([mcpRestarter]).
func (r engineRuntime) MCPRestarter() mcpapi.Restarter { return mcpRestarter{e: r.engine} }

// LatestAlarms is the engine's latest alarm evaluation
// ([engine.Engine.LatestAlarms]).
func (r engineRuntime) LatestAlarms() []statelog.Alarm { return r.engine.LatestAlarms() }

// AlarmsEvaluated is [engine.Engine.AlarmsEvaluated].
func (r engineRuntime) AlarmsEvaluated() bool { return r.engine.AlarmsEvaluated() }

// AlarmMarks is [engine.Engine.AlarmMarks].
func (r engineRuntime) AlarmMarks() ([]coord.AlarmMark, []coord.AlarmLapse, bool) {
	return r.engine.AlarmMarks()
}

// AlarmRuns is [engine.Engine.AlarmRuns].
func (r engineRuntime) AlarmRuns() *coord.AlarmRuns { return r.engine.AlarmRuns() }

// MCPChecker is the engine's test of an MCP server and check of an address,
// its refusals mapped onto the routes' ([mcpChecker]).
func (r engineRuntime) MCPChecker() mcpapi.Checker { return mcpChecker{e: r.engine} }

// MCPChecks is the engine's read of each MCP server's latest test.
func (r engineRuntime) MCPChecks() queries.MCPCheckReader { return r.engine }

// SeatPauses is the fleet store's pauses, nil without one: a nil store in the
// interface would read as a node that can list them.
func (r engineRuntime) SeatPauses() queries.SeatPauseLister {
	if b := r.engine.Backends(); b != nil && b.Fleet != nil {
		return b.Fleet
	}
	return nil
}

// AgentAccess is the engine's read of each agent's access ([engine.Engine.AgentCapabilities]).
// delegatedRuntime is a runtime whose access log the delegated-decisions read
// answers from: the engine's, and no test runtime that keeps none.
type delegatedRuntime interface {
	DelegatedReads() queries.DelegatedReads
	DelegatedCode() queries.DelegatedCode
}

// linkRuntime is a runtime that knows how the company's modules' apps, and links
// to them, are drawn.
type linkRuntime interface {
	ModuleLinks(ctx context.Context) []queries.LinkHost
	ModuleApps(ctx context.Context) map[string]queries.ModuleApp
}

var _ linkRuntime = engineRuntime{}

// ModuleLinks is the engine's, as the readers of links take them.
func (r engineRuntime) ModuleLinks(ctx context.Context) []queries.LinkHost {
	var out []queries.LinkHost
	for _, l := range r.engine.ModuleLinks(ctx) {
		forms := make([]queries.LinkForm, 0, len(l.Forms))
		for _, f := range l.Forms {
			forms = append(forms, queries.LinkForm(f))
		}
		out = append(out, queries.LinkHost{URL: l.Base, Owners: l.Owners,
			App: queries.LinkApp{Title: l.Title, Logo: l.Logo, Forms: forms}})
	}
	return out
}

// ModuleApps is the engine's, as the readers of links take them.
func (r engineRuntime) ModuleApps(ctx context.Context) map[string]queries.ModuleApp {
	out := map[string]queries.ModuleApp{}
	for word, app := range r.engine.ModuleApps(ctx) {
		out[word] = queries.ModuleApp(app)
	}
	return out
}

// atlasRuntime is a runtime that reads the company's atlas: the settings it
// runs and the engine's records.
type atlasRuntime interface {
	AtlasReads() builtin.AtlasDeps
}

// AtlasReads is the engine's atlas reads, the same the atlas tools read.
func (r engineRuntime) AtlasReads() builtin.AtlasDeps { return engine.AtlasToolDeps(r.engine) }

// DelegatedReads is the engine's access log, as the delegated-decisions read
// takes it.
func (r engineRuntime) DelegatedReads() queries.DelegatedReads { return r.engine.SSHAccess() }

// growthRuntime is a runtime whose access log the growth changes read answers
// from: the engine's, and no test runtime that keeps none.
type growthRuntime interface {
	GrowthReads() queries.GrowthReads
}

// GrowthReads is the engine's access log, as the growth changes read takes it.
func (r engineRuntime) GrowthReads() queries.GrowthReads { return r.engine.GrowthAudit() }

// DelegatedCode is the company's code hosts as a rule's form reads them, through
// the agents' accounts there.
func (r engineRuntime) DelegatedCode() queries.DelegatedCode { return r.engine.CodeHosts() }

func (r engineRuntime) AgentAccess() queries.AgentAccess {
	return func(ctx context.Context) ([]queries.AgentAccessRow, error) {
		agents, err := r.engine.AgentCapabilities(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]queries.AgentAccessRow, len(agents))
		for i, a := range agents {
			out[i] = queries.AgentAccessRow{Seat: a.Handle, Name: a.Name, Access: a.Access}
		}
		return out, nil
	}
}

// IssueReports is the engine's reporter, nil where it has none: a nil pointer
// in the interface would register a question that panics.
func (r engineRuntime) IssueReports() queries.IssueReportReader {
	if reporter := r.engine.IssueReporter(); reporter != nil {
		return reporter
	}
	return nil
}

// Email is the engine's own part in agents' email.
func (r engineRuntime) Email() queries.EmailReader { return r.engine }

// EmailIsOff is the engine's own answer ([engine.Engine.EmailIsOff]).
func (r engineRuntime) EmailIsOff(ctx context.Context) (bool, error) { return r.engine.EmailIsOff(ctx) }

// EmailBook is the engine's book of emails, asked for at each call: an API is built before
// its engine has one.
func (r engineRuntime) EmailBook() emailapi.Book { return engineEmails{r.engine} }

// engineEmails is [engine.Engine.EmailBook] as people read and erase its emails. A node that
// has no book yet can't answer at the moment, and never says that there is no email.
type engineEmails struct{ engine *engine.Engine }

func (e engineEmails) book() (*emaildomain.Book, error) {
	b, err := e.engine.EmailBook()
	if err != nil {
		return nil, fmt.Errorf("%w: this node has no book of emails yet: %w", queries.ErrUnavailable, err)
	}
	return b, nil
}

func (e engineEmails) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	b, err := e.book()
	if err != nil {
		return nil, false, err
	}
	return b.List(ctx, f)
}

func (e engineEmails) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	b, err := e.book()
	if err != nil {
		return email.Body{}, err
	}
	return b.Body(ctx, id)
}

func (e engineEmails) Original(ctx context.Context, id uuid.UUID) (io.ReadCloser, error) {
	b, err := e.book()
	if err != nil {
		return nil, err
	}
	return b.Original(ctx, id)
}

func (e engineEmails) Delete(ctx context.Context, f email.Filter) (int, error) {
	b, err := e.book()
	if err != nil {
		return 0, err
	}
	return b.Delete(ctx, f)
}

// EmailStops is the fleet's record of the stop of agents' email; untyped nil without a
// fleet store, which answers its routes unavailable.
func (r engineRuntime) EmailStops() emailapi.Store {
	backends := r.engine.Backends()
	if backends == nil || backends.Fleet == nil {
		return nil
	}
	return backends.Fleet
}

// ExecutorTails is the engine's tail reader, nil where it built none, for
// IssueReports' reason.
func (r engineRuntime) ExecutorTails() queries.ExecutorTails {
	if reader := r.engine.ExecutorTails(); reader != nil {
		return reader
	}
	return nil
}

// ExecutorBrowsers is the engine's reader of its seats' browsers, nil where it
// built none, for IssueReports' reason.
func (r engineRuntime) ExecutorBrowsers() queries.ExecutorBrowsers {
	if reader := r.engine.BrowserReader(); reader != nil {
		return reader
	}
	return nil
}

// BrowserViews is the engine's reader of its seats' browsers as a take reads
// and tells it, nil where it built none, for IssueReports' reason.
func (r engineRuntime) BrowserViews() browserapi.Views {
	if reader := r.engine.BrowserReader(); reader != nil {
		return reader
	}
	return nil
}

// BrowserWatches is the engine's followers of its seats' browsers, nil where
// it built none, for IssueReports' reason.
func (r engineRuntime) BrowserWatches() browserapi.Watches {
	if followers := r.engine.BrowserFollowers(); followers != nil {
		return browserapi.Followers(followers)
	}
	return nil
}

// BrowserControls is the engine's store's control class and its opener of a
// run's sealed seat, nil where the store offers no class, for IssueReports'
// reason.
func (r engineRuntime) BrowserControls() browserapi.Controls {
	if class := r.engine.BrowserControlClass(); class != nil {
		return engineControls{BrowserControls: class, engine: r.engine}
	}
	return nil
}

// BrowserInputs is the engine's asker of the holders of its seats' browsers,
// nil where it built none, for IssueReports' reason.
func (r engineRuntime) BrowserInputs() browserapi.Inputs {
	if inputs := r.engine.BrowserInputs(); inputs != nil {
		return inputs
	}
	return nil
}

// engineControls is a store's control class beside the engine's opener of a
// run's sealed seat ([engine.Engine.RunSeat]).
type engineControls struct {
	coord.BrowserControls
	engine *engine.Engine
}

func (c engineControls) RunSeat(run sandbox.PendingRun) (builtin.RunSeat, func()) {
	return c.engine.RunSeat(run)
}

// GrowthCards words the card of each call held at a module's app.
func (r engineRuntime) GrowthCards() mcpapi.GrowthCards { return r.engine.GrowthCards() }

// MCPApprovals is the answer desk over the fleet's runs and this node's
// queue, the one `answer_executor` answers a run through; untyped nil without
// a fleet store or a queue, which answers an approval unavailable.
func (r engineRuntime) MCPApprovals() mcpapi.Approvals {
	backends := r.engine.Backends()
	if backends == nil || backends.Fleet == nil || backends.Queue == nil {
		return nil
	}
	return sandbox.AnswerDesk{Pending: sandbox.NewCoordStore(backends.Fleet, r.engine.FleetTime), Queue: backends.Queue,
		Seal: r.engine.AnswerSeal()}
}

// MCPAccepted is the fleet's store of accepted definitions; untyped nil
// without a fleet store, which answers a review unavailable.
func (r engineRuntime) MCPAccepted() AcceptedStore {
	backends := r.engine.Backends()
	if backends == nil || backends.Fleet == nil {
		return nil
	}
	return backends.Fleet
}

// RepoConfigTrusts is the fleet's record of the seats' trusted repository
// configs; untyped nil without a fleet store, which answers its routes
// unavailable.
func (r engineRuntime) RepoConfigTrusts() repoconfigapi.Store {
	backends := r.engine.Backends()
	if backends == nil || backends.Fleet == nil {
		return nil
	}
	return backends.Fleet
}

// MCPValues is the fleet's secret store under the engine's keyring; untyped
// nil without a fleet store, which [mcpapi.New] refuses.
func (r engineRuntime) MCPValues() mcpapi.ValueStore {
	backends := r.engine.Backends()
	if backends == nil || backends.Fleet == nil {
		return nil
	}
	return fleetsecrets.New(backends.Fleet, r.engine.Cipher())
}

// MCPSignIns is the engine's OAuth sign-in of an MCP server, its refusals
// mapped onto the routes' ([mcpSignIns]).
func (r engineRuntime) MCPSignIns() mcpapi.SignIns { return mcpSignIns{e: r.engine} }

// MCPGrants is the engine's read of each MCP server's OAuth grant.
func (r engineRuntime) MCPGrants() queries.MCPGrantReader { return r.engine }

// OAuthClients is the engine's read of the OAuth clients a person registered.
func (r engineRuntime) OAuthClients() queries.OAuthClientReader { return r.engine }

// OAuthLanding is the engine finishing a sign-in where the vendor sends the
// person back, its refusals mapped onto the page's ([oauthLanding]).
func (r engineRuntime) OAuthLanding() webhooks.OAuthSignIns { return oauthLanding{e: r.engine} }

// Builtins is the engine's own tools as this node's seats are offered them, off
// the registry of the revision this node runs ([builtinOffer]).
func (r engineRuntime) Builtins() queries.BuiltinOffer {
	company := r.engine.Company()
	if company == nil || company.Tools == nil {
		return queries.BuiltinOffer{}
	}
	return builtinOffer(company.Tools.Snapshot(), company.RunToolNames(), r.engine.FleetTime())
}

// builtinOffer is snapshot's built-ins as catalogue rows, each read as a run
// offered run beside them reads it ([catalogueRows]), and the engine's one
// decision of what each agent seat is not offered.
//
// THE REGISTRY'S BUILT-INS, not every tool the engine could offer: a company on
// Jira holds no Worklet tool, and listing one would claim what agents are never
// offered. THE WITHHOLDING IS engine.WithheldBuiltins, which every turn's surfaces are
// cut by, against the same snapshot the rows were read off.
func builtinOffer(snapshot tools.Snapshot, run []string, fleet fleettime.Clock) queries.BuiltinOffer {
	var builtins []tools.Entry
	for _, entry := range snapshot.Entries() {
		if entry.Origin == tools.OriginBuiltin {
			builtins = append(builtins, entry)
		}
	}
	return queries.BuiltinOffer{Rows: catalogueRows(nil, snapshot, run, builtins),
		Withheld: func(ctx context.Context, o *org.Organization, seat *org.Role) []string {
			return engine.WithheldBuiltins(ctx, o, seat, snapshot, fleet)
		}}
}

// ShuttingDown is the engine's own flag, which is set at the first moment of
// its drain rather than when the drain reaches the seat host.
func (r engineRuntime) ShuttingDown() bool { return r.engine.ShuttingDown() }

// Seats is the seats the engine's host holds, from memory.
func (r engineRuntime) Seats() []string { return r.engine.Node().Host().Held() }

// Snapshot is this node's live state.
func (r engineRuntime) Snapshot(ctx context.Context) RuntimeState {
	host := r.engine.Node().Host()
	state := RuntimeState{
		InFlight: r.engine.Backends().Queue.InFlightCount(),
		// THE SAME FLAG the drain gate refuses work on, so a probe can
		// never report a node in rotation while its routes refuse.
		ShuttingDown: r.ShuttingDown(),
		// And the same seats the placement read adds to its listing.
		Seats: r.Seats(),
		// WHICH IDENTITY DUTIES THIS NODE ARMED, off the engine's own
		// record of the loops it started — the same answer the arming
		// decision produced, never a second derivation from the roles.
		IdentityDuties: r.engine.IdentityDuties(),
		// The seats this node could not prove it let go of, and for how
		// long. The one fleet fault that is silent everywhere else: the
		// lease is still ours, so no peer claims the seat, and the host
		// will not run it.
		Unproven:  host.UnprovenAges(),
		StartedAt: r.engine.StartedAt().Format(time.RFC3339),
		// Which integrations have a PARSER, which is the only thing that
		// makes a verified delivery reach an agent. Read from the notify
		// service rather than from a list kept here: a hand-maintained
		// one is exactly what drifts, and it would drift towards claiming
		// more than the build does.
		RoutedSources: r.engine.RoutedSources(),
		// And which of them could actually verify a delivery, from the
		// RESOLVED secrets rather than from the config text. Same reason:
		// a list of what the document names would claim more than this
		// process can do.
		VerifiableSources: r.engine.VerifiableSources(),
		// The watchdog's own reading, so a node degrading towards its
		// self-terminate threshold is visible before it hits it.
		StallLag: r.engine.StallLag(),
		// Whether uploads may go straight to the bucket, as the object
		// store's boot probe found it.
		DirectUpload: r.engine.DirectUploadStatus(),
		// Read live, on every probe, rather than cached: a cached posture
		// is a node that reports healthy through the whole window in which
		// it stopped being so. This is the ONLY place an operator can see
		// why a node left rotation, since /ready answers a bare 503 either
		// way and "draining" and "cannot apply epoch 41" call for opposite
		// responses.
		Posture:      string(r.reconciler.Posture(ctx)),
		AppliedEpoch: r.reconciler.Applied(),
	}
	if attempt, ok := r.reconciler.Attempt(); ok {
		state.ConfigAttempt = &ConfigAttempt{Epoch: attempt.Epoch,
			RevisionID: attempt.RevisionID, Status: attempt.Status}
	}
	return state
}

// Fleet is the envelope's fleet counts: the standing alarms, from memory, and
// the presence count, from the coordination plane under the caller's context.
//
// THE ALARMS FIRST, and unconditionally: they cost no I/O, so a presence read
// that runs out of budget leaves the count absent without taking the alarm
// count with it.
func (r engineRuntime) Fleet(ctx context.Context) FleetState {
	var state FleetState
	if standing, evaluated := r.engine.Alarms(); evaluated {
		// NON-NIL ONCE EVALUATED, even with nothing firing: an empty
		// slice is the real claim that nothing holds, and nil is that no
		// evaluation has run — see [FleetState.Alarms].
		state.Alarms = append(make([]statelog.Kind, 0, len(standing)), standing...)
	}
	// THE FLEET'S SIZE, from the presence leases every fan-out on this node
	// divides its work by, read live for the posture's reason. A failed or
	// out-of-budget read leaves it nil — see [FleetState.LiveNodes].
	if nodes, err := r.engine.LiveNodes(ctx); err == nil {
		state.LiveNodes = &nodes
	}
	return state
}

// The engine runtime reaches the advisor log, so a node serving the API runs
// the Advisor's questions, routes and duty.
var _ advisorRuntime = engineRuntime{}

// AdvisorLog is the advisor log's two sides through the estate router, so a
// node without `data` reaches it through a data node; false where this node
// reaches no copy.
func (r engineRuntime) AdvisorLog() (AdvisorReads, AdvisorWrites, bool) {
	reads, ok := r.engine.AdvisorReads()
	if !ok {
		return nil, nil, false
	}
	writes, ok := r.engine.AdvisorWrites()
	if !ok {
		return nil, nil, false
	}
	return reads, writes, true
}

// AdvisorClaim is the claim on the Advisor's lease ([engine.Engine.AdvisorClaim]).
func (r engineRuntime) AdvisorClaim() func(context.Context) (bool, error) {
	return r.engine.AdvisorClaim()
}
