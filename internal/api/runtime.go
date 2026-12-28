// Package api serves the REST surface and the dashboard.
//
// # There is one shape: the API is served beside the engine
//
// `crewlet run` is the only thing that builds an [App], and it builds one inside
// the engine's own process, over the engine's own store, broker and
// coordination plane. What `node.roles` changes is what that engine does (an
// ingress-only node claims no seats and runs no worker duties), never whether
// it exists, and a node with `api.port: 0` builds no App at all. A node
// without the ingress role builds none either: it serves its two probes
// alone, through [Probes], answered by the same engine runtime. There is no
// API process without an engine.
//
// So every dependency the engine supplies is REQUIRED, and [New] refuses a
// missing one by name. A nil here is a wiring mistake, and an answer built
// around it (an omitted field, a 503, an unregistered route) would read to an
// operator as a deliberate one, hiding the mistake at the one place it could
// have been caught.
//
// [NodeRuntime] is a seam for one reason: it declares, in the consumer, the
// facts this package asks the engine for, so a route can be tested against
// fixed answers without standing a node up.
//
// # One route table, behind one chain, on one or two listeners
//
// Every surface mounts on ONE table ([routeTable]), and every route there
// states the authority it is decided by where it is mounted — a grant through
// internal/authz, or its place on internal/api/auth's exemption list. With
// Tier A's `api.public` set, the routes outside parties call ([auth.Public]:
// the webhooks, the vendor app landings and the sandbox endpoints) are served
// on a listener of their own ([App.Public]) and api.port serves the rest — the
// same table and the same chain behind a partition, so a route is guarded,
// cross-site checked and drained exactly once whichever socket answers it.
//
// # A surface states its verb where it mounts
//
// The guard answers only whether somebody resolved, so a surface leaning on it
// alone is open to every signed-in reader (the day sessions arrived, every
// such surface was). Each surface [New] mounts, `/config`, `/secrets` and
// `/setup` included, is therefore a guardedMounter whose routes go through
// [authz.Router] with the verb that decides them, and the deployment's own
// controls (`/backup`, every `/worklet/retention*` route, the fleet broker's
// removals, `/feeds/dead-letters`) are mounted on `admin`. A question reached
// by REST or by socket carries one declared posture in internal/api/queries,
// so no question is reachable by choosing a channel.
//
// # The operate surface admits its own grant and no principal
//
// `/operate/` (operate.go) is for whatever runs the engine. Tier A holds only
// the grant's SHA-256, and the surface compares a presented bearer against it
// in constant time. The guard exempts the prefix and never learns the grant, so
// the grant is an unknown bearer on every other route, and no session, Tier A
// token or access token opens this one. A principal would be wrong: the
// authority table admits one on every route that asks only whether somebody
// resolved. What it reads is how the company runs, never what is in it; what
// it writes runs the deployment (a backup under a directory Tier A names, a
// drain, a stop of every box), never the document, the secret store or the
// directory. Versioned by path; an engine serves its current version and the
// one before it, and the unversioned capabilities document lists them.
//
// # The operate gauges count the company, whichever node answers
//
// GET /operate/v1/gauges (operategauges.go) reads each count from a source
// every node shares. Turns running are the executors' run records in the
// coordination store: every run whose ending is not decided, but one waiting
// on a person (sandbox's PendingRun.WaitsOnPerson) or on another run, which
// counts itself; a run waiting on its own calls still works. A turn parks
// while its executor works in its box and holds no node's turn slot then, so
// a sum of the slots (internal/node's InFlightTurns, a presence lease's
// `in_flight`) misses most of the work, and a draining node's turns with its
// dropped lease. A `resumed` run counts though the executors panel leaves it
// out: the panel shows boxes and draws the resumed turn from its live calls,
// while here the record is the only witness of that turn. The record does not
// see a turn's first segment before its first launch, and keeps a run of a
// node that stopped until its seat's next holder takes it over. Agent seats
// are the active revision's, counted as the seat limit counts them; people
// are the directory's, proved at the identity log's end, so a copy behind
// answers 503 rather than too few.
package api

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/mcpapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/repoconfigapi"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api")

