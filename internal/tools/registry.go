// Package tools is the engine's tool registry and the per-phase surfaces built
// from it.
//
// It holds four kinds of tool under one contract — the builtins the engine
// ships, tools an embedding application hands it, tools an extension
// registers, and tools an MCP server serves — and records WHICH at
// registration, because that is the only frame that knows and the last that
// can say.
//
// # A call is made in its turn
//
// A seat's call hands its turn to the tool that asks for it, and only through
// [Invoke] (ADR-0059): a [SeatCallable] cannot run without one
// (CallForTurn), and a [TurnBound] (the builtin gate, for every builtin that
// is not seat-scoped) is told it (CallInTurn) to bind the requester ceiling
// and answers as a plain Call outside any turn.
//
// # Refusals carry their class
//
// A first-party refusal carries its class ([Refusal], defined in mcp) as its
// CAUSE: [Classify] states it beneath the error that decided it, [RefusalOf]
// reads it back and [UnknownOf] asks whether a write may have landed. There is
// no class field beside the cause, which could tell one caller two stories;
// the sentence is prompt text tuned for a model, which a person's surface
// cannot parse. An MCP server's failure stays unclassified: the engine will
// not guess a class from prose it did not write.
//
// One rule picks the class for every domain, by what the refusal is ABOUT and
// what would make the same request land. The request itself (an argument
// outside its grammar, a value past a limit of its own, an argument naming
// ANOTHER object that cannot take part) is invalid. A COLLISION (a name,
// title, label, address or id the call gives an object that ANOTHER object
// already holds), and a create of what is already there, is exists, its
// sentence naming the holder. The object the call is about, or the container
// it writes into, absent is not_found. That object in a STATE that refuses the
// gesture until somebody changes it (archived, trashed, or its contents at
// their cap), like a lost race, is conflict. A limit the vocabulary names a
// class for (quota_exceeded, inbox_full, reassignment_budget, notes_full,
// notes_spent) is that class. agent/builtin's
// TestEveryDomainRefusalIsClassed holds every domain sentinel to its row's
// meaning and, where its NAME says one (…Taken, …Clash, …Exists, …Full), to
// that meaning's class; TestEveryFirstPartyRefusalIsClassified walks the
// source for a failed result that forgot (the surface's own recorded Call and
// the loop's ToolResult included), since the surface refuses an
// unknown, unoffered or guarded call before any tool runs.
//
// A call that LANDED carries its caveats on [Result].Caveats (internal/caveat)
// beside the model's words, never rendered, for the surface that answers a
// person.
//
// # MCP tools on the entry
//
// What a tool's MCP server is FOR ([Entry].ServerDescription) is stamped at
// registration from [Registry.DescribeServers] (each apply's revision, carried
// by Clone) and kept ON THE ENTRY, so every cut of a snapshot, one rebuilt
// entry by entry included, keeps it; a seat's bridge hands it to the harness
// as the server's instructions. A tool at Needs approval is marked on its
// entry ([Entry].NeedsApproval) and the SURFACE is the one place such a call
// is decided (ADR-0077): an executor's hands it to its Holder, which records
// the run's question; a surface without one refuses it forbidden; only
// [Surface.RunApproved], the call a person approved, runs it.
// [Surface.AsksFirst] says whether a call MAY ask a person first (Needs
// approval, or a definition a change can hold, [Entry].Unreviewed, ADR-0078),
// so the entry a bridged call's run writes before it runs keeps no digest of a
// call that may be held.
//
// # What a tool's own words say
//
// Every definition a surface offers is in every request its reader makes, so a
// tool's words are paid for on each call it takes no part in, and are bounded
// (ADR-3412; [toolschematest.Wordy], held over every builtin). A description
// says what the tool does and what its caller can't see: when to reach for it
// rather than its neighbour, whom it wakes, what it can't undo. An argument's
// says the shape or the limit its schema doesn't. Left out are what an enum
// lists (declare the enum), what a refusal says when it comes, what one
// company's integrations call a thing (a seat's own prompt says that of the
// ones it holds), the reason for a rule, and an argument the reader is always
// refused, which its schema doesn't offer.
//
// # A tool names another only to a reader offered it
//
// A model told to call a tool it lacks calls it anyway, so a description, a
// result or a refusal names another tool only where its reader is offered that
// one (ADR-0214). A description that does is a [DescribedAmong], rendered
// among the surface's active names ([DescriptionAmong]); its Description is
// the text for a reader offered nothing beside it, so a reader that says
// nothing is told of no other tool. A call carries its caller's offer on its
// context ([WithOffered]: a [Surface]'s active names, or an operator
// catalogue's), in place of the offer of any call it is made from, and an
// answer asks it with [Offers]; a call that carries none is answered naming no
// other tool.
// A reader listed fewer tools than its surface offers, as a bridge lists a
// run's harness `finish_run` only where its box asks, is described among what
// it is listed ([Surface.ToolDefsListed]), and each of its calls carries that
// list to the surface, which narrows that call's offer to it ([WithListed]).
package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// Callable, Result, Annotations and Refusal are the MCP package's, reused rather than
// re-declared.
//
// Not because MCP is special, but because a second structurally-identical
// interface is a conversion at every boundary and two places for a signature
// to drift. The names are general — a builtin satisfies Callable without
// knowing MCP exists.
type (
	// Callable is anything the engine can offer a model and then run.
	Callable = mcp.Callable
	// Result is what one call produced.
	Result = mcp.Result
	// Posted is where a result says its call put words people read.
	Posted = mcp.Posted
	// Annotations are a tool's behavioural hints, tri-state.
	Annotations = mcp.Annotations
	// Refusal is a first-party failure's machine-readable class.
	Refusal = mcp.Refusal
)

