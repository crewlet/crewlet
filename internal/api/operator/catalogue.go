// Package operator serves Worklet, Doclet and Chatlet — and, where it hosts
// code, its repositories' read tools, and the deployment's health tools — to
// the people who run it: ONE catalogue of tools, built for every call from
// what this node serves at that moment, and every transport that reaches it
// drawing from that one value through one dispatch.
//
// # Why this exists
//
// The premise of running Crewlet is that an AI manages your company. The
// person doing that management is very often working through an AI of their
// own — a coding agent, an assistant, whatever they already have open — and
// that assistant needs to be able to ask what is on the board, file the thing
// they just decided, and read what the company has written down. Without this
// they are reduced to describing the dashboard to it.
//
// # One catalogue, one dispatch, every transport
//
// The catalogue (catalogue.go) is the tool set, resolved against this
// company's backends by [builtin.OperatorTools]. THREE transports adapt a
// request into a call through [Server.Dispatch] and nothing else: MCP at
// [MCPPath] for an assistant (mcp.go), the act route at [ActPattern] for a
// person at the dashboard (act.go), and the human write surface's tool-backed
// routes (internal/api/workapi) for a script or the CLI. None of them decides
// which tools exist, what a schema says, which hints a tool carries, how a
// refusal is worded, what status it is answered with ([Fail], refusal.go) or
// what is recorded about the call (audit.go). A transport that built its own
// catalogue would be a second call to the same constructor with a second
// chance to pass it different deps — and the difference would surface as a
// verb that works from one surface and is missing from the other, which
// nobody tests for because each surface looks complete from inside.
//
// # Built for every call, never captured
//
// The catalogue is the native halves' — a node's tracker, knowledge base and
// chat come up with its FIRST COMPANY, which a node that booted with none
// meets at an apply, long after its API started serving — and the knowledge
// search beside them is whatever backend the company runs NOW, which an apply
// can add. So [Options.Halves] is read at the start of every call, and a node
// that has not met its company answers `503 no_active_revision` (a company that
// keeps the halves on a vendor has no route at all). A catalogue
// built once, when the API was wired, served the halves the node had at that
// moment for the life of the process: none, on the node a company was
// bootstrapped on.
//
// # Never empty once the company is up
//
// The seat controls — answering a parked run, pausing and resuming a seat,
// steering a running turn or a meet — read and write the fleet's own records,
// which every node reaches whatever backends its company runs. So [New]
// requires them ([Options.Runs], [Options.Pauses], [Options.Steer],
// [Options.Meets]), and a company that keeps none of the native halves is still
// served those five: there is no empty catalogue for a transport to answer.
//
// A [Server] is built ONCE per node and never changed; what changes is the
// catalogue each call reads off it, and a call is served by the one catalogue
// it read, never by half of two. The one thing a client can leave behind is
// the stream a 2026-07-28 client listens on, which stays on the catalogue its
// listen request was answered from — so the server keeps every such stream in
// the node's one registry ([Listeners]), and the node tells every stream
// there when what a call would be served has changed: at an apply, when a
// shared tool server comes back with other tools, and when another node says
// its own catalogue moved (the api package's operator listens).
//
// # It is the SAME TOOLS a seat holds, with a different writer
//
// Not a parallel implementation. Every tool here is the one from
// [internal/agent/builtin], constructed with [builtin.WorkDeps.Actor] set —
// so a schema, a default, a trimmed field and the wording of a refusal are
// each written once. Two copies of "file an item" drift on exactly the parts
// nobody looks at, and only one of the two is ever tested.
//
// What differs is WHO the write is attributed to, and that is the request's
// PRINCIPAL, read off its context ([builtin.PrincipalActor]): a person bound to
// a seat writes AS that seat, with kind `human`; a credential nobody is bound
// through writes under its own whole login, with kind `operator`; and the
// credential the call came through rides beside either as the operator id
// ([iam.ActorFor]). There is deliberately no way for a caller to name a seat
// to act as: a tracker whose author field is chosen by the writer is not an
// audit trail. The principal is resolved ONCE, by the request guard, and is a
// value on the context — so the dispatch, the tool's actor and the audit
// record read one answer, and a directory rebind or a company revision
// landing while a call runs changes the next request, never this one.
//
// CHAT IS THE ONE HALF A CREDENTIAL ACTING AS ITSELF CANNOT USE, and the
// authority table says so rather than this surface: a room renders its
// speakers by seat, its membership is seats and a direct conversation is
// named by their handles, so every chat verb is SEATED and a principal no seat
// binds is refused it — its reads included — by the table's own row
// (`unauthorized`, reason `unseated`, no grant named), on every transport and
// before any tool runs, and is never offered them on `viewer.acts`. A pipeline
// that should post is given a human seat and its credential bound to it. The chat destructions that are said in nobody's
// voice — an erase, a prune, a room's retention — are no seat's verb, so no
// tool serves them and they are not in this catalogue.
//
// # What a person is told, and MCP's statelessness
//
// A refusal's WORDS are a [caveat.Refusal]'s (ADR-0060): the refusal
// catalog's person phrasing as `detail`, or none where nobody has worded it,
// so the code's own sentence stands alone. The tool's sentence names the next
// call, so it goes only to the assistant's model, in process (FailTool), and
// never to a person. [Fail] maps a result's CAUSE, never its sentence, to a
// status; [FailIfMatched] is its one refinement, for a version stated in
// `If-Match`, and changes only the stale-version arm (`412 version_moved`).
//
// MCP is served STATELESS: the SDK's stateful session answers every later
// request through the context of the one that opened it, so a withdrawn
// grant would keep working and any credential echoing the `Mcp-Session-Id`
// would act as the opener. A body is read whole, so it is bounded at
// [MCPMaxBody] (4 MiB); a larger file goes up through
// `PUT /worklet/files/{project}/{path...}`, which streams to the object store.
//
// # A retry is the same operations
//
// A person has no turn and nothing redelivers their call, but they RETRY: a
// write whose answer never arrived is sent again. The transports differ in
// who names the operation:
//
//   - the act route and the human write surface take it from the
//     `Idempotency-Key` header (internal/api/opkey), SCOPED by the principal's
//     ID (a login, token label or session lineage is moved by a rename or a
//     step-up), REQUIRED on the act route (`400 op_id_invalid` names the
//     header), and every write the call makes derives its id from that
//     key (Worklet's through [builtin.Actor.WorkKey], Doclet's through
//     [doclet.Actor.OpKey], chat's through [chatlet.Actor.OpKey]), so the
//     request sent again is the first attempt's writes rather than new ones;
//   - an MCP client names none, so each of its calls is a new operation, and a
//     tracker write answers with the `op_id` that operation was, which the
//     assistant sends back with the same arguments to finish a write that
//     answered `unknown` or stopped part of the way through.
//
// A call that names its operation in the header and ALSO carries an `op_id`
// argument is refused `400`: two answers to "which operation is this", one of
// them the caller's pick ([NoOperationArg]).
//
// # It is ALWAYS authenticated, and every principal may call it
//
// Unlike the sandbox bridge at [mcpbridge.PathPrefix], which authenticates
// with a signed per-run token in its own path because the box inside holds no
// API credential, this surface is reached by a person's own client and sits
// behind the ordinary request guard — it is not on the exemption list, and it
// is under its own prefix rather than /mcp/. WHO MAY CALL WHAT is the
// authority table's, through [Options.Authorize], for every principal the
// guard resolved: nobody is refused for being unbound to a seat (ADR-0024;
// ADR-0032 says who can be unbound: a Tier A token or service account, never
// a person), because a credential acting as itself is a legitimate author and the table
// already says what each one may do.
//
// # Every call that may write is audited, on every transport
//
// The history of a work item or a page records what CHANGED; it has nothing
// to say about a call that was refused, one whose answer never came back, or
// a verb that is not a tracker or wiki write. So every call that is not a
// proven read publishes one `operator_acted` event (audit.go) — who, through
// which credential, on which transport, the tool, the operation and what
// became of it, never the arguments — and the event store writes it on this
// node. It is done in the ONE dispatch every transport calls, so what is
// recorded about a person cannot depend on which surface they used. [New]
// refuses a surface with no [Options.Audit]. A gesture with no tool
// ([AuditGesture], `POST /backup`'s `backup_requested`) is recorded through
// the same publisher, so the trail has no verb outside it.
package operator

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/logging"
	crewletmcp "github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/tools"
)

