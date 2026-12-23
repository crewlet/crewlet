// Package prompts builds the per-phase system prompts a turn runs on.
//
// Each phase gets only what it needs. Org-config context (mission / vision /
// policies / role profile / unit context / team roster) renders directly into
// the executor's prompt from the in-memory org chart — no DB seed step, no
// per-turn knowledge round-trip. Static org config is in the prompt, and the
// team knowledge base is the executor's to search; the harness's own memory is
// the seat's only memory, which the executor's `## Your memory` says what to
// save in (ADR-0211).
//
//   - Executor — identity + role profile + unit context + org mission/vision +
//     full policies + roster (team-member profiles for leads, for as many
//     reports as the ONE roster allowance pays for; then names; then a line
//     naming the tool that finds the rest — see rosterAllowanceTokens, the
//     only budget in this package the prompt itself enforces) + the
//     executor's contract + prefetch blocks. No tool list: every tool it
//     holds reaches its harness over the bridge. No tool-skills catalogue:
//     its harness is handed its skills as its own, and lists them itself
//     (internal/agent/runner, handedskills.go).
//   - Review — one-line identity + the rules that decide its decision + the
//     round's evidence + the skills scoped to review. No policies, no
//     roster: the reviewer judges one round's record and needs nothing else.
//
// # The engine states only what the model cannot know
//
// A seat's phase runs inside a vendor's harness, whose own harness and
// whose model already know how to be an agent. So the prompt carries what
// nothing else can: the seat's identity and chart, the company's own words,
// what the engine prefetched for this turn, and the phase's contract — and
// each rule once. A tool's semantics are its description and a field's are
// its schema, both of which reach the model with the tool on every round, so
// a rule about a tool or a field lives there and not here as well. The
// executor is the harness's own agentic run in a box, its seat's tools reaching
// it over the tool bridge; every other phase is the same harness's own loop on
// this host, its tools reaching it as one MCP server. The one protocol fact
// no harness can teach — that the harness's final text reaches nobody, so an
// action is a tool call and prose performs nothing — is stated here, once.
// Generic agent behaviour, worked examples and restated emphasis are
// not: a second copy of a rule is two texts that drift, and a model reads
// whichever it saw last. No tool a phase holds is listed: each reaches the
// harness defined in full over the tool bridge.
//
// Two prompts, not three: the frame that decides is the frame that acts, so
// the identity scaffold is sent once and not twice with one thrown away
// between.
//
// A section that sends a seat to a tool renders only where the seat holds
// EVERY tool its claims rest on (the executor's code sections, gated on
// [CodeHistoryTools], [CodeSearchTools], [CodeWriteTools] and
// [CodeMergeTools], which internal/agent/builtin's tests hold to what it
// registers). Code history is read on the server and not from a clone, a
// Gitlet repository being cloned blobless, so it is for building and not for
// answering questions. A server-keyed tool skill fires on the servers the
// registry holds a tool of, never on the keys of mcp_env, which name
// credentials.
//
// # Prompt text is behaviour
//
// The prose was tuned against observed model behaviour, and nearly every rule
// left in it is a production failure that already happened once — the
// comment beside each says which. A reworded sentence is therefore a
// behaviour change, made deliberately: with the tests that pin what it must
// still say, the docs that describe it, and a reason a reviewer can weigh.
// What no test here can show is how a model reads the new words, so a change
// says in its own record what it expects and why.
//
// # What a run is told of the memory it was laid
//
// [MemoryOfRun] is the brief's, added by the launch once it has read the
// seat's memory (sandbox.HarnessMemory.Note). A turn's prompts are published
// before that, so the one on a run's record does not show it.
//
// # Byte-stability across rounds
//
// A phase's system prompt must be byte-identical on round 1 and round 9 of the
// same phase, because the provider's prompt cache keys on the prefix and a
// single changed byte costs the full uncached rate for every remaining round.
// Two rules keep that true, and both are structural rather than checked at
// runtime:
//
//  1. Every builder is a pure function of its inputs, and the inputs are
//     frozen at turn start. Nothing here reads a clock, a counter, or the
//     process environment on its own.
//  2. Anything that GROWS as a phase loops — the prior-work ledger — rides the
//     user message ([BuildPhaseUserMessage]), never a system prompt; and so
//     does how the conversation's earlier turns ended, which is the turn's
//     and not the seat's.
//
// Assembly is deterministic for the same reason: map iteration order is not,
// so every set that reaches a prompt (the role's MCP servers, the matched
// skills) is sorted before it is rendered.
//
// # Every builder returns its outline beside its text
//
// A builder returns a [Prompt]: the text, and the sections it was assembled
// from — a stable key, a title and a byte length each, tiling the text exactly
// (see [Prompt] for the invariants). The phase record publishes both, so a
// reader shows a prompt as the parts this package appended rather than
// guessing them from the text's `##` lines, which embedded content — a
// trigger's body, a quoted reply, review evidence — brings with it. The
// [Builder] records a boundary where a part is appended and never changes a
// byte of the join, because the text is the cache key and the behaviour.
//
// A kept session its job went on past is told [SavedSession] in place of
// [InterruptedSession]: it was saved while its run still worked, when, and that
// the run went on after it, so it ends where it was saved and not where the run
// stopped, and what the run did beyond the calls told after it is in no record.
package prompts

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/org"
)

// Phase names the pass a prompt is built for. The values are the ones an
// operator writes in a tool skill's `phases:` list, so they are wire strings,
// not an internal enum.
type Phase string

