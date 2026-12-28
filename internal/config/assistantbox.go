package config

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// ASK CREWLET'S BOX GOES WHERE ITS MODEL'S ENTRY PUTS A SEAT'S ([Company.EntryCell]).
// Whoever set the entry up said there how far the engine's machine is trusted with what
// this model runs, so a setting beside it could only repeat that or contradict it.
//
// NEVER ON THE ENGINE'S OWN MACHINE: a seat's run there is its operator's risk, and a
// question can be asked by anybody in the company, about words that people outside it
// wrote. Without a box Ask Crewlet answers all the same, with no shell.

// AssistantBoxes are the providers.llm entries that Ask Crewlet answers on from a box of
// its own in cell, as far as the document says.
func (c *Company) AssistantBoxes(cell Placement) []string {
	var out []string
	if c == nil || !c.Assistant.On() {
		return nil
	}
	for _, key := range c.FleetMembers(c.Assistant.Model) {
		if c.EntryCell(key) == cell && c.AssistantBoxProblem(key) == "" {
			out = append(out, key)
		}
	}
	return out
}

// AssistantBoxProblem says why Ask Crewlet has no box where it answers on the
// providers.llm entry key, and what would give it one, or "" where it has one. That
// something makes boxes in that cell is the document's to hold ([Company.SandboxPlacements]).
func (c *Company) AssistantBoxProblem(key string) string {
	entry, ok := c.Providers.LLM[key]
	catalogue := c.Providers.Sandbox
	switch cell := c.EntryCell(key); {
	case !ok:
		return fmt.Sprintf("%q is not one of the company's models", key)
	case !catalogue.Enabled():
		return "this company sets up no boxes: providers.sandbox says where they are made"
	case catalogue.Fake:
		return "providers.sandbox.fake stands in for this company's boxes"
	case cell != PlacementContainer && cell != PlacementKubernetes:
		return fmt.Sprintf("its box is a container or a pod, and %s: set providers.llm.%s.run_in to container or kubernetes, "+
			"or give Ask Crewlet an entry of its own that has it", cellInWords(key, cell), key)
	}
	profile, err := harnessprofile.Load(entry.HarnessName(), entry.HelperOverrides())
	if err != nil {
		return fmt.Sprintf("the profile of providers.llm.%s does not load: %v", key, err)
	}
	if problem := profile.BoxedProblem(); problem != "" {
		return fmt.Sprintf("providers.llm.%s runs the %s harness, which %s", key, entry.HarnessName(), problem)
	}
	if c.keptLoginLeaves(key, &profile) {
		return fmt.Sprintf("its box is a pod, and providers.llm.%s signs in with the login that this server keeps, which goes "+
			"into none: sign it in with a key (auth.mode: api-key with auth.api_key, or env)", key)
	}
	return ""
}

// cellInWords is where the runs of entry key go, for a sentence.
func cellInWords(key string, cell Placement) string {
	if cell == PlacementDirect {
		return fmt.Sprintf("providers.llm.%s runs on the engine's own machine (run_in: direct)", key)
	}
	return fmt.Sprintf("nothing says where providers.llm.%s runs (run_in, or providers.sandbox.default_run_in)", key)
}
