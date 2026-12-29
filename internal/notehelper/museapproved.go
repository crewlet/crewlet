package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// museApprovals is the keys of Muse Code's settings an approval of a plugin's hooks writes:
// each hook's, and that hooks approved in an older release's way were looked at.
var museApprovals = []string{"runtime_capabilities", "legacy_hook_trust_amnesty_applied"}

// runMuseApproved is the muse-approved adapter: it writes to -out the settings at -kept, as the
// run's launch wrote them, with the approvals Muse Code saved in its own copy of them at -now.
// THE APPROVALS ALONE ARE TAKEN, since Muse drops from its copy every key it doesn't know. One
// without an approval of the plugin -plugin is refused: Muse saved it elsewhere.
func runMuseApproved(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.kept == "" || f.now == "" || f.out == "" || f.plugin == "" {
		fmt.Fprintln(stderr, "notehelper: muse-approved takes -kept, -now, -plugin and -out")
		return exitUsage
	}
	if err := museApproved(f); err != nil {
		fmt.Fprintf(stderr, "notehelper: taking Muse Code's approval of the run's plugin over: %v\n", err)
		return exitError
	}
	return exitDone
}

func museApproved(f flags) error {
	settings, err := museSettings(f.kept)
	if err != nil {
		return err
	}
	saved, err := museSettings(f.now)
	if err != nil {
		return err
	}
	var hooks map[string]json.RawMessage
	if raw, ok := saved[museApprovals[0]]; ok {
		if err = json.Unmarshal(raw, &hooks); err != nil {
			return fmt.Errorf("the %s of %s: %w", museApprovals[0], f.now, err)
		}
	}
	approved := false
	for id := range hooks {
		approved = approved || strings.HasPrefix(id, "plugin:"+f.plugin+":")
	}
	if !approved {
		return fmt.Errorf("%s holds no approval of %s", f.now, f.plugin)
	}
	for _, key := range museApprovals {
		if raw, ok := saved[key]; ok {
			settings[key] = raw
		}
	}
	if raw, ok := saved["schema_version"]; ok && settings["schema_version"] == nil {
		settings["schema_version"] = raw // a home without settings
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.out, out, 0o600)
}

// museSettings is the settings file at path by its keys, none for no file.
func museSettings(path string) (map[string]json.RawMessage, error) {
	text, err := settingsText(path)
	if err != nil {
		return nil, err
	}
	settings := map[string]json.RawMessage{}
	if !text.Exists {
		return settings, nil
	}
	if err = json.Unmarshal(text.Bytes, &settings); err != nil {
		return nil, fmt.Errorf("%s holds no JSON object: %w", path, err)
	}
	if settings == nil {
		return nil, fmt.Errorf("%s holds no JSON object but null", path)
	}
	return settings, nil
}
