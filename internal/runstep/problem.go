package runstep

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// ExitCode opens why a command that exited non-zero failed: its code after it,
// then what it printed. A problem is told by what was printed alone, or one
// error would be two problems by whether anything was printed before it.
const ExitCode = "exit code "

// errorWords and callWords are how many plain words a line needs to name a
// problem: two are as often how a program signs off as what went wrong in it.
const (
	errorWords = 3
	callWords  = 2
)

// problemOf is which problem s is, "" where its words say too little: a digest
// of the program its box lacks; else of the plain words of its error's last
// line, where that is known ([Cut]) and says why it failed; else of its call's.
func problemOf(s Step) string {
	line := cmp.Or(s.Last, printed(s.First))
	if program := lacked(line); program != "" {
		return problem("program", program)
	}
	if said := plainWords(line); line != Cut && len(said) >= errorWords && saysWhy(said) {
		return problem("error", said...)
	}
	if said := plainWords(command(s.Call)); len(said) >= callWords {
		return problem("call", said...)
	}
	return ""
}

// problem is the digest of said, words of kind.
func problem(kind string, said ...string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + strings.Join(said, " ")))
	return hex.EncodeToString(sum[:8])
}

// lackedProgram is how a shell says it has no such program, its name in one of
// the groups: zsh, then bash, then the /bin/sh of Debian and Alpine.
var lackedProgram = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:command not found: (\S+)|(?:^|\s)(\S+): command not found|` +
		`sh: (?:(?:line )?\d+: )?(\S+): not found)$`)
})

// lacked is the program line, a shell's, says is not in its box, "" where it
// says no such thing. READ BY NAME, since each shell words it its own way and
// the name is what one of these has that another has not: as plain words, a
// name with a digit in it (python3) would be left out, and one program would be
// a problem a shell.
func lacked(line string) string {
	said := lackedProgram().FindStringSubmatch(line)
	if said == nil {
		return ""
	}
	return cmp.Or(said[1:]...)
}

// failureWords are what a program tells any failure in: that it failed, how
// many of what, and where to read more.
var failureWords = strings.Fields(`
	a about all an and any are as at be been by can could did do does done due for from had has have how if in is it
	more no not of off on or out see than that the then there this to try up was were what when while will with you your
	abort aborted code complete completed error errors err exception exit exited fail failed failing failure failures fatal
	finished found nonzero ok pass passed previous problem problems return returned skipped status stopped succeeded
	success successful successfully total warning warnings
	bin build builds checked command commands compile compiled details documentation elifecycle files help information info
	job jobs lib lifecycle line log logs matching note output process ran recipe rerun result results run running script
	solve source step steps subcommand suite suites target task tasks test tests time usage visit
	gradle jest maven ninja npm pnpm pytest yarn`)

// saysWhy is whether said, a line's plain words, has one beyond [failureWords].
// A line of those alone is how a package manager, a test runner or a build tool
// signs off, whatever went wrong before it ("A complete log of this run can be
// found in", "2 failed, 5 passed in 0.4s"): two failures that end on it are no
// sign of one problem, and their calls tell them apart.
func saysWhy(said []string) bool {
	return slices.ContainsFunc(said, func(w string) bool { return !slices.Contains(failureWords, w) })
}

// printed is why, a step's first line, without the exit code it may open with.
func printed(why string) string {
	if code, ok := strings.CutPrefix(why, ExitCode); ok {
		_, why, _ = strings.Cut(code, ": ")
	}
	return why
}

// command is call without the login shell it was handed to, as Codex states each
// of its commands (`/bin/bash -lc 'go test ./...'`), and without the step into a
// directory it opens on.
func command(call string) string {
	if shell, script, ok := strings.Cut(call, " -lc "); ok && !strings.Contains(shell, " ") &&
		strings.HasSuffix(shell, "sh") {
		call = strings.Trim(script, `'"`)
	}
	for {
		into, rest, ok := strings.Cut(call, "&&")
		if !ok || len(strings.Fields(into)) != 2 || !strings.HasPrefix(into, "cd ") {
			return call
		}
		call = strings.TrimSpace(rest)
	}
}

// plainWords is line's words that are letters alone, in lower case: no path, no
// number and nothing quoted, which is what differs between two turns that met
// one problem.
func plainWords(line string) []string {
	var out []string
	for word := range strings.FieldsSeq(unquoted(line)) {
		word = strings.TrimFunc(word, func(r rune) bool { return !inWord(r) })
		if word != "" && !strings.ContainsFunc(word, func(r rune) bool { return !isLetter(r) && !joinsLetters(r) }) {
			out = append(out, strings.ToLower(word))
		}
	}
	return out
}

// unquoted is line with a space for every text it quotes. A quote opens only
// where no word runs into it, so the one in "can't" is an apostrophe, and one
// that nothing closes quotes nothing.
func unquoted(line string) string {
	var out strings.Builder
	before := ' '
	for line != "" {
		r, size := utf8.DecodeRuneInString(line)
		rest := line[size:]
		if at := strings.IndexAny(rest, closes(r)); at >= 0 && !inWord(before) {
			before, size = utf8.DecodeRuneInString(rest[at:])
			line = rest[at+size:]
			out.WriteByte(' ')
			continue
		}
		out.WriteRune(r)
		line, before = rest, r
	}
	return out.String()
}

// closes is what may end the text that r opens, "" where it opens none.
func closes(r rune) string {
	switch r {
	case '\'', '"':
		return string(r)
	case '`':
		return "`'"
	case '‘':
		return "’"
	case '“':
		return "”"
	}
	return ""
}

func inWord(r rune) bool { return isLetter(r) || unicode.IsDigit(r) }

func isLetter(r rune) bool { return unicode.IsLetter(r) || unicode.IsMark(r) }

func joinsLetters(r rune) bool { return r == '-' || r == '\'' || r == '’' }
