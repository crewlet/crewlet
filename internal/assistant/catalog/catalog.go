// Package catalog is the Dashboard Assistant's tool catalogue: the generic API
// tools, the curated writes, and the descriptor each tool the model is offered
// is built from.
//
// # The person's whole API, read through one tool
//
// The assistant may do with the API whatever its person may (ADR-0052's
// parity, the human-only list aside): the generic tools ([DescribeAPITool],
// [ReadAPITool], [ProposeAPIChangeTool]) name any route of the table the API
// binds ([API.Bind]) and are decided by that route, as the person. Every read
// is [ReadAPITool]'s. The curated writes are shortcuts onto the changes a
// question most often needs, each with a schema and a preview of its own; the
// [Exposure] rows say which surface each is built on, and the walks beside the
// engine metadata (the registry, the operator catalogue, the API's route
// table) hold every row to a surface this build serves.
//
// # Only what the person can take now is offered
//
// A tool the person could not take is not offered at all, so the model cannot
// be talked into trying it: reads by their question's posture against the
// person's grants, writes by the viewer's `acts`. Offering is a filter and
// never authority; every call is still decided by the route it sends, as the
// person (internal/assistant/exec).
//
// # No tool names who acts
//
// No schema here has an argument naming the company, a principal, an actor,
// a login, an operation id or an operator: identity is the forwarded grant and
// nothing else. An argument naming a person or a seat names the SUBJECT of a
// read the authority table then decides, never "act as".
//
// # One place shapes what the model reads
//
// [Shape] is the whole path from a read's answer to the two things made of it:
// every string through redact.Secrets, the card by the tool's declared spec
// (internal/assistant/cards), and a summary of whole rows within
// cards.ModelBytes with the fence included, fenced under the turn's boundary
// with the tool's Source and Trust where the answer carries text somebody
// wrote (ADR-0040) and with every marker defused where it does not. A second
// copy of any step elsewhere is a step that can be skipped.
//
// # Names resolve to keys before anything is built
//
// A person names a seat, a unit, a project or a space by its name, and a route
// takes its key. A tool declares the arguments that name one ([Tool.Names]),
// and [Resolver.Resolve] replaces a name with the key, reading each directory
// through the turn's grant, before a read is sent or a write is previewed
// (names.go). It never decides access: a directory the person cannot read
// resolves nothing, and the route decides the value as written. The call is
// held to its schema in the same pass ([Resolver.Prepare]), and every fault
// of both, every name it cannot place included, is one refusal (ADR-0059). A
// read keeps a key-shaped value it cannot place (a removed seat still has
// turns) for the route to decide.
//
// # A write is previewed from the object as it is now
//
// Every write and page action carries its Preview (internal/assistant/proposal):
// the object read through the turn's grant, the change rows, the revision it
// binds and the exact request the approval sends, which is the one the tool
// builds. [Revision] re-reads a recorded revision, so an approval refuses a
// change prepared against a version the object has left.
//
// # A generic call names a route, never a URL
//
// A call names a route of the table the API binds once built ([API.Bind]):
// each wildcard is one escaped segment, a dot segment is refused, a verb on
// authz's human-only list is left out, and the request is held to the table
// again before it is sent. The table is a filter; the route's own row and the
// grant decide every call. [ProposeAPIChangeTool] is always a proposal.
// [DescribeAPITool] answers from the API reference
// the binary embeds, which internal/api's walk holds to the route table both
// ways. A generic preview (apipreview.go) merges a PATCH onto the
// representation the path serves (RFC 7396), shows only the fields that move
// and binds the change to a strong entity tag or version field the approval
// re-reads.
//
// # A change is named for what it does
//
// The title is read off the same diff the card shows, in the words a person
// uses for the route family (actions.go), never the route pattern or an opaque
// id. A generic request is titled from its path, not the reference's prose
// ([RequestTitle]). A record is named by its name, read through the grant,
// else by a key a person types. A POST is titled by what its route declares
// (authz.Policy.Effect) and one that declares nothing is never a card. A
// change a verb nothing undoes decides (authz.IrreversibleOf) is destructive
// whatever its method and says what goes. The request and its redacted body
// are technical details for an approver holding Admin, never rows. A call a
// curated write makes is refused on the act route, naming that write, whose
// preview reads what the tool changes. internal/api's walk previews every
// write route with every id a UUID and refuses one in a card's words.
//
// # Curated tools: names, tiers and pages
//
// A curated write's act tool is named by its verb: the authority table names
// a verb after the tool, and the tool's owner is a package the assistant may
// not reach, so the verb is the one spelling the catalogue can read. A
// tool's name is the assistant's own word, recorded on steps and proposals,
// so the few that are also an engine tool's name are declared once in
// toolnames.go, the file internal/toolname's walk exempts. A tier is derived
// (R3 for a human-only, step-up or destructive verb) and a row may not lower
// it. A read is ONE PAGE and takes no cursor: a second page would be a read
// titled as the first, which the drawer keeps once. A read's [Tool.Scope]
// is carried by its step and its card so two reads of one tool never look
// like one. Every page action is held, before any card, to the arguments its
// screen declares in the page context.
//
// # Chat rooms
//
// A room is keyed by its name with its "#", is a record a brief's row may cite
// by id or name, and is read one at a time through its own read, never a
// list, since a name reaches every room the person may read and the rail only
// those they are in. A card binds the room as shown, never its revision,
// which every message moves, or the message's position. A room's whole
// membership is the members it adds and removes, and a removal the call does
// not name in `removes` is refused. A card that takes something away leads
// with what goes.
package catalog

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// As is how a curated tool is built on one surface.
type As string

