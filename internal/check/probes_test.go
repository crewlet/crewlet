package check_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/googlecloud"
	"github.com/crewlet/crewlet/internal/integration"
)

// declared is every probe an integration declares.
func declared() check.Probes {
	return googlecloud.Probes()
}

// EVERY DECLARED PROBE IS BOUND AND DOCUMENTED: it says what it reads with,
// binds a target to the company's values, names a known integration once per
// name, and has its row on the checks page.
func TestEveryDeclaredProbeIsBoundAndDocumented(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../../docs/concepts/checks.md")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range declared() {
		key := p.Integration + "." + p.Name
		if err := p.Check(); err != nil {
			t.Errorf("%s: %v", key, err)
		}
		if !slices.Contains(integration.Kinds, integration.Kind(p.Integration)) {
			t.Errorf("%s names no integration this build knows", key)
		}
		if seen[key] {
			t.Errorf("%s is declared twice", key)
		}
		seen[key] = true
		if !strings.Contains(string(page), "| `"+p.Name+"` |") {
			t.Errorf("docs/concepts/checks.md has no row for %s", key)
		}
	}
	if len(seen) == 0 {
		t.Error("no probe is declared, and the checks page lists one")
	}
}