// RuntimeState is what only the engine can answer.
//
// A SNAPSHOT, taken in one call, rather than a field read per question. Six
// independent reads describe six different instants, and a health body that
// mixed them would report a node draining with turns in flight from before the
// drain began — which is exactly the window an operator is watching.
type RuntimeState struct {
	// InFlight is how many turns are running.
	InFlight int

	// ShuttingDown is true from the moment a drain begins. It is what
	// takes the node out of rotation while it stays alive.
	ShuttingDown bool

	// Posture is what this node concluded about its own config lag:
	// serve, wait, shed, isolated or stuck. It is WHY a node left rotation
	// when it was not draining, and the two call for opposite responses:
	// "draining" is an operator's own stop, "cannot apply epoch 41" is a
	// fault to go and read.
	Posture string

	// AppliedEpoch is the config revision this node is running.
	AppliedEpoch int64

	// ConfigAttempt is this node's last concluded apply attempt, nil before
	// this process has concluded one. See [ConfigAttempt].
	ConfigAttempt *ConfigAttempt

	// StallLag is how far behind the node's watched duty is: the time
	// since its last beat, once it has missed one, and the early warning
	// before the watchdog ends the process at the lease TTL. Zero is
	// "nothing to report" (the duty is on its beat) rather than "measured
	// as zero", which is the same answer a health surface wants for both.
	StallLag time.Duration

	// StartedAt is when the engine started, which is this node's start:
	// the API is served inside the engine's process.
	StartedAt string

	// IdentityDuties are the identity estate's fleet-singleton duties THIS
	// NODE armed, each with the interval it runs at when it holds the
	// lease. Nil is "armed none", which is a real answer: a node running
	// no workers arms none — and a duty that was never armed looks from
	// every other vantage point exactly like one quietly finding nothing
	// to do.
	IdentityDuties map[string]time.Duration

	// Seats are the handles this node is serving. The first question about
	// any fleet, and one previously answerable only by reading three
	// processes' logs at debug level.
	Seats []string

	// Unproven is how long each seat whose teardown could not be proven
	// has been stranded: still leased by this node, so no peer can claim
	// it, while this node will not run it either.
	//
	// The DURATION is the alarm, not the membership. A release that fails
	// once and succeeds on the next heartbeat is a working system, and a
	// seat still here minutes later is a seat nothing in the fleet runs.
	// Empty is "none stranded".
	Unproven map[string]time.Duration

	// RoutedSources names the integrations whose deliveries can actually
	// wake a seat — the ones with a parser, not the ones with a config
	// block.
	//
	// Nil means "cannot say", never "none route": an engine mid-boot, or
	// one with no active revision, has not started notifications yet.
	// That is the opposite of an empty slice, which is a real claim that
	// nothing routes.
	RoutedSources []string

	// DirectUpload is whether this node's object store hands clients
	// presigned puts: "available", "unavailable (<reason>)", or "" on a
	// node running no object store ([engine.Engine.DirectUploadStatus]).
	DirectUpload string

	// VerifiableSources names the integrations whose RESOLVED verification
	// material could accept a delivery right now.
	//
	// The other half of RoutedSources, and it answers the earlier question:
	// routed says a verified delivery would reach a seat, this says one
	// would be verified at all. Both depend on what the process resolved
	// rather than on what the document says — a secret is a ${VAR}, and one
	// that did not resolve renders as configured while the route answers
	// 503 to every delivery and the third-party app reports a healthy hook.
	//
	// Nil is "cannot say", exactly as above, and an empty slice is the real
	// claim that nothing here can verify anything.
	VerifiableSources []string

	// IngressHolds names, by surface, why a route refuses every delivery of
	// a kind although its material resolved: a Forge product with no cloud
	// id ([engine.Engine.IngressHolds]). Nil is "cannot say".
	IngressHolds map[string]string
}