// The refusal classes, re-exported for the same reason as the types above: a
// builtin names its class without knowing MCP exists, and one definition is
// the only way the two spellings cannot drift. See [mcp.Refusal].
const (
	RefusalInvalid            = mcp.RefusalInvalid
	RefusalNotFound           = mcp.RefusalNotFound
	RefusalForbidden          = mcp.RefusalForbidden
	RefusalStaleVersion       = mcp.RefusalStaleVersion
	RefusalConflict           = mcp.RefusalConflict
	RefusalNotReady           = mcp.RefusalNotReady
	RefusalExists             = mcp.RefusalExists
	RefusalAlreadyAnswered    = mcp.RefusalAlreadyAnswered
	RefusalReassignmentBudget = mcp.RefusalReassignmentBudget
	RefusalInboxFull          = mcp.RefusalInboxFull
	RefusalQuotaExceeded      = mcp.RefusalQuotaExceeded
	RefusalNotesFull          = mcp.RefusalNotesFull
	RefusalNotesSpent         = mcp.RefusalNotesSpent
	RefusalNotRunning         = mcp.RefusalNotRunning
	RefusalCompanyHeld        = mcp.RefusalCompanyHeld
	RefusalStoreFull          = mcp.RefusalStoreFull
	RefusalUnavailable        = mcp.RefusalUnavailable
	RefusalInternalError      = mcp.RefusalInternalError
	RefusalVendorForbidden    = mcp.RefusalVendorForbidden
)

// The class is READ, never stored: a failed [Result] carries one value, its
// [Result.Cause], and these are the only way anything above this package
// learns its class or whether its write may have landed. Re-exported for the
// reason the classes are — a builtin and a reader of a recorded [Call] name
// them without knowing MCP exists — and as the very functions, so there is one
// definition to drift from rather than two.
var (
	// Classify states a refusal's class beneath the error that decided it.
	// See [mcp.Classify].
	Classify = mcp.Classify

	// RefusalOf is a failed result's class, read out of its cause. See
	// [mcp.RefusalOf].
	RefusalOf = mcp.RefusalOf

	// UnknownOf reports whether a failed result's write may have landed.
	// See [mcp.UnknownOf].
	UnknownOf = mcp.UnknownOf

	// ErrOutcomeUnknown is the cause of a write nobody can vouch for, and
	// a tool's own unknown-outcome error wraps it. See
	// [mcp.ErrOutcomeUnknown].
	ErrOutcomeUnknown = mcp.ErrOutcomeUnknown
)

