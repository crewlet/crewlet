package config

import (
	"cmp"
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

// ASK CREWLET'S BOX GOES WHERE ITS MODEL'S ENTRY PUTS A SEAT'S, and only in a container or a
// pod: a question is anybody's, so none is answered with a shell on the engine's own machine.
// Where it has a box, the engine is told to build what makes one; where it has none, the
// reason names what would give it one. A login that this server keeps goes into no pod.
//
// Mutations: give a direct entry a box, and "the engine's own machine" goes red; leave its
// cell out of SandboxPlacements, and "its own cell" and "a pod" do; let a kept login go, and
// "a pod with a kept login" does.
func TestAskCrewletsBoxGoesWhereItsModelsEntrySays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		more, sandbox string
		// cell is where its box is, a container where it says none, at the path that has that
		// reached, "" where nothing does, and why what the reason holds, "" where it has a box.
		cell    Placement
		at, why string
	}{
		"its own cell": {more: "run_in: container", sandbox: boxImage + "    default_run_in: direct\n",
			at: "providers.llm.assistant.run_in"},
		"the company's default": {sandbox: boxImage + "    default_run_in: container\n",
			at: "providers.sandbox.default_run_in"},
		"the engine's own machine": {sandbox: "    local: {}\n    default_run_in: direct\n",
			why: "providers.llm.assistant runs on the engine's own machine (run_in: direct): set providers.llm.assistant.run_in to container or kubernetes"},
		"a pod": {more: "run_in: kubernetes\n      auth: {mode: api-key, api_key: \"${ANTHROPIC_API_KEY}\"}",
			sandbox: kubeBlock + "    local: {}\n    default_run_in: direct\n", cell: PlacementKubernetes, at: "providers.llm.assistant.run_in"},
		"the company's default, pods": {more: "auth: {mode: env}\n      env: {ANTHROPIC_AUTH_TOKEN: \"${GATEWAY_TOKEN}\"}",
			sandbox: kubeBlock + "    default_run_in: kubernetes\n", cell: PlacementKubernetes, at: "providers.sandbox.default_run_in"},
		"a pod with a kept login": {sandbox: kubeBlock + "    default_run_in: kubernetes\n", cell: PlacementKubernetes,
			at: "providers.sandbox.default_run_in", why: "providers.llm.assistant signs in with the login that this server keeps, which goes into none: sign it in with a key"},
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
			cell := cmp.Or(tc.cell, PlacementContainer)
			cfg := mustCompany(t, boxedAssistant("assistant", tc.more, tc.sandbox))
			if got := cfg.SandboxPlacements()[cell]; got != tc.at {
				t.Errorf("the %s cell is reached at %q, want %q", cell, got, tc.at)
			}
			why := cfg.AssistantBoxProblem("assistant")
			if (why == "") != (tc.why == "") || !strings.Contains(why, tc.why) {
				t.Errorf("the reason for no box is %q, want %q", why, tc.why)
			}
			if boxes := cfg.AssistantBoxes(cell); slices.Equal(boxes, []string{"assistant"}) != (tc.why == "") {
				t.Errorf("AssistantBoxes(%s) = %v with the reason %q", cell, boxes, why)
			}
			if other := cfg.AssistantBoxes(map[Placement]Placement{PlacementContainer: PlacementKubernetes,
				PlacementKubernetes: PlacementContainer}[cell]); other != nil {
				t.Errorf("with its boxes in the %s cell, %v has one in the other", cell, other)
			}
		})
	}
}

// A BOX THAT ONLY ASK CREWLET ASKS FOR NEEDS WHAT MAKES IT as a seat's does, a container its
// image and a pod its cluster, said where the document is read rather than by every question
// answered without a shell. An entry that Ask Crewlet does not run on asks for none.
//
// Mutation: reach the cell of every entry with one of its own.
func TestABoxForAskCrewletNeedsWhatMakesIt(t *testing.T) {
	t.Parallel()
	bare := "    local: {}\n    default_run_in: direct\n"
	err := parseProblem(t, boxedAssistant("assistant", "run_in: container", bare))
	if at := "providers.sandbox.local.image"; !strings.Contains(err, at) || !strings.Contains(err, "providers.llm.assistant.run_in runs in a container") {
		t.Errorf("refused with %q, want it at %s for the entry that asks", err, at)
	}
	off := strings.Replace(boxedAssistant("assistant", "run_in: container", bare), "assistant: {model: assistant}\n", "", 1)
	cfg := mustCompany(t, off)
	if reached := cfg.SandboxPlacements(); reached[PlacementContainer] != "" || cfg.AssistantBoxes(PlacementContainer) != nil {
		t.Errorf("with Ask Crewlet off, %v is reached and %v has a box", reached, cfg.AssistantBoxes(PlacementContainer))
	}
	err = parseProblem(t, boxedAssistant("assistant", "run_in: kubernetes\n      auth: {mode: api-key, api_key: \"${ANTHROPIC_API_KEY}\"}", bare))
	if at := "providers.sandbox.kubernetes"; !strings.Contains(err, at) || !strings.Contains(err, "providers.llm.assistant.run_in runs in the kubernetes cell") {
		t.Errorf("refused with %q, want it at %s for the entry that asks", err, at)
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
	if boxes := cfg.AssistantBoxes(PlacementContainer); !slices.Equal(boxes, []string{"boxed"}) {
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