var log = logging.Get("api.operator")

// Halves are Worklet, Doclet, Chatlet and knowledge search as
// ONE call finds them. Their Actor and Authorize fields are this surface's to
// set and are overwritten: the actor is the request's principal carrying the
// call's operation, and the decision is [Options.Authorize].
type Halves struct {
	// Work and Pages are Worklet and Doclet. A zero half serves none of
	// its tools — the honest shape for a company on Jira or Confluence.
	Work  builtin.WorkDeps
	Pages builtin.PageDeps

	// Chat is the company's own chat: its rooms through the estate router,
	// their ranked search, and a person's read state. A zero half serves
	// none of its tools — a company talking on a vendor's chat — and a
	// half holding the read state alone serves `mark_chat_read` alone: a
	// node in a maintenance mode publishes no chat record, and a person's
	// read cursor is the fleet's coordination record rather than one.
	Chat builtin.ChatDeps

	// Knowledge is the company's ranked search, or nil. It is offered
	// whatever backend the company runs, Doclet or not: ranked search over
	// the company's own wiki is exactly as useful on Confluence.
	Knowledge builtin.KnowledgeSearcher

	// Artifacts are the artifacts tools' halves, or the zero value on a node
	// that takes no artifact uploads. Every data node runs the artifacts
	// domain, so they do not follow the company's native halves.
	Artifacts builtin.ArtifactDeps

	// ArtifactData is the datastore tools' own half, served beside the
	// artifacts tools and only where they are.
	ArtifactData builtin.ArtifactDataDeps

	// Code is the code read tools' half — the company's repositories, read
	// on the server — or the zero value for a company that hosts none. Read
	// with the halves, for every call, so a revision that sets code.backend: gitlet
	// serves the tools from the next call and one that clears it withdraws
	// them from the next. Its Actor is set per call.
	Code builtin.CodeDeps

	// Readers is `code_repo_readers`' half — who read a `visibility: unit`
	// repository, from the usage domain — served only with Code.
	Readers builtin.ReadersDeps

	// Health is the health tools' half — the fleet's nodes and their alarms,
	// and the Gitlet nodes' status — or the zero value on a node with no
	// coordination store. Read with the halves, for every call, as Code is:
	// code_status follows Gitlet. Its code half's Actor is set per
	// call.
	Health builtin.HealthDeps

	// Atlas is the atlas tools' half, or the zero value on a node that runs
	// no company yet. Its tools read Gitlet through Code, as the caller.
	Atlas builtin.AtlasDeps

	// AtlasWrite is the atlas's write tools' half, or the zero value on a
	// node that reaches no copy of its log. Who writes and the chart an
	// owner is named from are set per call.
	AtlasWrite builtin.AtlasWriteDeps
	// AtlasRefresh is the half a person asks for a read of an atlas source
	// through, or the zero value on a node with no coordination store.
	AtlasRefresh builtin.AtlasRefreshDeps

	// HomeBoard is the half a person saves their Home board through, or the
	// zero value on a node with no coordination store. Who saves is set per
	// call.
	HomeBoard builtin.HomeBoardDeps

	// Instructions is the half a person saves their own Ask Crewlet
	// instructions through, or the zero value on a node with no coordination
	// store. Who saves is set per call.
	Instructions builtin.InstructionsDeps

	// ScheduleRuns is the half a person runs one schedule now through, or
	// the zero value on a node that wakes no seats. Who asks and the chart
	// the schedule is named in are set per call.
	ScheduleRuns builtin.ScheduleRunDeps

	// PlanResets is the half a person resets a seat's conversation's plans
	// through, or the zero value on a node with no executor log to write.
	// Who resets and the chart the seat is named in are set per call.
	PlanResets builtin.SessionPlanResetDeps

	// SeatMemory is the half a person deletes a seat's harness memory
	// through, or the zero value on a node with no executor log to write.
	// Who deletes and the chart the seat is named in are set per call.
	SeatMemory builtin.SeatMemoryDeleteDeps

	// FollowUps is the half a person cancels a seat's follow-up through, or
	// the zero value on a node with no executor log to write. Who cancels and
	// the chart the seat is named in are set per call.
	FollowUps builtin.FollowUpCancelDeps

	// Company names the company in the MCP server's own title, so an
	// operator with two of these connected can tell which is which.
	Company string
}

