package queries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/insights"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/speech"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

var log = logging.Get("api.queries")

// Page sizes. Two numbers per listing, and both are load-bearing: the default
// is what a dashboard gets when it names none, and the ceiling is what stops
// one tab pulling the whole log through a process every other tab shares.
const (
	// DefaultEventPage matches what one screen of the activity feed shows.
	// Larger would spend a round trip on rows nobody scrolls to; smaller
	// would make the first scroll a second query.
	DefaultEventPage = 100

	// MaxEventPage bounds it. Chosen against the feed ring the projection
	// keeps — asking for more than the live buffer holds is a request the
	// store answers and the screen cannot use.
	MaxEventPage = livestate.EventFeedLimit
)

// Sources are what the answers read from.
//
// Every field is optional, and an absent one leaves its questions UNREGISTERED:
// [ErrUnknown] (`unknown_query`, 404), not an empty answer, so "no tracker
// here" and "the tracker is empty" stay distinguishable. "Not here" is
// permanent, unlike [ErrUnavailable], whose `retry_after` says whether coming
// back helps; a Retry-After here would loop a client.
//
// Only a few are absent on a real node: Work and Pages on a company that runs
// the vendor tracker and wiki, Knowledge with no knowledge backend, Retention
// with no state log. The API wires the rest.
type Sources struct {
	State *livestate.LiveState

	// Events is the FLEET's turn-level history: every data node's own event
	// store, asked at query time, with a [eventfan.Coverage] beside every
	// answer saying which nodes it came from (ADR-0021).
	//
	// An interface every method of which answers a coverage, so a bare
	// *store.EventLog does not compile here: a read of this node's store
	// alone answered for a third of a three-node fleet and said nothing
	// about the other two, which is exactly the answer a screen must never
	// be handed without being told.
	Events FleetEvents

	// Usage is the replicated estate's usage domain: every data node's
	// company days, for every NAMED spend window and its series (ADR-0020),
	// and every schedule's fires, read through the estate's router
	// ([UsageReads]) so a node whose own copy is out of service answers from
	// a peer's (ADR-0079). Not this node's event log, which answered for this
	// node alone and only thirty days back. Nil leaves `token_series` and
	// `schedule_runs` unregistered, a named `tokens` window empty and the
	// schedules' recent runs an empty list.
	Usage UsageReads

	// Company reads the CURRENT company, for the questions answered from
	// the company rather than from a store: the document this node applied
	// and the ORG it built from it.
	//
	// A function, not a value: a company is republished by every
	// activation, and an answer bound to the one this process booted on
	// would describe a company that is no longer running.
	//
	// ONE FUNCTION RETURNING BOTH, never two accessors: two reads can
	// straddle a publish — and a screen that took the integrations from
	// one and the roster from the next would describe a company that never
	// existed.
	Company func() (*config.Company, *org.Organization)

	// PlacementSeats reads the current company's agent seats as placement
	// weighs them, with what each needs of its node's machine
	// ([engine.Company.Seats]): what each node of the fleet question is
	// without, and which seats no node can run. Nil leaves both out.
	PlacementSeats func() []placement.Seat

	// Research reads the web pages Ask Crewlet may read (ADR-0151), and
	// Searcher searches them.
	Research ResearchReader
	Searcher ResearchSearcher

	// AwaitingRestart is what the company it is handed turns on that this node
	// serves only once restarted, by the org projection's key for it: `code`,
	// or nothing (`engine.Engine.AwaitingRestart`); nil names none. Asked of the
	// company the projection is being built from rather than read beside it, for
	// Company's reason: two reads can straddle a publish.
	AwaitingRestart func(*config.Company) []string

	// Delegated is the access log's verdicts, which `delegated_decisions`
	// reads (ADR-0125); nil serves no such question.
	Delegated DelegatedReads

	// Growth is the access log's growth records, which `growth_changes`
	// reads (ADR-0171); nil serves no such question.
	Growth GrowthReads

	// DelegatedCode is the company's code hosts as a rule's form offers them
	// (delegatedcode.go); nil serves none of its three questions.
	DelegatedCode DelegatedCode

	// ModuleLinks are the link hosts that the company's modules bring
	// (linkhosts.go); nil brings none.
	ModuleLinks func(ctx context.Context) []LinkHost

	// ModuleApps are the apps that the company's modules connect, by the word
	// each goes by (linkhosts.go); nil brings none.
	ModuleApps func(ctx context.Context) map[string]ModuleApp

	// Atlas is the atlas's reads on this node (atlas.go); nil serves no
	// atlas question.
	Atlas AtlasReads

	// Chart answers the lead relations the personal questions are scoped
	// by, through the SAME seam internal/authz asks every other surface's
	// through — see [Sources.recordHandle]. Nil is a surface with no
	// chart, which [authz.NoChart] reports as UNKNOWN rather than as
	// "leads nobody": a 503 a caller retries, never a 403 that sends them
	// to ask for authority they already hold.
	//
	// internal/api REQUIRES it: a node serving the API always has a chart
	// and the unknown answer never clears by waiting. The live socket's
	// `watch` decides by the same seam.
	Chart authz.Chart

	// Holders says whose record somebody else's LOGIN names — the identity
	// directory's half of [iam.OwnerOf], through which every personal
	// question resolves the `handle` it was asked about before it decides
	// or reads anything. See [Sources.recordHandle].
	//
	// internal/api REQUIRES it, for Chart's reason: a node serving the API
	// always runs the identity domain, and a nil here answers "this node
	// cannot say" to every question naming a login, for the life of the
	// process. Read literally instead — which is what these questions did
	// — a bound person's login named an empty record under the login,
	// while everything of theirs is kept under their seat.
	Holders iam.Holders

	// Acts names the operator catalogue's WRITE tools the authority table
	// can admit this principal to before any object is named
	// (internal/api/operator): `viewer`'s `acts`, so a screen enables
	// exactly the controls a press would be decided for.
	//
	// ASKED OF THE PRINCIPAL, never of the transport: what separates one
	// caller's buttons from another's is the table, not whether a seat is
	// bound. An ERROR is the table's UNKNOWN and `viewer` refuses rather
	// than answer an empty list a screen would draw as "you may do
	// nothing". Nil answers none: no operator catalogue, no act route.
	Acts func(ctx context.Context, p iam.Principal) ([]string, error)

	// Assistant answers whether the Dashboard Assistant is available to this
	// principal on this node, and the first reason not
	// (internal/api/assistantapi's Surface.Viewer), which `viewer` answers as
	// `assistant`, so the Ask pill decides without a second request. NIL IS A
	// NODE THAT SERVES NO ASSISTANT, answered as `disabled`.
	Assistant func(ctx context.Context, p iam.Principal) wire.ViewerAssistant

	// WithheldContacts reads the identity directory's withholding as the
	// party registry holds it now — whether a human seat's contact
	// identities are withheld because the person bound to it may not be
	// reached — so `colleague` builds its corpus as a seat's own lookup
	// does ([builtin.Corpus]). A FUNCTION returning the check, read per
	// call for [Sources.Company]'s reason: the registry is rebuilt by a
	// directory change and by a publish.
	//
	// internal/api REQUIRES it, for Chart's reason: nil reads the chart
	// alone, which offers a suspended person as somebody to hand work to.
	WithheldContacts func() func(handle string) bool

	// Env resolves a `${VAR}` a seat's CONTACT IDS carry (an account at a
	// connected app) through the serving node's own chain: its secret store, then
	// the environment it was handed (the engine's LookupSecret). `colleague`
	// reports those ids, and a seat's own lookup resolves them through the same
	// chain ([builtin.Corpus]). Nil reads the process environment.
	//
	// THE NODE'S CHAIN because the routing that mentions a person resolves
	// the same fields through it: an id sealed in the store, read from the
	// process environment, showed no id for a person deliveries still
	// reached. It resolves contact ids and nothing else: who a caller IS is the identity directory's answer.
	Env org.EnvLookup

	// CompanyWriters is Tier A's `api.auth.company_writers`: the ids of
	// the Tier A tokens that alone may change the company document while
	// it is managed (ADR-0030), or empty while it is not. `viewer` answers
	// from it whether this principal may change the document and who
	// manages it, through [config.APIAuth.MayWriteCompany] — the one
	// reading the config surface enforces it by — so a screen offers
	// exactly the edits that surface admits.
	CompanyWriters []string

	// ArtifactPages is whether Tier A names an artifact origin
	// (`api.artifacts.external_url`), so a framed kind's page can be opened on
	// this deployment at all: `viewer`'s `artifact_pages`. internal/api fills it
	// from the Bootstrap it is handed.
	ArtifactPages bool

	// Dictation is whether this node's recognizer can serve /ws/dictation
	// now, and why not: `viewer`'s `dictation`. Nil answers it switched off.
	Dictation func() speech.Availability

	// SignIn is this node's `api.auth`, whose limits the company's sign-in
	// policy is held within ([SignInPolicyOf]). Nil leaves `sign_in_policy`
	// unregistered; internal/api fills it from the Bootstrap it is handed.
	SignIn *config.APIAuth

	// Coord is the lease table: the fleet's one shared answer to "which
	// node holds what". Nil leaves the fleet question unregistered.
	Coord coord.Backend

	// NodeStatuses is the fleet's node status records: each node's MCP,
	// model and runner rows and what its machine is doing, counted against the
	// lease table's presence ([coord.LiveNodeStatuses]). Nil, or a nil Coord,
	// leaves the questions that draw those rows unregistered, and `fleet`
	// without the machines.
	NodeStatuses NodeStatusReader

	// SeatUses is what each seat's last boxes used, for the fleet's rows; nil says of
	// none.
	SeatUses SeatUseLister

	// Builtins is the engine's own tools as this node's revision offers its
	// seats them ([BuiltinOffer]): `mcp_servers_status`'s built-in groups, and
	// what each agent is withheld of them, which its `builtin_tools` counts.
	// Nil, or an offer with no rows (a node with no active revision), sends no
	// group and counts every agent none.
	//
	// THIS NODE'S, and that is the fleet's answer: every node applies the
	// same revision, so the tools a seat is offered do not depend on the
	// node holding it.
	Builtins func() BuiltinOffer

	// MCPListings is the fleet's listings of its MCP servers' tools and the
	// schemas they name, as this node's watched copy holds them: what one
	// server's detail is read from ([Sources.MCPServer]). Nil, or a nil
	// [Sources.Config], answers the detail unavailable.
	MCPListings MCPListingReader

	// MCPInstances reads one server's instances from the nodes holding
	// them, which only the engine can ask: what a server's detail says of
	// each instance's health. Nil answers the detail with no instances read.
	MCPInstances MCPInstanceReader

	// IssueReports reads the defects the engine found in itself and what a report
	// of one would say; nil on a build with no reporter, whose question is not
	// registered and whose Advisor says that source is unread.
	IssueReports IssueReportReader

	// Email is what the answering node knows of agents' email. Nil leaves `email_status`
	// unregistered.
	Email EmailReader

	// EmailBook is the book of the company's emails, as people read it (emails.go). Nil
	// leaves `email_messages` and `email_message` unregistered.
	EmailBook EmailBook

	// Insights is the fleet's record of the operating insights the company
	// shares (ADR-0119); nil leaves `diagnostics_insights` unregistered.
	Insights insights.RecordStore

	// OperatorLimits is the company's limits record, whose open notices
	// `operator_notices` answers; nil leaves it unregistered.
	OperatorLimits coord.OperatorLimitsRecords

	// Withheld refuses a use of a feature whatever runs the engine withholds
	// (ADR-0209): nil where the company has it, a
	// [*coord.FeatureWithheldError] where not, another error where this node
	// cannot say. Nil withholds none.
	Withheld func(coord.Feature) error

	// Advisor is the advisor log's reads (ADR-0164), nil on a node that
	// reaches no copy, which leaves the findings, the run and the notices
	// unregistered. AdvisorModel is what the Advisor's model runs on, and EngineDocs and
	// EngineSource the engine's documentation and source its look into a finding searches,
	// each nil where this build has none.
	Advisor      AdvisorLog
	AdvisorModel modelpass.Models
	EngineDocs   modelpass.Docs
	EngineSource modelpass.Source

	// Machines is the same log's reads of what each node's machine did, nil where
	// Advisor is, which leaves both questions of it unregistered.
	Machines MachineLog

	// MCPChecks reads each MCP server's latest test, which a server's
	// detail answers. Nil answers none.
	MCPChecks MCPCheckReader

	// MCPGrants reads each MCP server's OAuth grant and the addresses a
	// vendor is given for a sign-in. Nil answers every server signed in to
	// with OAuth as one nobody has signed in to, and no addresses.
	MCPGrants MCPGrantReader

	// OAuthClients reads the OAuth clients a person registered at their
	// vendors and this node's sign-in callback, which the redirect notice is
	// read off ([notice.FromRedirects]). Nil raises no such notice.
	OAuthClients OAuthClientReader

	// Plane is the control plane, for the config columns of the fleet view.
	Plane coord.Plane

	// Objects is the collector's last report on the object store this node
	// agreed with the fleet, read from the fleet's record, for the fleet
	// view's file-storage card. Nil leaves the card out of the answer rather
	// than reporting a fleet whose collector never ran.
	Objects ObjectsReader

	// FleetBroker is the fleet broker's membership — what every live node
	// advertises against what the metadata group counts. Nil leaves the
	// question unregistered.
	FleetBroker BrokerLister

	// FleetNodes is the nodes that take no work, for the fleet view. Nil
	// leaves `away` out of the answer.
	FleetNodes AwayLister

	// NodeRemovals is the nodes that somebody removed, and how far each is, for the fleet view. Nil leaves
	// `removals` out of the answer.
	NodeRemovals RemovalLister

	// NodeJoins is the servers that join the fleet, and how far each is, for the fleet view and the platform notices. Nil leaves `joins` out
	// of the answer.
	NodeJoins JoinLister

	// NodeLooks is what goes on inside each node. Nil leaves `node_log`, `node_programs` and `node_profile` unregistered.
	NodeLooks NodeLooks

	// FleetGrowth is what it takes for three nodes to keep the company's data. Nil leaves `fleet_growth` unregistered.
	FleetGrowth FleetGrowthLook

	// Meets is the fleet's meet record ([MeetRecords]). Nil leaves `meets`
	// and `meet` unregistered.
	Meets MeetRecords

	// Knowledge resolves the company's ONE knowledge backend, behind the
	// same seam a seat's own turn searches through, so an operator
	// asking "what would an agent find" gets the answer an agent would
	// get, rather than one from an index somebody has to keep fresh.
	//
	// A FUNCTION, not a value, for the reason [Sources.Company] is one: an
	// apply REPLACES the searcher (a credential rotation, a retired
	// integration block, a backend repaired after a failed boot), and a
	// value captured at assembly keeps searching with the revoked
	// credential, or answers "no backend" forever. Nil, and a nil answer
	// from it, both leave the question unregistered.
	Knowledge func() knowledge.Searcher

	// Budget is the DURABLE token counter — what the engine actually
	// enforces against, across every node and every restart. Nil answers
	// the budget surface with `durable: false` rather than zeros: "nobody
	// looked" and "nothing was spent" are different facts, and only one of
	// them is a measurement.
	//
	// A consumer-defined interface rather than the whole coord.Fleet: the
	// budget screen reads spend and nothing else, and a source that could
	// reach the activation pointer would eventually be given a reason to.
	Budget interface {
		Usage(ctx context.Context, windows coord.Windows) ([]coord.Usage, error)
	}

	// Sandbox is the durable record of detached executors, the fleet's
	// rather than this node's. Nil leaves the question unregistered.
	Sandbox PendingRuns

	// Access is each asking agent's pending access review (ADR-0111), which
	// `decisions` notes on its questions. Nil notes nothing.
	Access AccessReviews

	// Holds is the fleet's held conversations (ADR-0117), which the advisor's
	// notices name. Nil holds nothing.
	Holds interface {
		ListConversationHolds(ctx context.Context) ([]coord.ConversationHold, error)
	}

	// RunAnswers opens a run's recorded answer for who gave it, which only
	// the answer's seal says ([sandbox.AnswerSeal]). Nil, or a seal that
	// does not open here, leaves a row's `answered_by` empty.
	RunAnswers *sandbox.AnswerSeal

	// HeldCalls opens the arguments of a call a run holds for a person's
	// approval (ADR-0077): an executor row's `held_arguments` and the MCP
	// answer's `approvals`, as sent to who may answer the call while it
	// waits and redacted to every other reader. Nil, or a seal that does
	// not open here, answers them null.
	HeldCalls *sandbox.CallSeal

	// ExecutorTail is a running executor's live output, ANSWERED BY THE
	// NODE THAT HOSTS ITS BOX (internal/sandbox/livetail.go): the box is
	// reachable only through the node that launched it, and what it has said so
	// far is on no record anywhere until the run is collected. The app sets
	// it from its NodeRuntime, whichever root built it; nil leaves the
	// question unregistered.
	ExecutorTail ExecutorTails

	// ExecutorBrowser is what state a seat's browser is in, judged from the
	// run's record and ASKED OF THE SEAT'S HOLDER only where the record leaves
	// it to them (internal/browser/screen): the box's screen reaches only the
	// node holding the seat. The app sets it from its NodeRuntime, as it sets
	// ExecutorTail; nil, or a nil Sandbox, which names the run's seat and
	// launch, leaves the question unregistered.
	ExecutorBrowser ExecutorBrowsers

	// ExecutorSessions is the seats' executor sessions — a row per turn whose
	// executor captured its harness's session (ADR-0073) — read THROUGH THE
	// ESTATE ROUTER, so a node without `data` answers as a data node does.
	// Nil leaves `executor_sessions` and `executor_session` unregistered.
	ExecutorSessions ExecutorSessions

	// FollowUps is the seats' follow-ups (ADR-0212), read through the
	// estate router. Nil leaves `seat_followups` and `followups_for_me`
	// unregistered.
	FollowUps FollowUps

	// HarnessMemory is the files each seat's harness keeps between turns,
	// read through the estate router and opened out of their sealed objects
	// on this node (harnessmemory.go). Nil leaves `seat_harness_memory` and
	// `seat_harness_file` unregistered.
	HarnessMemory SeatHarnessMemory

	// HarnessWaiting is the harness memory taken from a seat's runs that waits
	// in the coordination store for a node to apply it. Nil, or one that does
	// not answer, leaves a seat's `waiting` null: not known.
	HarnessWaiting HarnessWaiting

	// HarnessFormats splits a harness file into entries by the format its
	// row names, as the executor log's writer does (executordomain.WriterDeps):
	// nil is the builtin set.
	HarnessFormats executorkeep.Formats

	// SessionObjects opens a session's sealed object in the fleet's one
	// object store, which every node reaches. Nil — a node with no object
	// store — leaves `executor_session` unregistered: the rows are still
	// listed, and no node here could read a transcript.
	SessionObjects SessionObjects

	// SessionRuns and RelaunchTargets are what a session's row is told
	// whether a launch continues it by (`continuable`) — a relaunch of its
	// turn, or its conversation's next turn — beside the row and its
	// conversation's head: the turns' run records in the fleet's coordination
	// store, and the member that launch would be launched on, as the node
	// holding the seat picks it — the sources the launch decides on (see
	// executorsessions.go). Nil leaves undecided, said as such, every row
	// either decides: a node that cannot read what a launch reads cannot say
	// what that launch would do.
	SessionRuns     SessionRuns
	RelaunchTargets RelaunchTargets

	// Config serves the config family, every one of which is admin's: the
	// document names every ${VAR} the company holds a credential under.
	Config *configapi.Service

	// Routed names the integrations whose deliveries can wake a seat, or
	// nil when this node cannot say: an engine mid-boot, or one with no
	// active revision, has not started its notification service yet. The
	// app populates it from its NodeRuntime; nil here is not an error and
	// not "none route", and the integrations answer keeps those three apart
	// rather than folding them into a boolean.
	Routed func(ctx context.Context) []string

	// Verifiable names the integrations whose resolved material could
	// accept a delivery, or nil when this process cannot say. Populated
	// from the same NodeRuntime as Routed, and kept apart from it for the
	// same reason: "would a delivery be verified" and "would a verified
	// delivery reach anyone" fail independently, and an operator staring at
	// a silent integration has to know which half broke.
	Verifiable func(ctx context.Context) []string

	// Reconciles is what the integration reconcile loop last found for
	// each surface, or nil when this process cannot say.
	//
	// The FLEET's record rather than this node's: the loop is a worker
	// duty, so on a split-role deployment the node answering this request
	// is never the one that wrote it.
	//
	// Nil is "cannot say" and an empty slice is "nothing has been
	// reconciled", as with Routed and Verifiable above; the integrations
	// answer keeps them apart so an unreadable coordination store is not
	// reported as every surface unchecked. Each state carries the findings
	// its record names, read in a pass of their own.
	Reconciles func(ctx context.Context) []integration.State

	// ReconcileStatuses is Reconciles without the findings: each surface's
	// status alone, which names its findings by digest, for a reader that
	// shows none (the Advisor duty's signature). Nil is "cannot say".
	ReconcileStatuses func(ctx context.Context) []integration.State

	// Work and Pages are Worklet and Doclet, read through this node's
	// estate router: a data node's copy of each state-log domain — this
	// node's while it serves, another data node's while it does not
	// (ADR-0025) — never a projection kept beside them. Nil — a surface
	// built without them — leaves their questions unregistered. The sources
	// `crewlet run` wires resolve their half per question (see native.go),
	// so a half not up yet answers [ErrUnavailable] and one the company
	// keeps on a vendor [ErrUnknown].
	//
	// READ side only: a board's edit goes through a seat's tools or the
	// operator surface (internal/api/operator), both attributed to somebody.
	Work  WorkReader
	Pages PageReader

	// Files is a project's files — the rows, never the bytes, which the
	// download route streams. SEPARATE from [Sources.Work] for the reason
	// [Sources.WorkSearch] is: a node can answer one and not the other,
	// and a screen needs to know which. Nil leaves `work_files`
	// unregistered.
	Files FileReader
	// Backlinks is which pages and tasks link to a page — a data node's
	// lexical index, which derives the links from the bodies it reads
	// ([search.Backlinks]), asked through the estate router of a data node
	// whose copies of both the knowledge base and the tracker serve, since
	// the links are named from both (ADR-0079). Nil leaves the `page`
	// answer without `linked_from`, which is absent rather than empty:
	// "nothing links here" is a claim only a data node holding the index,
	// and serving the copies it is named from, can make.
	Backlinks PageBacklinks

	// WorkSearch is the ranked item search, and it is SEPARATE from
	// [Sources.Work] because the two fail independently: the rows are the
	// replicated estate's and the lexical index is each data node's own,
	// so a data node still building one answers every board question and
	// cannot rank a word.
	// Nil leaves `work_search` unregistered, which is what a screen needs
	// in order to offer the board's filters instead of an empty ranking.
	WorkSearch WorkSearcher

	// Chat is the company's own conversation through the estate router,
	// the third native backend beside the tracker and the wiki and resolved
	// per question the same way: a company talking on a vendor's has each chat
	// question answered unknown. Nil leaves them unregistered.
	//
	// EVERY QUESTION IT SERVES IS ABOUT THE CALLER, as the seat the
	// request's principal acts as — see chat.go's file doc. There is no
	// handle parameter anywhere on this family and no arm that reads
	// somebody else's rooms.
	Chat ChatReader

	// ChatSearch is the ranked search over that conversation, through the
	// router: the data node that answers resolves the viewer's rooms beside
	// the index it reads. A seam of its own rather than a method of
	// [Sources.Chat] because it is a search FOR A VIEWER rather than a read
	// of rooms — see [ChatSearcher]. Nil leaves `chat_search`
	// unregistered.
	ChatSearch ChatSearcher

	// ChatDraft is a post's dry run through the router, and ChatMentions
	// the seats a message's words name, read by the post tool's own
	// reading: together they answer `chat_reach`, whom a draft would reach.
	// Nil ChatDraft leaves it unregistered.
	ChatDraft    ChatDrafter
	ChatMentions builtin.MentionResolver

	// ChatReads is where each person's eye has reached, which rooms they
	// muted and whether they are in do-not-disturb: the ONE piece of chat
	// state that is not on the log, kept in coordination. Nil is "this
	// process cannot say", which the rail reports rather than badging
	// every room with its whole history.
	ChatReads ChatReads

	// HomeBoards is where each person's Home board is kept, in coordination.
	// Nil leaves `home_board` unregistered: this node keeps none.
	HomeBoards HomeBoards

	// Instructions is where each person's own Ask Crewlet instructions are
	// kept, beside their Home board. Nil leaves `assistant_instructions`
	// unregistered.
	Instructions InstructionsStore

	// WebhookBase is where a THIRD-PARTY APP reaches this deployment
	// (`config.API.WebhookBase`: `api.public.external_url` where `api.public`
	// is set, `api.external_url` otherwise), or nil when it cannot say.
	//
	// THE VENDOR'S ADDRESS, NEVER THE PERSON'S: compared against the
	// endpoint a surface was REGISTERED at ([integration.StampEndpoint]).
	// Behind a public listener the person's `api.external_url` answers 404
	// for every webhook route, so comparing against it read every healthy
	// registration as moved. A seam: no import of the operator's config.
	//
	// Nil is "cannot say", as with Routed, Verifiable and Reconciles above:
	// it must not make a screen call a healthy registration stale.
	WebhookBase func() string
	// DashboardBase is where a PERSON's browser reaches this deployment,
	// `api.external_url`: the origin a link in chat must carry to be one of
	// this dashboard's own addresses, which is what lets a message's link
	// to a task, a page or an artifact be previewed as that record
	// (`chat_unfurls`). Nil, or empty, is "cannot say", and then no link is
	// taken for one of this dashboard's: a preview of the company's task
	// under somebody else's address would vouch for a link that does not
	// go there.
	DashboardBase func() string
	// CodeChanges reads a change on the company's code host for a chat link's
	// preview (`chat_unfurls`). Nil previews none: a change's link is then drawn
	// by the link rules alone.
	CodeChanges CodeChanges
	// Retention is this node's answer about the state log's own history:
	// how far each domain's log may be trimmed, what is stopping it, and
	// what this node costs to replace.
	//
	// A FUNCTION rather than a value, for the reason [Sources.Company] is
	// one: the answer is assembled per call from coordination and from
	// this node's own loops, and a document captured when the API was
	// assembled would name a fleet from before every node it describes
	// had reported. Nil leaves the question unregistered, which is honest
	// for a node running no state log: it has no applier and no floor to
	// say anything about.
	Retention func(ctx context.Context) any

	// Backups is the fleet's backup register — each node's newest announced
	// point and the operator's newest acknowledgement of each log, which is
	// what each log's backup term reads. With [Sources.Events] it answers
	// `backups`; nil leaves that unregistered.
	Backups interface {
		BackupPoints(ctx context.Context) ([]coord.BackupPoint, error)
	}

	// BackupFloor is whose word the trim takes for what is backed up
	// (`stream.tracker_retention.backup_floor`, Tier A, fixed for the life
	// of the process), so `backups` marks exactly the points the trim
	// counts. Empty reads as the default, `engine`.
	BackupFloor config.BackupFloor

	// LogGenerations is the generation each log is at, by stream, which chooses its
	// newest backup ([coord.NewestBackupOf]). A log not in it goes by time alone.
	LogGenerations func(ctx context.Context) map[string]uint32

	// GoneNodes is the data nodes that are not there ([engine.Engine.GoneNodes]). Nil leaves
	// the Advisor's source of them unread.
	GoneNodes func(ctx context.Context) ([]advisor.GoneNode, error)

	// NodeID names this node in the fleet answer, so a reader can tell
	// which row is the one they are talking to. The RESOLVED id
	// (config.ResolveNodeID), which is also the name the node's presence
	// lease carries, never the raw `node.id` field.
	NodeID string

	// Incarnation is this process's incarnation, the clock an instant it judges
	// against another process's stamp is named by (internal/sandbox's
	// rowclock.go). Empty reads every such instant as another clock's.
	Incarnation string

	// Now is the ONE clock every answer here reads, injectable so a caller
	// can pin it. Nil is the wall clock.
	//
	// EVERY ANSWER: `tokens` labels its window with the instant it was
	// asked, so a stray wall-clock read made one question answer
	// differently twice. clock_test.go's source walk holds it.
	//
	// The store is handed it where an answer labels what the store counts
	// ([store.EventLog.PhaseTokens]), or heading and rows are two windows.
	// What the store labels itself is not on it: a history read's pair and
	// `event_series`' axis are on the fleet's time ([eventfan.Fleet.AskedAt]),
	// `fleet`'s lease countdowns on the lease table's ([coord.TimeLeft]).
	Now func() time.Time

	// Models is the engine's half of the model questions (`llm_entries`):
	// what this node resolved for each entry. Nil leaves `llm_entries`
	// unregistered, with `llm_runners` beside it.
	Models ModelSource

	// Alarms is this node's latest alarm evaluation, nil before one has run
	// or on a node that runs no state log: the ONE evaluation the Models and
	// the MCP servers answers carry their kinds from, the same one the health
	// count, the gauge and the log lines were told. Nil answers no alarm.
	Alarms func() []statelog.Alarm

	// AlarmsEvaluated reports whether this node's alarm table has been
	// evaluated: false mid-boot and on a node running no state log. Nil says false.
	AlarmsEvaluated func() bool

	// AlarmMarks is the alarms that stand on this node, as its heartbeat gives them
	// ([statelog.Tracker.Marks]), false before an evaluation: what the fleet's
	// answers say of this node, never its own heartbeat ([Sources.alarmsOf]).
	// Nil reads the heartbeat, as a peer's.
	AlarmMarks func() ([]coord.AlarmMark, []coord.AlarmLapse, bool)

	// AlarmRuns is the company's alarms as this node's table judges them
	// ([statelog.Tracker.Runs]), nil before an evaluation: its word in what the
	// fleet says of them ([Sources.companyRuns]). Nil says it has judged none.
	AlarmRuns func() *coord.AlarmRuns

	// AgentAccess reads what each agent may do and where it runs, the
	// engine's; nil on a node with no engine.
	AgentAccess AgentAccess

	// Pauses lists every seat's pause, which the advisor reads for the seats
	// the engine paused on a failure (ADR-0117). Nil on a node with no pause store.
	Pauses SeatPauseLister

	// Secrets is the fleet's secret rows, metadata only, which an MCP
	// server's values are read against (`set`, `stored_at`, `stored_by`).
	// Nil answers every stored value unset.
	Secrets SecretRows

	// DeviceSignIns is the fleet's device sign-in records. Nil leaves
	// `llm_device_sign_in` unregistered and `device_sign_in` null.
	DeviceSignIns DeviceSignIns
	// ModelChecks is each model entry's latest check, as any node reads it.
	// Nil leaves `llm_check` unregistered.
	ModelChecks ModelChecks
	// FleetTime is the fleet's time, which a device sign-in's lapse, a
	// check's loss and a caller's step-up proof are judged on: another node
	// wrote each (the engine's FleetTime). internal/api fills it from its
	// required Options.FleetTime; a zero Clock panics on its first judge.
	FleetTime fleettime.Clock

	// Catalogue is the model catalogue a model step suggests from, beside the
	// harness's own names ([Sources.Models]). Nil of either leaves
	// `llm_models` unregistered.
	Catalogue ModelCatalogue

	// Artifacts is the artifacts' admission and reads, for the artifacts'
	// questions. Nil leaves them unregistered: a node built with no
	// artifacts estate to route to.
	Artifacts *ArtifactsSource
	// ArtifactData is the artifact datastore's admission and reads, for the
	// datastore's questions. Nil leaves them unregistered: a node built with
	// no datastore.
	ArtifactData *ArtifactDataSource

	// Code is Gitlet's rows, asked for on EVERY question — the code
	// reads come up with the native runtime, which a node that booted with
	// no company meets at an apply, after this surface was wired — and
	// answering, where this node serves none now, why, in this surface's
	// vocabulary ([CodeSource]). Every node that serves the API holds one:
	// internal/api fills it from the code surface its Options require, over
	// whatever was set here. Nil leaves the code questions unregistered.
	Code CodeSource
}

