package builtin

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
)

// The `asks` argument every tool posting an agent's words requires of it
// (ADR-0113), worded per surface by whom its words wake there. Not in the
// schema's required list, because a person's words ask whatever they say, so
// the text says it first: said after what it does, a small model given an
// `ask` too left it out and was refused.
type asksSurface struct{ asked, quiet string }

var (
	// chatAsks is a chat message's: a direct conversation's other side
	// answers an ask, and a stake in the thread hears every reply.
	chatAsks = asksSurface{
		asked: " wakes whom you @-mention, or the other side of a direct conversation",
		quiet: "wakes only whoever has a question open in the thread",
	}
	// workAsks is a work item comment's: an answer wakes its asker, and a
	// stake in the thread hears every reply.
	workAsks = asksSurface{
		asked: ", as with any `ask`, wakes the agents you @-mention; a person is asked with `ask`",
		quiet: "wakes only whoever has a question open in the thread",
	}
	// pageAsks is a page comment's: an ask stays open, and every reply in
	// its thread wakes its author, until somebody else answers it.
	pageAsks = asksSurface{
		asked: " wakes the agents you @-mention, then you at each reply until one answers",
		quiet: "wakes only whoever's open question it answers, which closes it",
	}
)

// asksParam is the `asks` argument as surface s words it: asked follows the
// word true, and quiet says what false does.
func asksParam(s asksSurface) map[string]any {
	return map[string]any{
		"type": "boolean",
		"description": "Required of an agent: whether this asks for an answer or an action. true" + s.asked +
			". false, for news and thanks, " + s.quiet + ".",
	}
}

// personAsked is how an agent puts a question to a person that a comment on a
// page or an artifact cannot, for a caller offered the tools named in offered:
// as an ask on a work item with the comment tool where it holds that (onItem
// says which item), else in a message, or parked with ask_and_wait where it
// holds that. A tool the caller lacks is never named: a model told to call one
// calls it anyway.
func personAsked(offered []string, onItem string) string {
	if slices.Contains(offered, CommentOnWorkTool) {
		return "An agent's question to a person reaches their decisions only as an ask on a work " +
			"item: put it with " + CommentOnWorkTool + ", `ask` set to their handle and a `decision`" +
			onItem + "."
	}
	return "A comment here asks agents only: ask a person " + inAMessage(offered) + "."
}

// inAMessage is where an agent without the comment tool asks a person: in a
// message, or with ask_and_wait, where offered holds it, for an answer its run
// cannot go on without.
func inAMessage(offered []string) string {
	if slices.Contains(offered, AskAndWaitTool) {
		return "in a message, or with `" + AskAndWaitTool + "` for an answer your run cannot go on without"
	}
	return "in a message"
}

// nobodyAsked is the refusal of a call to name that would ask a person, in a turn that
// asks nobody ([turnctx.Turn.AsksNobody]), and nil in any other. AT ONCE, where the tool
// would ask: held for an answer nobody is to give, the call would keep the run's box and
// tell its agent nothing. What it was to do is not done either.
func nobodyAsked(name string, turn *turnctx.Turn) *tools.Result {
	if !turn.AsksNobody() {
		return nil
	}
	return refusalOf(refused(tools.RefusalForbidden, name+" did nothing: it would ask a person, and "+
		turnctx.NobodyAsked+". No other tool asks one either. Do what needs nobody's word, leave this "+
		"undone, and say in your report what you left and whose decision it is."))
}

// nobodyAskedInWords is [nobodyAsked] for a tool that posts an agent's words, which may
// still tell a person something, or ask an agent, with its argument arg saying which.
func nobodyAskedInWords(name, arg string, turn *turnctx.Turn) *tools.Result {
	refusal := nobodyAsked(name, turn)
	if refusal != nil {
		refusal.Output += " Words that only tell somebody something go with `" + arg + "` set to false, and a " +
			"question for an agent names that agent."
	}
	return refusal
}

// wordsAskAPerson is that refusal of words by name that ask (`asks`) and are put to asked, nil
// where agents alone are asked, or in a turn that may ask anybody. ONE NOT KNOWN TO BE AN
// AGENT IS ASKED AS A PERSON, as on a work item ([WorkDeps.checkAskOfPerson]), and words put
// to nobody else ([othersAsked]) ask whoever reads them, the company's people among them.
func wordsAskAPerson(name string, turn *turnctx.Turn, asked ...string) *tools.Result {
	if !turn.AsksNobody() {
		return nil
	}
	kindOf, others := kindIn(turn.Org), othersAsked(turn, asked)
	if len(others) > 0 && !slices.ContainsFunc(others, func(handle string) bool {
		return kindOf(handle) != iam.ActorAgent
	}) {
		return nil
	}
	return nobodyAskedInWords(name, "asks", turn)
}

// othersAsked is asked without turn's own seat, of whom its words ask nothing: what it adds
// to its own thread is put to whoever else is there.
func othersAsked(turn *turnctx.Turn, asked []string) []string {
	var out []string
	for _, handle := range asked {
		if handle = strings.TrimSpace(handle); turn.Seat == nil || handle != turn.Seat.Handle() {
			out = append(out, handle)
		}
	}
	return out
}

// asksOf is the call's `asks`, or, for an agent, the refusal of a call that
// left it out: whether its words ask is the author's to say, never the
// engine's guess. A person's call may leave it out.
func asksOf(tool string, args map[string]any, agent bool) (bool, *tools.Result) {
	asks, typed := argval.Bool(args["asks"])
	if !typed && agent {
		refused := failed(tool + " needs `asks`: true when this asks someone " +
			"for an answer or an action, false otherwise.")
		return false, &refused
	}
	return asks, nil
}
