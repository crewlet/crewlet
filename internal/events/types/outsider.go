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

// InEmail reports a conversation that is an email thread's, whoever wrote in it: one of
// the company's people, a system or an outsider.
func InEmail(conversation string) bool { return strings.HasPrefix(conversation, EmailSource+":") }

// OutsiderOf is the outsider who wrote in thread, as somebody work is for.
func OutsiderOf(thread uuid.UUID) *WorkingFor {
	return &WorkingFor{Kind: WorkingForOutsider, Login: EmailConversation(thread)}
}

// Outsider is the thread of the outsider w names, and false where it names anybody
// else, no thread, or one in another spelling than [EmailConversation]'s: two
// spellings of one outsider would be two.
func (w *WorkingFor) Outsider() (thread uuid.UUID, ok bool) {
	if w == nil || w.Kind != WorkingForOutsider {
		return uuid.Nil, false
	}
	thread, err := uuid.Parse(strings.TrimPrefix(w.Login, EmailSource+":"))
	if err != nil || thread == uuid.Nil || w.Login != EmailConversation(thread) {
		return uuid.Nil, false
	}
	return thread, true
}

// IsOutsiders reports whether w names an outsider ([WorkingFor.Outsider]).
func (w *WorkingFor) IsOutsiders() bool {
	_, ok := w.Outsider()
	return ok
}