// The tool-origin grammar: who put a tool in front of the agents.
//
// Recorded AT REGISTRATION because it cannot be recovered afterwards: an MCP
// tool is structurally identical to a builtin (name, schema, call signature),
// and a tool missing because its server failed to start would read as a
// missing builtin, sending someone to debug the wrong subsystem.
//
// TWO registrants, and mcp/origin.go says why there are not four.
//
// These strings are a CONTRACT with the operator surface, which groups on
// them. Re-exported rather than redefined: one definition, in mcp.
const (
	// OriginBuiltin marks a tool the engine itself ships.
	OriginBuiltin = mcp.OriginBuiltin

	// OriginMCPPrefix prefixes the bare name of the MCP server serving
	// the tool.
	OriginMCPPrefix = mcp.OriginMCPPrefix
)

// Origin is the origin for a tool served by an MCP server.
func Origin(server string) string { return mcp.Origin(server) }

// Entry is a registered tool with everything the engine knows about it.
type Entry struct {
	Tool Callable

	// Origin is the grammar above.
	Origin string

	// Annotations are the behavioural hints. Tri-state, and the tri-state
	// is the point: an UNANNOTATED tool is not a known read, and treating
	// unknown as read exempts most of a fresh MCP server from the delivery
	// fence.
	Annotations Annotations

	// Surface is a FIRST-PARTY declaration that calling this tool can put
	// something in front of somebody outside this turn, and names WHERE.
	//
	// A NAME RATHER THAN A BOOLEAN: the question is "did the party who is
	// waiting get told", not "did this turn reach anybody". Empty means the
	// tool delivers nowhere; for an MCP tool it is unset and the surface is
	// its SERVER ([deliverySurface]). First-party because keying on ORIGIN
	// fails for a builtin that reaches the asker (a work-item comment). Not
	// derived from Annotations: a write (ReadOnly==No && OpenWorld!=No) is
	// also call_meet, which would count though its words reach only the
	// seats in the meet.
	Surface string

	// ServerDescription is what the operator says this tool's MCP server is
	// for, in their words ([Registry.DescribeServers]): the line the prompt
	// lists beside the server's name, which is all a model is shown of a
	// server before it asks for its tools. Empty for a builtin, and for a
	// server nobody described.
	//
	// ON EVERY ENTRY rather than in a table beside them, because a phase's
	// universe is a snapshot cut from the registry and recut again (a
	// phase's own tools are added entry by entry, [Snapshot.With]), and a table
	// kept beside the entries is one each cut would have to remember to
	// carry. On the entry, it goes wherever the tool goes.
	ServerDescription string

	// NeedsApproval is whether a call to this tool waits for a person's
	// answer before it runs: an MCP tool its server's entry sets at approve,
	// by its own level, the entry's default, or the level its hints start it
	// at ([mcp.Definition.Level]). Decided by the surface a call reaches
	// ([Surface]), on the entry for the reason ServerDescription is: it goes
	// wherever the tool goes, through every cut of a phase's universe. On a
	// builtin, which no level governs, only beside ApprovalFixed.
	NeedsApproval bool

	// ApprovalFixed is an engine tool that asks a person before every call
	// and has no level anybody can set (ssh_operate): held as a tool at Needs
	// approval is, and answered once or deny alone ([AsksBeforeEveryCall]).
	ApprovalFixed bool

	// OutputUnkept is a tool whose answer reaches the model and no record:
	// every record of a call keeps its size and digest alone
	// ([UnkeptOutput]), ssh_read's and ssh_operate's server output.
	OutputUnkept bool

	// Unreviewed reports, at each call, whether the tool's definition is not
	// the one its level was decided on, so that a call to it asks a person
	// first though its level is allow ([mcp.Tool.Unreviewed], ADR-0078).
	// A function rather than a flag because it moves when a person accepts
	// a change, which refiles nothing. Nil for every tool no change can
	// hold: a builtin, and an MCP tool that asks before each call anyway.
	Unreviewed func() bool
	// Held is a tool filed under a server's name whose schema is the engine's
	// own ([HeldToSchema]), so a call to it is held to that schema.
	Held bool
}

// thirdParty reports a tool somebody else's server holds the schema of, which
// checks its own calls.
func (e Entry) thirdParty() bool {
	_, fromMCP := e.FromMCP()
	return fromMCP && !e.Held
}

