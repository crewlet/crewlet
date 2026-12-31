package types

import (
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/provenance"
)

// AN OUTSIDER IS WHOEVER WROTE AN AGENT AN EMAIL and is none of the company's
// people. A turn works for them as it does for a person, and hands them on as it
// does a person ([WorkingFor]), but they have no seat, no app and no name anybody
// can vouch for. So they are named by the thread they wrote in and by nothing of
// their own: the name and the address stand in the engine's store of emails, and a
// carrier, copied onto records and rows that deleting an email never reaches, holds
// neither.
//
// NEVER A STRANGER, whose turn holds no app: an email passes the company's fixed
// rules and its checks before it wakes an agent, and the agent then works with all
// it has (internal/authz's CeilingOutsider). So a carrier that names no thread is
// read as a stranger's, the closed end.

// EmailSource is what an email's wake is stated under, and so the namespace of its
// conversation: the surface a fence names ([provenance.SourceEmail]).
const EmailSource = string(provenance.SourceEmail)

// OutsiderSaid is an outsider as the engine names one to a model or a person, never
// by their thread's id.
const OutsiderSaid = "somebody outside the company who wrote an email"

// EmailConversation is the conversation that every email of thread is part of, as
// internal/notify spells a source's conversations (notify.Namespaced).
func EmailConversation(thread uuid.UUID) string { return EmailSource + ":" + thread.String() }

// EmailThread is the thread that conversation is, and false for one of anything else, or in
// another spelling than [EmailConversation]'s: two spellings of one thread would be two.
func EmailThread(conversation string) (thread uuid.UUID, ok bool) {
	id, ok := strings.CutPrefix(conversation, EmailSource+":")
	if !ok {
		return uuid.Nil, false
	}
	thread, err := uuid.Parse(id)
	if err != nil || thread == uuid.Nil || conversation != EmailConversation(thread) {
		return uuid.Nil, false
	}
	return thread, true
}

// InEmail reports a conversation that is an email thread's, whoever wrote in it: one of
// the company's people, a system or an outsider.
func InEmail(conversation string) bool { return strings.HasPrefix(conversation, EmailSource+":") }

// WHOSE WORDS WORK CAME WITH IS A SECOND FACT BESIDE WHOM IT IS FOR (ADR-0109). An agent at work
// for an outsider writes on what is somebody else's: the reason an item waits, a title, a comment
// in another app. The next turn on that is still for whom the item is, with their bound, and she
// can be asked in it. But the sentence it reads there was made of an outsider's, so the work says
// so wherever it goes ([WorkingFor.WordsOf]), until one of the company's people writes on it. While
// it does it writes first to nobody outside, it joins no run without it, and what it says is no order.

// WordsUntold is a [WorkingFor.WordsOf] where it can't be told whether an outsider's words are
// in the work: read as if they were, the closed end.
const WordsUntold = "untold"

// OutsidersWords reports whether an outsider's words are in the work that w is carried on, and
// whose: THE ONE ANSWER for work that is the outsider's own and for work that came with their
// words. Whose is the email thread they wrote in, or [WordsUntold], as an outsider of no thread's
// are. Whatever else a carrier has where a thread should stand is words too.
func (w *WorkingFor) OutsidersWords() (of string, came bool) {
	switch {
	case w == nil:
		return "", false
	case w.IsOutsiders():
		return w.Login, true
	case w.Kind == WorkingForOutsider:
		return WordsUntold, true
	}
	return w.WordsOf, w.WordsOf != ""
}

// BringsWordsTo reports whether work that w is carried on would bring an outsider's words into a
// run that works for run and has none of them: it is told apart from there, since what it says would
// stand in the run beside what one of the company's people ordered. One outsider's words are not
// another's; words of which it can't be told whose they are count as the same.
func (w *WorkingFor) BringsWordsTo(run *WorkingFor) bool {
	of, came := w.OutsidersWords()
	in, _ := run.OutsidersWords()
	return came && of != in
}

// SpellsWords reports whether [WorkingFor.WordsOf] says something a build writes: nothing, an email
// thread, or [WordsUntold], and never beside an outsider, whose work the words are anyway.
func (w *WorkingFor) SpellsWords() bool {
	_, thread := EmailThread(w.WordsOf)
	return w.WordsOf == "" || w.Kind != WorkingForOutsider && (thread || w.WordsOf == WordsUntold)
}

// WithWords is the carrier of the work that w is carried on, seat's own for nil, where the words of
// the outsider that of names came with it: w's own where of is "" or the work is the outsider's.
// Beside another outsider's it can't be told of any of them whose they are ([WordsUntold]).
func WithWords(w *WorkingFor, seat, of string) *WorkingFor {
	if of == "" || w != nil && w.Kind == WorkingForOutsider {
		return w
	}
	if w == nil {
		return &WorkingFor{Kind: WorkingForSeat, Seat: seat, WordsOf: of}
	}
	with := w.Clone()
	if with.WordsOf != "" && with.WordsOf != of {
		of = WordsUntold
	}
	with.WordsOf = of
	return with
}

// WithoutWords is w as it names whom work is for, whoever's words came with that: nil for nil.
func (w *WorkingFor) WithoutWords() *WorkingFor {
	without := w.Clone()
	if without != nil {
		without.WordsOf = ""
	}
	return without
}

// wordsSaid is whose words work came with, as a follow-up's brief tells it.
func wordsSaid(of string) string {
	if of == WordsUntold {
		return "It can't be told whether the words of " + OutsiderSaid + " are in this work."
	}
	return "The words of " + OutsiderSaid + " are in this work."
}

// AsksNobody reports whether work in conversation, for whom w names, puts no question to a
// person, an approval and a request for access among them: work an email started, WHOEVER
// WROTE IT, and any for an outsider, however far it was handed on, one its carrier does not
// name included. Nothing in an email may have the company's people answer, and a run that
// waits for one would hold its machine, for days perhaps, for somebody outside. Work for one
// of them that only came with an outsider's words asks as any does: her answer is what helps.
func AsksNobody(conversation string, w *WorkingFor) bool {
	return InEmail(conversation) || w != nil && w.Kind == WorkingForOutsider
}

// OutsiderOf is the outsider who wrote in thread, as somebody work is for.
func OutsiderOf(thread uuid.UUID) *WorkingFor {
	return &WorkingFor{Kind: WorkingForOutsider, Login: EmailConversation(thread)}
}

// Outsider is the thread of the outsider w names, and false where it names anybody
// else or no thread ([EmailThread]).
func (w *WorkingFor) Outsider() (thread uuid.UUID, ok bool) {
	if w == nil || w.Kind != WorkingForOutsider {
		return uuid.Nil, false
	}
	return EmailThread(w.Login)
}

// IsOutsiders reports whether w names an outsider ([WorkingFor.Outsider]).
func (w *WorkingFor) IsOutsiders() bool {
	_, ok := w.Outsider()
	return ok
}
