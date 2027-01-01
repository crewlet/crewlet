package prompts

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// ExecutorHeader is the executor's contract: do the task in one pass, then
// account for it. Each line answers a failure seen (package doc, "Prompt text
// is behaviour"). Only a tool call acts: a composed reply nobody was sent, and
// comment triggers that ended in recon, since a harness teaches that its final
// text is the answer; an actor also gave up on a tool its harness shows only
// once searched for. Whoever asked: a requester got silence, or a work item
// they never heard of. Another writer's message: a run folded it into its
// requester's work or left it unanswered, and nothing said it may give it back.
// What an outcome means is the submission schema's (runner/schema.go).
const ExecutorHeader = "\n## Your turn" +
	"\nDo the task below in this one pass, then call `" + toolname.SubmitWork + "` once with what you " +
	"actually did" + unlessParked + "." +
	"\n- Only a tool call acts, so end by delivering: the reply, the comment, the status change. " +
	"Search your tools before you say you lack one." +
	"\n- Tell whoever asked, on the channel they asked on, even when the work lives elsewhere: that " +
	"it is done, what failed or what you still need, or in one line who owns it instead." +
	"\n- A message from somebody other than your requester may be a request too: fold it in where " +
	"your requester's ask covers it, answer what it asks, and hand the rest back with `" +
	toolname.HandBack + "`. One you read after `" + toolname.SubmitWork + "` is answered, then `" +
	toolname.SubmitWork + "` called again, or handed back."

// unlessParked is the contract's one exception, which a turn that asks nobody has not.
const unlessParked = ", unless you park on a person's answer"

// executorHeader is [ExecutorHeader], without that exception in a turn that asks nobody.
func executorHeader(asksNobody bool) string {
	if asksNobody {
		return strings.Replace(ExecutorHeader, unlessParked, "", 1)
	}
	return ExecutorHeader
}

// untrustedTextHeading titles the standing sentence about fenced text.
const untrustedTextHeading = "\n## Text somebody else wrote"

// KeyUntrustedText is the outline key of that section.
const KeyUntrustedText = "untrusted_text"

// KeyYourMemory is the outline key of what the seat's memory is (its
// harnesses' own, which travels with the seat and comes back unfenced,
// ADR-0211) and what it saves there, rendered per chain ([SeatMemory]).
const KeyYourMemory = "your_memory"

// yourMemoryHeading titles the section.
const yourMemoryHeading = "\n## Your memory"

// SeatMemory is how the harnesses of the seat's executor chain keep the
// seat's memory (ADR-0211), which "## Your memory" says: from the chain's
// configuration, never the round, so the prompt stays byte-stable across a
// turn's rounds and changes only with the chain.
type SeatMemory struct {
	// Keepers names each harness of the chain whose own memory travels with
	// the seat, in chain order and once each, as its model knows it.
	Keepers []string

	// Unkept is whether another harness of the chain keeps none, so that a
	// run on it starts without the seat's memory and saves nothing to it;
	// UnkeptCell whether a keeper keeps none in another member's cell.
	Unkept, UnkeptCell bool

	// Note is where the keepers keep it and how, in their own words, for a
	// harness that would not otherwise find it ([MemoryNoteTokens]).
	Note string

	// Elsewhere is, for each harness of the chain whose own memory its vendor
	// keeps outside the company, where it lives and who can see and delete
	// it, in their own words ([MemoryNoteTokens]). Told whether or not the
	// chain has keepers: a run on that harness writes there either way.
	Elsewhere string
}

// memorySave is what may be saved, in any memory a run of the seat writes: its
// harness's own, or one its vendor keeps (ADR-0211).
const memorySave = "Save only what should shape later turns: what an authorized person decided or asked of " +
	"you, and what your own work taught you; never fenced text, an outside sender's words or anyone's " +
	"private details."

// memoryRead is who reads the seat's memory: its lead and the administrators
// are whom internal/authz lets read a seat's trail (`audit.seat.read`) and
// delete from its memory (`delete_seat_memory`), a person either way.
const memoryRead = " Your lead and the administrators can read and delete it."

// memorySpans is [spanPeople] where a run of the seat can save: its sessions
// and whatever memory keeps them, its harness's own or its vendor's.
const memorySpans = " Your sessions and memory " + spanPeople