// asksFirst reports whether a call to the tool waits for a person's answer:
// its level says so, or its definition changed since that level was decided.
func (e Entry) asksFirst() (asks, changed bool) {
	if e.NeedsApproval {
		return true, false
	}
	if e.Unreviewed != nil && e.Unreviewed() {
		return true, true
	}
	return false, false
}

// Name is the tool's catalogue name.
func (e Entry) Name() string { return e.Tool.Name() }

// FromMCP is the server name for an MCP-served tool, and "" with false
// otherwise ([mcp.OriginServer]).
//
// THE EMPTY NAME ON A MISS IS THE CONTRACT, not a courtesy: a builtin's server
// read as `builtin` gave the skill guard's check, whose server triggers are
// documented as covering no builtin because a builtin's server is "", a match
// against every engine tool for a required skill naming a server `builtin`.
func (e Entry) FromMCP() (string, bool) { return mcp.OriginServer(e.Origin) }

// Registry holds every tool the engine can offer.
//
// Safe for concurrent use: MCP instances register and unregister as servers
// restart, while turns read the catalogue on every round.
type Registry struct {
	mu     sync.RWMutex
	byName map[string]Entry
	// order preserves registration order so a catalogue rendered for a
	// prompt is stable. A map range would reorder it every turn and
	// invalidate the provider's prefix cache on a prompt that did not
	// change.
	order []string
	// servers is what each MCP server is for, by its configured name
	// ([Registry.DescribeServers]), stamped on every tool it serves.
	servers map[string]string
}

// NewRegistry builds an empty registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Entry)}
}

// Clone returns an independent registry holding the same entries.
//
// A SEAT'S SURFACE STARTS AS THE COMPANY'S, then diverges: every seat sees the
// builtins and shared MCP servers plus only its own per-role children. A flat
// registry cannot express that: a `shared: false` server is a template giving
// each role a child with that role's credentials, and two children publish the
// SAME tool names, so in one registry the second shadows the first and every
// seat would act under another seat's identity, invisibly. See
// internal/mcp/instance.go.
//
// The entries are copied, not the tools: a Callable is shared by reference.
func (r *Registry) Clone() *Registry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := &Registry{
		byName:  make(map[string]Entry, len(r.byName)),
		order:   slices.Clone(r.order),
		servers: maps.Clone(r.servers),
	}
	for name, e := range r.byName {
		out.byName[name] = e
	}
	return out
}

// DescribeServers records what each MCP server is for, keyed by its configured
// name, and stamps it on every tool of that server the registry holds or is
// later given ([Entry.ServerDescription]); a server it does not name is
// described by nothing. A clone carries the descriptions, so a seat's own
// registry, cloned from its epoch's, stamps its own children's tools too.
//
// ON THE REGISTRY because the registry is what every phase is built from: the
// epoch's is new on every apply and is described from that revision, so a
// description edited without a restart reaches the next turn like any other
// change to the revision, and no registration path can file a server's tool
// without it.
func (r *Registry) DescribeServers(descriptions map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.servers = maps.Clone(descriptions)
	for name, e := range r.byName {
		if server, ok := e.FromMCP(); ok {
			e.ServerDescription = r.servers[server]
			r.byName[name] = e
		}
	}
}

// ErrDuplicate reports a name already registered.
type ErrDuplicate struct{ Name, Existing, Incoming string }

func (e *ErrDuplicate) Error() string {
	return fmt.Sprintf("tools: %q is already registered by %s, cannot register from %s",
		e.Name, e.Existing, e.Incoming)
}

// Register adds a tool.
//
// A duplicate name is REFUSED rather than overwritten. Overwriting means the
// second registrant silently wins and the first's tool vanishes from every
// prompt — with the two being structurally identical, nothing downstream can
// even report which one the agent is now calling.
func (r *Registry) Register(tool Callable, origin string) error {
	return r.RegisterWith(tool, origin, Annotations{})
}

// Option is a registration detail that is neither the tool, its origin nor
// its annotations: [DeliversTo] for a first-party tool, and an MCP tool's
// approval ([Registry.RegisterMCP]).
type Option func(*Entry)