// withheld is [Sources.Withheld]'s refusal of a use of f, a record this node
// has not read answered unavailable.
func (s Sources) withheld(f coord.Feature) error {
	if s.Withheld == nil {
		return nil
	}
	err := s.Withheld(f)
	var refused *coord.FeatureWithheldError
	if err != nil && !errors.As(err, &refused) && !errors.Is(err, ErrUnavailable) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

// clock is [Sources.reading] in UTC, which every instant this package answers
// or compares is in.
func (s Sources) clock() time.Time { return s.reading().UTC() }

// reading reads the injected time, or the wall clock with its monotonic
// reading, which UTC would strip and the age of a lease's claim is judged on.
// It is the only read of the wall clock in this package — see [Sources.Now].
func (s Sources) reading() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// trackerNow is the instant a tracker read is asked at ([worklet.TrackerNow]):
// read once per answer, so every judgment in it is on one reading.
func (s Sources) trackerNow() time.Time { return worklet.TrackerNow(s.FleetTime) }

// zone is the company's ONE clock (ADR-0018) as the current epoch sets it, or
// UTC before one is running: what every day this surface cuts — a `due=`
// filter, a due band, an overdue mark, a person's day, a spend window —
// begins at.
//
// Read per call, like [Sources.Company] itself, because an apply can move it.
func (s Sources) zone() *time.Location {
	if s.Company == nil {
		return time.UTC
	}
	company, _ := s.Company()
	return company.Location()
}

// ErrUnavailable is a question this node understood and cannot answer HERE:
// its copy of the company's records is still catching up, the coordination
// store it reads could not be reached, or its state log refused the read — at
// the level asked, or at all while it holds a record it cannot decode, is
// evicted or its log is full.
//
// Distinct from an empty answer ("there is no work" drawn during an outage)
// and from [ErrUnknown], a source this node does not have at all. Whether
// waiting helps is said by [statelog.RetryAfter] on what it wraps: zero, so no
// Retry-After, for a refusal no wait changes. Answers do not return it
// themselves: the registry classifies at one boundary (see ClassifyFailure).
var ErrUnavailable = errors.New("queries: not available on this node")

// ErrNotFound is a question this surface understood, about a record it does
// not hold.
//
// Distinct from [ErrUnavailable] and from a plain failure, because a client
// acts on all three differently: a dead link to show the person, a retry in a
// moment, and a bug to report. Folding the first into the third is how a
// mistyped item key reads to an operator as the server being broken.
var ErrNotFound = errors.New("queries: no such record")

// Register wires every question these sources can answer.
//
// A question whose source is missing is NOT registered, so it comes back as
// unknown rather than as a failure — the honest answer for a node that does not
// have that surface at all.
func Register(r *Registry, s Sources) {
	// WHAT A PAGE'S LINES NAME, each decided by the question its object's
	// own page asks (references.go), so everybody's: it grants nothing.
	r.Register("references", Everybody(), s.references(r))
	if s.State != nil {
		r.Register("agent", Everybody(), s.agent)
		// ONE SEAT'S CALL IN FLIGHT, WHOLE: what a tab asks when an `agents`
		// push names a version of a heavy field newer than the copy it
		// holds — the push that carried it was dropped. From the projection
		// alone, so it costs what a push does; `agent` reads the seat's
		// history from every data node as well. Everybody's, as the `agents`
		// push is, and masked as that push is: only a reader the seat's
		// trail is open to — its lead, or an admin — receives the body.
		r.Register("live_call", Everybody(), s.liveCall)
		r.Register("tokens", Everybody(), s.tokens)
	}
	if s.Events != nil {
		// THE COMPANY-WIDE AUDIT TRAIL is admin's, every question of it:
		// a phase record carries its prompts and its response, and a
		// company-wide listing is every seat's at once — which no lead's
		// relation reaches, since a lead reads their own seats' trail.
		r.Register("events", Requires(iam.GrantAdmin), s.events)
		// THE SAME ROWS WITH A TIME AXIS, which the listing has no
		// dimension for: a page of rows says what happened and nothing
		// about when the company was busy. A second question rather than
		// a flag on the first, because the two answers have different
		// shapes and one route returning either would make every caller
		// branch on what came back — the same split `tokens` and
		// `token_series` already carry.
		r.Register("event_series", Requires(iam.GrantAdmin), s.eventSeries)
		r.Register("event", Requires(iam.GrantAdmin), s.event)
		r.Register("trace", Requires(iam.GrantAdmin), s.trace)
		// A turn is its own question, not a slice of the trace: one trace
		// can span several turns and one turn several traces. See the
		// answer, and migration 0015 which made it askable at all.
		r.Register("turn", Requires(iam.GrantAdmin), s.turn)
		// AND THE LIST OF THEM, which did not exist: a turn is the unit
		// of work this engine does and every other surface is a
		// projection of one. The dashboard faked it by paging the raw
		// feed sixty-one times and folding in the browser.
		//
		// DECIDED PER SEAT rather than admin's whole: one seat's turns
		// (`seat=`) are that seat's trail, which its lead reads
		// (`audit.seat.read`), and the company's are admin's.
		r.Register("turns", DecidedBy(authz.ActionSeatTrailRead), s.turns)
		// The company's phase records, with their payloads. `events` cannot
		// serve this: its listing never selects the payload, and a phase
		// record without one has no prompts, no response and no decision.
		// Decided as `turns` is.
		r.Register("phases", DecidedBy(authz.ActionSeatTrailRead), s.phases)
	}
	if s.Usage != nil {
		// AND THE TIME AXIS. `tokens` is a breakdown whose every row is a
		// sum over the whole window, so it cannot say WHEN — which is the
		// question a cost explorer is for. Gated on the usage domain rather
		// than on the projection: its buckets are company days, which only
		// the replicated rows hold, and an axis that changed source when a
		// reader widened the range is a seam across the one comparison the
		// screen exists to make.
		r.Register("token_series", Everybody(), s.tokenSeries)
		// EVERY SEAT'S TURNS over a window of company days, from the same
		// replicated rows: counts, the first-pass rate over reviewed turns,
		// merged duration quantiles and a day-by-day series. A screen
		// counting the rows of a list it loaded was counting the list.
		r.Register("seat_activity", Everybody(), s.seatActivity)
		// AND WHAT THOSE TURNS DID, by what woke them: how many changed
		// nothing and what they spent, from the turn ledger's same rows.
		r.Register("turn_outcomes", Everybody(), s.turnOutcomes)
		// WHO READ A PAGE, from every data node's days — see pagereads.go.
		// Gated on the USAGE domain rather than on Doclet's pages: a
		// read is recorded with its backend, so a company on another
		// wiki has readers too. Doclet's, as the pages are.
		r.Register("page_reads", Requires(iam.GrantDoclet), s.pageReads)
	}
	if s.Coord != nil {
		// THE DEPLOYMENT'S OWN SHAPE rather than the company's work: the
		// node ids, which node holds which seat, the lease epochs and how
		// far a config rollout has reached. So it is admin's, as every
		// other control of the deployment is — `retention` and `backups`
		// included — rather than everybody's overview.
		r.Register("fleet", Requires(iam.GrantAdmin), s.fleet)
	}
	if s.Coord != nil && s.NodeStatuses != nil {
		// WHAT EACH MCP SERVER DID ON EACH NODE, off the nodes' status
		// records counted against the same lease table: every node
		// re-publishes its starts on its record, so one listing of each
		// answers for the fleet. Everybody's, in two readings, as
		// `llm_entries` is: the configuration's reader reads every
		// server's launch command and the first line of each failure,
		// which `/config` shows the same reader, and
		// anybody else each server's condition with none of that. The
		// routes beside it (internal/api/mcpapi) are `tools.read`, which
		// admits exactly whom this posture does. See
		// [Sources.mcpServersStatus].
		r.Register("mcp_servers_status", Everybody(), s.mcpServersStatus)
		// WHAT EACH MODEL IS DOING, from the same records: everybody's,
		// in two readings (see [Sources.llmEntries]), and the runners'
		// readiness the admin's, as the configuration is.
		if s.Models != nil {
			r.Register("llm_entries", Everybody(), s.llmEntries)
			r.Register("llm_runners", Requires(iam.GrantAdmin), s.llmRunners)
		}
		// WHICH MEMBER OF EACH LLM FLEET TAKES WHOSE WORK, from the same
		// records: everybody's, in two readings that carry the same words.
		r.Register("llm_fleets", Everybody(), s.llmFleets)
		// WHAT THE NODES LOGGED AT ERROR, by name, from the same records: an
		// administrator's, whose the engine's own running is.
		r.Register("engine_errors", Requires(iam.GrantAdmin), s.engineErrors)
	}
	if s.IssueReports != nil {
		// THE COMPANY'S CHOICE, and an administrator's as the setting is.
		r.Register("issue_reports", Requires(iam.GrantAdmin), s.issueReports)
	}
	if s.Email != nil && s.Coord != nil && s.NodeStatuses != nil {
		// WHETHER THE COMPANY HAS EMAIL and what stands in the way, an administrator's
		// as the switch and the stop are: it names servers, their addresses and what
		// each lacks.
		r.Register("email_status", Requires(iam.GrantAdmin), withinEmailTime("the state of the company's email", s.emailStatus))
	}
	if s.EmailBook != nil {
		// WHAT AN AGENT GOT AND SENT BY EMAIL, its leads' and an administrator's to read as
		// its trail is, and no agent's and never Ask Crewlet's.
		r.Register("email_messages", DecidedBy(authz.ActionEmailRead), withinEmailTime("the company's emails", s.emailMessages))
		r.Register("email_message", DecidedBy(authz.ActionEmailRead), withinEmailTime("this email", s.emailMessage))
	}
	if s.OperatorLimits != nil {
		// WHAT WHATEVER RUNS THE ENGINE TELLS THE MEMBERS, everybody's,
		// unlike the advisor's notices, which only an administrator acts on.
		r.Register("operator_notices", Everybody(), s.operatorNotices)
	}
	if s.Insights != nil {
		// THE COMPANY'S CONSENT and what it shares, an administrator's as the setting is.
		r.Register("diagnostics_insights", Requires(iam.GrantAdmin), s.insightsReading)
	}
	if s.Events != nil {
		// WHAT CHANGED, which is what whoever reads why something broke asks
		// first: a node's settings are among it, so it is an administrator's.
		r.Register("changes", Requires(iam.GrantAdmin), s.changes)
	}
	if s.Backups != nil && s.Events != nil && s.Coord != nil && s.NodeStatuses != nil {
		// THE DEPLOYMENT'S, for retention's reason and more: every row
		// names a directory on a named host that holds the company's
		// sealed credentials. Gated on ALL of it, since an answer with the
		// register and no history would read as a fleet nothing ever backed
		// up, and one with no status records as a fleet whose nodes do not
		// back themselves up.
		r.Register("backups", Requires(iam.GrantAdmin), s.backups)
	}
	if s.FleetBroker != nil {
		// ADMIN'S, for the fleet question's reason: node ids, their roles
		// and which member the broker counts are the deployment's shape,
		// not the company's work — and the removal it is read beside is an
		// admin's gesture too.
		r.Register("fleet_broker", Requires(iam.GrantAdmin), s.fleetBroker)
	}
	// WHO IS ASKING. Registered unconditionally: a process with no company
	// still has a credential presented to it, and "this token resolves to
	// no seat" is the answer a screen needs in order to say what to bind.
	// Everybody's, since the answer is about the asker and nobody else.
	r.Register("viewer", Everybody(), s.viewer)
	// THE ASKER'S OWN HOME BOARD, everybody's for the viewer's reason, where
	// this node reaches the store that keeps it.
	if s.HomeBoards != nil {
		r.Register("home_board", Everybody(), s.homeBoard)
	}
	// AND THE ASKER'S ASK CREWLET INSTRUCTIONS, with the company's beside them.
	if s.Instructions != nil {
		r.Register("assistant_instructions", Everybody(), s.assistantInstructions)
	}
	if s.Catalogue != nil && s.Models != nil {
		r.Register("llm_models", Requires(iam.GrantAdmin), s.llmModels)
	}
	// ONE DEVICE SIGN-IN WHILE ITS RECORD LINGERS, the admin's, as starting
	// one is.
	if s.DeviceSignIns != nil {
		r.Register("llm_device_sign_in", Requires(iam.GrantAdmin), s.llmDeviceSignIn)
	}
	// ONE MODEL'S LATEST CHECK WHILE ITS RECORD ANSWERS, the admin's, as
	// asking for one is: its lines are the doctor's, a vendor's sentences
	// among them (decision D7).
	if s.ModelChecks != nil {
		r.Register("llm_check", Requires(iam.GrantAdmin), s.llmCheck)
	}
	if s.Usage != nil {
		// ONE SCHEDULE'S OWN HISTORY, gated on the USAGE DOMAIN rather
		// than on the company: the configured rows are a projection of
		// the org and this is a read of the replicated fires, so a node
		// with one and not the other is a real shape.
		r.Register("schedule_runs", Everybody(), s.scheduleRuns)
	}
	if s.Company != nil {
		// Gated on the COMPANY, not on the durable counter: the caps are
		// what the screen is about, and a counter that cannot be read
		// answers "these are the ceilings, and nobody can read the usage",
		// which is a real state an operator needs to see and is not the
		// same as the question being unavailable here.
		r.Register("budgets", Everybody(), s.budgets)
		// THE CAPS A TURN IS HELD TO, as the engine enforces them, beside
		// its defaults: read from the company document, and the
		// configuration's, so an administrator's like the `config`
		// question it is read beside. See [LimitRow].
		r.Register("limits", Requires(iam.GrantAdmin), s.companyLimits)
		// THE SETTINGS THAT ARE NOT NUMBERS, as the engine applies them,
		// beside their defaults: an administrator's for the same reason.
		// See [SettingRow].
		r.Register("settings", Requires(iam.GrantAdmin), s.companySettings)
		// Both are projections of the epoch: what the company DECLARES,
		// which is a different question from what it has done.
		r.Register("schedules", Everybody(), s.schedules)
		// ADMIN'S, alone among the projections, because of what it
		// projects. `/setup` is guarded in FULL — reads
		// included — for the reason its own package doc gives: "the list
		// of which credentials a company has NOT configured is a map of
		// what to attack." This answer is that same map, per surface:
		// which are configured, which hold a secret, which are
		// half-set-up, and the address each is registered against.
		r.Register("integrations", Requires(iam.GrantAdmin), s.integrations)
		// Gated on the COMPANY, not on the searcher, for the same reason
		// budgets is: "this company has no knowledge backend configured" is
		// a fact the company alone establishes, and it is a far more useful
		// answer than an unknown query. A nil searcher IS the answer here,
		// not the absence of one.
		//
		// EVERYBODY MAY ASK, and only the knowledge base's holder is
		// searched for: the answer says a caller without it was not
		// searched for, and refuses a caller with neither app — see
		// [Sources.knowledgeSearch].
		r.Register("knowledge", Everybody(), s.knowledgeSearch)
		// WHERE THE COMPANY'S APPS LIVE IN A BROWSER, the least of the
		// integrations a reader needs to draw a vendor's mark beside a link
		// and to link a bare reference: a kind and a base address per app.
		// Everybody's, unlike `integrations`, because it carries nothing
		// else; see [Sources.linkHosts].
		r.Register("link_hosts", Everybody(), s.linkHosts)
		// A NAME TO A SEAT, through the tiers an agent's own lookup uses —
		// the command palette's assign and ask pickers. A projection of
		// the chart, so it rides the company like the others here, and is
		// everybody's as the chart is — with the contact ids a vendor
		// knows the seat by kept to an admin (see [Sources.colleague]).
		r.Register("colleague", Everybody(), s.colleague)
	}
	if s.Sandbox != nil {
		// THE STATUS OF EVERY EXECUTOR is everybody's overview; what a
		// run was asked, what it asked and what it was answered are its
		// seat's trail, and its answer withholds them from a reader the
		// seat's trail is not open to.
		r.Register("executors", Everybody(), s.executorRows)
	}
	if s.ExecutorTail != nil {
		// ASKED ONLY WHILE SOMEBODY WATCHES: a trace polls it while a
		// running executor's span is open, and nothing else does. There
		// is no event and no row behind it — see [Sources.ExecutorTail].
		// DECIDED ON THE RUN'S SEAT, as that seat's trail: what a harness
		// prints is its transcript, as a phase record's prompt and
		// response are, so its lead reads it and an admin reads any.
		r.Register("executor_tail", DecidedBy(authz.ActionSeatTrailRead), s.executorTail)
	}
	if s.ExecutorBrowser != nil && s.Sandbox != nil {
		// A SEAT'S BROWSER'S STATE, asked while a run's box card is open or a
		// panel of its browser is seen: read from the run's record and, only
		// where it leaves the state to them, from the seat's holder, which
		// takes no lease and hands over no word of the page. DECIDED AS A
		// WATCH IS, on the run's seat: its leads and an admin, and never an
		// agent or the assistant.
		r.Register("executor_browser", DecidedBy(authz.ActionBrowserWatch), s.executorBrowser)
	}
	if s.ExecutorSessions != nil {
		// A SEAT'S EXECUTOR SESSIONS, the session each turn's harness kept
		// when its run ended — the whole record of what the run read, called
		// and wrote: the seat's TRAIL, decided per seat by the verb the run's
		// live output is — what a harness wrote is what it printed, so the
		// seat, its lead and an admin read it and nobody else (see
		// executorsessions.go).
		r.Register("executor_sessions", DecidedBy(authz.ActionSeatTrailRead), s.executorSessions)
		if s.SessionObjects != nil {
			r.Register("executor_session", DecidedBy(authz.ActionSeatTrailRead), s.executorSession)
			// ITS PLANS AND TASK LISTS, the harness's model's words read from the
			// same object: the trail too (see executorsessionplans.go).
			r.Register("executor_session_plans", DecidedBy(authz.ActionSeatTrailRead), s.executorSessionPlans)
		}
	}
	if s.FollowUps != nil {
		// A SEAT'S PENDING FOLLOW-UPS, each its model's words: the seat's
		// trail, read by the seat, its lead and an admin, as its sessions are.
		r.Register("seat_followups", DecidedBy(authz.ActionSeatTrailRead), s.seatFollowUps)
		// AND A PERSON'S OWN, every seat's working for them in one read.
		r.Register("followups_for_me", DecidedBy(authz.ActionFollowUpsForMe), s.followUpsForMe)
	}
	if s.Retention != nil {
		// THE DEPLOYMENT'S. The answer names every node in the fleet, its
		// position, its disk and its snapshot repository — a map of which
		// machine to take out to lose the company's history — and it is
		// read by a person or their cron.
		r.Register("retention", Requires(iam.GrantAdmin), s.retention)
	}
	if s.SignIn != nil {
		// HOW A PERSON SIGNS IN HERE, for the administrators who answer
		// for it: posture rather than a secret, but the company's own
		// machinery (ADR-0033). See [SignInPolicyAnswer].
		r.Register("sign_in_policy", Requires(iam.GrantAdmin), s.signInPolicy)
	}
	// The NATIVE backends, each gated on its own reader: a company can run
	// Worklet beside a connection's wiki, or Doclet beside a connection's
	// tracker, and registering the pair together would offer one screen a
	// question its half of the company cannot answer. Each is its app's —
	// the tracker's questions the tracker's, the pages' the knowledge
	// base's — with the overview's cross-app answers (`company_feed`,
	// `decisions`) everybody's and filtered per row.
	if s.Work != nil {
		r.Register("work_items", Requires(iam.GrantWorklet), s.workItems)
		// ONE ITEM, DECIDED ON THE ITEM: a tracker holder reads any, and
		// somebody an open ask on it names reads that one to answer it
		// (`get_work_item`'s asked arm) — which only the item says.
		r.Register("work_item", DecidedBy(authz.ActionWorkRead), s.workItem)
		// A TASK'S THREAD, PAGED — the one collection on a detail with
		// no bound of its own, so the detail returns its newest page and
		// this walks the rest. See [Sources.workComments].
		r.Register("work_comments", Requires(iam.GrantWorklet), s.workComments)
		// A TASK'S TURNS, PAGED, from the tracker's own rows — the
		// durable account its cost panel sums. See
		// [Sources.workItemTurns].
		r.Register("work_item_turns", Requires(iam.GrantWorklet), s.workItemTurns)
		// A SEPARATE QUESTION from `work_items`, for the reason
		// `containers` is separate from `pages`: a screen draws the tab
		// strip once and the rows in it on every filter change.
		r.Register("work_views", Requires(iam.GrantWorklet), s.workViews)
		// AND EVERY VIEW THE CALLER CAN SEE, across the containers: the
		// inventory and the sidebar's pins are about the caller's own
		// views, not one container's tabs. See [Sources.workSavedViews].
		r.Register("work_saved_views", Requires(iam.GrantWorklet), s.workSavedViews)
		// A SEPARATE QUESTION from `work_items` for the reason
		// `work_views` is: a home screen draws the project list once
		// and its rows' tasks on every navigation, and the counts here
		// are three MAINTAINED columns rather than an aggregate over
		// every task in the company.
		r.Register("work_projects", Requires(iam.GrantWorklet), s.workProjects)
		r.Register("work_project", Requires(iam.GrantWorklet), s.workProject)
		// AND WHO IS CARRYING HOW MUCH, across every project at once.
		// A caller that grouped it itself paid one round trip per
		// project and rewrote the arithmetic per surface.
		r.Register("work_workload", Requires(iam.GrantWorklet), s.workWorkload)
		// THE FEED IS ITS OWN QUESTION, because it is ordered by the
		// LOG rather than by anything a board sorts on: one durable
		// table at any age, with a cursor that is a position.
		r.Register("work_activity", Requires(iam.GrantWorklet), s.workActivity)
		// AND ONE PERSON'S DAY, plus the notices that reached them.
		//
		// SCOPED RATHER THAN ADMIN-ONLY — see [Sources.recordHandle].
		// A caller reads their own record, and naming anybody else's is
		// the owner-or-lead rule the tools that WRITE these records are
		// decided by: theirs, whoever leads them, or an admin — each with
		// the tracker. Registered admin-only, the landing screen becomes
		// the most-gated screen in the product and the human teammate —
		// one of the two readers this dashboard is for — is fictional.
		r.Register("work_my_work", Requires(iam.GrantWorklet), s.workMyWork)
		// THE READER HAS ALWAYS EXISTED and nothing asked it: eighteen
		// typed wake reasons, an addressed flag, a fallback flag and
		// this person's own read and snooze marks, swept on a 365-day
		// retention and reaching no screen.
		r.Register("work_inbox", Requires(iam.GrantWorklet), s.workInbox)
		// WHO ONE CHANGE WOKE. The applier has written the set
		// since the domain landed and its only trace on any surface
		// was `work_activity.notified`: a boolean saying that
		// somebody, somewhere, was told.
		r.Register("work_routing", Requires(iam.GrantWorklet), s.workRouting)
		r.Register("work_catalogue", Requires(iam.GrantWorklet), s.workCatalogue)
		r.Register("work_person", Requires(iam.GrantWorklet), s.workPerson)
		// THE LANDING SCREEN'S SERIES: the tracker's history replayed
		// backward from today's census. See home.go.
		r.Register("work_flow", Requires(iam.GrantWorklet), s.workFlow)
	}
	// THE LANDING SCREEN'S TWO MERGED ANSWERS, registered wherever ANY half
	// they merge is wired rather than behind the tracker alone: the feed
	// merges the tracker's completions, creates and hand-offs with the
	// pages' and the schedules' where this node keeps them, and what is
	// waiting on a person is their open asks beside the executors parked
	// on a question to them, scoped as `work_my_work` is. Each leaves out a
	// half that is not kept here ([keptHere]) and answers the rest, so a
	// company on Jira still sees its schedules' runs and the runs waiting on
	// a person. Both are the overview's and everybody's: each row is
	// filtered by the app it belongs to ([authz.Shows]), and a person's own
	// asks need no tracker to be listed, since answering them needs none
	// (section 5a of ADR-0033).
	if s.Work != nil || s.Pages != nil || s.Usage != nil {
		r.Register("company_feed", Everybody(), s.companyFeed)
	}
	if s.Research != nil {
		r.Register("research_page", Everybody(), s.researchPage)
	}
	if s.Searcher != nil {
		r.Register("research_search", Everybody(), s.researchSearch)
	}
	if s.Work != nil || s.Sandbox != nil {
		r.Register("decisions", Everybody(), s.decisions)
	}
	// ONE INBOX FROM EVERY NATIVE DOMAIN, registered wherever any half is
	// wired, own or lead WITH NO APP; each half is read under its own
	// permission ([Sources.composedInbox]).
	if s.Work != nil || s.Code != nil || s.Artifacts != nil {
		r.Register("inbox", DecidedBy(authz.ActionInbox), s.composedInbox)
	}
	// WHAT A PERSON DECIDED LATELY, the other half of `decisions` and
	// scoped as it is: the asks put to them and closed, by them or by
	// somebody else. The tracker's alone, since a parked run that was
	// answered is gone from the sandbox; and everybody's, since a person's
	// own asks need no tracker (section 5a of ADR-0033).
	if s.Work != nil {
		r.Register("answered_decisions", Everybody(), s.answeredDecisions)
	}
	if s.Pages != nil {
		r.Register("pages", Requires(iam.GrantDoclet), s.pageList)
		r.Register("page", Requires(iam.GrantDoclet), s.page)
		// A SEPARATE QUESTION from `pages`, not a facet of it: a browser
		// draws the container list once and the page list on every
		// navigation, and folding them together would ship every
		// container's record with every page listing.
		r.Register("containers", Requires(iam.GrantDoclet), s.containers)
		// WHAT HAPPENED TO THE PAGES, which `pages_history` has recorded
		// since the domain landed with two indexes naming readers nobody
		// wrote — and ONE REVISION'S BODY, which the detail's summaries
		// could say existed and never show.
		r.Register("page_activity", Requires(iam.GrantDoclet), s.pageActivity)
		r.Register("page_revision", Requires(iam.GrantDoclet), s.pageRevision)
	}
	if s.Chat != nil {
		// CHATLET, and then the SEAT: the registry asks for `chatlet`
		// as it asks every app's questions, and each answer decides its
		// own verb on the authority table before it reads a thing, so a
		// credential acting as itself is refused as the table refuses it
		// (`unseated`) — a room is read as a seat, and such a caller has
		// none to be shown it as. See chat.go.
		r.Register("chat_channels", Requires(iam.GrantChatlet), s.chatChannels)
		r.Register("chat_channel", Requires(iam.GrantChatlet), s.chatChannel)
		r.Register("chat_messages", Requires(iam.GrantChatlet), s.chatMessages)
		// A THREAD IS ITS OWN QUESTION, not a filter on the room: it is
		// opened beside the transcript and paged the other way, because a
		// conversation is read forwards.
		r.Register("chat_thread", Requires(iam.GrantChatlet), s.chatThread)
		// THE READER'S OWN VIEWS, each across the rooms they may read and
		// each read with their own record (chatreader.go): what waits for
		// them, the threads they follow, what they saved and sent, a
		// room's shared links, and one message read in place.
		r.Register("chat_activity", Requires(iam.GrantChatlet), s.chatActivity)
		r.Register("chat_threads", Requires(iam.GrantChatlet), s.chatThreads)
		r.Register("chat_saved", Requires(iam.GrantChatlet), s.chatSaved)
		r.Register("chat_sent", Requires(iam.GrantChatlet), s.chatSent)
		r.Register("chat_links", Requires(iam.GrantChatlet), s.chatLinks)
		r.Register("chat_message", Requires(iam.GrantChatlet), s.chatMessage)
		// A MESSAGE'S LINKS PREVIEWED, each asked of the question its
		// record's own screen asks, through this registry and so as the
		// caller (chatunfurls.go).
		r.Register("chat_unfurls", Requires(iam.GrantChatlet), s.chatUnfurls(r))
		// THE NAMES OF THE ROOMS A SEAT MAY READ, joined or not: how a
		// reader tells a room written in prose from a colour or an
		// issue's number spelled the same way.
		r.Register("chat_room_names", Requires(iam.GrantChatlet), s.chatRoomNames)
		r.Register("chat_rooms", Requires(iam.GrantChatlet), s.chatRooms)
		if s.ChatSearch != nil {
			r.Register("chat_search", Requires(iam.GrantChatlet), s.chatSearch)
		}
		// WHOM A DRAFT WOULD REACH, before it is sent: the post's own
		// decision run dry (chatreach.go).
		if s.ChatDraft != nil {
			r.Register("chat_reach", Requires(iam.GrantChatlet), s.chatReach)
		}
	}
	if s.HarnessMemory != nil {
		// WHAT A SEAT'S HARNESS KEEPS BETWEEN TURNS, so decided per seat by
		// the verb the rest of its trail is: the seat, its lead, or an admin.
		// Its listing names files and entries, never their text; one file's
		// text is its own question.
		r.Register("seat_harness_memory", DecidedBy(authz.ActionSeatTrailRead), s.seatHarnessMemory)
		r.Register("seat_harness_file", DecidedBy(authz.ActionSeatTrailRead), s.seatHarnessFile)
	}
	if s.Meets != nil {
		// WHAT SEATS SAID TO EACH OTHER, a trail as their turns are: a seat's
		// meets are its lead's to read, and every seat's an admin's.
		r.Register("meets", DecidedBy(authz.ActionSeatTrailRead), s.meets)
		if s.Events != nil {
			r.Register("meet", DecidedBy(authz.ActionSeatTrailRead), s.meetByID)
		}
	}
	if s.Files != nil {
		// A PROJECT'S FILES, a page at a time in path order. The bytes are
		// not an answer on this channel — a download streams from its own
		// route — so this is everything a file list draws and nothing a
		// reader opens. The tracker's, as every other work question.
		r.Register("work_files", Requires(iam.GrantWorklet), s.workFiles)
	}
	if s.WorkSearch != nil {
		// SEARCH IS A QUESTION, not a filter on the board, and it is
		// gated on its own index rather than on the tracker: the ranked
		// reader is what `search_work_items` gives a seat, and the operator
		// reading the same company had only `q=` — an escaped LIKE over
		// the excerpt, gated to a span of days. The tracker's, as the
		// board is.
		r.Register("work_search", Requires(iam.GrantWorklet), s.workSearch)
	}
	// WHAT THE ADVISOR FOUND, AND THE NOTICES IT RAISES, read off its own
	// log wherever this node reaches it: the administrator's, as the
	// document it advises on is.
	if s.Advisor != nil {
		r.Register("advisor_findings", Requires(iam.GrantAdmin), s.advisorFindings)
		r.Register("advisor_finding", Requires(iam.GrantAdmin), s.advisorFinding)
		if s.Events != nil {
			// THE STEPS BEHIND ONE, read off the event log, which holds what
			// a finding does not keep.
			r.Register("advisor_finding_steps", Requires(iam.GrantAdmin), s.advisorFindingSteps)
		}
		r.Register("advisor_run", Requires(iam.GrantAdmin), s.advisorRun)
		r.Register("advisor_notices", Requires(iam.GrantAdmin), s.advisorNotices)
		r.Register("advisor_reports", Requires(iam.GrantAdmin), s.advisorReports)
		r.Register("advisor_report", Requires(iam.GrantAdmin), s.advisorReport)
		r.Register("advisor_snapshot", Requires(iam.GrantAdmin), s.advisorSnapshot)
		r.Register("advisor_capacity", Requires(iam.GrantAdmin), s.advisorCapacity)
	}
	if s.Machines != nil {
		// WHAT EACH NODE'S MACHINE DID, the reader's of the fleet it is of.
		r.Register("machine_histories", Requires(iam.GrantAdmin), s.machineHistories)
		r.Register("machine_history", Requires(iam.GrantAdmin), s.machineHistory)
	}
	if s.NodeLooks != nil {
		// WHAT GOES ON INSIDE ONE NODE: admin's, as the errors of all of them are.
		r.Register("node_log", Requires(iam.GrantAdmin), s.nodeLog)
		r.Register("node_programs", Requires(iam.GrantAdmin), s.nodePrograms)
		r.Register("node_profile", Requires(iam.GrantAdmin), s.nodeProfile)
	}
	if s.FleetGrowth != nil {
		r.Register("fleet_growth", Requires(iam.GrantAdmin), s.fleetGrowth)
	}
	if s.Config != nil {
		// ADMIN'S, all four. Reading the config document exposes the
		// whole company — which integrations are wired, and every ${VAR}
		// reference by name.
		r.Register("config", Requires(iam.GrantAdmin), s.configDocument)
		r.Register("config_audit", Requires(iam.GrantAdmin), s.configAudit)
		r.Register("config_diff", Requires(iam.GrantAdmin), s.configDiff)
		r.Register("config_entities", Requires(iam.GrantAdmin), s.configEntities)
		// WHAT EACH AGENT MAY DO AND WHERE IT RUNS, as its next turn is told:
		// the go-live check's review. Admin's, as the advisor is.
		if s.AgentAccess != nil {
			r.Register("go_live_review", Requires(iam.GrantAdmin), s.goLiveReview)
		}
		// AND THE CHANGE AN AGENT'S ACCESS REQUEST WOULD MAKE, built from
		// the same document for the person deciding it (ADR-0118).
		r.Register("advisor_access", Requires(iam.GrantAdmin), s.advisorAccess)
	}
	if s.Delegated != nil {
		// WHAT DELEGATES DECIDED, for the people they answer to: decided
		// per caller against the rules' escalate_to (ADR-0125).
		r.Register("delegated_decisions", DecidedBy(authz.ActionDelegatedRead), s.delegatedDecisions)
	}
	if s.Growth != nil {
		// WHAT AGENTS ASKED FOR AT A MODULE'S APP, the
		// company-wide trail's question (ADR-0171).
		r.Register("growth_changes", DecidedBy(authz.ActionAuditRead), s.growthChanges)
	}
	if s.DelegatedCode != nil {
		// WHAT A RULE CAN NAME AT THE COMPANY'S CODE HOST, for the
		// administrator who writes the rule into the document.
		r.Register("delegated_repositories", Requires(iam.GrantAdmin), s.delegatedRepositories)
		r.Register("delegated_branches", Requires(iam.GrantAdmin), s.delegatedBranches)
		r.Register("delegated_checks", Requires(iam.GrantAdmin), s.delegatedChecks)
	}
	if s.Artifacts != nil {
		// THE ARTIFACTS, each decided per artifact by the artifacts' one
		// admission and shaped by the reader's role; the listing filtered
		// row by row rather than refused.
		registerArtifacts(r, *s.Artifacts, s.clock, s.withheld)
	}
	if s.ArtifactData != nil {
		// AN ARTIFACT'S DATA, decided per artifact by the datastore's one
		// admission and shaped by each collection's read rule.
		registerArtifactData(r, *s.ArtifactData, s.clock)
	}
	if s.Code != nil {
		// GITLET'S ROWS, each decided per repository by the grant
		// the serving node derives from its chart (code.go).
		registerCode(r, s)
	}
	if s.Atlas != nil {
		// THE ATLAS, read as its asker on the atlas app (atlas.go).
		registerAtlas(r, s)
		registerAtlasWork(r, s)
	}
}

// agent answers one seat's live state.
func (s Sources) agent(ctx context.Context, p Params) (any, error) {
	// BY HANDLE, the dashboard's one address for a seat — `query("agent",
	// {id})` from the seat page and /agents/{id} from the REST table — and
	// resolved to the seat's AGENT ID, which is what both halves of the
	// answer are keyed by: the projection holds a seat's live state under it,
	// and the event store promotes it on every phase row.
	//
	// It used to accept a ROLE NAME as well and answer by name, from a
	// projection keyed by name and a history matched on `agent_role`. A
	// name is prose two seats may share, so two "Engineer"s answered each
	// other's live call and read each other's transcript.
	handle := p.String("id")
	if handle == "" {
		return nil, fmt.Errorf("%w: agent needs the seat's handle as id", ErrBadParams)
	}
	seat, agentID := s.agentSeat(handle)
	if seat == nil {
		return nil, fmt.Errorf("%w: no agent seat answers to the handle %q", ErrNotFound, handle)
	}
	// LIVE STATE AND HISTORY are two sources: the projection holds the call
	// in flight, the event store the ones that finished. Answering only the
	// first left a seat page disagreeing with the spend chart beside it.
	//
	// A seat the projection has never seen is NOT an error: a seat
	// configured and never spawned is exactly that, and a 404 would make a
	// healthy new company look broken. Its history is answered the same way.
	//
	// `history=false` asks for the seat alone, its status without the
	// finished calls: their payloads are whole transcripts, too large for a
	// caller asking only what a seat is doing (the assistant's step).
	history, next, coverage := []store.EventRecord{}, "", (*eventfan.Coverage)(nil)
	if p.Bool("history", true) {
		history, next, coverage = s.phaseHistory(ctx, agentID, p)
	}
	// WHAT THIS READER MAY SEE OF THE SEAT: its status, everybody's; its
	// body — the live call's transcript and every finished call's payload
	// — the seat trail's readers' ([Sources.reach]). See livestate's
	// mask.go for the split.
	reach := s.reach(ctx, seat.Handle())
	words := s.emailWords()
	answer := map[string]any{
		"handle":   seat.Handle(),
		"agent_id": agentID,
		"role":     seat.Name,
		"live":     nil,
		// WHETHER THE BODY WAS WITHHELD, so a seat page draws "not shown
		// to you" over the transcript rather than a seat that said
		// nothing.
		"body_withheld": !reach.Body,
		// The rows are `store.EventRecord`s, PAYLOAD NESTED — the same
		// shape `event`, `trace` and `turn` answer with. They used to be
		// the payload flattened with an id and a timestamp merged in,
		// which meant one client had to carry two readers for one kind of
		// thing and a field added to the envelope reached three screens
		// and not the fourth.
		//
		// MASKED AS THE LIVE CALL IS: a finished call's payload is the
		// same transcript the live one was, so a reader without the
		// seat's body is shown each row's columns — when, which phase,
		// what it cost, its summary — and not its payload.
		// A turn that held emails is shown whoever may read those.
		"llm_history": maskHistory(words.rows(ctx, history), reach),
		// The cursor the caller pages with, or "" at the end of the
		// record. Its absence is why a seat's transcript was a hard fifty
		// rows with no way past them, while the events it was made of sat
		// in the store addressable by id.
		"next": next,
		// WHICH NODES THE HISTORY CAME FROM. A seat moves between nodes,
		// so its history is on every data node it ran on or that kept its
		// events in custody; null when it could not be read at all, which
		// is not the same as a seat that has never run.
		"coverage": coverage,
	}
	// ASSIGNED ONLY WHEN THERE IS ONE, because a nil *Overlay stored in an
	// any is not nil: every `live != nil` check above this layer would read
	// a seat that has never run as one that has. It marshals to null either
	// way, so the client never saw it and only a Go caller would — which is
	// exactly the kind of trap that survives until something depends on it.
	if overlay := s.State.AgentOverlay(agentID); overlay != nil {
		answer["live"] = overlay.For(reach)
		words.live(ctx, seat.Handle(), overlay.LiveCalls)
	}
	return words.noted(answer), nil
}

// reach is what the asking principal may see of the live state of the seat
// with handle: its body where the authority table's `audit.seat.read` admits them
// to the seat (an admin, or its lead), THE SAME decision the seat's turns, memory
// and sessions are read under; the work item it is on where they hold Worklet; the
// company's configuration (which entries served a run, a failure's own text) where
// they are an admin; its agent's emails, which the words of a turn that held any ask
// beside the body, where `email.read` admits them; and their own record, to which a
// run's question may be put, with whether an email's words in one are theirs to read.
//
// AN UNDECIDABLE DECISION IS NO BODY: a chart this node cannot read withholds
// the transcript and still shows the status, because what is withheld is the
// part a wrong answer would leak.
func (s Sources) reach(ctx context.Context, handle string) livestate.Reach {
	principal, how := iam.From(ctx)
	if how != iam.Resolved {
		// THE REGISTRY HAS ANSWERED ANY OTHER CALLER BEFORE THE ANSWER
		// RUNS; a reader nobody resolved is shown the status and nothing
		// else, never the zero principal read as somebody.
		return livestate.Reach{}
	}
	r := livestate.Reach{Tracker: principal.Can(iam.GrantWorklet),
		Record: iam.RecordOwner(principal)}
	r.Config = readsConfig(ctx)
	r.Emails = s.mayReadEmailOf(ctx, "agent", handle) == nil
	r.OwnEmails = authz.Decide(ctx, principal, authz.ActionEmailRead,
		authz.Object{Kind: authz.KindPerson, ID: r.Record, Owner: r.Record}, s.Chart, s.FleetTime).Allowed
	switch {
	case r.Config:
		r.Body = true
	case handle != "":
		r.Body = authz.Decide(ctx, principal, authz.ActionSeatTrailRead,
			authz.Object{Kind: authz.KindPerson, Owner: handle}, s.Chart,
			s.FleetTime).Allowed
	}
	return r
}

// maskHistory is a seat's finished calls as reader r receives them: each row's
// payload — the call's prompts and response — only with the seat's body, and
// the work item a row was charged to only with the tracker. A COPY wherever it
// changes anything, so the rows the store handed back are never edited.
//
// THE ITEM IS WITHHELD FROM THE PAYLOAD TOO, not only from the tags: a phase
// record states the item it was charged to as its own top-level `work_item`
// (types.AgentPhaseCompleted.WorkItem), so a lead reading their agent's body
// without Worklet would otherwise be handed exactly the field the live
// call's mask (livestate.MaskCall) and the turn listing withhold from them.
func maskHistory(rows []store.EventRecord, r livestate.Reach) []store.EventRecord {
	if r.Body && r.Tracker {
		return rows
	}
	out := make([]store.EventRecord, len(rows))
	for i, row := range rows {
		switch {
		case !r.Body:
			row.Payload = nil
		case !r.Tracker:
			row.Payload = withoutWorkItem(row.Payload)
		}
		if !r.Tracker && (row.Tags[historyWorkItemTag] != "" ||
			row.Tags[historyTaskTag] != "") {
			tags := maps.Clone(row.Tags)
			delete(tags, historyWorkItemTag)
			delete(tags, historyTaskTag)
			row.Tags = tags
		}
		out[i] = row
	}
	return out
}

// withoutWorkItem is a record's payload with its top-level `work_item`
// removed, as a FRESH encoding: the bytes the store handed back are shared by
// every reader of the page. A payload that names no item comes back as it is.
// One that is not a JSON object is withheld whole — a record this build cannot
// read is not one it can vouch carries no item, and a status read of it loses
// nothing a reader without the body or the tracker was owed.
func withoutWorkItem(payload json.RawMessage) json.RawMessage {
	if len(payload) == 0 {
		return payload
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil || fields == nil {
		return nil
	}
	if _, named := fields[historyWorkItemTag]; !named {
		return payload
	}
	delete(fields, historyWorkItemTag)
	out, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return out
}

// The tags a phase row names the work it was charged to by: the tracker's,
// and withheld with it.
const (
	historyWorkItemTag = "work_item"
	historyTaskTag     = "task_id"
)

// agentSeat resolves a handle to the AGENT seat answering to it in the
// company this node runs, and that seat's
// agent id. Nil for a handle no agent seat answers to, and on a node running
// no company.
func (s Sources) agentSeat(handle string) (*org.Role, string) {
	if handle == "" || s.Company == nil {
		return nil, ""
	}
	company, roster := s.Company()
	// THE COMPANY'S OWN ORG, the one this node built when it applied the
	// epoch, rather than one re-derived from the document per read: both
	// come from ONE read of the epoch, so they never describe two revisions.
	if company == nil || roster == nil {
		return nil, ""
	}
	seat := roster.AgentSeatByHandle(handle)
	if seat == nil {
		return nil, ""
	}
	id, ok := roster.AgentIDFor(seat)
	if !ok {
		return nil, ""
	}
	return seat, id.String()
}

// liveCall answers `live_call{agent_id}`: the seat's in-flight calls, one per
// turn, each with every field and its versions; `[]` while it has none.
//
// The repair for an `agents` push the socket dropped. A push leaves out a heavy
// field its tabs already hold at the version it names (internal/api/stream's
// pushAgents), so a tab that missed one asks for the calls whole here.
//
// BY AGENT ID, the key every `agents` push uses; a role name may be shared. The
// handle is a label, empty for an id the company no longer holds.
//
// MASKED AS THE `agents` PUSH IS ([livestate.MaskCalls]): each call whole to a
// reader the seat's trail is open to, its status alone to anybody else.
func (s Sources) liveCall(ctx context.Context, p Params) (any, error) {
	agentID := strings.TrimSpace(p.String("agent_id"))
	if agentID == "" {
		return nil, fmt.Errorf("%w: live_call needs the seat's agent_id", ErrBadParams)
	}
	handle := ""
	if id, err := uuid.Parse(agentID); err == nil {
		if organization := s.organization(); organization != nil {
			if seat := organization.AgentSeatByID(id); seat != nil {
				handle = seat.Handle()
			}
		}
	}
	// live_call_seq orders this answer against the `agents` pushes for the
	// same seat: the answer runs on its own goroutine and can be delivered
	// after a push generated later (a clear, a new call), so the tab drops
	// an answer whose sequence is behind what it has applied. Always carried,
	// an empty list included — see [livestate.Overlay.LiveCallSeq].
	answer := map[string]any{"agent_id": agentID, "handle": handle,
		"live_calls": []any{}, "live_call_seq": 0}
	words := s.emailWords()
	if overlay := s.State.AgentOverlay(agentID); overlay != nil {
		answer["live_call_seq"] = overlay.LiveCallSeq
		answer["live_calls"] = livestate.MaskCalls(overlay.LiveCalls, s.reach(ctx, handle))
		words.live(ctx, handle, overlay.LiveCalls)
	}
	return words.noted(answer), nil
}

// phaseHistory is the seat's finished calls, newest first, as the rows the
// dashboard renders beside the live one.
//
// BEST EFFORT. The live half is the answer's point and comes from memory;
// refusing the seat page because the event log was unreadable would turn a
// degraded history into no screen. An unreadable log and a seat that has not
// run both render as "no invocations".
//
// Each row is the event's PAYLOAD with the envelope's timestamp merged in; its
// field names are already the client's. The price rides along as stored (rule
// 19 in docs/reference/dashboard-design.md). BY AGENT ID, never the role name a
// unit template stamps onto every seat it makes.
func (s Sources) phaseHistory(ctx context.Context, agentID string, p Params) ([]store.EventRecord, string, *eventfan.Coverage) {
	if s.Events == nil {
		return []store.EventRecord{}, "", nil
	}
	var before *store.Cursor
	if id := p.String("before_id"); id != "" {
		at, err := time.Parse(time.RFC3339Nano, p.String("before_time"))
		if err == nil {
			before = &store.Cursor{Time: at, ID: id}
		}
		// A malformed cursor falls back to the newest page rather than
		// failing: this is best effort, and refusing the whole seat page
		// over a bad query parameter would turn a paging bug into no
		// screen at all.
	}
	listing, coverage, err := s.Events.SeatPhases(ctx, agentID, before)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "agent_history_unavailable", "agent_id", agentID, "error", err)
		return []store.EventRecord{}, "", nil
	}
	records := listing.Rows
	if len(records) == 0 {
		// EMPTINESS, not nil-ness, and the two are not interchangeable here:
		// a store answers a nil slice for a seat it cannot name, an
		// allocated empty one for a seat with no phases yet, and the index
		// below is out of range on BOTH. Testing for nil alone left a seat
		// whose history read came back empty indexing a slice of length zero.
		return []store.EventRecord{}, "", &coverage
	}
	// The cursor is the LAST row's key, echoed rather than left for a client
	// to assemble: (time, id) is the table's key, and a client rebuilding it
	// from a rendered timestamp would lose the sub-second precision the
	// tiebreak depends on. Offered only when the fleet holds MORE — a node
	// whose read found a row past its page, or a page the merge cut at the
	// newest point such a node stopped at — since a cursor past the end would
	// page for ever, and one on a page that merely filled pages onto nothing.
	next := ""
	if listing.More {
		last := records[len(records)-1]
		next = last.Time.UTC().Format(time.RFC3339Nano) + "|" + last.ID
	}
	return records, next, &coverage
}

