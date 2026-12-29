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
// reads as one. A runner's collection sets [Result.ShellsStopped] with it, and
// [Result.Scheduled], [Result.TimedOut], [Result.Folded], [Result.Dropped],
// [Result.NotesKept] and [Result.Review], whose names are a job's prompt, a
// sub-agent's description, a hook's word or a step, words from the box as a command is.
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
	return "Shells it left running in the background were stopped with the run before they finished, " +
		"so their results are not in its answer: " + quotedNames(result.ShellsStopped, result.ShellsStoppedMore) + "."
}

// harnessLeftText is a run's report lines for what its harness keeps, cut,
// folded or kept from its agent past its answer ([Result.Scheduled],
// [Result.TimedOut], [Result.Folded], [Result.Dropped], [Result.NotesKept]), and
// for what it refused its agent or let it do unreviewed ([Result.Review]), none for
// none of them.
func harnessLeftText(result Result) []string {
	var lines []string
	review := result.Review
	if review.Unreviewed != "" {
		lines = append(lines, "Its entry has auto mode on, but not every step it took was reviewed first: "+
			review.Unreviewed+".")
	}
	if len(review.Refused) > 0 {
		lines = append(lines, "Its harness's review refused it steps that nobody had asked for or allowed: "+
			quotedNames(review.Refused, review.RefusedMore)+".")
	}
	if len(review.Unjudged) > 0 {
		lines = append(lines, "Its harness refused it steps that its review gave no verdict on: "+
			quotedNames(review.Unjudged, review.UnjudgedMore)+".")
	}
	// A LINE EACH, AS SAID: an entry quotes the hook's own words itself
	// (ADR-0040), which quoting the entry again would escape.
	for _, by := range result.NotesKept {
		lines = append(lines, "A hook of its harness's own kept a person's note from its agent, so that note was "+
			"not delivered: "+by+".")
	}
	if result.NotesKeptMore > 0 {
		lines = append(lines, fmt.Sprintf("Hooks of its harness's own kept %d more of a person's notes from its agent.",
			result.NotesKeptMore))
	}
	if len(result.Folded) > 0 {
		lines = append(lines, "A job it scheduled with its harness fired as the engine gave it a note, and its harness "+
			"folded the job's prompt into the note's turn, where its agent read it: "+
			quotedNames(result.Folded, result.FoldedMore)+".")
	}
	switch dropped := "Its harness may have dropped the fires of other jobs due then, a one-time job's for good"; {
	case len(result.Dropped) > 0 && result.DroppedUnnamed:
		lines = append(lines, dropped+": "+quotedNames(result.Dropped, result.DroppedMore)+", and others it did not name.")
	case len(result.Dropped) > 0:
		lines = append(lines, dropped+": "+quotedNames(result.Dropped, result.DroppedMore)+".")
	case result.DroppedUnnamed:
		lines = append(lines, dropped+".")
	}
	if len(result.Scheduled) > 0 {
		lines = append(lines, "Jobs it scheduled with its harness were still pending as it ended, and a later run "+
			"may fire those its harness keeps past it: "+quotedNames(result.Scheduled, result.ScheduledMore)+".")
	}
	if len(result.TimedOut) > 0 {
		lines = append(lines, "Its harness's own time limit stopped work it had started before that work finished: "+
			quotedNames(result.TimedOut, result.TimedOutMore)+".")
	}
	return lines
}

// quotedNames is names quoted and listed, and how many more there were.
func quotedNames(names []string, more int) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = strconv.Quote(name)
	}
	text := strings.Join(quoted, ", ")
	if more > 0 {
		text += fmt.Sprintf(" (and %d more)", more)
	}
	return text
}