// Options configure the surface.
type Options struct {
	// Halves is what the catalogue is built from, read at the start of
	// every call — never once, when the surface is built. False is a node
	// that has not been handed a company yet, which every transport answers
	// `503 no_active_revision`. REQUIRED.
	Halves func() (Halves, bool)

	// Org is the company chart, resolved per call because a config apply
	// replaces it. An operator has no turn to carry one: `search_knowledge`
	// is scoped against it, and nil serves none;
	// `steer_turn` names the seat a reply comes from through it where it
	// can. A pause resolves the seat it names through [Options.Pauses]' own
	// Org, which is required.
	Org func() *org.Organization

	// Authorize decides whether the party behind a call may make it, and
	// it is the SAME decision a seat's own registry is built with — one
	// table, one function, every surface. REQUIRED: a surface that wired no
	// decision would serve every verb to every caller while looking exactly
	// like one that had, so [New] refuses it rather than serving the
	// refusal [builtin.OperatorTools] makes of a nil one on every call.
	Authorize builtin.Authorizer

	// Runs answers a parked executor by its turn (`answer_executor`). Its
	// Actor is set per call. REQUIRED (its Desk): see [Options.Steer].
	Runs builtin.RunDeps

	// Pauses is the fleet's record of which seats a person paused
	// (`pause_seat`, `resume_seat`). Its Actor is set per call. REQUIRED
	// (its Pauses, and the Announce and Org the tools are required with):
	// see [Options.Steer].
	Pauses builtin.SeatPauseDeps

	// Steer reaches the node running a turn, so a person can send it a note
	// (`steer_turn`). Its Actor is set per call. REQUIRED (its Asker, and
	// the Wire and Runs the tool is required with), with [Options.Runs] and
	// [Options.Pauses]: the three are the fleet's own records, which every
	// node reaches, so a surface built without one is a wiring mistake, and
	// they keep the catalogue from ever being empty once the company is up.
	//
	// EVERY SEAM A CONTROL IS REQUIRED WITH IS REQUIRED HERE TOO:
	// [builtin.OperatorTools] offers a control on its record alone, and one
	// offered without its announcer, chart, signed wire or run records refuses
	// every call as `unavailable`, listed yet failing on each use.
	Steer builtin.SteerDeps

	// Meets is the fleet's meets, as a person speaks in one (`steer_meet`).
	// REQUIRED: see [Options.Steer].
	Meets builtin.MeetSteers

	// Listeners is the registry this server keeps the streams MCP clients
	// listen on in — ONE per node, so whoever announces that the node's
	// tools changed reaches every stream whichever catalogue answered it
	// (see [Listeners]). Nil keeps them in a registry of this server's own,
	// which nothing else announces through: a server built alone.
	Listeners *Listeners

	// Audit is where every call that is not a proven read publishes its
	// runtime audit record (see [Audit]). REQUIRED: a surface that writes
	// to the company and records nothing about who called it is the one
	// [New] refuses to build.
	Audit AuditPublisher

	// Counter counts a call a tool answered outside its schema
	// ([metrics.ToolArgsOutsideSchema]), the node's recorder. Nil counts
	// nothing, and the call is still logged.
	Counter tools.Counter
}