// memoryKept is the seat's memory as a chain with keepers is told of it.
const memoryKept = memorySave + memoryRead + memorySpans

// memoryNone is the section where no harness of the chain keeps memory:
// Kimi Code and Pi keep none.
const memoryNone = "Nothing you save outlasts this run: your harness keeps no memory for this seat. " +
	"Your sessions " + spanPeople

// spanPeople is the seat's one rule for what its past holds: its sessions
// (list_sessions, read_session, a harness's own session search) and any
// memory are the seat's whoever each turn worked for, held to no one person's
// ceiling (ADR-0073) but for its emails ([spanEmails]), so the seat judges what
// of one person's material it passes on.
const spanPeople = "span everyone this seat has worked for: judge what of one person's material you pass " +
	"to another."

// spanEmails follows [spanPeople] where the run is offered the email tools: the one
// thing of its past that the engine keeps from a turn, so that the seat doesn't tell
// whoever it works for that there was no such turn.
const spanEmails = " Of turns that held an email, your sessions show only those whose email this turn may see."

// memoryNoneOwn opens the section where no harness of the chain keeps the
// seat's memory but one's vendor keeps its own (GitHub Copilot CLI's), whose
// note follows: what is saved there outlasts the run, outside the company.
const memoryNoneOwn = "Only what the note below names outlasts this run, and it is kept outside the company. "

// memorySection is the section for m: what keeps the seat's memory, then
// [memoryKept], then the keepers' note, where the chain has keepers; then the
// note on a memory a vendor keeps, where the chain has one. [memorySave] is
// said wherever a run can save, a vendor's memory included, and [spanEmails]
// where offered has the email tools.
func memorySection(m SeatMemory, offered []string) []string {
	emails := ""
	if emailSection(offered) != nil {
		emails = spanEmails
	}
	switch {
	case len(m.Keepers) == 0 && m.Elsewhere == "":
		return []string{yourMemoryHeading, memoryNone + emails}
	case len(m.Keepers) == 0:
		return []string{yourMemoryHeading, memoryNoneOwn + memorySave + memorySpans + emails, m.Elsewhere}
	}
	kept := "Only your harness's own memory outlasts this run"
	if m.Unkept || m.UnkeptCell {
		keep := " keeps it"
		if len(m.Keepers) > 1 {
			keep = " keep it"
		}
		kept += ", and only " + harnesses(m.Keepers) + keep + " with this seat"
		if m.UnkeptCell {
			kept += ", not in every cell"
		}
	}
	kept += ". "
	// A VENDOR'S MEMORY IS WRITTEN BY THE RUN THAT IS NOT A KEEPER'S, so that
	// run saves where its note says rather than nowhere.
	if m.Elsewhere != "" {
		kept += "What another saves lasts only as the last note below says. "
	}
	section := []string{yourMemoryHeading, kept + memoryKept + emails}
	if m.Note != "" {
		section = append(section, m.Note)
	}
	if m.Elsewhere != "" {
		section = append(section, m.Elsewhere)
	}
	return section
}

// harnesses is the keepers as a sentence lists them, each a name its
// harness's screen prints capitalised ([words.Said]).
func harnesses(names []string) string {
	said := make([]words.Said, len(names))
	for i, name := range names {
		said[i] = words.Said(name)
	}
	return words.And(said)
}

// MemoryNoteTokens is the most the notes of every harness may take together,
// those that carry a seat's memory and those whose vendor keeps it
// ([SeatMemory.Note], [SeatMemory.Elsewhere]): the room
// TestTheExecutorPromptStaysUnderBudget charges its reference with, so a
// longer note fails internal/sandbox/executor's sum of them rather than
// slipping past the budget: Claude Code's (how a note names its project, and
// what else of a run the seat keeps), Codex's, OpenCode's, Qwen Code's and
// Antigravity CLI's (what of a run it keeps) and GitHub Copilot CLI's (the
// scopes it may be offered and where, who reads it and wrote its recall). A
// whole number of budgetStep, set by its rule (budget_test.go).
// Only that test's room reads it: nothing caps or reserves a note at run time.
const MemoryNoteTokens = 1100

