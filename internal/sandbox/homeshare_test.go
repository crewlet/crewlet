package sandbox_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SETUP FILE KEPT AS A LINK IS WRITTEN WHERE THE LINK LEADS HOWEVER ITS STEP
// SPELLS THE PATH: under the home, from `~`, or whole. The person's link stays.
//
// Mutation: resolve only a path spelled whole, and a case goes red.
func TestASetupFileKeptAsALinkIsWrittenHoweverItsPathIsSpelled(t *testing.T) {
	t.Parallel()
	for name, spell := range map[string]func(home string) string{
		"relative":    func(string) string { return ".config/tool/token" },
		"from a ~":    func(string) string { return "~/.config/tool/token" },
		"spelled out": func(home string) string { return home + "/.config/tool/token" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { box.Close(t.Context()) })
			target := filepath.Join(t.TempDir(), "token")
			link := filepath.Join(box.Home(), ".config/tool/token")
			if err = os.WriteFile(target, []byte("the person's"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err = os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if err = sandbox.ApplySetup(t.Context(), box, []sandbox.SetupStep{{Name: "auth",
				Files: map[string]string{spell(box.Home()): "the step's"}}}, nil); err != nil {
				t.Fatalf("ApplySetup: %v", err)
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != "the step's" {
				t.Errorf("where the link leads stands %q (%v), want the step's file", got, err)
			}
			if at, err := os.Readlink(link); err != nil || at != target {
				t.Errorf("the link leads to %q (%v), want it kept", at, err)
			}
		})
	}
}