// Server is the operator surface: the dispatch, and the transports over it.
type Server struct {
	halves    func() (Halves, bool)
	org       func() *org.Organization
	authorize builtin.Authorizer
	runs      builtin.RunDeps
	pauses    builtin.SeatPauseDeps
	steer     builtin.SteerDeps
	meets     builtin.MeetSteers
	audit     AuditPublisher
	listeners *Listeners
	counter   tools.Counter
}

// ErrNoAudit refuses a surface that would publish no audit record of the
// calls it serves.
var ErrNoAudit = errors.New("operator: Options.Audit is required: every call " +
	"that is not a proven read publishes a runtime audit record, and a surface " +
	"that writes to the company without one is a wiring mistake")

// ErrNoAuthorize refuses a surface built with no authority decision.
var ErrNoAuthorize = errors.New("operator: Options.Authorize is required: " +
	"every tool is decided by the authority table, and a surface wired with " +
	"no decision is a wiring mistake rather than a surface that allows")

// ErrNoHalves refuses a surface with nothing to build a catalogue from.
var ErrNoHalves = errors.New("operator: Options.Halves is required: every " +
	"call reads Worklet, Doclet and Chatlet as this node serves them when the " +
	"call finds them")

// ErrNoSeatControls refuses a surface built without one of the seat controls,
// naming which: see [Options.Steer].
var ErrNoSeatControls = errors.New("operator: the seat controls are required: " +
	"every node reaches the fleet's records they read and write, whatever " +
	"its company runs")

