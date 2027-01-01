package sandbox_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN IN A DIRECT BOX FINDS WHAT THE ENGINE FINDS, behind what the host's login profile leads to: a
// profile that makes a PATH of its own, as Debian's does, would hide a harness kept in ~/.local/bin. And
// it is what [sandbox.DirectPath] says, by which agents go to the nodes that have their programs.
//
// Mutations, each red: hand the box no PATH of the engine's; put it before the profile's; leave it out
// of its login shell; ask for the PATH outside a login shell.
func TestADirectBoxFindsWhatTheEngineFinds(t *testing.T) {
	engine, profile := t.TempDir(), t.TempDir()
	for path, says := range map[string]string{
		filepath.Join(engine, "a-harness"): "the harness", filepath.Join(engine, "a-tool"): "the engine's",
		filepath.Join(profile, "a-tool"): "the profile's",
	} {
		sandbox.WriteExecutable(t, path, "#!/bin/sh\necho "+shellword.Quote(says)+"\n")
	}
	t.Setenv("PATH", engine+string(filepath.ListSeparator)+os.Getenv("PATH"))

	box := directBox(t)
	if err := box.WriteFile(t.Context(), box.Home()+"/.profile",
		[]byte(fmt.Sprintf("PATH=%s:/usr/bin:/bin\nexport PATH\n", profile))); err != nil {
		t.Fatalf("write the profile: %v", err)
	}
	got, err := box.Exec(t.Context(), shellword.Login("a-harness; a-tool"), sandbox.ExecOptions{})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if said, _ := shellword.LoginSaid(got.Stdout); said != "the harness\nthe profile's\n" {
		t.Errorf("the box's shell ran %q, want the engine's harness and the profile's tool (%s)", said, got.Stderr)
	}

	path, err := sandbox.DirectPath(t.Context())
	if err != nil {
		t.Fatalf("DirectPath: %v", err)
	}
	before, found := strings.CutSuffix(path, string(filepath.ListSeparator)+os.Getenv("PATH"))
	if !found || before == "" {
		t.Errorf("PATH in a direct box is said to be %q, want the login shell's own and the engine's behind it", path)
	}
}
