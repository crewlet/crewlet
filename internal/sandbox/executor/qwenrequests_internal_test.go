package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN'S NEW LINES COME WHOLE OFF BOTH ITS FILES ([qwenNewLines]): a chat file
// that ends inside a line, as a killed run leaves it, takes no record beside it
// into that line, and neither file's lines from before the run are among them.
//
// Mutation: read the two as one text, or either from its start, and the lines
// differ.
func TestAQwenRunsNewLinesAreWholeOffBothItsFiles(t *testing.T) {
	t.Parallel()
	const earlier, cut = `{"type":"user","n":1}`, `{"type":"assistant","message":{"par`
	const before, first, second = `{"kind":"request","n":1}`, `{"kind":"request","n":2}`, `{"kind":"request","n":3}`
	chat := filepath.Join(t.TempDir(), "s.jsonl")
	for path, text := range map[string]string{
		chat: earlier + "\n" + cut,
		strings.TrimSuffix(chat, ".jsonl") + qwenTelemetryExt: before + "\n" + first + "\n" + second + "\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		chatLines, requestLines int
		want                    []string
	}{
		{0, 0, []string{earlier, cut, before, first, second}},
		{1, 1, []string{cut, first, second}},
	} {
		out := runSh(t, fmt.Sprintf("%scf=%s n=%d qwtn=%d\n%sqwnew\n", unreadRecordShell, shellword.Quote(chat), tc.chatLines,
			tc.requestLines, qwenNewLines))
		if got := strings.Fields(string(out)); !slices.Equal(got, tc.want) {
			t.Errorf("past %d lines of its chat and %d of its requests, the run's new lines are %q, want %q", tc.chatLines,
				tc.requestLines, got, tc.want)
		}
	}
}
