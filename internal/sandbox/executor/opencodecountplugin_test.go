package executor_test

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// probeCount runs the count plugin under node with options (JSON) and the
// server's events (JSON), answering what the record it names holds.
func probeCount(t *testing.T, options, events string) string {
	t.Helper()
	node := nodeForNotes(t)
	cmd := exec.CommandContext(t.Context(), node, "opencode_count_probe.mjs", "opencode_count.js", options, events) //nolint:gosec // the probe under test
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got struct {
		File string `json:"file"`
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	return got.File
}

// AN OPENCODE COUNT PLUGIN COUNTS EACH ANSWERED REQUEST AND KEEPS A COUNTER,
// NEVER A RECORD: driven under node with the events OpenCode's server hands it,
// it keeps one line, {"started":true,"requests":N}, written as it loads and
// rewritten whole on each `session.usage.updated`, every session's, holding no
// word the events carry, the same size after one request as after five
// hundred; any other event counts nothing; a plugin set up again over its
// counter goes on from its count; and a plugin handed no file writes nowhere.
//
// Mutation: count another event, append a line a request, start again at 0,
// write no line as it loads, or write where no file is named, and a check goes
// red.
func TestAnOpenCodeCountPluginCountsEachAnsweredRequestInACounter(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "count.json")
	options, _ := json.Marshal(map[string]string{"file": file})
	usage := func(session string) string {
		return `{"type":"session.usage.updated","data":{"sessionID":"` + session + `","text":"a word of the session's"}}`
	}
	events := `[{"type":"session.step.started","data":{"sessionID":"ses_a"}},` + usage("ses_a") + `,` +
		`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a"}},` + usage("ses_b") + `]`
	if got := probeCount(t, string(options), events); got != `{"started":true,"requests":2}`+"\n" {
		t.Errorf("the counter holds %q after two answered requests", got)
	}
	if got := probeCount(t, string(options), `[]`); got != `{"started":true,"requests":2}`+"\n" {
		t.Errorf("set up again with no request, the counter holds %q, want the 2 it found", got)
	}
	many := make([]string, 500)
	for i := range many {
		many[i] = usage("ses_c")
	}
	got := probeCount(t, string(options), "["+strings.Join(many, ",")+"]")
	if got != `{"started":true,"requests":502}`+"\n" {
		t.Errorf("after 500 more the counter holds %q, want 502 in one line", got)
	}
	loaded, _ := json.Marshal(map[string]string{"file": filepath.Join(t.TempDir(), "count.json")})
	if got := probeCount(t, string(loaded), `[]`); got != `{"started":true,"requests":0}`+"\n" {
		t.Errorf("a plugin loaded with no request yet holds %q, want its counter started at 0", got)
	}
	if got := probeCount(t, `{}`, events); got != "" {
		t.Errorf("a plugin handed no file recorded %q", got)
	}
}
