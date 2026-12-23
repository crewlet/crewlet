package harness

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// EVERY BUILT-IN PROFILE'S ENVIRONMENT REACHES THE CHILD, over the whole table
// (BuiltinNames), not a list a profile's author must remember to edit.
func TestEveryProfilesOwnEnvironmentReachesItsHarness(t *testing.T) {
	t.Parallel()

	for _, name := range harnessprofile.BuiltinNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, ok := harnessprofile.Builtin(name)
			if !ok {
				t.Fatalf("Builtin(%q) missing from a table BuiltinNames just listed", name)
			}

			home := t.TempDir()
			at := &Checkout{Home: home, Cache: filepath.Join(home, "cache"), Work: home}
			got := map[string]string{}
			for _, kv := range buildEnv(p, at, nil, Auth{}) {
				k, v, found := strings.Cut(kv, "=")
				if !found {
					t.Fatalf("environment entry %q is not KEY=VALUE", kv)
				}
				got[k] = v
			}

			// The fixed environment: an auto-update switch, an offline flag,
			// a retry cap.
			for k, want := range p.Env {
				if got[k] != want {
					t.Errorf("%s = %q, want %q, as the profile declares it", k, got[k], want)
				}
			}

			// The relocation variables, each inside the seat's home, or the
			// harness would write to the one of whoever runs the engine.
			for k, rel := range p.ConfigEnv {
				if want := filepath.Join(home, rel); got[k] != want {
					t.Errorf("%s = %q, want %q, inside the seat's home", k, got[k], want)
				}
			}

			// A zero Auth signs nothing in: a key the engine's own environment
			// happens to hold is not the entry's to spend.
			if p.APIKeyEnv != "" {
				if _, present := got[p.APIKeyEnv]; present {
					t.Errorf("%s reached a harness whose entry signs in with no key", p.APIKeyEnv)
				}
			}

			// HOME is the isolation everything else hangs off.
			if got["HOME"] != home {
				t.Errorf("HOME = %q, want %q", got["HOME"], home)
			}
		})
	}
}
