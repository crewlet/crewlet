package prompts

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A RUN THAT CONTINUES A SESSION IS TOLD: its NEXT MESSAGE, not a whole
// brief (the session holds the task, internal/sandbox restore.go), and only
// what it lacks: what changed, whether it was cut off and what it may not show
// ([InterruptedSession], [InterruptedCopy], [MayBeInterruptedCopy],
// [SavedSession]), the calls and notes it may lack ([LeadsToldAgain],
// [CalledAfter], [NotesReadAgain]), and what a new box changes. A run starting
// a session gets [BuildPhaseUserMessage]'s brief ([CalledBefore] for a round
// carried on). A CONVERSATION'S NEXT TURN continues a session holding another
// turn, so its run is told where the turn boundary is and where the session
// ends ([BuildNextTurn]), then the turn's whole fresh brief.

// sentBackHeader opens a reviewer's send-back to the session that did the round.
// A send-back told again says it in [sentBackAgainHeader]'s words instead.
const sentBackHeader = "## Your work was reviewed and sent back" +
	"\nThis is the same turn and the same session: carry on from the work above rather than starting again."

// ContinuedRoundRules is [PriorWorkHeader]'s rules for a run that continues the
// session its earlier rounds of the turn worked in: those rounds' calls are in
// the session above, so it is told the rules without the list. The session
// remembers each call, but not that an earlier write must not be repeated nor
// that its delivery is citable: without that a model submitted with no citation.
const ContinuedRoundRules = "## Already done earlier in this turn" +
	"\nEvery call of your earlier rounds above that succeeded ALREADY RAN:" + continuedRoundRules

// sentBackAgainHeader is [sentBackHeader] for a send-back told again
// ([ContinuedRound.Again]): the turn's work was reviewed and sent back, and it
// is carried on from where it stands, whatever the session above holds of it.
const sentBackAgainHeader = "## Your work was reviewed and sent back" +
	"\nThis is the same turn: carry on from what its earlier rounds did, whether or not the session above" +
	" shows it, rather than starting again."

// continuedRoundRulesAgain is [ContinuedRoundRules] for a send-back told again
// ([ContinuedRound.Again]): the same rules, said of every call the turn's
// earlier rounds made rather than of the calls in the session above, which may
// hold none of them.
const continuedRoundRulesAgain = "## Already done earlier in this turn" +
	"\nEvery call of your earlier rounds that succeeded ALREADY RAN, whether or not the session above shows it:" +
	continuedRoundRules

// continuedRoundRules is the rules [ContinuedRoundRules] and
// [continuedRoundRulesAgain] read a turn's earlier calls by, after the line
// that says which calls those are.
const continuedRoundRules = "\n- **A read** may be run again for fresh data; never invent it." +
	notMadeAgain + "\n- **A call that failed**" + failedCall + stillMissing

// The rules [PriorWorkHeader] and [continuedRoundRules] share.
//
// A FAILED CALL WHOSE OUTCOME IS UNKNOWN IS EXCEPTED: a call in flight when an
// earlier round was read is on its record failed, and may have taken effect.
// Told only that a failed call did not, a run would make it twice.
const (
	notMadeAgain = "\n- **Everything else** is not made again: a person would see a duplicate. An earlier delivery" +
		" still counts: name it in `" + toolname.SubmitWork + "`'s `deliveries`."
	failedCall   = " did not take effect" + unlessUnknown
	stillMissing = "\nDeliver only what is still missing, adding to an earlier delivery (a reply in its thread, an" +
		" edit to the item) rather than sending it again."
)

// unlessUnknown ends a sentence saying a failed call did not take effect.
const unlessUnknown = ", unless it says its outcome is unknown: check that one's effect before making it again."

// outcomesStand is how a list of calls made before the run is read, up to what
// a failed one means, which each list ends in its own words.
const outcomesStand = "A call marked `→ success` ALREADY RAN, so don't issue a write among them again; one marked" +
	" `→ error` did not take effect"

// differentlyHeader introduces what the review asked of the round that comes next.
const differentlyHeader = "## What to do differently"

// ContinuedRound is a reviewer's send-back as the session that did the round
// reads it: the task restated, since a compacted session holds only its own
// summary of it; the rules its earlier rounds' calls are read by; and what the
// review and the engine asked of the next round. The fourth part, every note a
// person sent the turn that the session has not read and then the ones this
// brief is the first to read, follows it as the notes follow a fresh brief
// ([UserMessage.Steered]), each rendered by [SteerMessage].
type ContinuedRound struct {
	Task   string
	Review string

	// Again says the send-back is told again, as a lead a later brief tells
	// a session of the work that may lack it (internal/agent/runner's
	// leadAgain), rather than sent to the session that did the round: told
	// in words true of any session of the work ([sentBackAgainHeader],
	// [continuedRoundRulesAgain]). A continuation that may be a summary is
	// told every lead the run keeps, a send-back that continued another
	// session among them, and hands them on in turn, so "the same session"
	// and "in this session above" are no longer known of the session a
	// send-back told again reaches.
	Again bool
}

// BuildContinuedRound renders a send-back's next message to the session, or,
// told again ([ContinuedRound.Again]), the send-back as any session of the
// work may read it.
func BuildContinuedRound(m ContinuedRound) Prompt {
	task := m.Task
	if task == "" {
		task = "(no description)"
	}
	sentBack, rules := sentBackHeader, ContinuedRoundRules
	if m.Again {
		sentBack, rules = sentBackAgainHeader, continuedRoundRulesAgain
	}
	b := NewBuilder("\n\n")
	b.Heading("sent_back", sentBack)
	b.Heading("task", taskHeader+"\n"+task)
	b.Heading("prior_work", rules)
	if review := strings.TrimSpace(m.Review); review != "" {
		b.Heading("review", differentlyHeader+"\n"+review)
	}
	return b.Build()
}

// unansweredCall is what a run is told of a session that may end in the middle
// of a call.
const unansweredCall = "A tool call above with no result may or may not have run: check its effect before making" +
	" it again."

// InterruptedSession tells a run that continues a session its harness was cut
// off in that the session above may end in the middle of a call.
//
// TRUE OF EVERY CUT-OFF CAPTURE, whatever packed it: one taken while its
// harness still worked, and one taken as or after its harness was stopped, by a
// stop, a loss, its turn's cap or its own death; so it says neither. A capture
// its job went on past, never that job's final one, is told [SavedSession] in
// its place, which says this and that the job went on.
const InterruptedSession = "## The session above was cut off\n" + unansweredCall

// SavedSession tells a run that continues a session saved while the run that
// worked in it still worked (internal/agent/runner's SessionBasis.WentOn) that
// it was saved then, and when (at), and that the run went on: the session ends
// where it was saved, not where its run stopped. Told only [InterruptedSession],
// the run would take the session's end for where its work stopped, while its job
// went on changing files no record keeps; so it is told to read the working tree
// first. "Any call" and never "the calls": a run that made none after the save
// gets no list ([CalledAfter]), and the words stay true. With at zero the
// instant is left out, as [BuildNextTurn] leaves out a zero CapturedAt.
func SavedSession(at time.Time) string {
	when := ""
	if !at.IsZero() {
		when = ", at " + at.UTC().Format(time.RFC3339)
	}
	return "## The session above was saved while its run still worked\nThat run went on after it was saved" + when +
		". Any call it then made through your tools is told below; the commands it ran and the files it changed" +
		" are in no record, so check the working tree before doing any of it again. " + unansweredCall
}

// InterruptedCopy is [InterruptedSession] for the copy of a session its job's
// own box holds, continued in place where the job's record says its harness
// was cut off: it may also not show the last of what its run did, which the
// calls told after it are the seat's share of. TOLD WHETHER OR NOT A CALL IS
// LISTED AFTER IT: the call a harness was cut off in may be one of its own
// tools', which never reach the seat's.
const InterruptedCopy = "## The session above was cut off" +
	"\nIts run ended before it finished, so it may not show the last of what that run did. " + unansweredCall

// MayBeInterruptedCopy is [InterruptedCopy] for a copy whose job's record says
// nothing of how its harness ended, or says it in a word this build does not
// know: the engine has no word that its run finished cleanly by itself and none
// that it did not, so the copy is told only what is known, and what it may then
// lack.
const MayBeInterruptedCopy = "## The session above may have been cut off" +
	"\nNo record says its run finished, so it may not show the last of what that run did. " + unansweredCall

