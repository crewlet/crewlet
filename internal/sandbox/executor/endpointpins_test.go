package executor_test

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// pinsOf is h's pins for req, by name.
func pinsOf(t *testing.T, h interface {
	Pins(ctx context.Context, req sandbox.RunRequest, paths executor.Paths) []executor.Pinned
}, req sandbox.RunRequest) map[string]string {
	t.Helper()
	pins := map[string]string{}
	for _, pin := range h.Pins(t.Context(), req, executor.Paths{Home: "/home/box"}) {
		pins[pin.Name] = pin.Value
	}
	return pins
}

// A QWEN RUN'S KEY GOES WHERE ITS ENTRY SAYS, OR TO QWEN CODE'S OWN ENDPOINT,
// never where an env file says, and no file replaces its prompt.
//
// Mutations, each red: pin OPENAI_BASE_URL only where the entry names it;
// leave QWEN_SYSTEM_MD unset rather than pinned.
func TestAQwenRunsKeyGoesWhereItsEntrySays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"naming no endpoint": {map[string]string{"OPENAI_API_KEY": "key-placeholder"},
			"https://dashscope.aliyuncs.com/compatible-mode/v1"},
		"naming one": {map[string]string{"OPENAI_API_KEY": "key-placeholder", "OPENAI_BASE_URL": "https://example.com/v1"},
			"https://example.com/v1"},
		"a subscription login": {nil, "https://dashscope.aliyuncs.com/compatible-mode/v1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pins := pinsOf(t, executor.QwenCode{}, sandbox.RunRequest{Env: tc.env})
			if pins["OPENAI_BASE_URL"] != tc.want || pins["QWEN_SYSTEM_MD"] != "false" ||
				pins["QWEN_WRITE_SYSTEM_MD"] != "false" {
				t.Errorf("the run pins %v, want OPENAI_BASE_URL %q and the prompt variables false", pins, tc.want)
			}
		})
	}
}