// events answers a page of the log.
//
// The filters are the store's own, passed through rather than re-implemented:
// a listing this surface filtered itself would page differently from one the
// store filtered, and the difference shows up as rows that vanish when a reader
// scrolls.
func (s Sources) events(ctx context.Context, p Params) (any, error) {
	words := s.emailWords()
	q, err := s.eventFilters(ctx, p, words)
	if err != nil {
		return nil, err
	}
	// THE RELATED FILTER IS KEYED ON AGENT IDS, and `agent` is the seat's
	// HANDLE, resolved through the org this node holds, exactly as the
	// event log resolved the handles each event
	// named when it was written (see store.DB.SetEventSeats). A handle no
	// agent seat answers to is refused rather than compared: there is no
	// id it could match, and an empty page reads as an agent that has done
	// nothing.
	if q.RelatedAgent != "" {
		id, ok := s.agentSeatID(q.RelatedAgent)
		if !ok {
			return nil, fmt.Errorf("%w: agent %q names no agent seat in this "+
				"company. The related filter is about an agent; a person's "+
				"events are the ones they acted in, under `actor`",
				ErrBadParams, q.RelatedAgent)
		}
		q.RelatedAgent = id
	}
	q.Limit = Clamp(p.Int("limit", 0), DefaultEventPage, MaxEventPage)
	if before := p.String("before_id"); before != "" {
		//nolint:govet // shadow: scoped to this block; see .golangci.yml
		at, err := cursorTime(p)
		if err != nil {
			return nil, err
		}
		q.Before = &store.Cursor{Time: at, ID: before}
	}

	listing, coverage, err := s.Events.List(ctx, q)
	if err != nil {
		return nil, err
	}
	rows := words.rows(ctx, listing.Rows)
	return words.noted(map[string]any{
		"events": rows,
		// The cursor the caller pages with next, echoed rather than left
		// for a client to assemble: (time, id) is the table's key and a
		// client that built it from the last row's fields would be
		// reimplementing the one thing that must not drift.
		"next": cursorOf(rows),
		// A page shorter than the limit does NOT mean history is
		// exhausted when a related-agent filter is set: that filter
		// folds each page's trace siblings into it, so only a zero-row
		// page ends the walk. Saying so beats a client inferring it
		// wrongly.
		"exhausted": len(rows) == 0,
		// WHICH NODES THE PAGE WAS MERGED FROM. A node that did not answer
		// is named here, because its rows are simply absent from the page
		// and nothing else on it could say so.
		"coverage": coverage,
	}), nil
}