// DeliversTo marks a first-party tool as one whose successful call reaches
// somebody outside the engine, on the named surface. See [Entry.Surface].
//
// The surface name has to be the SAME vocabulary the trigger's own source is
// reported in, because the delivery gate compares the two: an engine builtin
// says `work` or `page` (Worklet's and Doclet's feed sources), and a vendor's
// tool takes its MCP server's name, which is what an inbound notification
// reports itself as.
func DeliversTo(surface string) Option { return func(e *Entry) { e.Surface = surface } }

// RegisterWith adds a tool together with its annotations.
func (r *Registry) RegisterWith(tool Callable, origin string, ann Annotations, opts ...Option) error {
	if tool == nil {
		return fmt.Errorf("tools: cannot register a nil tool")
	}
	name := tool.Name()
	if name == "" {
		return fmt.Errorf("tools: cannot register a tool with no name")
	}
	if origin == "" {
		return fmt.Errorf("tools: %q has no origin — the registration call is "+
			"the only frame that knows who is registering", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, dup := r.byName[name]; dup {
		return &ErrDuplicate{Name: name, Existing: existing.Origin, Incoming: origin}
	}
	entry := Entry{Tool: tool, Origin: origin, Annotations: ann}
	if server, ok := entry.FromMCP(); ok {
		entry.ServerDescription = r.servers[server]
	}
	for _, opt := range opts {
		opt(&entry)
	}
	r.byName[name] = entry
	r.order = append(r.order, name)
	return nil
}

// RegisterMCP adds a bridged MCP registration, carrying its annotations and
// whether a call to it waits for a person's answer: by its level
// ([Entry.NeedsApproval]), and, for a tool its level allows, by whether its
// definition changed since ([Entry.Unreviewed]).
func (r *Registry) RegisterMCP(reg mcp.Registration) error {
	ann, approval := Annotations{}, false
	var unreviewed func() bool
	if t, ok := reg.Tool.(*mcp.Tool); ok {
		ann, approval = t.Annotations(), t.Level() == mcp.LevelApprove
		if t.Level() == mcp.LevelAllow {
			unreviewed = t.Unreviewed
		}
	}
	return r.RegisterWith(reg.Tool, reg.Origin, ann, func(e *Entry) {
		e.NeedsApproval, e.Unreviewed = approval, unreviewed
	})
}

// AsksBeforeEveryCall files an engine tool as one whose every call waits for a
// person's answer, which no configuration can lower ([Entry.ApprovalFixed]).
func AsksBeforeEveryCall(e *Entry) { e.NeedsApproval, e.ApprovalFixed = true, true }

// HeldToSchema files a tool that stands beside MCP servers' tools and is the
// engine's own to run, a connected module's: a call to it is held to its schema
// as a built-in's is.
func HeldToSchema(e *Entry) { e.Held = true }

// KeepsNoOutput registers a tool whose output no record keeps
// ([Entry.OutputUnkept]).
func KeepsNoOutput(e *Entry) { e.OutputUnkept = true }

// UnkeptOutput is what a record keeps of an output no record keeps: its size
// and its SHA-256.
func UnkeptOutput(output string) string {
	sum := sha256.Sum256([]byte(output))
	return fmt.Sprintf("(output not kept: %s, sha256 %s)", kept.Size(len(output)), hex.EncodeToString(sum[:]))
}

// RequireApproval makes every call to the MCP tool filed as name wait for a
// person's answer ([Entry.NeedsApproval]), reporting whether such a tool is
// filed. It only ever adds the wait: a tool already at approve stays there, and
// a builtin, which no level governs, is left as it is and reported absent.
//
// What a seat's surface is cut with where a limit on the way down to the seat
// holds a tool at approve that its entry lets run (internal/engine): the entry
// is the surface's own copy, so the epoch's registry and every other seat's
// keep the tool's own level.
func (r *Registry) RequireApproval(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byName[name]
	if !ok {
		return false
	}
	if _, fromMCP := e.FromMCP(); !fromMCP {
		return false
	}
	e.NeedsApproval = true
	r.byName[name] = e
	return true
}

// Unregister removes a tool, reporting whether it was there.
func (r *Registry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byName[name]; !ok {
		return false
	}
	delete(r.byName, name)
	r.order = slices.DeleteFunc(r.order, func(n string) bool { return n == name })
	return true
}

// UnregisterOrigin removes every tool from one origin, returning their names.
//
// The names are captured BEFORE anything is removed. A server restart
// unregisters then re-registers, and computing the doomed set while mutating
// the map means the second half of it is decided by a map that is already
// changing underneath.
func (r *Registry) UnregisterOrigin(origin string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var doomed []string
	for _, name := range r.order {
		if r.byName[name].Origin == origin {
			doomed = append(doomed, name)
		}
	}
	for _, name := range doomed {
		delete(r.byName, name)
	}
	r.order = slices.DeleteFunc(r.order, func(n string) bool { return slices.Contains(doomed, n) })
	return doomed
}

// Lookup returns one entry.
func (r *Registry) Lookup(name string) (Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.byName[name]
	return e, ok
}

// List returns every entry in registration order.
func (r *Registry) List() []Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Entry, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name])
	}
	return out
}