const (
	// AsReadTool is a surface a curated read tool reads (risk tier R0).
	AsReadTool As = "read_tool"
	// AsWriteTool is a surface a curated write tool proposes on, its call
	// becoming a proposal the person approves (R2 or R3).
	AsWriteTool As = "write_tool"
	// AsPreviewRead is a question read only by the named write tool's
	// preview, or an approval's re-read of the revision that preview
	// recorded (a person's tracker record, which a priority change is bound
	// to).
	AsPreviewRead As = "preview_read"
)

// Ases are the three, in declaration order.
var Ases = []As{AsReadTool, AsWriteTool, AsPreviewRead}

// Valid reports whether a is a decision this build knows.
func (a As) Valid() bool { return slices.Contains(Ases, a) }

// Exposure is one curated tool's surface. It names the surface by the
// identifier the engine already uses for it, exactly one of Question, Tool and
// Route.
type Exposure struct {
	// Question is a registry question's name.
	Question string
	// Tool is an operator catalogue tool's name.
	Tool string
	// Route is a route's pattern, "METHOD /path".
	Route string
	As    As
	// Name is the curated tool built on the surface.
	Name string
}

// Tier is a tool's risk, DERIVED rather than chosen: R3 when its verb row is
// human-only, asks a step-up, or its tool is destructive beyond the caller's
// own record; R2 for any other write; R1 for a page action; R0 for a read. A
// table row may not state a tier lower than the derivation.
type Tier string

const (
	// TierRead is a read (R0): sent at once, through the turn's read grant.
	TierRead Tier = "R0"
	// TierPageLocal is a page action (R1): a change to the screen the
	// person has open, applied by the page itself.
	TierPageLocal Tier = "R1"
	// TierReversible is any write that is not consequential (R2).
	TierReversible Tier = "R2"
	// TierConsequential is a write whose verb row is human-only or asks a
	// step-up, or whose tool is destructive beyond the caller's own record
	// (R3).
	TierConsequential Tier = "R3"
)

// Tiers are the four, lowest first.
var Tiers = []Tier{TierRead, TierPageLocal, TierReversible, TierConsequential}

// Valid reports whether t is a tier this build knows.
func (t Tier) Valid() bool { return slices.Contains(Tiers, t) }

// Kind is how a tool's call is carried out.
type Kind string

const (
	// KindRead is sent at once, through the grant, and its answer fenced
	// and carded.
	KindRead Kind = "read"
	// KindWrite is never sent by the turn: it becomes a proposal, and the
	// approval sends it under an exec grant.
	KindWrite Kind = "write"
	// KindPageAction becomes a proposal the page applies.
	KindPageAction Kind = "page_action"
	// KindNavigate builds an open in app card and sends nothing.
	KindNavigate Kind = "navigate"
	// KindOutside builds an open outside card ([OpenOutsideTool]): a place
	// that takes a value of the company's reads the places route as the
	// person, and the vendor's home sends nothing.
	KindOutside Kind = "outside"
	// KindPlan builds a setup plan card from the setup's own answer, read
	// as the person ([StartSetupPlanTool]); it sends nothing.
	KindPlan Kind = "plan"
	// KindDocs answers from the engine's own API reference and the route
	// table the API bound, and sends nothing ([DescribeAPITool]).
	KindDocs Kind = "docs"
	// KindBrief is a brief turn's answer ([BriefTool]): the engine checks it,
	// resolves every record it cites as the person, and draws it as a brief
	// card. It sends nothing of its own and writes nothing.
	KindBrief Kind = "brief"
	// KindBrowser is a call into the person's desktop browser ([BrowserTools]),
	// made by the tab holding the turn's scope and reported back; it writes
	// nothing to the company (ADR-0186).
	KindBrowser Kind = "browser"
	// KindRecall answers from the turn's own conversation, read as its owner
	// through the engine's own record, and sends nothing ([RecallTool]).
	KindRecall Kind = "recall"
)

