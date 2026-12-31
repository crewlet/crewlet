package executorkeep

import (
	"regexp"
	"strings"
)

// BoxHome is what a kept text names the home of the box it is in: a direct box's is made with the box,
// so by its path what a run wrote would lead nowhere in the seat's next one (ADR-0211).
const BoxHome = "${BOX_HOME}"

// What tells a home's path in a text from a part of another path: `/home/user` is no home in
// `/home/username`, `/home/user.bak`, `src/home/user` or `https://example.com/home/user`.
var (
	// homeGoesOn is a home's last name going on after it.
	homeGoesOn = regexp.MustCompile(`^\.?[\w-]`)

	// pathBefore is the end of a path a home's would go on from, and letterBefore a letter that is
	// none: an option's (`-I/home/user/include`), or an escape's (`\n/home/user`).
	pathBefore   = regexp.MustCompile(`[\w.~*})-]$`)
	letterBefore = regexp.MustCompile(`(?:(?:^|[^\w.-])-|\\)[A-Za-z]$`)
)

// WithoutHome is text, as a box whose home is at homes holds it, as the seat keeps it: with [BoxHome]
// in place of each path of the home. What says [BoxHome] itself is kept with a `!` more before its
// brace, so that [WithHome] gives every text back as it was.
func WithoutHome(text string, homes ...string) string {
	return eachHome(text, func(marks int) string { return boxHome(marks + 1) }, func(at int) int {
		for _, home := range homes {
			rest, ok := strings.CutPrefix(text[at:], home)
			if !ok || home == "" || homeGoesOn.MatchString(rest) {
				continue
			}
			if before := text[max(0, at-3):at]; !pathBefore.MatchString(before) || letterBefore.MatchString(before) {
				return len(home)
			}
		}
		return 0
	})
}

// WithHome is kept, a text a seat keeps, as a box whose home is at home is given it.
func WithHome(kept, home string) string {
	return eachHome(kept, func(marks int) string {
		if marks == 0 {
			return home
		}
		return boxHome(marks - 1)
	}, func(int) int { return 0 })
}

// boxHome is [BoxHome] with marks of `!` before its brace.
func boxHome(marks int) string {
	return strings.TrimSuffix(BoxHome, "}") + strings.Repeat("!", marks) + "}"
}

// eachHome is text with [BoxHome] in place of each path there that path gives a length of, by where it
// begins, and named in place of each [BoxHome] text holds itself, by how many marks it has.
func eachHome(text string, named func(marks int) string, path func(at int) int) string {
	var out strings.Builder
	open, written, at := strings.TrimSuffix(BoxHome, "}"), 0, 0
	for {
		next := strings.IndexAny(text[at:], "/$")
		if next < 0 {
			break
		}
		at += next
		length, to := path(at), BoxHome
		if rest, ok := strings.CutPrefix(text[at:], open); ok {
			marks := len(rest) - len(strings.TrimLeft(rest, "!"))
			if strings.HasPrefix(rest[marks:], "}") {
				length, to = len(open)+marks+len("}"), named(marks)
			}
		}
		if length == 0 {
			at++
			continue
		}
		out.WriteString(text[written:at])
		out.WriteString(to)
		at += length
		written = at
	}
	if written == 0 {
		return text
	}
	out.WriteString(text[written:])
	return out.String()
}