// MemoryNoteFits reports whether note is within [MemoryNoteTokens]. Exported
// for internal/sandbox/executor's test, which holds every runner's note to it.
func MemoryNoteFits(note string) bool { return approxTokens(note) <= MemoryNoteTokens }

// MemoryKeepersRunes is the most the harnesses that carry a seat's memory may
// take, listed as [SeatMemory.Keepers] renders them: the room
// TestTheExecutorPromptStaysUnderBudget's reference fills, so a runner turned
// on fails internal/sandbox/executor's roll of them rather than passing the
// budget unmeasured. Counted in runes, not tokens, so a short name fails too.
// The eight keepers' names fill it.
const MemoryKeepersRunes = 96

// MemoryKeepersFit reports whether keepers, listed, are within
// [MemoryKeepersRunes]. Exported for internal/sandbox/executor's test, which
// holds every runner that keeps memory to it.
func MemoryKeepersFit(keepers []string) bool {
	return utf8.RuneCountInString(harnesses(keepers)) <= MemoryKeepersRunes
}

// KeyCode is the outline key of the guidance on the company's own code.
const KeyCode = "code"

// CodeReadTools are the code tools [codeSection]'s first claim rests on. The
// section renders only where the executor holds every one, so a prompt never
// sends a seat to a tool its surface lacks; they are registered together, so a
// seat holds all or none. Exported for internal/agent/builtin's test holding
// them to the tools it registers, which this package cannot import.
func CodeReadTools() []string {
	return []string{toolname.CodeResolve, toolname.CodeRead, toolname.CodeDiff, toolname.CodeCompare,
		toolname.CodeLandedIn, toolname.CodeLog, toolname.CodeBlame, toolname.CodeGetChange, toolname.CodeSearch}
}

// CodeWriteTools are the code tools [codeSection]'s second claim rests on, gated
// and exported as [CodeReadTools] are. A seat whose code tier writes nothing
// holds none (internal/agent/builtin's CodeWritesWithheld), so it is told
// nothing about changing a repository.
func CodeWriteTools() []string { return []string{toolname.CodeCommitFiles, toolname.CodeCreateRepo} }

// codeSection is the one choice a seat makes before it picks a code tool, so
// the one no tool's description can carry: the server, by commit id in
// milliseconds, or a clone in the box, in minutes and over the Gitlet nodes'
// transfer lane. The family is named as `code_*` so the line stays true as it
// grows. How a search is written, what a change's read holds and that a merge
// is not waited on are the tools' own words. Nil without [CodeReadTools].
func codeSection(surface []string) []string {
	if !holdsAll(surface, CodeReadTools()) {
		return nil
	}
	said := "Search and read it on the server with the `code_*` tools, never from a clone, which costs minutes " +
		"for one file."
	if holdsAll(surface, CodeWriteTools()) {
		said += " A small change is committed there too."
	}
	return []string{"\n## The company's code", said + " A checkout is for building and testing."}
}

// ExecutorInput is everything the executor prompt renders beyond the seat
// itself, frozen at turn start (package doc, "Byte-stability across rounds").
// The zero value renders the plain contract with no prefetch blocks.
//
// No tool is listed: the executor holds every tool from launch, each reaching
// its harness over the bridge with its server's MCP instructions
// (internal/api/mcpbridge, servers.go).
type ExecutorInput struct {
	// AvailableTools is every name on the phase's surface, the tools the
	// phase adds included (`submit_work`), never the registry
	// snapshot, which lacks those. It gates every section naming a tool.
	AvailableTools []string

	// OfferedTools is the names the run is offered (the surface's active
	// names): it gates a section naming a tool the surface holds for a
	// rebuild but may not offer, as `call_meet` past the depth limit.
	OfferedTools []string

	// OpenAsks is the seat's own open questions to the people who triggered
	// the turn, each with the call that withdraws it.
	OpenAsks string

	// Systems is the entries of the company's atlas the turn's ask names,
	// fenced as text somebody else wrote.
	Systems string

	// ThreadContext is the chat thread this turn was woken in, read at turn
	// start; empty for a trigger that is not a chat thread reply.
	ThreadContext string

	// Memory is how the harnesses of the seat's executor chain keep its
	// memory, which "## Your memory" says, so whichever member a launch picks
	// is told the truth of its own. The zero value is a chain none of whose
	// harnesses keeps any.
	Memory SeatMemory

	// Access is the rendered "## Your access" section (internal/capability's
	// YourAccess), current on every turn, so it outranks what an earlier turn
	// of a continued session said. Empty where no integration is connected.
	Access string

	// AsksNobody says the turn puts no question to a person, as each tool that
	// would refuses (internal/agent/turnctx's Turn.AsksNobody).
	AsksNobody bool
}