// Names returns every registered name in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.order)
}

// MCPNames returns the names of every MCP-served tool.
//
// The tool ROOM groups on this. The delivery gate does not — see
// [Registry.Deliveries], which asks whether a tool reaches anybody and where
// rather than who serves it.
func (r *Registry) MCPNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for _, name := range r.order {
		if _, ok := r.byName[name].FromMCP(); ok {
			out = append(out, name)
		}
	}
	return out
}

// Deliveries maps every tool whose successful call can put something in front
// of somebody outside this turn to the SURFACE it puts it on.
//
// TWO KINDS, one question. An MCP-served tool delivers unless its annotations
// POSITIVELY say it is a read (fail closed), to its own SERVER, the name an
// inbound notification from that vendor reports itself under. A first-party
// tool delivers only when registered with [DeliversTo]: a work-item comment
// reaches the tracker, call_meet nobody (its words stay among the meet's seats).
//
// Not an origin test (a seat answering in in-process Worklet looped to
// failure), nor a flat set of NAMES (a tracker write would discharge a Slack
// DM): a name and a destination answer both.
func (r *Registry) Deliveries() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.order))
	for _, name := range r.order {
		if s := deliverySurface(r.byName[name]); s != "" {
			out[name] = s
		}
	}
	return out
}

// MCPDelivery is where a call to one of server's tools delivers, by the
// predicate the registry answers with ([deliverySurface]): the server, unless
// the tool is proven read-only.
//
// FOR A TOOL NO REGISTRY HERE HOLDS: one only another node's instance of a
// per-agent server lists, whose catalogue row must say what a registry
// holding it would, rather than a second reading of its hints.
func MCPDelivery(server string, ann Annotations) string {
	return deliverySurface(Entry{Origin: mcp.Origin(server), Annotations: ann})
}

// deliverySurface is the one predicate both the registry and a snapshot answer
// with, so a tool cannot deliver through one view and not the other. It
// returns "" for a tool that reaches nobody.
func deliverySurface(e Entry) string {
	if server, fromMCP := e.FromMCP(); fromMCP {
		if mcp.ReadOnlyProven(e.Annotations) {
			return ""
		}
		// THE SERVER IS THE SURFACE. Nothing else about an MCP tool says
		// where its call lands, and the server name is already the
		// vocabulary the rest of the company uses for that vendor — it
		// keys `role.mcp_env`, and it is what an inbound notification
		// reports as its source.
		return server
	}
	return e.Surface
}

// presumedWrite reports whether e delivers by [deliverySurface]'s fail-closed
// default alone: an MCP-served tool that no hint marks as a read or as a
// write, its server's or an operator's, so the fence counts its call a write
// though nothing says it is one.
//
// A HINT MARKS A WRITE when it is `read_only: false`, or `destructive: true`.
// `destructive: false` alone marks neither: it says only that whatever the
// tool changes it does not destroy, and a read-only tool may carry it.
// [mcp.RiskOf] reads it as a write that only adds, since it asks how much a
// call may change and errs toward more; this asks whether a turn may be told
// it wrote, and one that only searched, told so, argues with the correction.
func presumedWrite(e Entry) bool {
	_, fromMCP := e.FromMCP()
	return fromMCP && e.Annotations.ReadOnly == mcp.Unknown && e.Annotations.Destructive != mcp.Yes
}

