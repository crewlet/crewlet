package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// workflowsDoc is a company of one agent seat, SWE, on chain (its own `llm`, or
// the company's fallback where empty) over entries, with seatCap its
// sandbox.max_turns and defaultCap providers.sandbox.default_max_turns, each
// unwritten where empty.
func workflowsDoc(entries, chain, defaultCap, seatCap string) string {
	doc := "name: Acme\nproviders:\n  sandbox:\n    local: {image: img}\n    default_run_in: container\n"
	if defaultCap != "" {
		doc += "    default_max_turns: " + defaultCap + "\n"
	}
	doc += "  llm:\n" + entries + "roles:\n  - name: SWE\n"
	if chain != "" {
		doc += "    llm: " + chain + "\n"
	}
	if seatCap != "" {
		doc += "    sandbox:\n      max_turns: " + seatCap + "\n"
	}
	return doc
}

// A SEAT WHOSE EXECUTOR CAN LAUNCH ON AN ENTRY WITH WORKFLOWS ON HAS A TURN CAP:
// the cap is all that holds a workflow's agents, and a run is charged only once
// it ends, so an uncapped seat is refused at its sandbox.max_turns, naming the
// first entry of its chain that turns them on, the two fields that cap it and
// the entry's own, in a person's words too, on copilot as on claude-code. A
// cap of its own or the company's admits it; its own 0 opts out of the
// company's and is refused. An admission rule: a stored revision keeping it
// still applies.
//
// Mutation: check only the chain's head, take the company's cap over the
// seat's own 0, or judge the rule at apply, and a case goes red.
func TestASeatOnAnEntryWithWorkflowsOnHasATurnCap(t *testing.T) {
	t.Parallel()
	const at = "roles[0].sandbox.max_turns"
	plain := entryIn("plain", "")
	on := entryIn("main", "") + "      workflows: true\n"
	for _, tc := range []struct {
		name, doc, names string
	}{
		{"uncapped", workflowsDoc(on, "", "", ""), "providers.llm.main"},
		{"a fallback member", workflowsDoc(plain+on, "[plain, main]", "", ""), "providers.llm.main"},
		{"its own 0 over the company's cap", workflowsDoc(on, "", "40", "0"), "providers.llm.main"},
		{"on copilot", workflowsDoc("    pilot:\n      harness: copilot\n      model: gpt-5.2\n      workflows: true\n",
			"", "", ""), "providers.llm.pilot"},
	} {
		_, err := config.ParseCompany([]byte(tc.doc))
		got := problemsAt(err, at)
		if len(got) != 1 {
			t.Errorf("%s: problems at %s = %+v, want one (all: %v)", tc.name, at, got, err)
			continue
		}
		p := got[0]
		if p.Kind != "conflict" || !strings.Contains(p.Message, tc.names+", which turns its harness's workflows on") ||
			!strings.Contains(p.Message, "sandbox.max_turns") ||
			!strings.Contains(p.Message, "providers.sandbox.default_max_turns") ||
			!strings.Contains(p.Message, "remove workflows from the entry") {
			t.Errorf("%s: %+v, want a conflict naming %s and the caps", tc.name, p, tc.names)
		}
		heldToAPersonsWords(t, p.Said)
		appliesAndWarns(t, tc.doc, at)
	}
	for name, doc := range map[string]string{
		"copilot, capped": workflowsDoc("    pilot:\n      harness: copilot\n      model: gpt-5.2\n      workflows: true\n",
			"", "40", ""),
		"its own cap":             workflowsDoc(on, "", "", "40"),
		"the company's cap":       workflowsDoc(on, "", "40", ""),
		"workflows off":           workflowsDoc(entryIn("main", ""), "", "", ""),
		"an entry it can't reach": workflowsDoc(plain+on, "plain", "", ""),
	} {
		if _, err := config.ParseCompany([]byte(doc)); len(problemsAt(err, at)) != 0 {
			t.Errorf("%s: refused at %s: %v", name, at, err)
		}
	}
}