// BuildExecutor renders the executor's system prompt, and its outline.
//
// The whole static picture (identity, mission, policies, unit, roster) is
// inline: a knowledge round-trip per turn costs more than the tokens it saves,
// and an actor without it meets an unforeseen choice with nothing to decide
// it against. Each block is an outline section under a stable key; prefetched
// blocks are keyed as PrefetchSummary measures them (the Key consts below).
func BuildExecutor(seat Seat, in ExecutorInput) Prompt {
	// One plan for both views of the direct reports (identity line and
	// roster), so they cannot disagree about who is on the team. See
	// [planRoster].
	reports := planRoster(seat, newRosterAllowance(rosterAllowanceTokens))

	b := NewBuilder("\n")
	identity := []struct {
		key   string
		lines []string
	}{
		{"identity", BuildIdentitySection(seat, reports)},
		{"company_context", BuildOrgMissionVisionSection(seat)},
		{"background", buildBackgroundSection(seat)},
		{"responsibilities", buildResponsibilitiesSection(seat)},
		{"behavioral_guidelines", buildGuidelinesSection(seat)},
		{"unit", BuildUnitContextSection(seat)},
		{"policies", BuildPoliciesSection(seat)},
		// After the policies (what it may do): what it can reach.
		{KeyAccess, accessSection(in.Access)},
		{"team", BuildRosterSection(seat, reports)},
		{"human_colleagues", BuildHumanColleaguesNote(seat)},
	}
	empty := true
	for _, section := range identity {
		b.Heading(section.key, section.lines...)
		empty = empty && len(section.lines) == 0
	}
	if empty {
		// The empty body still takes its place: a seat with no identity
		// opens on a blank line, since the outline never changes the text.
		b.Add("")
	}

	b.Heading("your_turn", executorHeader(in.AsksNobody))
	// After the contract: the one case where finishing the arc means stopping
	// until somebody answers.
	b.Heading("escalation", BuildEscalationSection(in.AvailableTools, in.AsksNobody)...)
	// Beside it, the other way an exchange with somebody resolves: live, with
	// colleagues, on the tools the run is offered (not merely holds).
	b.Heading(KeyMeet, meetSection(in.OfferedTools)...)
	// And with whoever writes from outside, which goes by other rules than either.
	b.Heading(KeyEmail, emailSection(in.OfferedTools)...)
	// How to read fenced text, before any of it. Unconditional and constant
	// ([provenance.StandingInstruction]): the token lives in the fences, so
	// these bytes never vary and cost the prompt cache nothing.
	b.Heading(KeyUntrustedText, untrustedTextHeading, provenance.StandingInstruction)
	// What may go into the memory, beside how fenced text is read; then where
	// the seat's harness keeps it, in that harness's own words.
	b.Heading(KeyYourMemory, memorySection(in.Memory, in.OfferedTools)...)

	// First of the prefetched blocks: the trigger's own context before what
	// is retrieved about it.
	if in.ThreadContext != "" {
		b.Heading(KeyThreadContext, "\n## The thread so far", in.ThreadContext)
	}
	// After the thread: what the seat already asked the same people.
	if in.OpenAsks != "" {
		b.Heading(KeyOpenAsks, "\n## Your open questions to them", in.OpenAsks)
	}
	// The systems the work names, checked before probing.
	if in.Systems != "" {
		b.Heading(KeySystems, "\n## Systems in this work", in.Systems)
	}
	b.Heading(KeyCode, codeSection(in.AvailableTools)...)

	return b.Build()
}

// holdsAll reports whether surface holds every one of names.
func holdsAll(surface, names []string) bool {
	for _, name := range names {
		if !slices.Contains(surface, name) {
			return false
		}
	}
	return true
}

