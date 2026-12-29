package executorkeep

import (
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/provenance"
)

// AN AGENT'S PAST HOLDS ITS EMAILS TOO, word for word: a kept session has what its run read and wrote.
// Who sees which of them is one decision (internal/agent/builtin's EmailSightOf), and a past turn that
// holds one is shown by that same decision ([EmailSight]). So each says what it holds ([EmailHeld]).

// EmailHeld is what a turn holds of its agent's emails: nothing, one conversation, whose key it then
// is, or one of the words below.
type EmailHeld string

const (
	// EmailNone is a turn that no email's words reached.
	EmailNone EmailHeld = ""

	// EmailWritten is a turn that began emails to somebody and has read none: words of its own, which
	// whoever it worked for asked for.
	EmailWritten EmailHeld = "written"

	// EmailOfMany is a turn that has more than one conversation, or one and what it began itself.
	EmailOfMany EmailHeld = "email"

	// EmailOfSite is one that has what a site sent for a sign-up: a code or a link that signs somebody
	// in, which is for no other turn at all.
	EmailOfSite EmailHeld = "site"
)

// EmailHeldMaxBytes bounds one on a record and a row: an email conversation's key, the longest there is.
const EmailHeldMaxBytes = len(emailConversations) + len("00000000-0000-0000-0000-000000000000")

// emailConversations begins the key of every email's conversation (events/types.EmailConversation).
const emailConversations = string(provenance.SourceEmail) + ":"

// EmailOf is what a turn of conversation holds by that alone: the emails of its own thread.
func EmailOf(conversation string) EmailHeld {
	if strings.HasPrefix(conversation, emailConversations) {
		return EmailHeld(conversation)
	}
	return EmailNone
}

// Valid reports whether h is a word of this build.
func (h EmailHeld) Valid() bool {
	return slices.Contains([]EmailHeld{EmailNone, EmailWritten, EmailOfMany, EmailOfSite}, h) || h.isThread()
}

func (h EmailHeld) isThread() bool {
	id, ok := strings.CutPrefix(string(h), emailConversations)
	if !ok {
		return false
	}
	thread, err := uuid.Parse(id)
	return err == nil && thread.String() == id
}

// With is what a turn holds that held h and then got more. A WORD OF A NEWER BUILD STAYS, since nobody
// here can weigh it and [EmailSight.Shows] hands it to no other turn.
func (h EmailHeld) With(more EmailHeld) EmailHeld {
	switch {
	case h == more, more == EmailNone, !h.Valid():
		return h
	case h == EmailNone, !more.Valid(), more == EmailOfSite:
		return more
	case h == EmailOfSite:
		return h
	}
	return EmailOfMany
}

// EmailScope is which of an agent's emails a turn sees.
type EmailScope string

const (
	// EmailsAll is every conversation, but for what a site sent.
	EmailsAll EmailScope = "all"
	// EmailsOfThread is one conversation and no other ([EmailSight.Conversation]).
	EmailsOfThread EmailScope = "thread"
	// EmailsNone is none.
	EmailsNone EmailScope = "none"
)

// EmailScopes is the closed set.
var EmailScopes = []EmailScope{EmailsAll, EmailsOfThread, EmailsNone}

// Valid reports whether s is one of [EmailScopes].
func (s EmailScope) Valid() bool { return slices.Contains(EmailScopes, s) }

// EmailSight is which of an agent's emails one of its turns sees, and so which of its past turns.
//
// A TURN'S READ OF ITS AGENT'S PAST ALWAYS NAMES ONE. The zero sight is no bound at all: it is a
// person's read, whose own right decides about the words, or a run's of the very turn it goes on with.
type EmailSight struct {
	Scope EmailScope `json:"scope"`

	// Conversation is the key of the one that [EmailsOfThread] is about.
	Conversation string `json:"conversation,omitempty"`

	// Turn is the turn itself, which sees what it holds.
	Turn string `json:"turn,omitempty"`
}

// IsZero reports whether s is no bound.
func (s EmailSight) IsZero() bool { return s == EmailSight{} }

// Valid reports whether s is a bound that this build can hold a read to.
func (s EmailSight) Valid() bool {
	return s.Scope.Valid() && (s.Scope == EmailsOfThread) == (EmailOf(s.Conversation) != EmailNone) &&
		(s.Scope == EmailsOfThread || s.Conversation == "")
}

// Shows reports whether s sees turn, which holds held. What it can't tell is not shown.
func (s EmailSight) Shows(turn string, held EmailHeld) bool {
	switch {
	case s.IsZero(), held == EmailNone, s.Turn != "" && turn == s.Turn:
		return true
	case s.Scope == EmailsAll:
		return held.Valid() && held != EmailOfSite
	case s.Scope == EmailsOfThread:
		return held.isThread() && string(held) == s.Conversation
	}
	return false
}
