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

// AsksNobody reports whether work in conversation, for whom w names, puts no question to a
// person, an approval and a request for access among them: work an email started, WHOEVER
// WROTE IT, and any for an outsider, however far it was handed on, one its carrier does not
// name included. Nothing in an email may have the company's people answer, and a run that
// waits for one would hold its machine, for days perhaps, for somebody outside.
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