// FleetState is what the health ENVELOPE says about the fleet beyond this
// node: two counts, and nothing a probe decides on.
//
// NOT PART OF [RuntimeState], because /ready and every other Snapshot reader
// would then pay for it. The presence count is a key-iterating coordination
// scan, and a readiness probe that scans the fleet on every call to throw the
// answer away turns a wedged broker into a probe hang for a fact it never
// reads. Only the envelope asks, through [NodeRuntime.Fleet].
type FleetState struct {
	// LiveNodes is how many nodes hold a presence lease — the fleet's
	// size as this node's fan-outs see it. NIL IS A READ THAT DID NOT
	// HAPPEN, never zero: a health card told "0 nodes" by the node that
	// is serving it has been told something false, where "cannot say" is
	// what an unreachable coordination plane (or a read that outran its
	// budget) actually means.
	LiveNodes *int

	// Alarms are the kinds this node's latest alarm evaluation found
	// firing, the longest-standing first: the evaluation that set the
	// `crewlet.alarm.active` gauge and wrote the alarm log lines, never a
	// second one. ONE ENTRY PER KIND, however many logs a per-log kind
	// stands on, because the count is how many problems an operator has to
	// look at and one cause on several logs is one of them, as the gauge
	// beside it says ([statelog.Alarm.Domains]). Nil is "no evaluation has
	// run" (mid-boot, or a node running no state log), which is the
	// opposite of an empty slice: the real claim that nothing is firing.
	// Held in memory, so a presence read that did not finish never costs
	// the envelope its alarms.
	Alarms []statelog.Kind
}

