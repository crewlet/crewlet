package mailread_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

var update = flag.Bool("update", false, "write what the messages in testdata read as now")

// TestMessagesAsProgramsWriteThem holds the whole of what is read of a message to a file
// beside it: the copy first, then all else as JSON.
func TestMessagesAsProgramsWriteThem(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/messages/*.eml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no messages: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			m := mailread.Read(bytes.ReplaceAll(source, []byte("\n"), []byte("\r\n")))
			if err := m.Validate(); err != nil {
				t.Error(err)
			}
			text := m.Text
			m.Text = ""
			rest, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got := text + "\n\n=====\n" + string(rest) + "\n"
			golden := strings.TrimSuffix(path, ".eml") + ".txt"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, want)
			}
		})
	}
}