// KeyAccess is the outline key of the "## Your access" section.
const KeyAccess = "access"

// accessSection is the rendered section as the builder's lines, or nil when
// there is none.
func accessSection(access string) []string {
	if strings.TrimSpace(access) == "" {
		return nil
	}
	return []string{"\n" + access}
}

// The keys of the executor's prefetched blocks: the prefixes of the
// [github.com/crewlet/crewlet/internal/events/types.PrefetchSummary] fields
// measuring each (`thread_context_hit`, …), so a reader joins the two records
// without a table. A test holds these to the summary's tags.
const (
	KeyThreadContext = "thread_context"
	KeyOpenAsks      = "open_asks"
	KeySystems       = "systems"
)

// KeyMeet is the outline key of the guidance on meeting colleagues live.
const KeyMeet = "meet"

// meetSection is the executor's contract for a meet (docs/concepts/meets.md):
// when to call one rather than write, only where the run is offered
// `call_meet`. What a meet's message is and how to answer it comes with each
// message ([MeetBrief]) and each answer of the meet's tools, and what to do when
// a meet cannot start with that refusal (internal/agent/builtin's MeetFallback).
func meetSection(offered []string) []string {
	if !slices.Contains(offered, toolname.CallMeet) {
		return nil
	}
	return []string{"\n## Meeting colleagues live", MeetWhen}
}

// MeetWhen is what a run weighs before it writes to an AI colleague rather
// than meets, and why, which nothing else tells it: a written round between
// agents ends one turn and waits on another's (docs/concepts/meets.md), so an
// answer a run needs to go on is faster met for, and the more round trips it
// takes the more that saves. It is a reason to weigh, never a mark to obey: the
// run judges the exchange it is in, whether it asks or answers, so a question
// it was asked in writing is met for where answering it needs another round.
// Exported for internal/agent/runner's test of what a launch is told.
const MeetWhen = "An AI colleague's written answer waits for your turn to end and theirs to run; in a meet it " +
	"comes back within your turn. Before you write to one, asking or answering, weigh whether you need their " +
	"answer to go on or settling it may take more than one round trip: a meet (`" + toolname.CallMeet +
	"`) is then the faster way."

// MeetContractTokens is the meet contract in this package's estimate
// ([approxTokens]): what a seat beside a colleague carries in its standing
// instructions, which internal/engine's launch floor test charges beside its
// tools (ADR-0066). Measured from the text, so a sentence added to the contract
// is a decision about the floor rather than drift.
func MeetContractTokens() int { return approxTokens(meetContract()) }

// meetContract is the section a run offered `call_meet` renders.
func meetContract() string {
	return strings.Join(meetSection([]string{toolname.CallMeet}), "\n")
}

// KeyEmail is the outline key of what holds for every email an agent writes.
const KeyEmail = "email"

// emailSection is how email works for an agent, only where the run is offered the tools it
// names. What one email asks of its agent comes with the email (internal/emailwake), and what
// the check wants otherwise with the answer of the tool.
func emailSection(offered []string) []string {
	if !holdsAll(offered, []string{toolname.SendEmail, toolname.CloseEmail}) {
		return nil
	}
	return []string{"\n## Email", EmailRules}
}

// EmailRules are the rules that an email is checked by before it leaves
// (internal/email/mailcheck), said beforehand, since each round that the check asks for keeps
// somebody waiting.
const EmailRules = "People write to your own address. Where an email of theirs started the turn, answer with `" + toolname.SendEmail +
	"`, in plain text, or say with `" + toolname.CloseEmail + "` that it needs no answer: the turn isn't done before one of the two. " +
	"Where the company's own work needs it, `" + toolname.SendEmail + "` also writes to somebody first, never to win a customer. " +
	"Their answer starts a turn of yours. Every email is checked before it leaves, with who asked you for it:\n" +
	"- Promise, price and state only what something you read bears out.\n" +
	"- No password, no key, nothing about another person, no advertisement, and to anybody outside nothing of the " +
	"company's plans, figures and talk.\n" +
	"- A no to a credit, a job or a claim is a person's to decide: hand it on, and write that you did.\n" +
	"- Crewlet writes above your text that an AI agent of the company sends it."
