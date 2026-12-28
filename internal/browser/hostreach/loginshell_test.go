package hostreach

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
)

// THE BOX'S LINE IS READ PAST WHAT THE LOGIN PROFILE PRINTS, the shell's own (no node on
// PATH) and node's alike: what a silent profile's box says.
//
// Mutations, each red: start the shell without the mark; take the last line.
func TestTheBoxsLineIsReadPastWhatTheLoginProfilePrints(t *testing.T) {
	t.Parallel()
	node := t.TempDir()
	if err := programtest.WriteFile(filepath.Join(node, "node"), []byte("#!/bin/sh\nprintf '%s' '"+cleanLine(testKernel)+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"no node": t.TempDir(), "node": node} {
		answer := func(profile string) (boxLine, lineState) {
			home := t.TempDir()
			// After the machine's own profile, which may set PATH too.
			if err := os.WriteFile(filepath.Join(home, ".profile"),
				[]byte("PATH="+shellword.Quote(path)+"\n"+profile), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", Command())
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: the box's half: %v", name, err)
			}
			said, _ := shellword.LoginSaid(string(out))
			return parseLine(said)
		}
		silent, state := answer("")
		if state != lineRead {
			t.Fatalf("%s: under a silent profile the line reads as %v", name, state)
		}
		for prints, profile := range shellwordtest.PrintingProfiles {
			if got, state := answer(profile); state != lineRead || got != silent {
				t.Errorf("%s, a profile printing %s: read %+v (%v), want %+v", name, prints, got, state, silent)
			}
		}
	}
}