// New builds the surface, or refuses a missing required dependency by name.
//
// ALWAYS A SURFACE, never the nil an empty one used to be: which of the
// company's tools exist is a question a call asks ([Options.Halves]), and the
// seat controls beside them are required, so the catalogue a call finds once
// the company is up is never empty.
func New(opts Options) (*Server, error) {
	switch {
	case opts.Halves == nil:
		return nil, ErrNoHalves
	case opts.Authorize == nil:
		return nil, ErrNoAuthorize
	case opts.Audit == nil:
		return nil, ErrNoAudit
	case opts.Runs.Desk == nil:
		return nil, fmt.Errorf("%w: Options.Runs.Desk (%s) is nil", ErrNoSeatControls, builtin.AnswerExecutorTool)
	case opts.Pauses.Pauses == nil:
		return nil, fmt.Errorf("%w: Options.Pauses.Pauses (%s, %s) is nil",
			ErrNoSeatControls, builtin.PauseSeatTool, builtin.ResumeSeatTool)
	case opts.Pauses.Announce == nil:
		return nil, fmt.Errorf("%w: Options.Pauses.Announce (seat_paused, seat_resumed) is nil",
			ErrNoSeatControls)
	case opts.Pauses.Org == nil:
		return nil, fmt.Errorf("%w: Options.Pauses.Org (the chart a pause names a seat of) is nil",
			ErrNoSeatControls)
	case opts.Steer.Asker == nil:
		return nil, fmt.Errorf("%w: Options.Steer.Asker (%s) is nil", ErrNoSeatControls, builtin.SteerTurnTool)
	case opts.Steer.Wire == nil:
		return nil, fmt.Errorf("%w: Options.Steer.Wire (%s's signed envelopes) is nil",
			ErrNoSeatControls, builtin.SteerTurnTool)
	case opts.Steer.Runs == nil:
		return nil, fmt.Errorf("%w: Options.Steer.Runs (the run records %s files a note on) is nil",
			ErrNoSeatControls, builtin.SteerTurnTool)
	case opts.Meets == nil:
		return nil, fmt.Errorf("%w: Options.Meets (%s) is nil", ErrNoSeatControls, builtin.SteerMeetTool)
	}
	listeners := opts.Listeners
	if listeners == nil {
		listeners = NewListeners()
	}
	return &Server{
		halves: opts.Halves, org: opts.Org, authorize: opts.Authorize,
		runs: opts.Runs, pauses: opts.Pauses,
		steer: opts.Steer, meets: opts.Meets, audit: opts.Audit, counter: opts.Counter,
		listeners: listeners,
	}, nil
}