// MayCompactSession tells a run continuing a session its harness may hand it as a
// summary (internal/agent/runner's firstRequest) why what carried the work on,
// its calls and its notes are told again below: a harness compacts a session
// near its window's size before a request, which leaves the model a summary of
// everything before its last reply. NEVER "CUT OFF": the session may be whole
// and may still show all of it, so each told again is said to be one message,
// call or note, not two. Where the job's record also says it was cut off, the
// cut-off words are told in its place ([InterruptedCopy],
// [MayBeInterruptedCopy], [InterruptedSession], [SavedSession]).
const MayCompactSession = "## The session above may reach you as a summary" +
	"\nIts harness may compact it, so what carried this work on, every call of this round and every note sent" +
	" while it worked are told again below. Anything shown both above and below is ONE message, call or note," +
	" made or sent once."

// calledAfterHeader introduces the calls a session's run made through the seat's
// tools after the point the session was saved at.
const calledAfterHeader = "## Calls made after the session above was saved" +
	"\nThe run working in it made these through your tools past the point it ends. " + outcomesStand + "."

// calledSinceHeader introduces the calls a session CUT OFF had its run make
// through the seat's tools after the newest point it is known to hold
// ([AfterSave.Interrupted]): a kept capture's save point, or, for the copy a
// job's own box holds, the round's start. That is not where it ends: the
// session may show some of them, so they are never said to be missing from it,
// and one shown in both places is said to be one call. Never "every call" since
// the point: a reading of the archive leaves out the ones it found the session
// holding (internal/agent/runner's heldReading). Why the session may not show
// them is the section before it's to say ([InterruptedCopy]).
const calledSinceHeader = "## Calls this run made that the session above may not show" +
	"\nMade through your tools since the last point the session is known to have reached. One shown both above" +
	" and here is ONE call, made once. " + outcomesStand + "."

// subagentsHeader heads the calls a reading of a session cut off found in the
// threads of subagents whose report the session does not hold
// ([AfterSave.Subagents]), each under a heading naming its subagent
// ([subagentsSection]). Claude Code hands a resumed session's model the main
// thread alone, which holds a subagent's work only as its report, and the
// reading found none for these: so the words never say a call is shown twice.
const subagentsHeader = "## Calls subagents of this run made" +
	"\nEach subagent below made these through your tools, and the session above may not hold its report. " +
	outcomesStand + "."

// SubagentCalls is the calls a reading told under one subagent's name
// ([AfterSave.Subagents]): its agent id (Agent) and name (Name, "" for none),
// each defused by the caller, the name the box's words cut to a value's
// length; its calls (Calls), rendered as the prior-work ledger renders a
// round's calls, under the one read cap; and whether a successful
// `submit_work` is among them (Submission), said not to stand right after
// them ([earlierSubmission]).
type SubagentCalls struct {
	Agent, Name, Calls string
	Submission         bool
}

