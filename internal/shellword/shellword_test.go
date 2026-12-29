package shellword_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A QUOTED WORD IS READ BACK AS IT WAS WRITTEN, whatever it holds: a POSIX
// shell given `printf %s <word>` prints exactly the value (quotes, a command
// substitution, a backquote, a separator, a glob, a newline) and runs none of
// it.
//
// Mutation: quote without escaping the inner single quote and the quote rows
// end the word early and fail (and the substitution row runs `touch`).
func TestAShellWordIsReadBackLiterally(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, value := range []string{
		"",
		"plain",
		"dir with 'quote'",
		"'",
		"''",
		`a$(touch x)'b`,
		"`touch y`",
		"; touch z",
		`"$HOME" * ?`,
		"line one\nline two\n",
		`back\slash\'`,
		"tab\there",
		"ü and ☃",
	} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf %s "+shellword.Quote(value))
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("printf of %q: %v", value, err)
			continue
		}
		if string(out) != value {
			t.Errorf("the shell read %q back as %q", value, out)
		}
	}
	for _, name := range []string{"x", "y", "z"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("a quoted word ran a command: %s was created", name)
		}
	}
}

// A LINE SURVIVES BEING PASTED INTO A SHELL. A value with nothing a shell
// reads specially is written as it is; anything else is single-quoted, a
// quote inside it included.
//
// Mutation: write every value bare and the spaced and quoted rows fail.
func TestAWordIsQuotedOnlyWhereAShellWouldReadIt(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"jane.doe":             "jane.doe",
		"2026-06-01T00:00:00Z": "2026-06-01T00:00:00Z",
		"ci:release":           "ci:release",
		"two words":            "'two words'",
		"${NAME}":              "'${NAME}'",
		"it's":                 `'it'\''s'`,
		"":                     "''",
	} {
		if got := shellword.Word(value); got != want {
			t.Errorf("Word(%q) = %s, want %s", value, got, want)
		}
	}
}

// A PRINTED ANSWER IS READ BACK AS THE VALUE IT ENCODES, whatever its strings
// hold: a shell runs [shellword.PrintJSON]'s command and prints JSON that
// decodes to it, a reason with an apostrophe, a double quote, a backslash, a
// newline or a substitution included, and runs none of it.
//
// Mutation: build the command by hand, `printf '%s' '{"reason":"` + reason +
// `"}'`, and every row but the plain one fails.
func TestAPrintedAnswerIsReadBackAsItsValue(t *testing.T) {
	t.Parallel()
	type answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	dir := t.TempDir()
	for _, reason := range []string{
		"plain words",
		"the server's tools",
		`a "quoted" word`,
		`back\slash`,
		"line one\nline two",
		`$(touch x) and ` + "`touch y`",
	} {
		want := answer{Decision: "deny", Reason: reason}
		command, err := shellword.PrintJSON(want)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		cmd.Dir = dir
		out, err := cmd.Output()
		var got answer
		if err != nil || json.Unmarshal(out, &got) != nil || got != want {
			t.Errorf("the shell printed %q (%v) for %+v", out, err, want)
		}
	}
	for _, name := range []string{"x", "y"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("a printed answer ran a command: %s was created", name)
		}
	}
}
