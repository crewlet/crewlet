package executorkeep

import (
	"fmt"
	"strings"
)

// ValidSessionID reports whether id has the shape every session id a harness mints
// has (Claude Code's UUID, OpenCode's `ses_` and its characters), loosely: 1 to
// [SessionIDMaxBytes] of the characters of [OutsideIDCharset], each written as
// itself by JSON. internal/sandbox holds what a box names to it, and
// [Ending.Fitted] what an end does.
func ValidSessionID(id string) bool {
	return id != "" && len(id) <= SessionIDMaxBytes && !strings.ContainsFunc(id, OutsideIDCharset)
}

// OutsideIDCharset reports whether r is outside the characters an id a box hands
// the engine is held to: letters, digits, `-` and `_`.
func OutsideIDCharset(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
}

// NameableSessions is e naming only sessions a record may name ([ValidSessionID]),
// and what it left out: a spent one with its loss, the count of runs that did not
// start in one, and the summary's, which stays. THE WRITER'S ALONE
// ([Ending.Fitted]): an apply takes any id inside its bound.
func (e Ending) NameableSessions() (Ending, []Left) {
	var left []Left
	leave := func(part, id string) {
		left = append(left, Left{Part: part, Why: fmt.Sprintf("session id %q is not letters, digits, - and _, "+
			"at most %d of them", quoted(id), SessionIDMaxBytes)})
	}
	if e.SpentSessions != nil {
		spent := make([]SpentSession, 0, len(e.SpentSessions))
		for _, s := range e.SpentSessions {
			if !ValidSessionID(s.Session) {
				leave("spent_sessions", s.Session)
				continue
			}
			spent = append(spent, s)
		}
		e.SpentSessions = spent
	}
	if e.Unstarted != nil && !ValidSessionID(e.Unstarted.Session) {
		leave("unstarted", e.Unstarted.Session)
		e.Unstarted = nil
	}
	if s := e.Summary; s != nil && s.Session != "" && !ValidSessionID(s.Session) {
		leave("summary.session", s.Session)
		unnamed := *s
		unnamed.Session = ""
		e.Summary = &unnamed
	}
	return e, left
}
