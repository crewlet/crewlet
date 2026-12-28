package harnesscheck

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// saysWhoRefusedItsMemory holds the harness to what ends a run whose memory asks a model
// that refuses its key (qwen_helper.mjs, extracted): a person's second model, whose refusals
// the harness counts by model, time and status.
func (c *check) saysWhoRefusedItsMemory(t *testing.T, f *fact) {
	refuses, box := newEndpoint(t), c.box(t)
	settings, err := json.Marshal(map[string]any{
		"fastModel": "openai:other-model\x00" + refuses.URL + "/v1", // as its own menu writes one
		"modelProviders": map[string]any{"openai": []map[string]any{
			{"id": "other-model", "baseUrl": refuses.URL + "/v1", "envKey": "OTHER_KEY"}}}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(box.Home(), ".qwen", "settings.json"), string(settings))
	run := c.run(t, box, "memory-refused", sandbox.RunRequest{Brief: learnBrief, Env: map[string]string{"OTHER_KEY": "check-other-key"}})
	f.ended(run, firstAnswer)
	switch {
	case len(refuses.taken()) == 0:
		f.broke("no request went to a person's second model")
	case !slices.ContainsFunc(run.said, func(line string) bool { return strings.Contains(line, `the model "other-model" was refused (401)`) }):
		f.broke("its harness's memory was refused its key and the run did not say so, so it was held for as long as an extraction may take")
	}
}
