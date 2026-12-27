package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A HARNESS RUNS ONE PROVIDER'S MODELS OR NAMES THE PROVIDER IN THE MODEL, NEVER BOTH,
// and one whose profile splits its model at the slash is one that names it. The two
// decide which list of models a person chooses from, and whether two entries run one
// provider's.
//
// Mutation: give opencode a provider of its own, or leave it out of those naming one.
func TestAHarnessHasItsOwnProviderOrNamesOne(t *testing.T) {
	t.Parallel()
	own, naming := 0, 0
	for _, h := range config.Harnesses {
		if h.OwnProvider() != "" {
			own++
		}
		if h.NamesProvider() {
			naming++
		}
		if h.OwnProvider() != "" && h.NamesProvider() {
			t.Errorf("%s runs %s's models and names a provider in the model", h, h.OwnProvider())
		}
		profile, ok := harnessprofile.Builtin(string(h))
		if !ok {
			t.Fatalf("%s has no built-in profile", h)
		}
		if profile.ModelNamesProvider && !h.NamesProvider() {
			t.Errorf("%s reads its model as <provider>/<model> and is not one that names its provider", h)
		}
	}
	if own == 0 || naming == 0 {
		t.Errorf("%d harnesses run one provider's models and %d name it in the model, want some of each", own, naming)
	}
}
