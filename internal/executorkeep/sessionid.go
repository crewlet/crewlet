package executorkeep

import "strings"

// ValidSessionID reports whether id has the shape every session id a harness mints
// has (Claude Code's UUID, OpenCode's `ses_` and its characters), loosely: 1 to
// [SessionIDMaxBytes] of the characters of [OutsideIDCharset], each written as
// itself by JSON. internal/sandbox holds what a box names to it, and
// [Ending.Validate] what an end does.
func ValidSessionID(id string) bool {
	return id != "" && len(id) <= SessionIDMaxBytes && !strings.ContainsFunc(id, OutsideIDCharset)
}

// OutsideIDCharset reports whether r is outside the characters an id a box hands
// the engine is held to: letters, digits, `-` and `_`.
func OutsideIDCharset(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
}

// NameableSessions is e naming only sessions a record may name ([ValidSessionID]),
// and how many it left out: a spent one with its loss, the count of runs that did not
// start in one, and the summary's, which stays. AN ODD ID NEVER COSTS A TURN ITS
// END, which [Ending.Validate] refuses whole.
func (e Ending) NameableSessions() (named Ending, left int) {
	if e.SpentSessions != nil {
		spent := make([]SpentSession, 0, len(e.SpentSessions))
		for _, s := range e.SpentSessions {
			if ValidSessionID(s.Session) {
				spent = append(spent, s)
			}
		}
		left += len(e.SpentSessions) - len(spent)
		e.SpentSessions = spent
	}
	if e.Unstarted != nil && !ValidSessionID(e.Unstarted.Session) {
		e.Unstarted, left = nil, left+1
	}
	if s := e.Summary; s != nil && s.Session != "" && !ValidSessionID(s.Session) {
		unnamed := *s
		unnamed.Session = ""
		e.Summary, left = &unnamed, left+1
	}
	return e, left
}