// eventSeries answers the log's own time axis.
//
// THE FILTERS ARE THE LISTING'S, read through the same function, because the
// two are halves of one screen: a bar counting rows the list below it would not
// show is worse than no bar at all. The store compiles both from one predicate;
// this makes sure both are handed the same one.
func (s Sources) eventSeries(ctx context.Context, p Params) (any, error) {
	filters, err := s.eventFilters(ctx, p, s.emailWords())
	if err != nil {
		return nil, err
	}
	bucket := store.EventBucket(p.String("bucket"))
	if !bucket.Valid() {
		return nil, fmt.Errorf("%w: the bucket parameter is one of %s, and %q isn't",
			ErrBadParams, words.Or(store.EventBuckets), bucket)
	}
	got, coverage, err := s.Events.Histogram(ctx, store.HistogramQuery{ListQuery: filters, Bucket: bucket})
	switch {
	// A REQUEST THIS SURFACE UNDERSTOOD AND REFUSED, so it answers 400
	// rather than 500 with "something went wrong", each naming the
	// parameter the caller has to change — in words of this surface's,
	// because the store's open with its package's name and say the window
	// as Go prints a duration ("hour over 2160h0m0s is 2160 buckets").
	case errors.Is(err, store.ErrHistogramBucket):
		return nil, fmt.Errorf("%w: the bucket parameter is one of %s, and %q isn't",
			ErrBadParams, words.Or(store.EventBuckets), bucket)
	case errors.Is(err, store.ErrHistogramSpan):
		return nil, fmt.Errorf("%w: that window holds more %s bars than a "+
			"chart shows, which is %d at most. Pick a coarser bucket or a "+
			"shorter window", ErrBadParams, bucket, store.MaxHistogramBuckets)
	case errors.Is(err, store.ErrHistogramRelated):
		return nil, fmt.Errorf("%w: a chart can't be narrowed to a related "+
			"agent, since its bars would disagree with the events they "+
			"count. Leave related_agent out of it", ErrBadParams)
	case err != nil:
		return nil, err
	}
	return SeriesAnswer{EventHistogram: got, Coverage: coverage}, nil
}

