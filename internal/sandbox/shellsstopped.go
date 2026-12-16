package sandbox

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact"
)

// MaxShellsNamed and MaxShellNameRunes bound what a run's report says of the
// shells that ended with it ([Result.ShellsStopped]). The report is handed to
// the turn that resumes, in its prompt, and a command may be a whole heredoc:
// five names, each one line of at most 200 characters, say what was running
// without the report growing with what the model ran.
const (
	MaxShellsNamed    = 5
	MaxShellNameRunes = 200
)

// BoundShells is names held to [MaxShellsNamed], each redacted whole as the
// run's report is ([redact.Secrets]), then its first non-empty line cut to
// [MaxShellNameRunes] (an ellipsis ending one cut), and how many more there
// were: a command may hold a credential, and half of one cut first no longer
// reads as one. A runner's collection sets [Result.ShellsStopped] with it.
func BoundShells(names []string) (kept []string, more int) {
	for _, name := range names {
		if len(kept) == MaxShellsNamed {
			more++
			continue
		}
		kept = append(kept, shellLine(redact.Secrets(name)))
	}
	return kept, more
}

// shellLine is name's first non-empty line, cut to [MaxShellNameRunes] runes
// (the last an ellipsis where it was cut, or where more lines followed), never
// splitting a character.
func shellLine(name string) string {
	name = strings.ToValidUTF8(strings.TrimSpace(name), "�")
	line, rest, _ := strings.Cut(name, "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= MaxShellNameRunes && rest == "" {
		return line
	}
	if runes := []rune(line); len(runes) >= MaxShellNameRunes {
		line = string(runes[:MaxShellNameRunes-1])
	}
	return line + "…"
}

// withoutShells is result as a run the engine ended reports it: no shells
// named, since its report already says it was cut short, which ended them.
func withoutShells(result Result) Result {
	result.ShellsStopped, result.ShellsStoppedMore = nil, 0
	return result
}

// shellsStoppedText is a run's report line for the shells that ended with it
// ([Result.ShellsStopped]).
func shellsStoppedText(result Result) string {
	quoted := make([]string, len(result.ShellsStopped))
	for i, name := range result.ShellsStopped {
		quoted[i] = strconv.Quote(name)
	}
	more := ""
	if result.ShellsStoppedMore > 0 {
		more = fmt.Sprintf(" (and %d more)", result.ShellsStoppedMore)
	}
	return fmt.Sprintf("Shells it left running in the background were stopped with the run before they finished, "+
		"so their results are not in its answer: %s%s.", strings.Join(quoted, ", "), more)
}
