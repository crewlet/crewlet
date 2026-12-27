package catalog

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/assistant/cards"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A GENERIC REQUEST IS NAMED FOR THE RESOURCE IT REACHES, never for its route
// pattern ("Seat · engineer"): the card, its step and a change's prepare step
// are all titled by [RequestTitle]. It reads the PATH, not the reference's
// prose, which cannot be cut to a noun without a guess the next row breaks:
//   - the noun is the last literal segment, singular when a wildcard follows
//     it (`/config/roles/{id}` reads one role);
//   - a resource two or more literals deep names the one above too
//     (`/tokens/breakdown` is "Tokens breakdown");
//   - the call's filled values follow (`File · ENG › docs/plan.md`);
//   - a family whose path misnames it is named as people call it
//     ([resources]): a role is a seat;
//   - an act-route call is named for its tool ("React to message").

// TitleValueBytes bounds one path value in a title: a handle, a key or a short
// path reads whole, and a value the model wrote longer than a line is cut
// rather than widening the card's heading past the drawer.
const TitleValueBytes = 80

// RequestTitle is the title of the request a generic call names on pattern
// ("GET /config/roles/{id}") with the wildcard values
// path holds, as a person reads it. Every value passes redact.Secrets: a value
// is the model's to write, and a credential it pasted into a path is a
// credential in a heading.
func RequestTitle(pattern string, path map[string]string) string {
	if tool := oneLineValue(path["tool"]); strings.TrimSpace(pattern) == ActRoute && tool != "" {
		return cards.Humanise(tool)
	}
	_, template, found := strings.Cut(strings.TrimSpace(pattern), " ")
	if !found {
		template = pattern
	}
	segments := strings.Split(strings.Trim(template, "/"), "/")
	var literals []int
	var values []string
	for i, segment := range segments {
		name, wild := wildcardName(segment)
		switch {
		case segment == "" || name == "$":
		case wild:
			if v := oneLineValue(path[name]); v != "" {
				values = append(values, v)
			}
		default:
			literals = append(literals, i)
		}
	}
	if len(literals) == 0 {
		return "API"
	}
	last := literals[len(literals)-1]
	noun := cards.Humanise(segments[last])
	followed := false
	for _, segment := range segments[last+1:] {
		if name, wild := wildcardName(segment); wild && name != "$" {
			followed = true
		}
	}
	switch {
	case followed:
		noun = cards.Singular(noun)
	case len(literals) > 1 && len(values) == 0 && literals[len(literals)-2] == last-1:
		// A FIXED RESOURCE BENEATH ANOTHER: the one above names it.
		noun = cards.Humanise(segments[last-1]) + " " + lowerFirst(noun)
	}
	// WHAT A PERSON CALLS IT, where the path says it wrong: a
	// `/config/roles/{id}` is a seat ([resources]). A family that gives no
	// noun of its own, as a restart's, is named by its path.
	if r, ok := resourceAt(template); ok && r.Noun != "" {
		noun = capitalised(r.Noun)
	}
	if len(values) == 0 {
		return noun
	}
	return noun + " · " + strings.Join(values, " › ")
}

// wildcardName is a segment's wildcard name ("id" for `{id}`, "path" for
// `{path...}`), and whether the segment is one.
func wildcardName(segment string) (string, bool) {
	if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
		return "", false
	}
	return strings.TrimSuffix(strings.Trim(segment, "{}"), "..."), true
}

// oneLineValue is one path value as a title carries it: redacted, trimmed as
// [fill] sends it, and within [TitleValueBytes]. A value holding a character a
// person cannot tell apart (a line break, a zero-width or a non-breaking space)
// is spelled out quoted, so the title never reads as a value it is not.
func oneLineValue(v string) string {
	v = strings.TrimSpace(redact.Secrets(v))
	if strings.ContainsFunc(v, func(r rune) bool { return unseen(r) || unicode.IsSpace(r) && r != ' ' }) {
		v = strconv.Quote(v)
	}
	if len(v) > TitleValueBytes {
		v = textcut.Within(v, TitleValueBytes)
	}
	return v
}

// unseen reports a character nobody sees: a control or format character, or a
// line or paragraph separator.
func unseen(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// lowerFirst is a noun inside a phrase: its first letter lowered, unless it
// opens an initialism ("MCP servers" stays).
func lowerFirst(s string) string {
	if len(s) > 1 && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// callTitle is the title of the request a generic call names: [RequestTitle]
// of its route and the path values it filled in. The method plays no part.
func callTitle(args Args) string {
	path, _ := pathValues(args["path"])
	return RequestTitle(args.String("route"), path)
}