// eventFilters reads the filters both the listing and its axis take.
//
// ONE READER, for the reason the store has one predicate: a filter added to the
// list and forgotten here would draw an axis over a wider set than the rows
// beneath it, silently.
func (s Sources) eventFilters(ctx context.Context, p Params, words *emailWords) (store.ListQuery, error) {
	q := store.ListQuery{
		Type:     p.String("type"),
		Source:   p.String("source"),
		Category: p.String("category"),
		// ONE TRACE, and the same trace the `trace` question answers — but
		// as a FILTER, so it pages and takes a window and every other
		// filter beside it, where `trace` is the whole trace oldest first.
		TraceID: p.String("trace_id"),
		// ONE MEET, by the id its events carry. The meet's own page links
		// here, and before this the link could only land on the unfiltered log.
		MeetID:       strings.TrimSpace(p.String("meet_id")),
		Actor:        p.String("actor"),
		RelatedAgent: p.String("agent"),
		// TURN_ID WAS DECLARED, DOCUMENTED AGAINST MIGRATION 0015, AND
		// DEAD: the column exists, the reader filters on it, and no
		// surface ever passed one — so "every event of this turn" was
		// answerable by the store and unaskable from anywhere.
		TurnID: p.String("turn_id"),
		// AND THE UNIT OF WORK BEHIND IT, so "every event of every attempt
		// at this trigger" is askable. Declaring the column and shipping
		// its index without a caller is the mistake the paragraph above
		// records, one migration later. See ADR-0017.
		WorkKey: p.String("work_key"),
	}
	// WHO WROTE TO AN AGENT is an email's to say, so nobody finds it out by
	// narrowing the log to an address who is not shown it on the rows.
	q.HideEmailActors = q.Actor != "" && words.may(ctx, "") != nil
	item, err := workItemParam(p)
	if err != nil {
		return store.ListQuery{}, err
	}
	q.WorkItem = item
	// WHETHER A COMPLETION PARKED ITS TURN, three-valued as the turn list's
	// `failed` is and for its reason: absent is every row. It is what a turns
	// axis counts over — `type=agent_turn_completed&suspended=false` is the
	// turns that ENDED, one each, where the type alone counts a turn that
	// parked on its executor and resumed twice.
	if raw := strings.TrimSpace(p.String("suspended")); raw != "" {
		switch raw {
		case "true", "false":
			flag := raw == "true"
			q.Suspended = &flag
		default:
			return store.ListQuery{}, badParams("suspended", raw, []string{"true", "false"})
		}
	}
	// WHETHER THE EVENT REPORTS A FAILURE, three-valued for the same reason:
	// absent is every row. The event log's "Failures only" — a filter the
	// engine applies, so its axis and every page it fetches are the one set,
	// where narrowing the rows a tab held drew a window's worth of bars over
	// the failures among the newest hundred.
	if raw := strings.TrimSpace(p.String("failed")); raw != "" {
		switch raw {
		case "true", "false":
			flag := raw == "true"
			q.Failed = &flag
		default:
			return store.ListQuery{}, badParams("failed", raw, []string{"true", "false"})
		}
	}
	// THE ROWS THE ACTIVITY FEED CARRIES, which every view merged with the
	// live ring asks for: the ring holds no accounting row
	// ([events.KeptOutOfFeed]), so an older page that did — or an axis
	// counting them — would show a reader scrolling past the ring a log the
	// ring never was. Absent is every stored row: the event log's own reads
	// of a turn, a trace or a type want the accounting rows too.
	if raw := strings.TrimSpace(p.String("feed_only")); raw != "" {
		switch raw {
		case "true", "false":
			q.FeedOnly = raw == "true"
		default:
			return store.ListQuery{}, badParams("feed_only", raw, []string{"true", "false"})
		}
	}
	// THE EVENTS ONE SEAT PUBLISHED, named by its handle — see seatParam.
	agentID, err := s.seatParam(p)
	if err != nil {
		return store.ListQuery{}, err
	}
	q.AgentID = agentID
	// THE WINDOW, which is what a reader scrubbing a time range means and
	// is NOT the cursor: a cursor is where a page resumes and moves with
	// every page, while these are what was asked for and do not.
	since, err := instantParam(p, "since")
	if err != nil {
		return store.ListQuery{}, err
	}
	until, err := instantParam(p, "until")
	if err != nil {
		return store.ListQuery{}, err
	}
	q.Since, q.Until = since, until
	if !since.IsZero() && !until.IsZero() && !until.After(since) {
		return store.ListQuery{}, fmt.Errorf("%w: until (%s) is not after since (%s). The "+
			"window is half-open, so an empty one names no rows at all",
			ErrBadParams, until.Format(time.RFC3339), since.Format(time.RFC3339))
	}
	return q, nil
}