// Kinds are the ten, in declaration order.
var Kinds = []Kind{KindRead, KindWrite, KindPageAction, KindNavigate, KindOutside, KindPlan, KindDocs,
	KindBrief, KindBrowser, KindRecall}

// Valid reports whether k is a kind this build knows.
func (k Kind) Valid() bool { return slices.Contains(Kinds, k) }

// Trusted is what a read's TrustOf decides: the answer's trust and, where it
// can tell, the surface its outside text came from, which a later proposal
// names (D25). The model's fence keeps the tool's own Source.
type Trusted struct {
	Trust  provenance.Trust
	Source provenance.Source
}

// Tool is one tool the model may be offered.
type Tool struct {
	// Name is the model-facing name, snake_case.
	Name string
	// Description is what the model reads about it.
	Description string
	// Phrase completes "You do not have permission to ..." in a refusal
	// card ("file tasks"), so the sentence is never model text.
	Phrase string
	// Parameters is the call's JSON Schema; an argument it does not declare
	// is refused before anything is sent.
	Parameters map[string]any
	Kind       Kind
	Tier       Tier
	// Routes are every guarded route the call may be sent to, each
	// "METHOD /pattern" as the API mounts it; Build picks one by the
	// call's arguments and sends nothing else. A write's is only
	// `POST /operator/act/{tool}`, with Act as the tool.
	Routes []string
	// Act is the operator catalogue tool a write executes as.
	Act string
	// Apps are the apps a card built from this tool's answer needs, so a
	// stored card is withheld from a person who no longer holds one.
	Apps []iam.Grant
	// Fence marks an answer that carries text somebody else wrote, fenced
	// under the turn's boundary before the model reads it (ADR-0040), with
	// Source and Trust as its label.
	Fence bool
	// Source is the surface a read's answer is labelled as in its fence:
	// provenance.SourceAPIAnswer for every route's answer.
	Source provenance.Source
	// Trust is how far the model may rely on a read's answer: the least
	// its writers earn. Colleague where every text the card carries was
	// written by the company's own principals (agents and people alike,
	// by provenance.TrustForHosted, the one rule for a surface the engine
	// hosts); external where it originates outside the company. On a write,
	// the trust of what its request answers, which the turn its approval
	// resumes reads; empty is the engine's own records, by the hosted rule.
	Trust provenance.Trust
	// TrustOf, for a read whose answer may or may not carry text from
	// outside the company, decides the answer's trust from what it holds
	// (a row's origin, the backend that answered) or the call that asked
	// it (the route a generic read named), in place of Trust, and names the
	// surface such text came from where it can tell ([Trusted]).
	TrustOf func(args Args, answer any) Trusted
	// AppsOf, where set, are the apps one call's answer drew on, in place of
	// Apps: a generic read's, by the route it names.
	AppsOf func(args Args) []iam.Grant
	// Infer marks a read whose card is drawn from the answer's own shape
	// ([cards.Infer]) rather than a declared spec, and whose model text is
	// the answer itself, redacted, fenced and cut: a generic read, whose
	// route the catalogue holds no spec for ([ReadAPITool]).
	Infer bool
	// Title is an inferred read's card title where its call names no route
	// (a curated read of an answer with no fixed shape).
	Title func(args Args) string

	// PerTurn is the most calls of the tool one turn makes; zero is no bound.
	PerTurn int
	// Label renders the step's sentence from the call's safe arguments.
	Label func(args map[string]any) string
	// Scope is what the call's arguments narrowed a read to, in a few words
	// a person reads ("last 14 days", "urgent, due in the next 7 days"),
	// or "" for a call that narrowed nothing. The step's label and the
	// card's title both carry it ([Tool.StepLabel], [Shape]), so two reads
	// of one tool with different arguments never look like one read drawn
	// twice.
	Scope func(args Args) string
	// Room, for a read of one chat room, is the argument that names the
	// room: the step and the card's title say where the read is, before the
	// rest of its scope, as the turn says the room ("in #launch", "with Ada
	// Lovelace", [cards.Options.Room]). A room named by its id says nothing a
	// person reads, and a direct conversation has nothing else to be named
	// by, so two conversations read by their ids are two titles.
	Room string
	// Names are the arguments that name a seat, a unit, a project or a
	// space, each by its directory: the call takes the record's key or its
	// name, one or a list of them (the people a direct message goes to, a
	// room's members), and the turn resolves a name to the key before the
	// request or the preview is built ([Resolver.Resolve]).
	Names map[string]Directory
	// Build turns the call's arguments into the one request it sends, on
	// one of Routes. Call it through [Tool.Request], which checks the
	// arguments against the schema first and the request against Routes
	// after.
	Build func(args map[string]any) (exec.Request, error)

	// Cards are how a read's answer becomes a card: the one spec under "".
	Cards map[string]cards.Spec
	// Destructive is the act tool's own MCP hint (internal/agent/builtin's
	// annotations), stated here because this package may not import the
	// builtins; the catalogue walk holds it to the hint, and it is one of
	// the three inputs a write's tier is derived from.
	Destructive bool
	// ChangesVisibility marks a write that changes who can see something (a
	// share, an unshare) or puts something in front of people (every chat
	// write, read by whoever reads its room): its preview must name the
	// audience (D09), which proposal.Preview.Check holds when told so.
	ChangesVisibility bool

	// Preview is a write's or a page action's preview: what the call would
	// change, read from the object as it is now, and the exact request
	// the approval sends (internal/assistant/proposal).
	Preview proposal.Previewer

	// Routed marks a write that executes on whichever route its call names
	// ([ProposeAPIChangeTool]): it names no act tool, its preview names the
	// verb per call ([proposal.Preview.Act]), and it is offered to everybody
	// the generic tools are, every call decided by its route as the person.
	Routed bool

	// Docs answers a [KindDocs] call from the reference and the route table.
	Docs func(args Args) (string, error)

	// Composes marks a plan tool that sends nothing itself: each step it
	// binds is read by the tool of its own kind, as the person, and a change
	// is prepared through its own write tool.
	Composes bool

	// Receipt, for a write whose result is no task, is what its applied card
	// says and where it takes the person who approved it ([wire.Receipt.Open]):
	// from the target its card named and what the act tool said it did. Nil for
	// any other write, whose receipt names the task it is about.
	Receipt func(target string, did any) wire.Receipt

	// StepUp reports a call whose effect asks the approver to confirm who
	// they are on top of whatever the verb's own row asks: a share to the
	// whole company (D09). Nil asks nothing more. The approval asks the
	// verb's row (authz.RecencyOf) as well, always.
	StepUp func(args Args) bool

	// schema is Parameters as this package checks it.
	schema *schema
}

