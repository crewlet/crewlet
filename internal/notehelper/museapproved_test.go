package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// MUSE CODE'S APPROVAL GOES INTO THE SETTINGS AS THE LAUNCH WROTE THEM, and nothing else of the
// copy Muse saved, which lacks what Muse doesn't know; a copy without the approval is refused.
//
// Mutations, each red: take Muse's copy whole; leave the mark that old hooks were looked at; ask
// for no approval.
func TestMusesApprovalAloneIsTakenOver(t *testing.T) {
	const kept = `{"schema_version":1,"odd":1.0,"mcpServers":{"home":{"command":"c","required":true}},"runtime_capabilities":{"plugin:theirs:hook:x":{"enabled":true}}}`
	const saved = `{"schema_version":1,"mcpServers":{"home":{"command":"c"}},"runtime_capabilities":{"plugin:theirs:hook:x":{"enabled":true},"plugin:crewlet-notes:hook:a":{"enabled":true}},"legacy_hook_trust_amnesty_applied":true}`
	for name, tc := range map[string]struct{ kept, now, want, said string }{
		"a home's own":            {kept, saved, `{"schema_version":1,"odd":1.0,"mcpServers":{"home":{"command":"c","required":true}},"runtime_capabilities":{"plugin:theirs:hook:x":{"enabled":true},"plugin:crewlet-notes:hook:a":{"enabled":true}},"legacy_hook_trust_amnesty_applied":true}`, ""},
		"a home without settings": {"", `{"schema_version":1,"runtime_capabilities":{"plugin:crewlet-notes:hook:a":{"enabled":true}}}`, `{"schema_version":1,"runtime_capabilities":{"plugin:crewlet-notes:hook:a":{"enabled":true}}}`, ""},
		"saved elsewhere":         {kept, kept, "", "holds no approval of crewlet-notes"},
		"another run's alone":     {kept, strings.ReplaceAll(saved, "crewlet-notes", "crewlet-notes-00000000beef"), "", "holds no approval of crewlet-notes"},
		"no copy":                 {kept, "", "", "holds no approval of crewlet-notes"},
		"no object":               {kept, "null", "", "holds no JSON object"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, text := range map[string]string{"kept": tc.kept, "now": tc.now} {
				if text != "" {
					writeSettings(t, filepath.Join(dir, file), text)
				}
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "muse-approved", "-plugin", "crewlet-notes", "-kept", filepath.Join(dir, "kept"),
				"-now", filepath.Join(dir, "now"), "-out", filepath.Join(dir, "out")}, nil, nil, nil, &stderr)
			if !once || (code == exitDone) != (tc.said == "") || !strings.Contains(stderr.String(), tc.said) {
				t.Fatalf("muse-approved = %d (%v), saying %q, want it to say %q", code, once, stderr.String(), tc.said)
			}
			out := readSettings(filepath.Join(dir, "out"))
			if tc.want == "" {
				if out != "-" {
					t.Errorf("refused, it wrote %q", out)
				}
				return
			}
			var got, want any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("%v: %q", err, out)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("-out holds %s, want %s", out, tc.want)
			}
		})
	}
}