// The two passes a prompt is built for, the turn's own.
//
// `execute` keeps its wire string although the pass also decides: operators
// wrote it in every tool skill's `phases:` list, and a rename would silently
// stop matching them. The set an unknown value is refused against is
// [github.com/crewlet/crewlet/internal/agent/skills].ParsePhases.
const (
	PhaseExecute Phase = "execute"
	PhaseReview  Phase = "review"
)

// Seat is the narrow, prompt-facing view of the agent a prompt is built for:
// a chart and a seat within it.
//
// Not the full agent definition (LLM keys, budgets, tool wiring): a builder
// that could reach those would eventually render one, and what can change a
// cached prefix must stay small. Org and Role are both required; a Seat
// missing either renders its identity sections empty rather than panicking,
// since the phase contract alone is still a usable prompt.
type Seat struct {
	Org  *org.Organization
	Role *org.Role

	// Env resolves the ${VAR} references a human teammate's contact
	// identities may carry. Nil reads the process environment, matching
	// [org.HumanContact.ResolvedIdentities]; a field so a test need not touch
	// the environment the binary's other tests share.
	Env org.EnvLookup

	// Withheld reports whether a human seat's contact identities are
	// withheld (holder suspended, retired or removed), by the directory read
	// the party registry was built from (turnctx.Turn.Withheld). A withheld
	// seat renders no identity, or an agent would DM somebody the company
	// off-boarded. Nil withholds nothing.
	Withheld func(handle string) bool

	// Chatlet says the company runs the engine's own chat
	// (`chat.backend: chatlet`), where every seat, a person's included,
	// answers to its HANDLE (`@jane`, `send_dm`) with no vendor account
	// behind it. So a human report with no contact identity is still
	// reachable there. A bool, since reachability by handle is all this
	// package asks of the backend.
	Chatlet bool
}

// withholds is [Seat.Withheld], nil-safe.
func (s Seat) withholds(handle string) bool {
	return s.Withheld != nil && s.Withheld(handle)
}

// ok reports whether this seat can render identity at all.
func (s Seat) ok() bool { return s.Org != nil && s.Role != nil }

// manager, reports and unit are the chart walks the sections need, each
// nil-safe.

func (s Seat) manager() *org.Role {
	if !s.ok() {
		return nil
	}
	return s.Org.Manager(s.Role)
}

func (s Seat) reports() []*org.Role {
	if !s.ok() {
		return nil
	}
	return s.Org.Reports(s.Role)
}

func (s Seat) unit() *org.Unit {
	if !s.ok() {
		return nil
	}
	return s.Org.UnitFor(s.Role)
}

// Skill is one entry in the reviewer's tool-skill catalogue. It has no body:
// a catalogue names a skill, never inlines one.
type Skill struct {
	// Key names the skill, and is the sort key that fixes catalogue order.
	Key string

	// Summary is the one-line gloss. It may carry ${VAR} references and be
	// a multi-line YAML literal; the catalogue renders and flattens it.
	Summary string
}

// Surface is the tool surface a phase will actually have. It scopes which
// skills the catalogue offers: a skill for a tool the phase cannot call is
// noise.
//
// MCPServers is the servers the seat's tool registry holds a tool of
// ([github.com/crewlet/crewlet/internal/tools.Snapshot.MCPServers]), the set
// the skill guard arms its server triggers against, so the prompt offers
// exactly the skills the guard enforces. NEVER the keys of the seat's
// mcp_env: those name credentials, not reachable servers (a shared server
// needs no block; a vendor's block or a disabled server's has no server).
type Surface struct {
	Tools      []string
	MCPServers []string
}

// SkillCatalogue is the narrow view of the engine's tool-skill registry that
// prompt assembly needs: which skills fire for a phase's surface, and how a
// ${VAR} reference inside one renders.
type SkillCatalogue interface {
	// SkillsFor returns the skills whose trigger fires for surface and
	// whose phases include phase, in an order skillCatalogue does not trust.
	SkillsFor(phase Phase, surface Surface) []Skill

	// Render substitutes the registry's ${VAR} variables (operator-defined
	// facts such as a tenant URL) in text.
	Render(text string) string
}

// skillCatalogueHeader is the catalogue's header. The reviewer is the one
// phase whose prompt lists the company's skills, and it has no
// load_tool_skill: it weighs the work against them rather than loading one.
const skillCatalogueHeader = "\n## Tool skills" +
	"\nHow this company uses specific tools and MCP servers, one line per " +
	"skill: weigh the work you are reviewing against these conventions."

// skillCatalogue is the review phase's one-line-per-skill catalogue section
// for surface, heading first, or nil when no skill fires. Bodies are never
// inlined. Review enforces nothing, so a required skill renders unmarked; the
// executor's skills are its harness's own (internal/agent/runner,
// handedskills.go).
func skillCatalogue(cat SkillCatalogue, surface Surface) []string {
	if cat == nil {
		return nil
	}
	skills := cat.SkillsFor(PhaseReview, surface)
	if len(skills) == 0 {
		return nil
	}
	// Sorted here, not trusted from the catalogue: byte-stability is this
	// package's promise (package doc, "Byte-stability across rounds").
	skills = slices.Clone(skills)
	slices.SortFunc(skills, func(a, b Skill) int { return strings.Compare(a.Key, b.Key) })
	parts := []string{skillCatalogueHeader}
	for _, skill := range skills {
		// Rendered, then whitespace-collapsed, so a multi-line YAML literal
		// stays one bullet and a ${var} appears substituted.
		summary := strings.Join(strings.Fields(cat.Render(skill.Summary)), " ")
		parts = append(parts, "- `"+skill.Key+"` — "+summary)
	}
	return parts
}
