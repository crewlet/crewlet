package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A SETTING'S PLACE IS TOLD FROM A HOST'S NAME, in either file and through maps and lists,
// so words somebody else had a hand in may name the one and never the other. Mutation:
// answer true for a field one of its parts does not hold, and a host whose first label is
// a setting's name (chat.evil.example) passes.
func TestASettingsPlaceIsToldFromAHostsName(t *testing.T) {
	t.Parallel()
	for _, place := range []string{"store.path", "stream.replicas", "advisor.deep.tokens", "advisor.model",
		"providers.llm.main", "providers.sandbox.default_run_in", "roles.sre.sandbox.max_concurrent_runs",
		"roles.sandbox.max_concurrent_runs", "units.engineering.roles.sre.sandbox"} {
		if !config.NamesSetting(place) {
			t.Errorf("%s is no setting, want it known", place)
		}
	}
	for _, name := range []string{"", "store", "crewlet", "store..path", "providers.llm..model", ".store.path", "store.path.more",
		"evil.example", "api.github.com", "chat.evil.example", "store.evil.example", "docs.crewlet.com"} {
		if config.NamesSetting(name) {
			t.Errorf("%q passes for a setting", name)
		}
	}
}
