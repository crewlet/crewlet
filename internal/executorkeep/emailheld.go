package executorkeep

import (
	"slices"
	"strings"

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
// IT NEVER MOVES: every node folds a longer one to the same word ([EmailHeld.With]), and one that held
// it to another bound would write another row.
const EmailHeldMaxBytes = len(emailConversations) + len("00000000-0000-0000-0000-000000000000")

// emailConversations begins the key of every email's conversation (events/types.EmailConversation), and
// conversationsEnd is past the last one, for a read that seeks them by their order.
const (
	emailConversations = string(provenance.SourceEmail) + ":"
	conversationsEnd   = string(provenance.SourceEmail) + ";"
)

// EmailOf is what a turn of conversation holds by that alone: the emails of its own thread.
func EmailOf(conversation string) EmailHeld {
	switch {
	case !strings.HasPrefix(conversation, emailConversations):
		return EmailNone
	case len(conversation) > EmailHeldMaxBytes: // no thread's, and so one that nobody can weigh
		return EmailOfSite
	}
	return EmailHeld(conversation)
}

// EmailWrittenIn is what a turn of conversation holds once it began an email to somebody. IN AN EMAIL'S
// CONVERSATION NO MORE THAN BEFORE: one person writes there, who asked for it or gets it. With a word of
// its own beside that conversation the turn would hold several, which none of its next ones may see.
func EmailWrittenIn(conversation string) EmailHeld {
	if of := EmailOf(conversation); of != EmailNone {
		return of
	}
	return EmailWritten
}

// Valid reports whether h is a word of this build.
func (h EmailHeld) Valid() bool {
	return slices.Contains([]EmailHeld{EmailNone, EmailWritten, EmailOfMany, EmailOfSite}, h) || h.isConversation()
}

func (h EmailHeld) isConversation() bool { return EmailOf(string(h)) == h && h != EmailNone }

// With is what a turn holds that held h and then got more. A WORD OF A NEWER BUILD STAYS, since nobody
// here can weigh it and [EmailSight.Shows] hands it to no other turn. One past its bound is no word: it
// counts as what no other turn is shown.
func (h EmailHeld) With(more EmailHeld) EmailHeld {
	if len(more) > EmailHeldMaxBytes {
		more = EmailOfSite
	}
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

// SeenSQL is [EmailSight.Shows] over a turn's row whose columns are turn and emails, and [EmailSight.SeenArgs]
// what it is asked with. THE TWO ARE ONE RULE, which a test holds over every word and every sight: a page
// that left out a row after it was read would tell by its count and its cursor that there is one.
func SeenSQL(turn, emails string) string {
	return "(? = '' OR " + emails + " = '' OR " + turn + " = ? OR " + emails + " = ? OR (? = '" + string(EmailsAll) +
		"' AND (" + emails + " IN ('" + string(EmailWritten) + "', '" + string(EmailOfMany) + "') OR (" + emails +
		" >= '" + emailConversations + "' AND " + emails + " < '" + conversationsEnd + "'))))"
}

// SeenArgs is what a statement of [SeenSQL] is asked with, for s, in its order.
func (s EmailSight) SeenArgs() []any {
	scope, conversation := string(s.Scope), ""
	if s.Scope == EmailsOfThread {
		conversation = s.Conversation
	}
	if scope == "" && !s.IsZero() { // no scope is no bound, and this names one
		scope = string(EmailsNone)
	}
	return []any{scope, s.Turn, conversation, scope}
}

// Shows reports whether s sees turn, which holds held. What it can't tell is not shown.
func (s EmailSight) Shows(turn string, held EmailHeld) bool {
	switch {
	case s.IsZero(), held == EmailNone, s.Turn != "" && turn == s.Turn:
		return true
	case s.Scope == EmailsAll:
		return held.Valid() && held != EmailOfSite
	case s.Scope == EmailsOfThread:
		return string(held) == s.Conversation
	}
	return false
}