// StepLabel is the sentence the drawer shows for one call of the tool: its
// own [Tool.Label] where it has one, its scope after it as o says it
// ([Tool.ScopeOf]), and otherwise a sentence from what the catalogue already
// says of it, never its model-facing name. A write is a
// proposal being prepared, named by the task it touches where the call names
// one; a page action prepares a change to the screen; a link is looked up.
func (t Tool) StepLabel(args map[string]any, o cards.Options) string {
	if t.Label != nil {
		if l := strings.TrimSpace(t.Label(args)); l != "" {
			// A LABEL THAT ALREADY SAYS ITS SCOPE is not told it twice.
			if scope := t.ScopeOf(Args(args), o); !strings.Contains(l, scope) {
				return withScope(l, scope)
			}
			return l
		}
	}
	switch t.Kind {
	case KindWrite:
		if item := Args(args).String("item"); item != "" && len(item) <= nameBytes {
			return "Preparing a change to " + item
		}
		return "Preparing a change for your approval"
	case KindPageAction:
		return "Preparing a change to this screen"
	case KindNavigate:
		return "Finding where to open it"
	case KindOutside:
		return "Finding the vendor's page"
	case KindPlan:
		return "Reading the setup's steps"
	}
	if t.Phrase == "" {
		return t.Name
	}
	return strings.ToUpper(t.Phrase[:1]) + t.Phrase[1:]
}

// ScopeOf is the call's scope: where a read of one room is ([Tool.Room]), as
// o says the room, then what its own [Tool.Scope] says; "" for a tool that
// states neither.
func (t Tool) ScopeOf(args Args, o cards.Options) string {
	room, own := "", ""
	if t.Room != "" {
		room = roomWhere(args.String(t.Room), o)
	}
	if t.Scope != nil {
		own = t.Scope(args)
	}
	return scopeOf(room, own)
}

