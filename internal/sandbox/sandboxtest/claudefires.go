package sandboxtest

import (
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// ClaudeFires is the shell text of `fires PLUGIN EVENT [MATCHER]`, for a script that stands in
// for Claude Code: the plugin's hooks of the event, each handed the standard input and run as
// Claude Code runs it, one with arguments as its program and any other as a command line. It
// ends as the last one, and 97 where the plugin has none.
func ClaudeFires(t testing.TB) string {
	t.Helper()
	prereqtest.OnPath(t, "python3", "a stand-in for Claude Code reads the hooks it fires with it", "install python3")
	return `fires() { python3 -I -c 'import json, subprocess, sys
fed, end = sys.stdin.buffer.read(), 97
for m in json.load(open(sys.argv[1] + "/hooks/hooks.json"))["hooks"].get(sys.argv[2], []):
    for h in m["hooks"] if sys.argv[3:] in ([], [m.get("matcher")]) else []:
        run = [h["command"], *h["args"]] if "args" in h else ["/bin/sh", "-c", h["command"]]
        end = subprocess.run(run, input=fed).returncode
sys.exit(end)' "$@"; }
`
}