// catalogue is the tool set ONE call is served from, in the order
// [builtin.OperatorTools] returned it.
type catalogue struct {
	tools   []tools.Callable
	byName  map[string]tools.Callable
	company string
}

// lookup resolves one tool by name. A name the catalogue does not hold is
// absent, never a nearest match: a transport asked for a verb this company
// does not serve refuses it by name.
func (c catalogue) lookup(name string) (tools.Callable, bool) {
	tool, ok := c.byName[name]
	return tool, ok
}

// names is the catalogue's tool names, in catalogue order.
func (c catalogue) names() []string {
	out := make([]string, 0, len(c.tools))
	for _, tool := range c.tools {
		out = append(out, tool.Name())
	}
	return out
}

// catalogueFor is the catalogue this node serves NOW, and false where it has
// not been handed a company yet.
//
// EVERY ACTOR IS THE REQUEST'S PRINCIPAL, carrying the operation the call's
// transport named — read off the call's context, where [Server.run] puts it,
// so one catalogue serves a call whatever key it carries and no tool argument
// can set it ([withKey]).
func (s *Server) catalogueFor() (catalogue, bool) {
	halves, up := s.halves()
	if !up {
		return catalogue{}, false
	}
	work, kb, arts, talk, repos, health := halves.Work, halves.Pages, halves.Artifacts,
		halves.Chat, halves.Code, halves.Health
	work.Actor, kb.Actor, talk.Actor, repos.Actor, health.Code.Actor =
		workActor, pageActor, chatActor, workActor, workActor
	// THE CALL'S OWN OPERATION, where its transport names one: an artifact
	// write's records derive from it, as a page write's do.
	arts.CallerKey = keyFrom
	atlasWrite := halves.AtlasWrite
	atlasWrite.Actor, atlasWrite.Org = workActor, s.org
	atlasRefresh := halves.AtlasRefresh
	atlasRefresh.Actor = workActor
	homeBoard := halves.HomeBoard
	homeBoard.Actor = workActor
	instructions := halves.Instructions
	instructions.Actor = workActor
	scheduleRuns := halves.ScheduleRuns
	scheduleRuns.Actor, scheduleRuns.Org = workActor, s.org
	planResets := halves.PlanResets
	planResets.Actor, planResets.Org = workActor, s.org
	seatMemory := halves.SeatMemory
	seatMemory.Actor, seatMemory.Org = workActor, s.org
	followUps := halves.FollowUps
	followUps.Actor, followUps.Org = workActor, s.org
	runs, pauses, steer := s.runs, s.pauses, s.steer
	runs.Actor, pauses.Actor, steer.Actor = workActor, workActor, workActor
	callables := builtin.OperatorTools(builtin.OperatorDeps{
		Work: work, Pages: kb, Chat: talk, Knowledge: halves.Knowledge,
		Artifacts: arts, ArtifactData: halves.ArtifactData, Code: repos,
		Readers: halves.Readers, Health: health, Atlas: halves.Atlas, AtlasWrite: atlasWrite,
		AtlasRefresh: atlasRefresh, HomeBoard: homeBoard, Instructions: instructions,
		ScheduleRuns: scheduleRuns, Org: s.org,
		Authorize: s.authorize, Runs: runs, Pauses: pauses,
		Steer: steer, SteerMeet: builtin.SteerMeetDeps{Meets: s.meets, Actor: workActor},
		PlanResets: planResets, SeatMemory: seatMemory, FollowUps: followUps,
	})
	c := catalogue{
		byName:  make(map[string]tools.Callable, len(callables)),
		company: halves.Company,
	}
	for _, tool := range callables {
		c.tools = append(c.tools, tool)
		c.byName[tool.Name()] = tool
	}
	return c, true
}