// withScope is a label or a title with the call's scope after it, the one
// spelling a step and a card share.
func withScope(text, scope string) string {
	if scope == "" {
		return text
	}
	return text + ", " + scope
}

// Check reports what is wrong with a call's arguments, wrapping
// [ErrInvalidArguments]: an argument the schema does not declare, an
// identity argument ([IdentityArguments]), a missing required one, or a value
// of the wrong kind or out of its range. EVERY ONE at once (ADR-0059), so a
// model told its call was refused fixes them all in one attempt.
func (t Tool) Check(args map[string]any) error {
	if t.schema == nil {
		return fmt.Errorf("%w: %s declares no schema", ErrInvalidArguments, t.Name)
	}
	if args == nil {
		args = map[string]any{}
	}
	if found := t.schema.problems(t.Name, args); len(found) > 0 {
		return refusedFor(found)
	}
	return nil
}

// Request is the one request a call sends: its arguments checked, the request
// built, and the request held to one of the tool's Routes, so a Build that
// strayed is refused here rather than sent.
func (t Tool) Request(args map[string]any) (exec.Request, error) {
	if err := t.Check(args); err != nil {
		return exec.Request{}, err
	}
	if t.Build == nil {
		return exec.Request{}, fmt.Errorf("catalog: %s sends no request", t.Name)
	}
	req, err := t.Build(args)
	if err != nil {
		return exec.Request{}, fmt.Errorf("%w: %w", ErrInvalidArguments, err)
	}
	if t.Kind == KindBrowser {
		if req.Method != wire.BrowserMethod || !strings.HasPrefix(req.Path, wire.BrowserActionPath) {
			return exec.Request{}, fmt.Errorf("catalog: %s built %s %s, which is not a browser "+
				"call", t.Name, req.Method, req.Path)
		}
		return req, nil
	}
	if t.Kind == KindPageAction {
		if req.Method != PageMethod || !strings.HasPrefix(req.Path, PageActionPrefix) {
			return exec.Request{}, fmt.Errorf("catalog: %s built %s %s, which is not a page "+
				"action", t.Name, req.Method, req.Path)
		}
		return req, nil
	}
	if _, ok := t.RouteOf(req); !ok {
		return exec.Request{}, fmt.Errorf("catalog: %s built %s %s, which is none of its "+
			"routes %s", t.Name, req.Method, req.Path, words.And(t.Routes))
	}
	return req, nil
}

// RouteOf is the Routes entry req was built on.
func (t Tool) RouteOf(req exec.Request) (string, bool) {
	for _, route := range t.Routes {
		if matches(route, req.Method, req.Path) {
			return route, true
		}
	}
	return "", false
}

// StepRequest is how a step shows the request req makes: its method, and the
// path it was sent to with every wildcard filled in, never its query or its
// body. THE ONE RULE for a step's request, so a step never reads "GET GET
// /worklet/{id}", nor the pattern "GET /query/{what}" for a search that asked
// /query/knowledge: the person reads the request that was made. The path
// carries nothing the step's label does not already name (a task's key, a
// seat's handle, a question's name), each segment escaped as it was sent.
// False where req matches none of the tool's routes, so a request the tool
// could not have built is never shown as one it made.
func (t Tool) StepRequest(req exec.Request) (*wire.StepRequest, bool) {
	if _, ok := t.RouteOf(req); !ok {
		return nil, false
	}
	return &wire.StepRequest{Method: req.Method, Route: req.Path}, true
}

// CardFor is the spec a call's answer is carded by.
func (t Tool) CardFor(Args) (cards.Spec, bool) {
	spec, ok := t.Cards[""]
	return spec, ok
}

// matches reports whether method and path are a request route, "METHOD
// /pattern", serves: each `{name}` a single non-empty segment, a trailing
// `{name...}` the rest.
func matches(route, method, path string) bool {
	m, pattern, ok := strings.Cut(route, " ")
	if !ok || m != method {
		return false
	}
	want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
	for i, segment := range want {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "...}") {
			return i < len(got) && got[i] != ""
		}
		if i >= len(got) {
			return false
		}
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			if got[i] == "" {
				return false
			}
			continue
		}
		if segment != got[i] {
			return false
		}
	}
	return len(got) == len(want)
}

// AppsFor are the apps one call's answer drew on: [Tool.AppsOf]'s where the
// tool has it, else the tool's own Apps.
func (t Tool) AppsFor(args Args) []iam.Grant {
	if t.AppsOf != nil {
		return t.AppsOf(args)
	}
	return t.Apps
}