// workItemParam reads `work_item=`, a work item's identity across trackers:
// `<backend>:<id>`, the value [types.WorkItem.Ref] writes and schema/0033's
// column holds. Empty when absent.
//
// REFUSED RATHER THAN MATCHED when it is not that shape, because a malformed
// ref matches nothing and an empty answer to it reads as "nothing happened on
// this item" — the one conclusion a caller who pasted a key ("ENG-412") or a
// bare id instead must not draw. The backend is NOT tested against this build's
// set: a newer peer's tracker is stored under its own name, and a filter
// refusing it would hide rows this node holds.
func workItemParam(p Params) (string, error) {
	raw := strings.TrimSpace(p.String("work_item"))
	if raw == "" {
		return "", nil
	}
	backend, id, ok := strings.Cut(raw, ":")
	if !ok || backend == "" || id == "" {
		return "", fmt.Errorf("%w: work_item=%q is not a work item's identity. "+
			"Send `<backend>:<id>` (for example `native:<task id>`, or a connected tracker's name and its item's id), "+
			"never its key", ErrBadParams, raw)
	}
	return raw, nil
}

// seatParam reads `seat=<handle>` and answers the agent id of the seat it
// names, or "" when absent. See [Sources.seatAgentID].
func (s Sources) seatParam(p Params) (string, error) {
	handle := strings.TrimSpace(p.String("seat"))
	if handle == "" {
		return "", nil
	}
	return s.seatAgentID(handle)
}