// KnownReads returns the names POSITIVELY annotated read-only.
//
// Positively is the operative word and the reason this is not a filter over
// "not a write": an unannotated tool is not a known read, and treating unknown
// as read exempts most of a fresh MCP server from the delivery fence.
func (r *Registry) KnownReads() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for _, name := range r.order {
		if r.byName[name].Annotations.ReadOnly == mcp.Yes {
			out = append(out, name)
		}
	}
	return out
}

// KnownOpenWorld returns the names POSITIVELY annotated open-world: the tools
// whose own annotations say they reach entities outside this process.
//
// The same positive rule as KnownReads, in the opposite direction. Unknown is
// not open-world, so this OVER-reports nothing and UNDER-reports a server that
// annotates nothing: the right asymmetry for "can we PROVE this left the
// engine", where a false positive would discard work that never went anywhere.
func (r *Registry) KnownOpenWorld() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for _, name := range r.order {
		if r.byName[name].Annotations.OpenWorld == mcp.Yes {
			out = append(out, name)
		}
	}
	return out
}

// ForOrigin returns a view whose Register calls all carry one origin.
//
// The registrant does not have to repeat itself, and — more to the point —
// cannot get it wrong: an extension handed the bare registry could register
// under "builtin" by omission, and the whole grammar exists to stop exactly
// that reading.
func (r *Registry) ForOrigin(origin string) *OriginView { return &OriginView{reg: r, origin: origin} }

// OriginView is a registry view bound to one origin.
type OriginView struct {
	reg    *Registry
	origin string
}

// Register adds a tool under this view's origin.
func (v *OriginView) Register(tool Callable) error { return v.reg.Register(tool, v.origin) }

// RegisterWith adds a tool with annotations under this view's origin.
func (v *OriginView) RegisterWith(tool Callable, ann Annotations, opts ...Option) error {
	return v.reg.RegisterWith(tool, v.origin, ann, opts...)
}

// Unregister removes every tool this view registered.
func (v *OriginView) Unregister() []string { return v.reg.UnregisterOrigin(v.origin) }

// Snapshot is an immutable view of the registry, taken once.
//
// A turn reads the catalogue on every round and a server restarting mid-turn
// would otherwise change what a phase is judged against between the call and
// the gate. Taking one snapshot per phase is what makes "the surface Execute
// reported" a fact rather than a moving target.
type Snapshot struct {
	entries []Entry
	byName  map[string]Entry
}

// Snapshot takes one.
func (r *Registry) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s := Snapshot{
		entries: make([]Entry, 0, len(r.order)),
		byName:  make(map[string]Entry, len(r.order)),
	}
	for _, name := range r.order {
		e := r.byName[name]
		s.entries = append(s.entries, e)
		s.byName[name] = e
	}
	return s
}

// Lookup returns one entry from the snapshot.
func (s Snapshot) Lookup(name string) (Entry, bool) { e, ok := s.byName[name]; return e, ok }

// ArgsOf is a call to name's arguments in the canonical form its tool reads
// ([ArgsOf]): the one rule a surface over this snapshot reads a call by
// ([Surface.ArgsOf]). A name the snapshot does not hold keeps them as sent;
// nothing reads them but the ledger's refusal.
func (s Snapshot) ArgsOf(name string, raw map[string]any) toolargs.Args {
	e, known := s.Lookup(name)
	if !known {
		return toolargs.Of(nil, raw)
	}
	return ArgsOf(e.Tool, e.thirdParty(), raw)
}

// Names returns every name in the snapshot, in registration order.
func (s Snapshot) Names() []string {
	out := make([]string, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, e.Name())
	}
	return out
}

// Deliveries maps the snapshot's names that reach somebody outside the turn to
// the surface they reach — the same predicate [Registry.Deliveries] answers.
func (s Snapshot) Deliveries() map[string]string {
	out := make(map[string]string, len(s.entries))
	for _, e := range s.entries {
		if surface := deliverySurface(e); surface != "" {
			out[e.Name()] = surface
		}
	}
	return out
}