// subagentsSection is [CalledAfter]'s section of the calls told under
// subagents' names: [subagentsHeader], then per subagent with a call listed a
// `### Subagent <agent>: <name>` line (`### Subagent <agent>` where it has no
// name), its calls, and that a submission among them does not stand where one
// is ([SubagentCalls.Submission]). "" where none lists a call.
func subagentsSection(subs []SubagentCalls) string {
	var parts []string
	for _, s := range subs {
		calls := strings.TrimSpace(s.Calls)
		if calls == "" {
			continue
		}
		heading := "### Subagent " + s.Agent
		if s.Name != "" {
			heading += ": " + s.Name
		}
		part := heading + "\n" + calls
		if s.Submission {
			part += "\n" + earlierSubmission
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return ""
	}
	return subagentsHeader + "\n\n" + strings.Join(parts, "\n\n")
}

// shownAgainHeader introduces the calls the session above may show that a
// brief lists again ([AfterSave.Shown]), each one a call in another list could
// be taken for. It claims only that the session MAY show each (runner's
// closedShown, heldAt), and only "could be taken for", the one reason true on
// every path (runner's readAlike): arguments reading alike is one of several.
// It names neither list, which differ by path.
const shownAgainHeader = "## Calls the session above may show, listed again" +
	"\nEach is listed because a call in another list of this message could be taken for it: they are two calls," +
	" both made."

// EarlierRoundNote is the note a call listed again under [shownAgainHeader]
// ends its line with where it is a call of one of the turn's earlier rounds,
// closed before the round whose calls the brief tells (internal/agent/runner's
// closedShown): it says where in the session above the call may be, which
// anchors it to the rounds the session holds before this one. fire says the
// conversation is a schedule's, whose turns are its fires ([NextTurn.Fire]),
// so the words name a fire where they would name a turn.
//
// NEVER ON A CALL OF THE ROUND ITSELF, which a brief lists again as well: on a
// send-back that round is the one just sent back, so "this round" would be
// false of it, and "an earlier round" is true of none of its calls.
func EarlierRoundNote(fire bool) string {
	return "(made in an earlier round of this " + nextTurnWordsFor(NextTurn{Fire: fire}).turn + ")"
}

// ToldApartNote is the note a told call's line ends with where another call
// the same message tells could be taken for it (internal/agent/runner's
// notes): a line of another list, a line or tally of the work already done, a
// held call a lead tells, or the call a person approved. Without it, the words
// saying a call shown twice is ONE call would let a model read two as one and
// lose one. TRUE WHEREVER PRINTED: every partner is a call this message tells,
// never the marked call itself. So it says "could be taken for", as
// [shownAgainHeader] does, and never which call: the partner may be a tally's
// count or a lead's words, which no line names. The prior-work line carries
// none: its render is shared with the reviewer.
const ToldApartNote = "(a call of its own, though another told here could be taken for it)"

// otherCallsHeader heads the calls the session above may show that no list of
// the brief below names ([AfterSave.Other]); otherCallsOpening opens them and
// otherCallsClosing follows their parts. WHY WORDS, NOT LINES: the engine
// cannot list these calls (an earlier turn's, an earlier round's held only in a
// summary, ones kept only as a tool and a count), yet each could be taken for
// a told call and lose it. TRUE OF EVERY PART: "may" of each (runner's
// otherCalls), and "no list below holds one by one": the record lists a call or
// counts it, never both. NEVER "NO LIST BELOW NAMES": the tally
// (AfterSave.Tally) names the same calls by tool, so a model would count them
// twice.
const (
	otherCallsHeader  = "## Other calls the session above may show"
	otherCallsOpening = "The session above may also show calls no list below holds one by one:"
	otherCallsClosing = "One that reads like a call listed below is still a call of its own."
)

// OtherCalls is what the session above may show that no list of a brief below
// names ([AfterSave.Other]), each part told only where it holds: its calls by
// the tools the told calls name, never by a count, since the count the record
// keeps is no figure of what the session shows.
type OtherCalls struct {
	// EarlierTurns says the session may hold the conversation's earlier turns:
	// the turn continued the session its conversation's last turn left. Fire
	// says the conversation is a schedule's, whose turns are its fires
	// ([NextTurn.Fire]), so every part names a fire where it would a turn.
	EarlierTurns, Fire bool
	// EarlierRounds is the told tools of the turn's earlier rounds where the
	// session may hold those rounds only in a summary's words, less the calls
	// listed again; Unlisted the told tools of the calls the record no longer
	// lists one by one.
	EarlierRounds, Unlisted ToolsNamed
}

// ToolsNamed is the tools a part of [OtherCalls] names, defused by the
// caller, in the order the told calls name them, and whether a count it speaks
// of names no tool. A part is told where either holds.
type ToolsNamed struct {
	Tools   []string
	Unnamed bool
}

// told reports whether the part is told.
func (n ToolsNamed) told() bool { return len(n.Tools) > 0 || n.Unnamed }

// madeTo is the part's tools as its bullet ends with them: ", made to " and
// the tools, each in backticks, then "and to tools <namer> does not name"
// where a count names no tool, or that alone. namer is "the record", or "it"
// where the bullet has named the record already.
func (n ToolsNamed) madeTo(namer string) string {
	quoted := make([]words.Said, len(n.Tools))
	for i, tool := range n.Tools {
		quoted[i] = words.Said("`" + tool + "`")
	}
	switch {
	case !n.Unnamed:
		return ", made to " + words.And(quoted)
	case len(quoted) == 0:
		return ", made to tools " + namer + " does not name"
	}
	return ", made to " + words.And(quoted) + " and to tools " + namer + " does not name"
}

// otherCalls is the section [OtherCalls] is told in, "" where no part is:
// the header, the opening, a bullet per part in the order the session would
// hold them (the earlier turns, the earlier rounds, the calls the record no
// longer lists), and the closing.
func otherCalls(o OtherCalls) string {
	said := nextTurnWordsFor(NextTurn{Fire: o.Fire})
	var parts []string
	if o.EarlierTurns {
		parts = append(parts, "- calls of this "+said.whole+"'s earlier "+said.turn+"s")
	}
	if o.EarlierRounds.told() {
		parts = append(parts, "- calls of this "+said.turn+"'s earlier rounds"+o.EarlierRounds.madeTo("the record"))
	}
	if o.Unlisted.told() {
		parts = append(parts, "- calls of this "+said.turn+" the record no longer lists one by one"+
			o.Unlisted.madeTo("it"))
	}
	if len(parts) == 0 {
		return ""
	}
	return otherCallsHeader + "\n" + otherCallsOpening + "\n" + strings.Join(parts, "\n") + "\n" + otherCallsClosing
}

// lateCallsHeader introduces the calls of the round that finished only after
// the run that made them stopped waiting for them, and the ones still in flight
// as the round was read ([AfterSave.Late]), and ones whose outcome is unknown
// (internal/agent/runner's UnfinishedNote). TOLD UNDER WORDS OF THEIR OWN,
// WHATEVER THE SESSION'S END: the session may show such a call with no outcome,
// as running, interrupted or failed, so it is said to be ONE call whose outcome
// as told here stands. NEVER THAT THE CALLS FINISHED, NOR THAT EVERY ERROR
// FAILED ([unlessUnknown]): a call in flight is failed on the record, its line
// saying its outcome is unknown.
const lateCallsHeader = "## Calls the run that made them stopped waiting for, or whose outcome is unknown" +
	"\nEach is ONE call, made once, and the outcome told here stands, whatever the session above shows of it. " +
	outcomesStand + unlessUnknown

// LateCallHead is the heading [LateCallArrived] opens with, a line of its own:
// the session reader tells such an account from a person's note and from a
// brief by it (internal/sandbox/executor's lateCallHead, held equal by a test).
const LateCallHead = "## A call the run that made it stopped waiting for"

// LateCallArrived is one call of the work its run stopped waiting for, which
// finished since, as the engine hands it to the run working on the work
// (internal/engine's lateItemMessage): call its line's `name(args)` and outcome
// `success` or `error: …`, each one line, the outcome first. submission says it
// is a successful `submit_work`, which is no submission of the work, as
// [earlierSubmission] says of a listed one.
//
// STATEMENTS, for the reason [SteerMessage] states its own: a command in context
// a run did not ask for reads as steering.
func LateCallArrived(outcome, call string, submission bool) string {
	text := LateCallHead +
		"\nIt has finished since, and this is not a new request. The outcome told here stands, whatever the" +
		" session above shows: a call that succeeded has already run, and one that failed did not take effect." +
		" If this reached you as you were finishing, your next answer is this run's report, in place of the one" +
		" before it." +
		"\n\nOutcome: " + outcome + "\nCall: " + call
	if submission {
		text += "\n\nIt is not this work's submission: the one you make when the work is done is."
	}
	return carried(text)
}

// earlierSubmission tells a run that a successful `submit_work` among the calls
// listed before it is no submission of the work it carries on. Every call
// a brief tells was made before the relaunch whose brief tells it, or by a run
// that had stopped waiting for it, and none is the work's submission
// (internal/agent/runner's sinceAnswer and carriedRound). Told as `→ success`
// alone, it read as the work's: a run taking it for done could end without its
// own, and the work be rescued as incomplete.
const earlierSubmission = "A `" + toolname.SubmitWork + "` among them" + notTheSubmission

// heldSubmission tells a run that a successful `submit_work` of its round that
// the session above shows, and that no list of the brief tells, is no
// submission of the work it carries on ([AfterSave.HeldSubmission]). It stands
// no more than a listed one ([earlierSubmission]), and for the same reason: it
// was made before the relaunch whose brief continues that session (internal/
// agent/runner's heldReading). The commonest is a run that submitted and then
// asked, which its gate allows. SAID FIRST, WHETHER OR NOT A CALL IS LISTED,
// in words true of the session, not of a list: that copy is told no call, so a
// run reading its transcript's submission as done ended without its own.
const heldSubmission = "A `" + toolname.SubmitWork + "` the session above shows" + notTheSubmission

const notTheSubmission = " does NOT stand as this work's submission: call it yourself when your work is done."

// AfterSave is what a session's run did through the seat's tools after the
// session was saved, as a run that continues the session is told it
// ([CalledAfter]).
type AfterSave struct {
	// HeldSubmission says the session holds a successful `submit_work` of its
	// round that no list tells: one its save point holds, one a reading of its
	// archive, cut off, found it holding, or any but a late one or one
	// nobody waited for in the copy its job's own box holds where that job's
	// harness ended its own run. It is said first, whether or not a call is
	// listed, as no submission of the work ([heldSubmission]). Set only by the
	// round's own calls, so never by one the session holds from an earlier
	// turn, as the session its conversation's last turn left holds that turn's;
	// and never for one among Calls, which EarlierSubmission says, among Late,
	// which LateSubmission says, nor among a subagent's calls, which
	// [SubagentCalls.Submission] says.
	HeldSubmission bool

	// Owed are the reads of the round an earlier message to the session
	// counted without listing them, its read cap spent, which the session holds
	// only as that count (internal/agent/runner's heldAt, Resume.Owed and
	// SessionBasis.Owed): the reads its job's brief left out, as the prior-work
	// ledger renders them within its budgets, under one read cap with Calls',
	// Late's, Subagents' and Shown's, spent on these after Late, Subagents' and
	// Calls and before Shown, whose calls the session holds
	// (ledger.FormatCallGroups), "" for none.
	// Told first, in a section of their own ([owedHeader]): they are the
	// oldest calls the brief tells. Reads only, since only a read is ever
	// counted rather than listed, and settled before that message was built,
	// so none is a submission or a call whose outcome is unknown.
	Owed string

	// OwedDropped is how many of those reads the round's record has since
	// dropped from the middle of a long run's record, which no list can tell
	// one by one: counted in Owed's section ([owedDropped]), with Tally where
	// no later count of the brief needs it ([tallyBesideLast]).
	OwedDropped int

	// Calls are the calls its round's record still lists that came after the
	// save, as the prior-work ledger renders them within its budgets, under
	// one read cap with Late's, Subagents', Owed's and Shown's, spent on Late
	// first, then on Subagents', then on these, then on Owed and Shown
	// (ledger.FormatCallGroups), "" for none: but those a reading of the
	// session's archive found it holding, and those it found in an
	// unreported subagent's thread, which Subagents lists. For a run that
	// starts a session of its own ([CalledBefore]), every call of the round
	// but Late's.
	Calls string

	// EarlierSubmission says a successful `submit_work` is among Calls, which
	// is told after them as no submission of the work ([earlierSubmission]):
	// every call a brief tells was made before the relaunch whose brief tells
	// it, so none is the submission of the work that relaunch carries on.
	// Never set for one among Late, which LateSubmission says of Late's
	// calls, nor for one among a subagent's calls, which
	// [SubagentCalls.Submission] says under that subagent's heading.
	EarlierSubmission bool

	// Dropped is how many more calls the run made after the save that its
	// record did not keep one by one, dropped from the middle of a long run's
	// record. EXACT for a record only this version of the engine numbered: it
	// numbers every call it takes, so a count of the numbers past the save it
	// does not list is no estimate. A call an older version appended in a
	// fleet mid-upgrade carries no number, so where such a call is listed it
	// may be counted here as well as listed — an over-count, held to the
	// calls the record dropped at all, never an under-count. So may a late
	// call the record dropped past the save, counted here by its number and
	// again under LateDropped.
	Dropped int

	// Tally is the record's line for every call it dropped
	// (ledger.FormatElided), those made before the save among them: what
	// Dropped's calls were, by tool, beside calls the session holds. Said
	// only beside a count it accounts for (OwedDropped, Dropped or
	// LateDropped), and once: beside the LAST of them the brief gives, since
	// every count says the tally is below it ([tallyBesideLast]).
	Tally string

	// Interrupted says the session was, or may have been, cut off
	// ([InterruptedSession], [InterruptedCopy], [MayBeInterruptedCopy]), so
	// the point its calls are told from is the newest one its launch is known
	// to hold, not where it ends (internal/sandbox's savepoint.go) — or, for
	// the copy a job's own box holds where its harness may have been cut off,
	// the round's start (internal/agent/runner's calledInPlace): some of the
	// calls may be in it as well. They are told under [calledSinceHeader],
	// never as calls it lacks, and the dropped ones counted since that point.
	Interrupted bool

	// Subagents are the calls a reading found in the threads of subagents
	// whose report the session does not hold, one group per subagent in the
	// order of its first told call, each under its subagent's name
	// ([subagentsSection]), rendered under the one read cap after Late's and
	// before Calls'. Told after Calls and before Shown, under
	// [subagentsHeader]. Nil where no reading told the brief.
	Subagents []SubagentCalls

	// Shown are calls the session may show that a call told in Calls, Late or
	// Subagents could be taken for (internal/agent/runner's readAlike: the same
	// tool, and arguments neither line tells apart, or not comparable): first
	// earlier rounds' calls the brief tells nowhere else, each line ending with
	// [EarlierRoundNote], then the round's own calls the session holds, rendered
	// as the prior-work ledger does under the one read cap, spent on these after
	// every other (ledger.FormatCallGroups). "" for none, and where the cap left
	// no call, never a count alone. Told after Calls and before Late in a section
	// of their own ([shownAgainHeader]): the words over Calls and Late say a call
	// shown in both places is ONE call, so a told call whose like the session
	// shows could be read as that one and lost. Never set for a run that starts a
	// session of its own ([CalledBefore]), which holds no call of the round.
	Shown string

	// Other is what the session may show that no list of the brief names
	// ([OtherCalls]): told first, after the held submission and before the
	// owed reads, so "below" is every list, in a section of its own
	// ([otherCallsHeader]). The zero value tells nothing. Never set for a run
	// that starts a session of its own ([CalledBefore]), which has none above.
	Other OtherCalls

	// Late are the calls of the round that finished only after the run that
	// made them stopped waiting for them (sandbox.BridgeCall.Late), or that the
	// run gave up on or whose session ended before they returned
	// (sandbox.BridgeCall.Abandoned), rendered as the prior-work ledger does
	// under the one read cap, spent on these first, "" for none; none is among
	// Calls. Told in a section of their own, under [lateCallsHeader], whatever
	// Interrupted says ([lateBeforeHeader] for a run that starts a session).
	//
	// AND THE CALLS STILL IN FLIGHT AS THE ROUND WAS READ, rendered and capped
	// with them: each one whose outcome is unknown (ledger.Call.Unfinished),
	// failed, its line saying it may have taken effect. None finished on the
	// record, so the section's words never say its calls finished.
	Late string

	// LateSubmission says a successful `submit_work` is among Late, which is
	// told as no submission of the work ([earlierSubmission]).
	LateSubmission bool

	// LateDropped is how many such calls the record dropped from the middle of
	// a long run's record (sandbox.BridgeLog.LateElided), counted in Late's
	// section ([droppedLate]) whatever the session's save point, beside Tally,
	// the last count a brief gives ([tallyBesideLast]): a dropped call keeps
	// no mark and no number, so no point can be read against it. Said under
	// the words of calls after a save, they would be calls the session lacks,
	// made by its own run after it was saved, which a late call is not, and
	// one its run gave up on may be shown in it. One past the save point is
	// counted among Dropped as well, by its number: an over-count, never an
	// under-count.
	LateDropped int
}

// CalledAfter is the section telling a run that continues a session what its
// run did through the seat's tools after the session was saved ([AfterSave]),
// "" where there is none and the session holds no submission of its round.
//
// THE TALLY ONCE, beside the LAST count that needs it in section order (reads
// dropped, calls dropped after the save, late calls dropped), since every count
// says the tally is below it ([tallyBesideLast]).
//
// A LINE MAY END WITH [ToldApartNote] (internal/agent/runner's notes): the
// caller's words, already in the lines it hands, as with [EarlierRoundNote].
// Nothing here reads them, and no header needs them.
func CalledAfter(after AfterSave) string {
	var sections []string
	// THE ORDER: the held submission first, where none lists a call; the other
	// calls before every list, since their words speak of the lists below and
	// list no call; the owed reads, in words true of reads the session was told
	// were made, never as calls after its save; the calls since the save; the
	// subagents' and listed-again sections after the list most of their likes
	// are in; the late section, whose words also say a call shown twice is
	// one, last on every path. A successful submission in a list is said to be
	// none of the work's right after that list, so a listed-again one says nothing.
	if after.HeldSubmission {
		sections = append(sections, heldSubmission)
	}
	if other := otherCalls(after.Other); other != "" {
		sections = append(sections, other)
	}
	tally := tallyBesideLast(after.Tally, after.OwedDropped, after.Dropped, after.LateDropped)
	if owed := toldList(owedHeader, after.Owed, "", owedDropped(after.OwedDropped), tally[0]); owed != "" {
		sections = append(sections, owed)
	}
	if since := calledSince(after, tally[1]); since != "" {
		sections = append(sections, since)
	}
	if subs := subagentsSection(after.Subagents); subs != "" {
		sections = append(sections, subs)
	}
	if shown := toldList(shownAgainHeader, after.Shown, "", "", ""); shown != "" {
		sections = append(sections, shown)
	}
	if late := lateSection(lateCallsHeader, after, tally[2]); late != "" {
		sections = append(sections, late)
	}
	return strings.Join(sections, "\n\n")
}

// tallyBesideLast is where a brief says tally, the record's line for every
// call it dropped from its middle, among counts, the counts of dropped calls it
// gives in the order it gives them: beside the last of them above zero, and ""
// beside every other, so the tally is said once and only where a count needs
// it.
//
// THE LAST, NEVER THE FIRST: every count says the tally is below it
// ([owedDropped], [droppedAfter], [droppedLate], [droppedBefore]), which only
// the last place makes true of each. Said beside an earlier count, a later one
// would send the run looking below it for a line that is above it, and the run
// would find nothing there to tell it what a dropped call was.
func tallyBesideLast(tally string, counts ...int) []string {
	at := make([]string, len(counts))
	for i := len(counts) - 1; i >= 0; i-- {
		if counts[i] > 0 {
			at[i] = tally
			break
		}
	}
	return at
}

// calledSince is [CalledAfter]'s section of the calls after the save — or,
// of a session cut off, since the newest point it is known to hold — "" where
// the record lists none and dropped none; tally is the record's tally where
// this section's count is the last the brief gives, "" where a later one says
// it ([tallyBesideLast]).
//
// A SUCCESSFUL SUBMISSION AMONG THE CALLS IS SAID NOT TO STAND right after
// them ([AfterSave.EarlierSubmission]), before the count of calls dropped
// after the save and its tally, which list none: the sentence speaks of the
// calls listed above it, as it does after the late calls.
func calledSince(after AfterSave, tally string) string {
	header := calledAfterHeader
	if after.Interrupted {
		header = calledSinceHeader
	}
	dropped := ""
	if after.Dropped > 0 {
		dropped = droppedAfter(after.Dropped, after.Interrupted)
	}
	return toldList(header, after.Calls, saidIf(after.EarlierSubmission, earlierSubmission), dropped, tally)
}

// lateSection is the section of the late calls and the ones whose outcome is
// unknown ([AfterSave.Late]) under header, a submission among them said not to
// stand right after them ([AfterSave.LateSubmission]), and how many more the
// record dropped ([AfterSave.LateDropped]) with tally beside that count, the
// last a brief gives ([tallyBesideLast]): "" where none is listed and none
// dropped.
func lateSection(header string, after AfterSave, tally string) string {
	dropped := ""
	if after.LateDropped > 0 {
		dropped = droppedLate(after.LateDropped)
	}
	return toldList(header, after.Late, saidIf(after.LateSubmission, earlierSubmission), dropped, tally)
}

// toldList is one told list's section: header, then the calls listed under it
// and the line said of them (of, "" for none), then the count of the ones the
// record dropped (dropped, "" for none) and the record's tally beside it (tally,
// "" where the brief says it elsewhere). "" where nothing is listed and nothing
// dropped: a header over no call names nothing.
func toldList(header, calls, of, dropped, tally string) string {
	calls = strings.TrimSpace(calls)
	if calls == "" && dropped == "" {
		return ""
	}
	parts := []string{header}
	if calls != "" {
		parts = append(parts, calls)
		if of != "" {
			parts = append(parts, of)
		}
	}
	if dropped != "" {
		parts = append(parts, dropped)
		if tally = strings.TrimSpace(tally); tally != "" {
			parts = append(parts, tally)
		}
	}
	return strings.Join(parts, "\n")
}

// saidIf is line where set says to say it, "" where it does not.
func saidIf(set bool, line string) string {
	if !set {
		return ""
	}
	return line
}

// owedHeader introduces the reads of the round an earlier message to the
// session counted without listing them, its read cap spent ([AfterSave.Owed]).
//
// AS READS THE SESSION WAS TOLD WERE MADE, never as calls after its save: the
// message that counted them is in the session, so it holds that they were
// made, but not what any of them returned, which is what this list adds. A
// read fetched data only, so it may be run again for its data, and a read
// whose outcome is unknown is never among them: one still in flight as its
// round was read is told among the late calls, under their own words.
const owedHeader = "## Reads an earlier message counted but did not list" +
	"\nEach was made, and only fetched data: run one again if you need its data."

// owedDropped says that n of the reads an earlier message counted without
// listing them ([AfterSave.OwedDropped]) are no longer kept one by one, and
// what that asks of the run: a read fetched data only, so it runs one again
// for data it needs, rather than check whether it took effect. "" for none.
func owedDropped(n int) string {
	if n <= 0 {
		return ""
	}
	return "(+" + strconv.Itoa(n) + " more such " + plural(n, "read", "reads") + ", counted only in the tally" +
		" below, beside other calls.)"
}

// KeyCarriedOn and KeyRoundSoFar key the sections a fresh brief carrying a
// round on is appended under (internal/agent/runner's continueAgentRun): what
// became of the run before it (the reseed), and the round's calls so far
// ([CalledBefore]). Appended with [Prompt.Then], so the prompt the phase
// publishes as its opening frame keeps its outline where the box starts a
// session of its own.
const (
	KeyCarriedOn  = "carried_on"
	KeyRoundSoFar = "round_so_far"
)

// calledBeforeHeader introduces the calls of the round a run that starts a
// session of its own carries on: the calls the runs before it made, which its
// session holds none of.
//
// NEVER "THE SESSION ABOVE": a run that starts a session of its own has none
// above, and a session it started remembers none of these calls, so they are
// told as calls the runs before it made, in the order they made them.
const calledBeforeHeader = "## Calls the runs before you made on this task" +
	"\nMade through your tools, in this order. " + outcomesStand + ". A write's line ends with what it returned."

// lateBeforeHeader is [lateCallsHeader] for a run that starts a session of its
// own: no session above shows anything of the calls, so the words say nothing
// of one, and keep the rest.
const lateBeforeHeader = "## Calls the runs before you stopped waiting for, or whose outcome is unknown" +
	"\nEach is ONE call, made once through your tools. " + outcomesStand + unlessUnknown

// CalledBefore is the section telling a run that starts a session of its own,
// carrying a round on (internal/agent/runner's continueAgentRun), what the runs
// before it did through the seat's tools: every call of the round, listed
// then tallied once beside the last count ([tallyBesideLast]), with a
// successful `submit_work` said not to stand ([AfterSave.EarlierSubmission]),
// and the late calls in a section of their own ([AfterSave.Late]). "" where
// the round made no call. IN WORDS OF ITS OWN, never [CalledAfter]'s: a run of
// its own has no session above, so told calls made after a save it would look
// for them in a transcript it does not have; told nothing, it could make them
// again (a second post or delegation). A LINE MAY END WITH [ToldApartNote]
// (runner's notes), which the caller supplies: [lateBeforeHeader] says each
// late call is ONE call, which a model could read as one with an alike line.
func CalledBefore(told AfterSave) string {
	var sections []string
	dropped := ""
	if told.Dropped > 0 {
		dropped = droppedBefore(told.Dropped)
	}
	tally := tallyBesideLast(told.Tally, told.Dropped, told.LateDropped)
	if before := toldList(calledBeforeHeader, told.Calls, saidIf(told.EarlierSubmission, earlierSubmission),
		dropped, tally[0]); before != "" {
		sections = append(sections, before)
	}
	if late := lateSection(lateBeforeHeader, told, tally[1]); late != "" {
		sections = append(sections, late)
	}
	return strings.Join(sections, "\n\n")
}

// droppedBefore says that n of the calls the runs before a run of its own made
// are counted only in their record's tally.
func droppedBefore(n int) string { return countedOnly(n, "%s", "") }

// droppedAfter says that n of the calls a session's run made after it was
// saved are counted only in its record's tally, beside calls the session holds.
// Of a session cut off (interrupted), they are the calls since the point its
// section says, not since a save.
func droppedAfter(n int, interrupted bool) string {
	since := "after the session above was saved"
	if interrupted {
		since = "since that point"
	}
	return countedOnly(n, "%s this run made "+since, ", beside earlier ones")
}

// droppedLate says that n more calls like the ones under [lateCallsHeader] are
// counted only in the record's tally ([AfterSave.LateDropped]): calls the
// record took late, never this session's run's after a save.
func droppedLate(n int) string { return countedOnly(n, "such %s", ", beside other calls") }

// countedOnly says that n more calls, named by what ("%s" standing for the word
// "call" or "calls"), are counted only in the tally the brief gives below,
// beside what beside says it counts too, and what such a call asks of the run:
// it has no outcome to go by. A run's record keeps its first and last calls
// and a tally of those between, past two hundred (sandbox.BridgeLog).
func countedOnly(n int, what, beside string) string {
	return "(+" + strconv.Itoa(n) + " more " + strings.Replace(what, "%s", plural(n, "call", "calls"), 1) +
		", counted only in the tally below" + beside + ": check a call's effect before making it again.)"
}

// notesAgainHeader opens the notes a session is told again that it may not show
// ([NotesReadAgain]).
const notesAgainHeader = "## Notes this turn read that the session above may not show"

// NotesReadAgain is the section that tells a session again notes the turn has
// read that it may not show, each already rendered as the model reads a note
// ([SteerMessage]), "" for none: the notes the turn read that the session may
// not show (every note to a session cut off; every note from a read whose
// answer never reached its harness; a note the bridge served its harness
// unconfirmed), told as notes it MAY ALREADY SHOW, ONE NOTE WHEREVER SHOWN, AND
// COUNTED: each says it stands for the rest of the turn, so a model reading one
// twice could do what it asks twice. NEVER "EVERY NOTE": earlier ones are the
// session's. The notes after them are ones the turn had NOT READ, never new to
// the session: a harness can be handed a note before the record says it was
// read (OpenCode's is recorded only once its plugin confirms it); a note the
// bridge recorded serving is told among these (runner's toldNotes).
func NotesReadAgain(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	which := "The note below was"
	if len(notes) > 1 {
		which = "The " + strconv.Itoa(len(notes)) + " notes below, in order, were"
	}
	return notesAgainHeader + "\n" + which + " sent to this turn. One shown both above and here is ONE note," +
		" sent once: do what it asks once. A note after them is one the turn had not read." +
		"\n\n" + strings.Join(notes, "\n\n")
}

// BoxReplaced is what a run that continues its session in a box other than the
// one the session was last worked in is told beside its continuation: a fresh
// checkout, which branch to check out, the uncommitted work gone, and that the
// session's absolute paths were another machine's. branch (the session's pushed
// branch) and home (the earlier box's home) are "" where unknown, defused.
// checkout is the tool that checks a repository of Gitlet out (`code_checkout`,
// ADR-0093), "" where the surface offers none. WHERE IT OFFERS ONE, "a FRESH
// checkout" is true only of a repository the box's setup clones: nothing is
// cloned at launch, so a new box holds none the session checked out of Gitlet.
// The run is told to check each out again, the same branch and access and no
// base, so it is cloned at the branch's head with everything pushed there,
// rather than told a checkout is in front of it that is not.
func BoxReplaced(branch, home, checkout string) string {
	var w strings.Builder
	w.WriteString("## This run is in a new box\n" + newBox(checkout))
	if branch != "" {
		w.WriteString("\n\nCheck out the branch `" + branch + "` it pushed, re-read the code" +
			" there, and redo what is missing.")
	} else {
		w.WriteString("\n\nCheck out the work-in-progress branch the session pushed, if any," +
			" re-read the code there, and redo what is missing.")
	}
	w.WriteString("\n\n" + boxPaths(home))
	return w.String()
}

// newBox is what a run continuing a session in a new box is told of it: that
// what the session had not pushed went with its box, and what this one holds.
// Where its surface offers checkout, the tool that checks a repository of
// Gitlet out, none is in the box until it is checked out again, at its branch's
// head. [BoxReplaced] and [BuildNextTurn] tell it in the same words.
func newBox(checkout string) string {
	const gone = "Anything the session above had not committed and pushed went with its box, and so did the files " +
		"it speaks of."
	if checkout == "" {
		return gone + " This box has a FRESH checkout of the repository."
	}
	return gone + "\n\nCheck out again with `" + checkout + "` each repository the session checked out of Gitlet, " +
		"naming the same branch and access and no `base`: it comes at that branch's head, with everything " +
		"pushed to it. A repository the box's setup clones is a FRESH checkout."
}

// keptBox is what a run continuing its conversation's last turn's session in
// the box that turn left is told, in turn's word for a turn (internal/sandbox's
// keptbox.go): that its checkout and uncommitted changes are as that turn left
// them, its tools too unless the box was made again over its home (recreated) or its
// home restored into a new box (restored), both of which keep only its home;
// that nothing it left running runs, the box having been stopped; that the
// files written from credentials were written again; and each file the engine
// removed for holding a credential, as the box's own code named it.
func keptBox(turn string, box NextBox, removed []string, more int) string {
	var w strings.Builder
	w.WriteString("## This " + turn + " is in the box your last " + turn + " left\n")
	switch box {
	case NextBoxRecreated:
		w.WriteString("Its checkout and uncommitted changes are as you left them, but the box was made again from " +
			"its image: anything installed or written outside `$HOME` is gone.")
	case NextBoxRestored:
		w.WriteString("Its home, with the checkout and uncommitted changes as you left them, was moved into a new " +
			"box of the same setup: anything installed or written outside `$HOME` is gone.")
	default:
		w.WriteString("Its checkout, tools and uncommitted changes are as you left them.")
	}
	w.WriteString(" Nothing you left running still runs, and the files written from credentials were written again.")
	if len(removed) == 0 && more == 0 {
		return w.String()
	}
	w.WriteString(" These held a credential and were removed; write one again, without it, if you need it:")
	for _, path := range removed {
		w.WriteString("\n- `" + path + "`")
	}
	if more > 0 {
		w.WriteString("\n- and " + strconv.Itoa(more) + " more")
	}
	return w.String()
}

// boxPaths is what a run continuing a session in a new box is told of the
// session's absolute paths: that they were the box it was last worked in's —
// under home, where the engine knows it, defused by the caller.
func boxPaths(home string) string {
	if home != "" {
		return "Paths above under `" + home + "` were that box's: this box's home is `$HOME`."
	}
	return "Absolute paths above were that box's: this box's home is `$HOME`."
}

// NextTurn is where the session a conversation's last turn left ends and the
// turn that continues it begins, as [BuildNextTurn] tells the run: the ended
// turn whose session it continues and when it ended, where that session was
// last worked, and whether its harness was cut off when it was saved. Each is
// the engine's record of that session, defused by the caller.
//
// Checkout is not: it is the tool the run's surface checks a repository of
// Gitlet out with, "" where it offers none, which
// decides what the run is told its new box holds ([BoxReplaced]).
type NextTurn struct {
	BaseTurn    string
	EndedAt     time.Time
	Home        string
	Interrupted bool
	Checkout    string

	// WentOn says the session's turn went on past it, as that turn's end said:
	// the session was kept while the turn still worked, at CapturedAt (zero
	// where its row recorded no instant), so it ends there and not where the
	// turn did. Lost says the turn ended lost — the engine, not the turn,
	// ended it, or its end was never recorded (internal/executorkeep's
	// OutcomeLost) — so, where its end did not say WentOn, the session may
	// still not hold the last of what it did, which the engine cannot say more
	// of (internal/executorkeep's TurnRow.WentOn).
	WentOn     bool
	Lost       bool
	CapturedAt time.Time

	// Fire says the conversation is a schedule's, each of its turns a fire
	// (internal/notify's Scheduled): the run is told that the schedule has
	// fired again and that the session above is its last fire's.
	Fire bool

	// Box is which box the run is in ([NextBox]). Removed are the paths the
	// credential scan removed from the box the last turn left, where the run
	// is in it, defused by the caller, and RemovedMore how many more.
	Box         NextBox
	Removed     []string `untrusted:"name"`
	RemovedMore int

	// Unmoved is why the box the last turn left, kept on another node, was
	// not moved here where this node asked for it ([NextUnmoved]), told with
	// [NextBoxElsewhere]; "" where none was asked.
	Unmoved NextUnmoved
}

// NextUnmoved is why the box a conversation's last turn left, kept on another
// node, was not moved to the node a run of its next turn launched on, which
// asked that node to seal it to move (internal/engine's boxarchiveasker.go).
type NextUnmoved string

const (
	// NextUnmovedNone is no ask: the run is told only where the box is.
	NextUnmovedNone NextUnmoved = ""
	// NextUnmovedSlow is no answer within the launch's wait.
	NextUnmovedSlow NextUnmoved = "slow"
	// NextUnmovedBusy is a node busy sealing other boxes asked for.
	NextUnmovedBusy NextUnmoved = "busy"
	// NextUnmovedRefused is a node that would not seal it for this turn.
	NextUnmovedRefused NextUnmoved = "refused"
	// NextUnmovedStopping is a node shutting down.
	NextUnmovedStopping NextUnmoved = "stopping"
	// NextUnmovedGone is a node gone, or one whose build seals no box on ask.
	NextUnmovedGone NextUnmoved = "gone"
	// NextUnmovedTooLarge is a box that sealed past the size a box may move
	// at, so it was deleted.
	NextUnmovedTooLarge NextUnmoved = "too_large"
	// NextUnmovedLost is a box the node no longer had to seal, or whose seal
	// could not be read back.
	NextUnmovedLost NextUnmoved = "lost"
)

// NextUnmovedAll are every reason this build tells.
var NextUnmovedAll = []NextUnmoved{NextUnmovedSlow, NextUnmovedBusy, NextUnmovedRefused, NextUnmovedStopping,
	NextUnmovedGone, NextUnmovedTooLarge, NextUnmovedLost}

// Valid reports whether u is one this build tells, or none.
func (u NextUnmoved) Valid() bool { return u == NextUnmovedNone || slices.Contains(NextUnmovedAll, u) }

// unmovedSaid is what a run told u is told of the box its last turn left, ""
// for none.
func unmovedSaid(u NextUnmoved) string {
	why := map[NextUnmoved]string{
		NextUnmovedSlow:     "the move took too long",
		NextUnmovedBusy:     "that node was busy moving others",
		NextUnmovedRefused:  "that node refused",
		NextUnmovedStopping: "that node was shutting down",
		NextUnmovedGone:     "that node is gone or moves no boxes",
		NextUnmovedTooLarge: "it was too large to move and was deleted",
		NextUnmovedLost:     "that node no longer had it",
	}[u]
	if why == "" {
		return ""
	}
	return ", and could not be moved here: " + why
}

// NextBox is which box a run continuing its conversation's last turn's session
// is in, as [BuildNextTurn] tells it (internal/sandbox's keptbox.go).
type NextBox string

const (
	// NextBoxNew is a new box: none was kept, or it could not be taken.
	NextBoxNew NextBox = ""
	// NextBoxKept is the box the last turn left, kept where it ran.
	NextBoxKept NextBox = "kept"
	// NextBoxRecreated is the box the last turn left, made again over its home:
	// its container made again, or a kubernetes home's new pod.
	NextBoxRecreated NextBox = "recreated"
	// NextBoxRestored is the box the last turn left, its home sealed and
	// restored into a new box of the same setup.
	NextBoxRestored NextBox = "restored"
	// NextBoxTaken is a new box, another run having taken the one the last turn
	// left: another conversation's turn, one whose launch was cut, or a launch of
	// the same turn under a newer lease of its seat.
	NextBoxTaken NextBox = "taken"
	// NextBoxElsewhere is a new box, the one the last turn left being kept on
	// the node the seat ran on then.
	NextBoxElsewhere NextBox = "elsewhere"
	// NextBoxGone is a new box, the one the last turn left having been kept,
	// on this node's disk or a kubernetes claim, with its home since gone.
	NextBoxGone NextBox = "gone"
	// NextBoxUnsealed is a new box, the one the last turn left having been
	// sealed to move with its home unreadable since.
	NextBoxUnsealed NextBox = "unsealed"
	// NextBoxUnrestored is a new box, the one the last turn left having been
	// sealed to move while this node's restores stayed busy past the launch's
	// wait.
	NextBoxUnrestored NextBox = "unrestored"
	// NextBoxMismatch is a new box, the one the last turn left no longer
	// fitting this turn's harness, cell, image or setup steps.
	NextBoxMismatch NextBox = "mismatch"
	// NextBoxUnreachable is a new box, the one the last turn left having been
	// kept on storage no node could mount within the launch's wait, or gone
	// from under it.
	NextBoxUnreachable NextBox = "unreachable"
	// NextBoxSetupUnknown is a new box, the one the last turn left, kept or
	// sealed, naming no record of its setup that its harness's memory
	// directories could be brought back to.
	NextBoxSetupUnknown NextBox = "setup_unknown"
	// NextBoxUnstartable is a new box, the one the last turn left given up after the
	// launches that tried to go on in it failed.
	NextBoxUnstartable NextBox = "unstartable"
)

// NextBoxes are every box this build tells.
var NextBoxes = []NextBox{NextBoxNew, NextBoxKept, NextBoxRecreated, NextBoxRestored, NextBoxTaken,
	NextBoxElsewhere, NextBoxGone, NextBoxUnsealed, NextBoxUnrestored, NextBoxMismatch, NextBoxUnreachable,
	NextBoxSetupUnknown, NextBoxUnstartable}

// Valid reports whether b is one this build tells.
func (b NextBox) Valid() bool { return slices.Contains(NextBoxes, b) }

// nextTurnWords are the words a lead tells the turn boundary in: what the
// conversation and its turns are called.
type nextTurnWords struct {
	turn, whole string
}

// nextTurnWordsFor is the lead's words for m: a schedule's fire, or a
// conversation's turn.
func nextTurnWordsFor(m NextTurn) nextTurnWords {
	if m.Fire {
		return nextTurnWords{turn: "fire", whole: "schedule"}
	}
	return nextTurnWords{turn: "turn", whole: "conversation"}
}

// named is how the lead names the turn whose session it continues: by its id,
// where the engine's record of the session names one.
func (w nextTurnWords) named(turn string) string {
	if turn == "" {
		return "your last " + w.turn
	}
	return w.turn + " `" + turn + "`"
}

// BuildNextTurn is the lead of a run that continues the session its
// conversation's last turn left: the turn boundary the transcript cannot know,
// that what the session read may be stale and what it set up is set up anew,
// which box it is in ([NextTurn.Box]) and, where its harness was cut off, that
// it may end mid-call; a schedule's fire in its words ([NextTurn.Fire]). NOT
// THE SAME-TURN LEAD ([BuildContinuedRound]): the session is another turn's.
// NEVER "THROUGH" A TURN THAT WENT ON PAST ITS SESSION ([NextTurn.WentOn]): the
// session ends where it was kept, so the lead says what the turn did after it
// is not above, or the run would redo or contradict it. A turn lost
// ([NextTurn.Lost]) without that is told through, as far as the engine knows
// the session runs, and that it may not hold the last of what it did.
func BuildNextTurn(m NextTurn) string {
	said := nextTurnWordsFor(m)
	var w strings.Builder
	w.WriteString("## A new " + said.turn + " of this " + said.whole + " begins here" +
		"\nEverything above is this " + said.whole + " as your " + said.turn + "s left it" + nextTurnSpan(m, said) +
		". How they ended is told below, then this " + said.turn + "'s task." +
		"\n- **What you read above may be stale:** read it again before relying on it." +
		"\n- **Skills you loaded above** were set up anew: load them again before relying on them.")
	if m.Box == NextBoxKept || m.Box == NextBoxRecreated || m.Box == NextBoxRestored {
		w.WriteString("\n\n" + keptBox(said.turn, m.Box, m.Removed, m.RemovedMore))
	} else {
		w.WriteString("\n\n## This " + said.turn + " is in a new box\n")
		if why := lastBox(m); why != "" {
			w.WriteString("The box your last " + said.turn + " left " + why + ". ")
		}
		w.WriteString(newBox(m.Checkout) + "\n\n" + boxPaths(m.Home))
	}
	if m.Interrupted {
		w.WriteString("\n\n" + InterruptedSession)
	}
	return w.String()
}

// lastBox is what became of the box the last turn left, where the run is in a
// new one: in a few words, since what the run does about it is the same
// whichever, "" where none was kept.
func lastBox(m NextTurn) string {
	switch m.Box {
	case NextBoxTaken:
		return "was taken by another run"
	case NextBoxElsewhere:
		return "is kept on another node" + unmovedSaid(m.Unmoved)
	case NextBoxGone:
		return "was kept, but its files are gone"
	case NextBoxUnsealed:
		return "was sealed to move, and could not be read back"
	case NextBoxUnrestored:
		return "was sealed to move, and this node was too busy to restore it in time"
	case NextBoxMismatch:
		return "no longer fits what this " + nextTurnWordsFor(m).turn + " runs with (its harness, where it runs, its " +
			"image or its setup changed)"
	case NextBoxUnreachable:
		return "is on storage no node could reach in time"
	case NextBoxSetupUnknown:
		return "could not be brought back to its setup"
	case NextBoxUnstartable:
		return "was given up: several launches in a row could start no job in it"
	}
	return ""
}

// nextTurnSpan is how far the session a conversation's last turn left runs, as
// the clause that follows "as your turns left it". [NextTurnAgain] names the
// turn in [turnAgainSpan]'s words instead, which say nothing of the session.
func nextTurnSpan(m NextTurn, said nextTurnWords) string {
	at := func(open string, t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return open + t.UTC().Format(time.RFC3339)
	}
	switch {
	case m.WentOn:
		span := ", up to a copy kept while " + said.named(m.BaseTurn) + " still worked" + at(", at ", m.CapturedAt) +
			": what that " + said.turn + " did after it is not above"
		if m.Lost {
			span += ", and that " + said.turn + " was lost"
		}
		return span
	case m.Lost:
		return ", through " + said.named(m.BaseTurn) + ", which was lost" + at(" and ended at ", m.EndedAt) +
			": the session above may not hold the last of what it did"
	case m.BaseTurn == "":
		return at(", which ended at ", m.EndedAt)
	}
	return ", through " + said.named(m.BaseTurn) + at(", which ended at ", m.EndedAt)
}

// NextTurnAgain is the lead of a run that continued the session its
// conversation's last turn left, as a later brief to a session of the work that
// may lack it tells it again (runner's leadsAgain): the turn boundary
// [BuildNextTurn] said, in the past tense, what it makes stale, and, of a
// session that began as the one the earlier turns left, that its files are an
// earlier box's, that it ends where it was kept ([NextTurn.WentOn]) or may not
// hold the last of a lost turn ([NextTurn.Lost]), and any cut-off call.
// NEVER THAT THE SESSION ABOVE BEGAN THERE: a lead reaches sessions other than
// the one its brief went to, and one begun with a fresh brief would read its own
// opening as another turn's. NEVER THE NEW BOX: the brief says its own. NEVER
// "EVERYTHING ABOVE": the session may hold this turn's own work after it.
func NextTurnAgain(m NextTurn) string {
	said := nextTurnWordsFor(m)
	var w strings.Builder
	w.WriteString("### A new " + said.turn + " of this " + said.whole + " began here" +
		"\nIt began after your earlier " + said.turn + "s of this " + said.whole + turnAgainSpan(m, said) +
		". How they ended is told below, then its task. What was read before it began may be stale, and a skill " +
		"loaded before it is to be loaded again." +
		"\n\nWhere the session above began as the one those " + said.turn + "s left:")
	switch {
	case m.WentOn:
		w.WriteString("\n- It was kept while " + said.named(m.BaseTurn) + " still worked")
		if !m.CapturedAt.IsZero() {
			w.WriteString(", at " + m.CapturedAt.UTC().Format(time.RFC3339))
		}
		w.WriteString(": what that " + said.turn + " did after it is not in it.")
	case m.Lost:
		w.WriteString("\n- It may not hold the last of what " + said.named(m.BaseTurn) + " did, which was lost.")
	}
	w.WriteString("\n- What it says of files on disk from before this " + said.turn + " is of an earlier box.")
	if m.Interrupted {
		w.WriteString("\n- " + baseCutOffAgain)
	}
	return w.String()
}

// FreshTaskAgain is the lead of a fresh brief, which opened a session of the
// run's own with the turn's task, as a later brief to a session of the work
// that may be a summary tells it again (internal/agent/runner's leadsAgain):
// the task it opened with follows it, rendered again by its teller. NO TURN
// BOUNDARY AND NO BOX: that brief said neither, and the session it reaches may
// have begun as another, so it says only that the work was started on it.
const FreshTaskAgain = "### The task this work was started on" +
	"\nThe session above may show it only in a summary."

// turnAgainSpan is the turn a conversation's last turn left this one after, as
// [NextTurnAgain] names it, the clause that follows "your earlier turns of this
// conversation": that turn, and of how it ended only what is the turn's own,
// when it ended and that it was lost. Nothing of the session it left, which
// [NextTurnAgain] says only of a session that began as that one.
func turnAgainSpan(m NextTurn, said nextTurnWords) string {
	if m.BaseTurn == "" && !m.WentOn && !m.Lost {
		if m.EndedAt.IsZero() {
			return ""
		}
		return ", which ended at " + m.EndedAt.UTC().Format(time.RFC3339)
	}
	span := ", through " + said.named(m.BaseTurn)
	switch {
	case m.Lost && !m.WentOn && !m.EndedAt.IsZero():
		return span + ", which was lost and ended at " + m.EndedAt.UTC().Format(time.RFC3339)
	case m.Lost:
		return span + ", which was lost"
	case !m.WentOn && !m.EndedAt.IsZero():
		return span + ", which ended at " + m.EndedAt.UTC().Format(time.RFC3339)
	}
	return span
}

// baseCutOffAgain is [NextTurnAgain]'s word that the session a conversation's
// last turn left was cut off when it was kept ([InterruptedSession], as
// [BuildNextTurn] tells it), said of a session that began as that one: of
// where it began, never of where it ends, which the brief that tells it again
// says in its own cut-off section.
const baseCutOffAgain = "It was cut off when it was kept: a call in it from before this turn with no result may or " +
	"may not have run, so check its effect before making it again."

// leadsAgainHeader opens the messages a session is told again that carried its
// work on and that it may not show ([LeadsToldAgain]).
const leadsAgainHeader = "## Messages that carried this work on that the session above may not show"

// LeadsToldAgain is the section that tells a session again the messages that
// carried its work on that it may not show, each rendered under its own heading
// (runner's leadsAgain), "" for none: those the job's brief opened with
// where the session is not known to hold it, and every one the run keeps where
// its harness may summarize, in order sent (an unreadable one or a review no
// longer kept said in its place, [LeadUnread], [ReviewNotKept]); and how many
// earlier ones are not kept to tell (cut), said as not kept, never as no longer
// kept: the store may keep them still. TOLD AS MESSAGES IT MAY ALREADY SHOW,
// ONE MESSAGE WHEREVER SHOWN, as [NotesReadAgain] does: an answer read twice
// could be acted on twice. NEVER WHY IT MAY NOT SHOW THEM: the section before
// says that ([InterruptedSession], [InterruptedCopy], [MayBeInterruptedCopy],
// [MayCompactSession]), and here it would say what nothing bears out.
func LeadsToldAgain(leads []string, cut int) string {
	if len(leads) == 0 && cut <= 0 {
		return ""
	}
	var w strings.Builder
	w.WriteString(leadsAgainHeader + "\n")
	switch len(leads) {
	case 0:
		w.WriteString("The session above may not show every message that carried this work on.")
	case 1:
		w.WriteString("Shown both above and here, the message below is ONE message, sent once: do what it asks " +
			"once.")
	default:
		w.WriteString("The " + strconv.Itoa(len(leads)) + " messages below are in the order they were sent. One " +
			"shown both above and here is ONE message, sent once: do what it asks once. Where two differ, the " +
			"later one stands.")
	}
	if cut > 0 {
		w.WriteString("\n\n(+" + strconv.Itoa(cut) + " earlier " + plural(cut, "message", "messages") +
			", not kept to tell again.)")
	}
	for _, lead := range leads {
		w.WriteString("\n\n" + lead)
	}
	return w.String()
}

// plural is one where n is 1, many otherwise.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// LeadUnread is a message that carried the work on that the brief telling it
// again cannot read on the node that builds it ([LeadsToldAgain]): its seal under
// a key that node does not hold, of a kind its build does not know, or one that
// does not open. Told rather than left out, so the run knows a message is
// missing; never a word of what it said.
const LeadUnread = "### A message that carried this work on cannot be read here" +
	"\nThe engine's copy of it does not open on this node."

// ReviewNotKept is a review that sent the work back, said in its place among the
// messages a session is told again ([LeadsToldAgain]) where the turn's record
// no longer keeps the round it closed whole (internal/agent/runner's
// reviewOf): a parked turn past its share folds whole closed rounds into one
// entry keeping their calls by tool and none of their reviews
// (ledger's Iteration.Through). Never a word of what the review said.
//
// IN ITS PLACE, NEVER AMONG THE EARLIER MESSAGES NOT KEPT, which the section
// says before every message it tells: a review can follow a message the section
// tells, and the later of two that differ stands, so said as earlier, the run
// would take the messages before it as standing over a review that may have
// redirected the work. Nor as [LeadUnread], which says the engine holds a copy.
const ReviewNotKept = "### A review that sent this work back, which is not kept" +
	"\nWhat its reviewer said is gone."

// KeyAnswersBefore keys the section [EarlierAnswers] is appended to a fresh
// brief as (internal/agent/runner's continueAgentRun and executeAsAgentRun):
// after the turn's own brief, and before what carries a round on now
// ([KeyCarriedOn]) where one does, so the answers read in the order they came.
const KeyAnswersBefore = "answers_before"

// messagesBeforeHeader opens the messages that carried the turn's work on before
// the brief that tells them ([EarlierAnswers]).
const messagesBeforeHeader = "## Earlier messages that carried this work on"

// EarlierAnswers is the section that tells the leads that carried the turn's
// work on before the brief that tells them, each under a heading saying what it
// was and naming its round ([AnswerRound]; runner's earlierAnswers), oldest
// first, and how many earlier messages are not kept to tell (cut), never as no
// longer kept (the store may keep them still). AN ANSWER IS AN INSTRUCTION TO
// THE TURN, NOT TO ONE ROUND: a run starting a session of its own was told only
// the newest, so it is told every answer in order, the later of two that differ
// standing: said of ANSWERS, since the engine's account of what a run waited for
// is nobody's instruction. fresh is such a run; not fresh is the section told
// again inside the task (runner's taskAgain), where [LeadsToldAgain] says the
// cut, so it is zero. BUILT WITH AN OUTLINE, so the task nests each answer
// ([Prompt.Nested]).
func EarlierAnswers(leads []string, cut int, fresh bool) Prompt {
	if len(leads) == 0 && (cut <= 0 || !fresh) {
		return Prompt{}
	}
	var intro []string
	if len(leads) > 0 {
		intro = append(intro, "In the order they came, each in the round its heading names.")
		if fresh {
			intro = append(intro, "Your session holds none of them.")
		}
	}
	if len(leads) > 1 {
		intro = append(intro, "Where two answers differ, the later one stands.")
	}
	if cut > 0 && fresh {
		which := "The earliest is"
		if cut > 1 {
			which = "The " + strconv.Itoa(cut) + " earliest are"
		}
		intro = append(intro, which+" not kept to tell.")
	}
	b := NewBuilder("\n\n")
	b.Heading(KeyAnswersBefore, messagesBeforeHeader+"\n"+strings.Join(intro, " "))
	for i, lead := range leads {
		// A key per lead: a section's key is unique within its prompt, and
		// each lead is its own heading.
		b.Heading("answer_"+strconv.Itoa(i+1), lead)
	}
	return b.Build()
}

// AnswerRound is how an answer told to a run names the round of the turn it
// came in (round), to a run working in round current, as a suffix of its
// heading: this round; an earlier one, which a review sent back, since a later
// round of a turn is begun by nothing else; or a later one, which no record of
// this build makes and which is named as it is; "" for a round no record names.
func AnswerRound(round, current int) string {
	switch {
	case round <= 0:
		return ""
	case round == current:
		return " (in this round)"
	case round < current:
		return " (in round " + strconv.Itoa(round) + ", which a review sent back)"
	}
	return " (in round " + strconv.Itoa(round) + ")"
}

// HeldCallListed is what an answer told to a run says of the call it answered
// that was made, where the brief that tells it lists the calls of round, the
// round the answer came in, as work already done ([PriorWorkHeader], which
// heads each round "Iteration" and its number): that the call it says is one of
// those, made once, and that the list says how it ended. Never its outcome a
// second time, which would tell one call twice, the second time as a call of its
// own, as no list of a round's calls tells the one a lead tells.
func HeldCallListed(round int) string {
	return "The call was made once: Iteration " + strconv.Itoa(round) + " of the work already done earlier in this " +
		"turn says how it ended."
}

// HeldCallCounted is what an answer told to a run says of the call it answered
// that was made, before what became of the call, where the brief that tells it
// holds round, the round the answer came in, under an entry of the work already
// done ([PriorWorkHeader]) that may count the call rather than list it with how
// it ended (internal/agent/runner's heldIn): a span of rounds a park dropped,
// headed by its first round and its last (internal/agent/ledger's
// Iteration.Through), or a round alone, last not past first, whose record
// counts calls of its tool by tool, or its reads past the list's read cap.
// Said so the run reads the call as one of that entry's, never as a call
// beside the ones the entry counts, and is told how it ended, which the entry
// may not say. A span's rounds are written with "to", never the dash its
// heading has, which a run matches all the same.
func HeldCallCounted(round, first, last int) string {
	heading := "Iteration " + strconv.Itoa(first)
	if last > first {
		heading = "Iterations " + strconv.Itoa(first) + " to " + strconv.Itoa(last)
	}
	return "The call is one of round " + strconv.Itoa(round) + "'s, which " + heading + " of the work already " +
		"done earlier in this turn may only count. "
}

// EarlierUnread is a lead told to a run that the brief cannot read on the node
// that builds it ([EarlierAnswers]), its heading naming its round as
// [AnswerRound] says it (named): its seal under a key that node does not hold,
// or one that does not open. Told rather than left out, as [LeadUnread] is, so
// the run knows a lead is missing; never a word of what it said, and never as
// an answer, which it may not be.
func EarlierUnread(named string) string {
	return "### A message that carried this work on, which cannot be read here" + named +
		"\nThe engine's copy of it does not open on this node."
}
