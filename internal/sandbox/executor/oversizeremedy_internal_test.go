package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUN REFUSED FOR STANDING INSTRUCTIONS PAST ITS HARNESS'S BOUND NAMES ONLY
// WHAT A PERSON CAN SHORTEN: the seat's prompt and policies. A seat has no
// memory to shorten, so a remedy naming one sends the person looking for a
// setting that does not exist. Each refusal says what to shorten, never
// memory: Hermes's one variable, Muse's run's own text, and Muse's home's
// append counted with the run's.
//
// Mutation, red: restore any one of the old remedies naming memory.
func TestAnOversizeRefusalNamesOnlyThePromptAndPolicies(t *testing.T) {
	t.Parallel()
	p := PathsFor(sandbox.NewFakeSandbox("b"))
	errs := map[string]error{}
	_, errs["hermes"] = (Hermes{}).WriteConfig(t.Context(), sandbox.NewFakeSandbox("h"),
		sandbox.RunRequest{System: strings.Repeat("x", hermesSystemMaxBytes+1)}, Session{ID: "s"}, p)
	_, errs["muse"] = (Muse{}).WriteConfig(t.Context(), sandbox.NewFakeSandbox("m"),
		sandbox.RunRequest{System: strings.Repeat("x", museSystemMax+1)}, Session{ID: "s"}, p)
	held := sandbox.NewFakeSandbox("mh")
	answersHolds(held, [2]string{p.MuseSettings(), p.MuseHeldSettings()})
	home := `{"run":{"system_prompt_append":"` + strings.Repeat("h", museSystemMax-4) + `"}}`
	if err := held.WriteFile(t.Context(), p.MuseSettings(), []byte(home)); err != nil {
		t.Fatal(err)
	}
	_, errs["muse with the home's append"] = (Muse{}).WriteConfig(t.Context(), held,
		sandbox.RunRequest{System: "xxxxx"}, Session{ID: "s"}, p)
	for name, err := range errs {
		switch {
		case err == nil:
			t.Errorf("%s: an oversize run started", name)
		case strings.Contains(err.Error(), "memory"):
			t.Errorf("%s: the refusal names a memory to shorten: %v", name, err)
		case !strings.Contains(err.Error(), "prompt") || !strings.Contains(err.Error(), "policies"):
			t.Errorf("%s: the refusal does not name the prompt and policies: %v", name, err)
		}
	}
}