// seatAgentID resolves a seat a caller named by HANDLE to the agent id every
// node derives for it — the key the event log's `agent_id` column, a usage
// row and a phase record are filed under.
//
// Resolved server-side through the org this node holds (ADR-0013): a role name
// is shared by every seat a unit template stamps out, and a raw agent id is a
// derivation every client would repeat. A handle the org no longer holds still
// names the history its seat left, so it is derived as while the seat ran.
//
// Refused when it is not a handle or names a PERSON's seat, since either would
// match nothing and an empty answer reads as a seat that never did anything;
// UNAVAILABLE before a company is applied, since the id derives from its name.
func (s Sources) seatAgentID(handle string) (string, error) {
	if !org.ValidHandle(handle) {
		return "", fmt.Errorf("%w: seat=%q is not a handle. A seat is named by "+
			"its handle (lowercase, as on its page), never its role name", ErrBadParams, handle)
	}
	organization := s.organization()
	if organization == nil {
		return "", fmt.Errorf("%w: seat=%q cannot be resolved until a company "+
			"configuration is applied on this node, since a seat's id is derived from "+
			"the company's name", ErrUnavailable, handle)
	}
	if role := organization.Role(handle); role != nil {
		id, ok := organization.AgentIDFor(role)
		if !ok {
			return "", fmt.Errorf("%w: seat=%q is %s, a human seat. The engine "+
				"runs no turns for a person, so no seat's history is filed under "+
				"it; a person's events are the ones they acted in, under `actor`, "+
				"and what was spent for them is a row of its own in the "+
				"company's spend", ErrBadParams, handle, role.Name)
		}
		return id.String(), nil
	}
	id, ok := org.DeriveAgentID(organization.Name, handle)
	if !ok {
		return "", fmt.Errorf("%w: seat=%q cannot be resolved until the company "+
			"this node runs has a name, since a seat's id is derived from it",
			ErrUnavailable, handle)
	}
	return id.String(), nil
}

