package boxhelper_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
)

// ENSURE'S ANSWER IS READ PAST WHAT THE LOGIN PROFILE PRINTS, the prelude's own (no node
// on PATH) and the helper's alike: what a silent profile's box answers.
//
// Mutations, each red: start the shell without the mark; take the last line.
func TestEnsuresAnswerIsReadPastWhatTheLoginProfilePrints(t *testing.T) {
	t.Parallel()
	helper := t.TempDir()
	if err := programtest.WriteFile(filepath.Join(helper, "node"), []byte("#!/bin/sh\n"+
		"case \"$1\" in -p) echo 22.23.5 ;; *) echo '"+readyLine+"' ;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"no node": t.TempDir(), "the helper": helper} {
		answer := func(profile string) (boxhelper.Ensure, error) {
			home := t.TempDir()
			// After the machine's own profile, which may set PATH too.
			if err := os.WriteFile(filepath.Join(home, ".profile"),
				[]byte("PATH="+shellword.Quote(path)+"\n"+profile), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", boxhelper.EnsureCommand(home))
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: ensure: %v", name, err)
			}
			said, _ := shellword.LoginSaid(string(out))
			return boxhelper.ParseEnsure(said)
		}
		silent, err := answer("")
		if err != nil {
			t.Fatalf("%s: under a silent profile: %v", name, err)
		}
		for prints, profile := range shellwordtest.PrintingProfiles {
			if got, err := answer(profile); err != nil || got != silent {
				t.Errorf("%s, a profile printing %s: read %+v (%v), want %+v", name, prints, got, err, silent)
			}
		}
	}
}