// MCPNames returns the MCP-served names in the snapshot.
func (s Snapshot) MCPNames() []string {
	var out []string
	for _, e := range s.entries {
		if _, ok := e.FromMCP(); ok {
			out = append(out, e.Name())
		}
	}
	return out
}

// MCPServers returns the distinct MCP server names in the snapshot, sorted.
//
// The SERVERS rather than their tools, which is the vocabulary a tool-skill
// trigger is written in: an operator documents "how we use GitHub", not each
// of the forty tools that server publishes.
func (s Snapshot) MCPServers() []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range s.entries {
		if server, ok := e.FromMCP(); ok && !seen[server] {
			seen[server] = true
			out = append(out, server)
		}
	}
	slices.Sort(out)
	return out
}

// KnownReads returns the positively read-only names in the snapshot.
func (s Snapshot) KnownReads() []string {
	var out []string
	for _, e := range s.entries {
		if e.Annotations.ReadOnly == mcp.Yes {
			out = append(out, e.Name())
		}
	}
	return out
}

// KnownOpenWorld returns the positively open-world names in the snapshot.
// See [Registry.KnownOpenWorld] for what "positively" buys.
func (s Snapshot) KnownOpenWorld() []string {
	var out []string
	for _, e := range s.entries {
		if e.Annotations.OpenWorld == mcp.Yes {
			out = append(out, e.Name())
		}
	}
	return out
}

// PresumedWrites returns the snapshot's names that deliver by
// [deliverySurface]'s fail-closed default alone ([presumedWrite]): MCP-served
// tools that no hint marks as a read or as a write. A turn told what it did
// hears such a call named as one the engine cannot tell from a write, never as
// a write.
func (s Snapshot) PresumedWrites() []string {
	var out []string
	for _, e := range s.entries {
		if presumedWrite(e) {
			out = append(out, e.Name())
		}
	}
	return out
}

// Entries returns every entry in the snapshot.
func (s Snapshot) Entries() []Entry { return slices.Clone(s.entries) }

// Without returns a snapshot that does not carry the named entries; a name it
// does not hold is ignored.
//
// A COPY, for [Snapshot.With]'s reason, and THE WAY A PHASE IS KEPT FROM A
// TOOL: a surface runs a person's approved call of anything its snapshot
// resolves ([Surface.RunApproved]), and skill triggers read the whole
// snapshot, so a tool left off a phase's active list alone is still held.
func (s Snapshot) Without(names ...string) Snapshot {
	out := Snapshot{
		entries: make([]Entry, 0, len(s.entries)),
		byName:  make(map[string]Entry, len(s.byName)),
	}
	for _, e := range s.entries {
		if slices.Contains(names, e.Name()) {
			continue
		}
		out.entries = append(out.entries, e)
		out.byName[e.Name()] = e
	}
	return out
}

// With returns a snapshot carrying one additional entry.
//
// A COPY, because the extra tool is per-phase state: the executor's
// submission tool and the reviewer's are different objects belonging to
// different phases of one turn, and registering either into the shared
// registry would leave it visible to the other or, worse, to the next turn,
// still holding the last one's answer.
//
// A name already in the snapshot is refused for the same reason Register
// refuses it: silently shadowing a real tool with a phase-local one means the
// model's call reaches something other than what the catalogue described.
func (s Snapshot) With(e Entry) (Snapshot, error) {
	if e.Tool == nil || e.Name() == "" {
		return Snapshot{}, fmt.Errorf("tools: cannot add an unnamed tool to a snapshot")
	}
	if _, dup := s.byName[e.Name()]; dup {
		return Snapshot{}, fmt.Errorf("tools: %q is already in the snapshot", e.Name())
	}
	out := Snapshot{
		entries: append(slices.Clone(s.entries), e),
		byName:  maps.Clone(s.byName),
	}
	if out.byName == nil {
		out.byName = map[string]Entry{}
	}
	out.byName[e.Name()] = e
	return out, nil
}

// Innermost is c with every wrapper a registration put around it removed (a
// wrapper names what it wraps by Unwrap), so a caller can ask the tool itself
// what it declares beside Callable.
func Innermost(c Callable) Callable {
	for {
		w, ok := c.(interface{ Unwrap() Callable })
		if !ok {
			return c
		}
		c = w.Unwrap()
	}
}
