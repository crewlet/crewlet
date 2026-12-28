package config

import (
	"slices"
	"strings"
	"testing"
)

// boxImage is a providers.sandbox.local that makes containers.
const boxImage = "    local: {image: \"ghcr.io/example/box:1\"}\n"

// boxedAssistant is a company whose Ask Crewlet runs on model, over entries with lines more
// of the assistant entry's own, its boxes made as sandbox says.
func boxedAssistant(model, more, sandbox string) string {
	doc := "name: Acme\nassistant: {model: " + model + "}\nproviders:\n  llm:\n" + assistantEntry
	if more != "" {
		doc += "      " + more + "\n"
	}
	if sandbox != "" {
		doc += "  sandbox:\n" + sandbox
	}
	return doc
}

// ASK CREWLET'S BOX GOES WHERE ITS MODEL'S ENTRY PUTS A SEAT'S, and only in a container: a
// question is anybody's, so none is answered with a shell on the engine's own machine. Where
// it has a box, the engine is told to build what makes one; where it has none, the reason
// names what would give it one.
//
// Mutations: give a direct entry a box, and "the engine's own machine" goes red; leave its
// cell out of SandboxPlacements, and "its own cell" does.
func TestAskCrewletsBoxGoesWhereItsModelsEntrySays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		more, sandbox string
		// at is the path that has the container reached, "" where nothing does, and why
		// what the reason holds, "" where it has a box.
		at, why string
	}{
		"its own cell": {more: "run_in: container", sandbox: boxImage + "    default_run_in: direct\n",
			at: "providers.llm.assistant.run_in"},
		"the company's default": {sandbox: boxImage + "    default_run_in: container\n",
			at: "providers.sandbox.default_run_in"},
		"the engine's own machine": {sandbox: "    local: {}\n    default_run_in: direct\n",
			why: "providers.llm.assistant runs on the engine's own machine (run_in: direct): set providers.llm.assistant.run_in to container"},
		"its own cell beside a container default": {more: "run_in: direct", sandbox: boxImage + "    default_run_in: container\n",
			at: "providers.sandbox.default_run_in", why: "(run_in: direct)"},
		"no boxes":  {why: "this company sets up no boxes"},
		"stand-ins": {more: "run_in: container", sandbox: "    fake: true\n", why: "providers.sandbox.fake"},
		"a changed profile": {more: `overrides: {session_args: ["--session-id", "{session}"], usage_args: ["usage", "{session}"]}`,
			sandbox: boxImage + "    default_run_in: container\n", at: "providers.sandbox.default_run_in",
			why: `providers.llm.assistant runs the claude-code harness, which needs more of the engine's machine than a closed box has of it: "usage_args"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := mustCompany(t, boxedAssistant("assistant", tc.more, tc.sandbox))
			if got := cfg.SandboxPlacements()[PlacementContainer]; got != tc.at {
				t.Errorf("a container is reached at %q, want %q", got, tc.at)
			}
			why := cfg.AssistantBoxProblem("assistant")
			if (why == "") != (tc.why == "") || !strings.Contains(why, tc.why) {
				t.Errorf("the reason for no box is %q, want %q", why, tc.why)
			}
			if boxes := cfg.AssistantBoxes(); slices.Equal(boxes, []string{"assistant"}) != (tc.why == "") {
				t.Errorf("AssistantBoxes = %v with the reason %q", boxes, why)
			}
		})
	}
}

// A CONTAINER THAT ONLY ASK CREWLET ASKS FOR NEEDS ITS IMAGE as a seat's does, said where the
// document is read rather than by every question answered without a shell. An entry that Ask
// Crewlet does not run on asks for none.
//
// Mutation: reach the container for every entry with a cell of its own.
func TestAContainerForAskCrewletNeedsItsImage(t *testing.T) {
	t.Parallel()
	bare := "    local: {}\n    default_run_in: direct\n"
	err := parseProblem(t, boxedAssistant("assistant", "run_in: container", bare))
	if at := "providers.sandbox.local.image"; !strings.Contains(err, at) || !strings.Contains(err, "providers.llm.assistant.run_in runs in a container") {
		t.Errorf("refused with %q, want it at %s for the entry that asks", err, at)
	}
	off := strings.Replace(boxedAssistant("assistant", "run_in: container", bare), "assistant: {model: assistant}\n", "", 1)
	cfg := mustCompany(t, off)
	if reached := cfg.SandboxPlacements(); reached[PlacementContainer] != "" || cfg.AssistantBoxes() != nil {
		t.Errorf("with Ask Crewlet off, %v is reached and %v has a box", reached, cfg.AssistantBoxes())
	}
}

// EACH MODEL OF ITS FLEET IS PLACED BY ITS OWN ENTRY, since the answer goes to whichever takes
// it: the others keep their boxes where one has none.
//
// Mutation: judge the fleet by its first model.
func TestEachOfAskCrewletsModelsHasItsOwnBox(t *testing.T) {
	t.Parallel()
	doc := boxedAssistant("fleet:mixed", "", boxImage+"    default_run_in: direct\n")
	doc = strings.Replace(doc, assistantEntry, assistantEntry+
		"    boxed:\n      harness: claude-code\n      model: sonnet\n      run_in: container\n"+
		"  llm_fleets:\n    mixed: {name: Mixed, members: [assistant, boxed]}\n", 1)
	cfg := mustCompany(t, doc)
	if boxes := cfg.AssistantBoxes(); !slices.Equal(boxes, []string{"boxed"}) {
		t.Errorf("AssistantBoxes = %v, want the member in a container", boxes)
	}
	if at := cfg.SandboxPlacements()[PlacementContainer]; at != "providers.llm.boxed.run_in" {
		t.Errorf("a container is reached at %q", at)
	}
}

// parseProblem is why doc is refused.
func parseProblem(t *testing.T, doc string) string {
	t.Helper()
	_, err := ParseCompany([]byte(doc))
	if err == nil {
		t.Fatalf("accepted:\n%s", doc)
	}
	return err.Error()
}