// instantParam reads an RFC 3339 instant, or the zero time when absent.
//
// THE ZERO IS MEANINGFUL and is what makes each side of a window optional: an
// instant nobody named is unbounded rather than midnight in 1970. A value that
// is present and unparseable is refused naming the parameter, because a
// silently-dropped bound is a read that answers a different question than the
// one asked.
func instantParam(p Params, name string) (time.Time, error) {
	raw := strings.TrimSpace(p.String(name))
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		// NEVER THE PARSE ERROR, which says the value against Go's layout
		// ("cannot parse \"x\" as \"2006\""): what the caller sent and
		// what it should be are the whole of it.
		return time.Time{}, fmt.Errorf("%w: %s must be an RFC 3339 instant "+
			"(2026-04-16T09:00:00Z), and %q isn't", ErrBadParams, name, raw)
	}
	return at.UTC(), nil
}

// cursorTime is the before_time a before_id pages from, refused as
// [instantParam] refuses one, and required: a cursor is the pair.
func cursorTime(p Params) (time.Time, error) {
	at, err := instantParam(p, "before_time")
	switch {
	case err != nil:
		return time.Time{}, err
	case at.IsZero():
		return time.Time{}, fmt.Errorf("%w: before_id needs a before_time, an "+
			"RFC 3339 instant (2026-04-16T09:00:00Z)", ErrBadParams)
	}
	return at, nil
}

// cursorOf is the position a caller resumes from, or nil at the end.
func cursorOf(rows []store.EventRecord) any {
	if len(rows) == 0 {
		return nil
	}
	last := rows[len(rows)-1]
	return map[string]any{
		"before_time": last.Time.UTC().Format(time.RFC3339Nano),
		"before_id":   last.ID,
	}
}

// event answers one row, payload included.
func (s Sources) event(ctx context.Context, p Params) (any, error) {
	id := p.String("id")
	if id == "" {
		return nil, fmt.Errorf("%w: event needs an id", ErrBadParams)
	}
	rec, coverage, err := s.Events.ByID(ctx, id)
	if err != nil {
		// A DEAD LINK IS NOT A BROKEN NODE. `store.ErrNotFound` is not
		// [ErrNotFound], so passing it through untranslated classified an id
		// that simply is not in the log as `query_failed` — which tells a
		// reader the server is faulty and tells an operator to go looking for
		// a fault there is none of. Every event id on the dashboard is a link
		// somebody can follow after the 30-day window has closed over it, so
		// this is the ordinary case rather than the exotic one.
		//
		// The store's own sentence rides along, because across a fleet it
		// is the one that names any node that could not be asked.
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return nil, err
	}
	words := s.emailWords()
	rec = words.row(ctx, rec)
	return EventAnswer{EventRecord: rec, Coverage: coverage, EmailsWithheld: words.note()}, nil
}

// trace answers every row sharing one trace.
func (s Sources) trace(ctx context.Context, p Params) (any, error) {
	id := p.String("trace_id")
	if id == "" {
		return nil, fmt.Errorf("%w: trace needs a trace_id", ErrBadParams)
	}
	trace, coverage, err := s.Events.Trace(ctx, id)
	if err != nil {
		return nil, err
	}
	// SAYS WHEN IT CUT. A trace stops at store.MaxTraceEvents — and one
	// shown short with no note reads as a complete causal chain that simply
	// ends, which is the one thing a reader must not conclude from it.
	//
	// ASKED, NOT INFERRED: each node counts what it holds when its read
	// filled (see internal/eventfan), because a trace of exactly the cap
	// holds every row it has and `len(rows) == cap` would badge a complete
	// trace as cut.
	words := s.emailWords()
	return words.noted(map[string]any{
		"trace_id":  id,
		"events":    words.rows(ctx, trace.Rows),
		"truncated": trace.Total > len(trace.Rows),
		"coverage":  coverage,
	}), nil
}

// retention answers what the state log's history costs and what is stopping it
// from shrinking.
//
// A PASS-THROUGH, deliberately: the document is assembled by the node that
// runs the appliers, because half its fields are facts only that node can
// state. Re-shaping it here would be a second definition of the answer, and
// `crewlet retention status` reads exactly these bytes.
func (s Sources) retention(ctx context.Context, _ Params) (any, error) {
	return s.Retention(ctx), nil
}