// NodeRuntime is the seam for facts only the engine can answer.
//
// Required: every process that serves the API runs the engine beside it, so
// there is no process for which these facts are unknowable, and [New] refuses
// an App without one.
type NodeRuntime interface {
	// Snapshot is this node's live state.
	//
	// It TAKES A CONTEXT because it does I/O: the posture is read from the
	// coordination plane on every call, deliberately — a cached one is a
	// node that reports healthy through the whole window in which it
	// stopped being so. It was the only method on this seam with no ctx
	// and the only one that reaches the network, and both /health and
	// /ready spelled the discard as `_ *http.Request` while calling it.
	Snapshot(ctx context.Context) RuntimeState

	// ShuttingDown reports whether this node has begun to drain: the same
	// fact as Snapshot's ShuttingDown, read from the same place.
	//
	// A SECOND WAY TO READ IT because the drain gate asks on every request
	// that would start work, and Snapshot reaches the coordination plane on
	// every call. A write refused for draining must not first wait on a
	// network read that has nothing to do with the answer.
	ShuttingDown() bool

	// Seats is the handles this node is serving: the same fact as
	// Snapshot's Seats, read from the same place.
	//
	// A SECOND WAY TO READ IT for ShuttingDown's reason. The seat placement
	// asks on every shared tick and every socket connect, and wants this
	// node's seats and nothing else — while Snapshot reaches the
	// coordination plane for the config posture on every call, which the
	// placement read paid for and threw away: a second listing of the
	// fleet's apply status on every tick, beside the health body's own,
	// and one more per tab that connected.
	Seats() []string

	// Fleet is the envelope's fleet counts. It reads the coordination
	// plane, and its caller BOUNDS it (engine.ProbeReadBudget): the
	// envelope is the liveness probe's body, and the counts are what it can
	// most afford to leave out. It must honour ctx, and answer what it has
	// (the alarms, which are in memory) when ctx ends before presence does.
	Fleet(ctx context.Context) FleetState

	// Tools is the tool catalogue this node serves, for the dashboard's
	// tool screen.
	//
	// A SECOND METHOD rather than a field on RuntimeState, because
	// Snapshot is called on every health tick and this is the one answer
	// that is expensive to build — a company's catalogue is hundreds of
	// entries once its MCP servers are up, and rebuilding it every few
	// seconds to throw it away is work nobody asked for.
	//
	// A nil slice is "this node serves none", which is a real claim: a
	// node with no active revision has no catalogue.
	Tools() []queries.ToolRow

	// Builtins is the engine's own tools as this node's seats are offered
	// them ([queries.BuiltinOffer]): the registry's built-ins, the MCP page's
	// built-in catalogue, with no rows on a node with no active revision, and
	// what that same registry withholds from each agent seat, which the page
	// counts per agent. One read, so the rows and the withholding come off
	// one snapshot.
	Builtins() queries.BuiltinOffer

	// Listings is the fleet's listings of its MCP servers' tools as this
	// node's watched copy holds them, and the schemas they name: what a
	// server's detail (`GET /mcp-servers/{name}`) is read from. Nil on a
	// node that keeps no copy, whose detail then answers unavailable.
	Listings() queries.MCPListingReader

	// MCPInstances reads one MCP server's instances from the nodes holding
	// them, which only the engine can ask: what a server's detail says of
	// each instance's health.
	MCPInstances() queries.MCPInstanceReader

	// MCPRestarter asks the fleet to start an MCP server again
	// (`POST /mcp-servers/{name}/retry` and `/restart`), which only the engine can tell
	// every node.
	MCPRestarter() mcpapi.Restarter

	// LatestAlarms is this node's latest alarm evaluation, every kind it
	// found standing with what it measured, nil before one has run or on a
	// node that runs no state log: what the MCP servers answer carries of
	// the MCP kinds, from the evaluation the health count, the gauge and the
	// log lines were told, so the page cannot disagree with them.
	LatestAlarms() []statelog.Alarm
	// AlarmsEvaluated reports whether that evaluation has run at all.
	AlarmsEvaluated() bool
	// AlarmMarks is what that evaluation found on this node, as its heartbeat
	// gives it to its peers, false before one has run.
	AlarmMarks() ([]coord.AlarmMark, []coord.AlarmLapse, bool)
	// AlarmRuns is what it found of the company ([coord.AlarmRuns]), as this
	// node's status record gives it to its peers, nil before one has run.
	AlarmRuns() *coord.AlarmRuns

	// MCPChecker tests an MCP server where it runs and checks an address
	// before one is added (`POST /mcp-servers/{name}/check`,
	// `POST /mcp-checks`, `POST /mcp-probe`), which only the engine can ask
	// the nodes that run it; MCPChecks reads each server's latest test,
	// which its detail answers.
	MCPChecker() mcpapi.Checker
	MCPChecks() queries.MCPCheckReader

	// SeatPauses lists every seat's pause from the coordination store, nil on
	// a node with no fleet store.
	SeatPauses() queries.SeatPauseLister

	// AgentAccess reads what each agent may do and where it runs, as its next
	// turn is told; nil on a node that runs no engine.
	AgentAccess() queries.AgentAccess

	// IssueReports reads the company's issue reports and what one would say,
	// nil on a node with no reporter.
	IssueReports() queries.IssueReportReader

	// Email is how agents' email stands, as this node has it, for `email_status`.
	Email() queries.EmailReader

	// EmailIsOff is whether no node of the company has email at this moment, which an
	// erase of everything asks; an error is that nobody can tell.
	EmailIsOff(ctx context.Context) (bool, error)

	// EmailBook is the book of all the company's emails, which people read
	// (`email_messages`, `email_message`) and an administrator erases from
	// (`/email/erase`).
	EmailBook() emailapi.Book

	// ExecutorTails reads a running executor's live output from the node
	// hosting its box (`executor_tail`), nil where the engine built no
	// reader. READ HERE, not handed over by each composition root: every
	// root builds this runtime, so every node's API answers the question
	// alike, the test suites' as `crewlet run`'s.
	ExecutorTails() queries.ExecutorTails

	// ExecutorBrowsers reads what state a seat's browser is in, from the
	// run's record and the seat's holder (`executor_browser`), nil where the
	// engine built no reader: read here for ExecutorTails' reason.
	ExecutorBrowsers() queries.ExecutorBrowsers

	// BrowserViews is that reader as a take reads the holder's view of a
	// seat's browser, told of each change to its control a gesture on this
	// node stored, so the node's next read asks the holder afresh: nil where
	// the engine built no reader. Read here for ExecutorTails' reason.
	BrowserViews() browserapi.Views

	// BrowserWatches judges and starts a person's stream of a seat's browser
	// on this node (`GET /executors/{turn_id}/browser/frames`), nil where
	// the engine built no followers, which mounts no stream: read here for
	// ExecutorTails' reason.
	BrowserWatches() browserapi.Watches

	// BrowserControls takes and ends a person's control of a seat's browser
	// (`PUT` and `DELETE /executors/{turn_id}/browser/control`) in the
	// coordination store's control class, and opens the seat a run's record
	// names under its seal, which a take and every renewal are decided on:
	// nil where the store offers no control class, which mounts no control
	// route. Read here for ExecutorTails' reason.
	BrowserControls() browserapi.Controls

	// BrowserInputs asks the node holding a seat to carry out a person's
	// hand-back of its browser (`POST …/browser/control/hand-back`) or a
	// batch of their input to it (`POST …/browser/input`), nil on a node with
	// no broker or no coordination store, which reads no seat's holder and so
	// serves no watch to take a browser from. Read here for ExecutorTails'
	// reason.
	BrowserInputs() browserapi.Inputs

	// MCPValues is the secret store a server's value is sealed in, under
	// the engine's keyring.
	MCPValues() mcpapi.ValueStore

	// MCPSignIns starts, reads and ends a server's OAuth sign-in
	// (`POST` and `DELETE /mcp-servers/{name}/oauth`,
	// `GET /mcp-sign-ins/{id}`), whose grant only the engine holds;
	// MCPGrants reads each server's grant and the two addresses a vendor is
	// given, which the servers' answers carry.
	MCPSignIns() mcpapi.SignIns
	MCPGrants() queries.MCPGrantReader
	// OAuthClients reads the OAuth clients a person registered at their
	// vendors, which the redirect notice is read off; nil raises none.
	OAuthClients() queries.OAuthClientReader
	// OAuthLanding finishes a sign-in where the vendor sends the person back
	// (`GET /webhooks/mcp-oauth`) and publishes the engine's client
	// metadata document; nil answers both as an engine that finishes none.
	OAuthLanding() webhooks.OAuthSignIns

	// MCPApprovals finds a call held for a person's approval on the
	// fleet's runs and puts its answer on the control topic of the seat
	// holding the run (`POST /mcp-approvals/{id}`), nil on a node that
	// holds no fleet store.
	MCPApprovals() mcpapi.Approvals

	// GrowthCards reads a held growth act's decision card from its product
	// (`GET /mcp-approvals/{id}`'s `card`), nil on a node that runs none.
	GrowthCards() mcpapi.GrowthCards

	// MCPAccepted is where a decision about an MCP server's changed tool is
	// written: the fleet's accepted definitions, the store every node
	// decides a call by (`POST /mcp-servers/{name}/changes`, and an
	// approval's Always allow); nil on a node that holds no fleet store.
	MCPAccepted() AcceptedStore

	// RepoConfigTrusts is the fleet's record of the repository configs each
	// seat trusts, which Settings › Access lists and a person revokes
	// (`/setup/access/repo-config-trusts`); nil on a node that holds no
	// fleet store.
	RepoConfigTrusts() repoconfigapi.Store

	// EmailStops is the fleet's record of the stop of agents' email, which an
	// administrator sets and lifts (`/email/stop`); nil on a node that holds no
	// fleet store.
	EmailStops() emailapi.Store
}

// AcceptedStore writes one tool's accepted definition at a version
// ([coord.MCPAccepted.PutMCPAccepted]).
type AcceptedStore interface {
	PutMCPAccepted(ctx context.Context, a coord.MCPAcceptedTool, version uint64) (coord.MCPAcceptedTool, bool, error)
}