// Tools names what this surface serves NOW, and nil on a node that has not
// been handed a company yet.
func (s *Server) Tools() []string {
	if s == nil {
		return nil
	}
	c, up := s.catalogueFor()
	if !up {
		return nil
	}
	return c.names()
}

// Annotations is the behavioural hints this surface advertises for one tool,
// or the zero set for a name it does not serve now.
//
// It exposes what is advertised so a test can assert the hints an assistant
// sees (it must ask a person before an irreversible call) rather than assume.
//
// A NAME THIS SURFACE DOES NOT SERVE ANSWERS THE ZERO SET: the engine-wide
// hints for any name would report an unserved verb as annotated, and a check
// for "advertised with hints" would pass on a tool that was not advertised.
func (s *Server) Annotations(name string) tools.Annotations {
	if s == nil {
		return tools.Annotations{}
	}
	c, up := s.catalogueFor()
	if !up {
		return tools.Annotations{}
	}
	if _, ok := c.lookup(name); !ok {
		return tools.Annotations{}
	}
	return builtin.AnnotationsFor(name)
}

// Call is one tool call through the dispatch, as a transport hands it over.
type Call struct {
	// Transport is which surface the call arrived on — one of the
	// transports the runtime audit names (types.TransportAct, …).
	Transport string

	// Key is the operation the call's writes derive their ids from: the
	// request's own, scoped by internal/api/opkey, or empty on a transport
	// that names none — MCP, whose tracker writes mint one per call and
	// answer it as `op_id`. It is also what the audit record names as the
	// call's request.
	Key string

	// Tool is the catalogue tool to call, by name.
	Tool string

	// Args are the tool's own arguments.
	Args map[string]any
}

// ErrNotUp is a call to a node that has not been handed a company yet, which
// every transport answers `503 no_active_revision`.
var ErrNotUp = errors.New("operator: this node has not been handed a company " +
	"yet, so it serves none of Worklet, Doclet and Chatlet")

// ErrNotServed is a call naming a tool this company's catalogue does not
// serve. Not a refusal: the call is not one at all, so it is neither made nor
// audited.
var ErrNotServed = errors.New("operator: this company's catalogue serves no such tool")

// Dispatch is the ONE path every transport takes into a tool, and the one
// place a call is audited — so the dashboard, a person's assistant and a
// script cannot differ in what is made or recorded for them.
//
// It reads the halves, builds the catalogue the call is served from, calls the
// tool as the request's principal carrying the call's operation, and publishes
// the call's runtime audit record. [ErrNotUp] and [ErrNotServed] are answered
// before any tool runs; any other error is the tool's — the caller's context
// ended — and is a call whose write nobody can vouch for ([Interrupted]).
func (s *Server) Dispatch(ctx context.Context, c Call) (tools.Result, error) {
	cat, up := s.catalogueFor()
	if !up {
		return tools.Result{}, ErrNotUp
	}
	return s.run(ctx, cat, c)
}

// RecordWrite is a write to one person's record BY NAME, which no catalogue
// tool takes: [builtin.MarkInboxFor] and [builtin.SetPinsFor], the human write
// surface's door onto `mark_inbox` and `set_pins` for somebody other than the
// caller. The tools write only the caller's own record, deliberately — a model
// that could name whose inbox to mark could mark anybody's — so these are the
// tools' parsing and writer behind a resolution of the name, and not tools.
type RecordWrite func(ctx context.Context, deps builtin.WorkDeps, name string,
	args map[string]any) tools.Result

