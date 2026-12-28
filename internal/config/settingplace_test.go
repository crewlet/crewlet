package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A SETTING'S PLACE IS TOLD FROM A HOST'S NAME, in either file and through maps and lists, so
// words somebody else had a hand in may name the one and never the other: every label of a
// host but its owner's can be a setting's name, so an entry is one the company has or none.
//
// Mutations: answer true for a field one of its parts does not hold (chat.evil.example); take
// any name for an entry (roles.evil.name) or for a key below a value that reads itself
// (roles.token_budget.evil.example); take a server's own entry by a name; look for a seat or a
// unit only where the chart holds it; take one part alone for an entry's name.
func TestASettingsPlaceIsToldFromAHostsName(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompanyDocument([]byte(`name: Acme
providers:
  llm:
    main: {model: m, overrides: {temperature: 1}}
    gpt-4.1: {model: n}
  sandbox: {fake: true}
mcp_servers:
  - {name: tracker, url: "https://tracker.example", tool_annotations: {search: {read_only: true}}}
roles:
  - {name: Owner, handle: owner, kind: human, contact: {atlassian_account_id: acc-owner}}
units:
  - name: Engineering
    id: eng
    roles:
      - {name: SRE, handle: sre, llm: main, token_budget: {day: 5000}}
    children:
      - name: Platform
        id: eng-platform
        roles:
          - {name: Cook, handle: cook, llm: main}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, place := range []string{"store.path", "stream.replicas", "advisor.deep.tokens", "advisor.model",
		"providers.llm.main", "providers.llm.main.model", "providers.llm.model", "providers.llm.main.overrides.temperature",
		"providers.sandbox.default_run_in", "units.eng.roles.sre.sandbox", "units.roles.sre.token_budget.day",
		"units.eng.roles.sandbox.max_concurrent_runs", "roles.sandbox.max_concurrent_runs", "roles.owner.contact",
		"roles.llm.review", "roles.sre.sandbox.max_turns", "roles.cook.token_budget.day", "units.eng-platform.roles",
		"units.eng.children.eng-platform.roles.cook.llm", "units.eng-platform.roles.cook.sandbox",
		"providers.llm.gpt-4.1", "providers.llm.gpt-4.1.model", "mcp_servers.tracker.url",
		"mcp_servers.tracker.tool_annotations.search.read_only",
		"stream.cluster.peers", "node.labels", "api.auth.tokens.grants"} {
		if !config.NamesSetting(place, company) {
			t.Errorf("%s is no setting, want it known", place)
		}
	}
	for _, name := range []string{"", "store", "crewlet", "store..path", "providers.llm..model", ".store.path", "store.path.more",
		"evil.example", "api.github.com", "chat.evil.example", "store.evil.example", "docs.crewlet.com",
		"roles.evil.name", "providers.llm.com", "roles.token_budget.evil.example", "roles.llm.evil.example",
		"units.eng.roles.evil.name", "roles.evil.sandbox", "units.evil.roles", "units.evil.name", "roles.cook.evil.link",
		"units.sre.roles", "roles.eng.sandbox", "providers.llm.gpt-4.model", "providers.llm.gpt-4.1.com",
		"mcp_servers.tracker.tool_annotations.evil.link", "node.labels.com",
		"api.auth.tokens.evil.id", "providers.llm.main.overrides.temperature.com"} {
		if config.NamesSetting(name, company) {
			t.Errorf("%q passes for a setting", name)
		}
	}
	// AN ENTRY WITH NO NAME YET is said by none, rather than by nothing between two dots.
	if config.NamesSetting("units..name", &config.Company{Units: []config.Unit{{Name: "Loose"}}}) {
		t.Error("units..name passes for a setting where a unit has no id")
	}
	// NO COMPANY YET, its entries are only left out.
	if !config.NamesSetting("roles.sandbox", nil) || config.NamesSetting("roles.sre.sandbox", nil) {
		t.Error("with no company, want a place without its entry known and an entry's own unknown")
	}
}