// DispatchRecord makes one [RecordWrite] through the dispatch: over the same
// work half the catalogue is built from, as the request's principal carrying
// the call's operation, decided by the same authority — and audited under the
// tool's own name, as the same call through the catalogue would be.
// [ErrNotUp] and [ErrNotServed] are answered as [Server.Dispatch] answers them.
func (s *Server) DispatchRecord(ctx context.Context, c Call, name string,
	write RecordWrite) (tools.Result, error) {

	halves, up := s.halves()
	if !up {
		return tools.Result{}, ErrNotUp
	}
	work := halves.Work
	if work.PersonWriter == nil {
		return tools.Result{}, fmt.Errorf("%w: %q", ErrNotServed, c.Tool)
	}
	work.Actor, work.Authorize = workActor, s.authorize
	result := write(withKey(ctx, c.Key), work, name, c.Args)
	// BY NAME, so a company record whoever's it is: see [Server.audited].
	s.audited(ctx, c, result, nil, false)
	return result, nil
}

// run makes one call on a catalogue already built for it, and audits it.
//
// THE PRINCIPAL IS READ ONCE, here, for the record — and the tool's actor reads
// the same context, so the two cannot name different people: the guard
// resolved it before the request reached any handler, and nothing in a call
// resolves it again.
func (s *Server) run(ctx context.Context, cat catalogue, c Call) (tools.Result, error) {
	tool, served := cat.lookup(c.Tool)
	if !served {
		return tools.Result{}, fmt.Errorf("%w: %q", ErrNotServed, c.Tool)
	}
	// THE CANONICAL ARGUMENTS ARE MADE HERE, ONCE ([tools.ArgsOf]), and the
	// call carries them from here on: the tool and the audit record read
	// the same form, so a retry spelt "Draft" after "draft" is one call.
	args := tools.ArgsOf(tool, false, c.Args)
	c.Args = args.Map()
	// WHAT THE CALLER IS OFFERED, the catalogue it reads its descriptions
	// among ([Server.mcpServer]), which an answer naming another tool asks
	// ([tools.Offers], ADR-0214): restore_work_item where this one holds it,
	// never a seat's lookup_colleague.
	ctx = tools.WithOffered(ctx, cat.names())
	// THROUGH [tools.Invoke], as every caller calls a tool: an operator's
	// call is held to the schema the tool advertises like a seat's
	// (ADR-0059), a value the tool would misread refused before it runs.
	result, _, err := tools.Invoke(withKey(ctx, c.Key), tools.Invocation{
		Name: c.Tool, Tool: tool, Args: args, Where: "operator", Counter: s.counter,
	})
	if !readOnly(c.Tool) {
		s.auditCall(ctx, c, result, err)
	}
	return result, err
}

// readOnly reports whether a tool is a PROVEN read — the catalogue's own hint,
// never a guess from its name. A tool whose read-only hint is unknown is
// served as the write it may be.
func readOnly(name string) bool {
	return crewletmcp.ReadOnlyProven(builtin.AnnotationsFor(name))
}

// OperationArg is the argument the operator's tools take an operation id in on
// the transport that names none — MCP, whose writes answer the `op_id` they
// were.
const OperationArg = "op_id"

// NoOperationArg reports whether args may be called under a transport-named
// operation: false where they also carry an `op_id`.
//
// THE TRANSPORT'S OPERATION IS THE REQUEST'S KEY, and every write the call
// makes derives from it — so an `op_id` beside it is a second answer to which
// operation this is, one the caller picked. A transport refuses it `400`
// naming the header ([RefuseOperationArg]), because it is the caller's to
// change: let through, the tool refused it as an argument it would not take in
// a sentence written for an assistant, which a person's surface answered as
// the domain's refusal.
func NoOperationArg(args map[string]any) bool {
	_, sent := args[OperationArg]
	return !sent
}
