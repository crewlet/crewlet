package executor

import "strings"

// HOW EACH HARNESS NAMES AN MCP SERVER'S TOOL TO ITS MODEL ([Harness.NamesTool]):
// the server's name and the tool's joined in a form of its own. A run cites a tool by
// the name it was shown, so the bridge asks the run's harness whose that name is, and
// nothing reads it off the name's shape: another server, one of the box's own that the
// bridge never sees among them, may serve a tool of the same name. Grok Build and Muse
// Code are handed each server under its name and its session's nonce ([sessionNonce]),
// so a name of theirs without one is another server's.

// mcpToolName is `mcp__<server>__<tool>`, the form most harnesses join the two in.
func mcpToolName(server, tool string) string { return "mcp__" + server + "__" + tool }

// underscored is name with every character outside [A-Za-z0-9_] as `_`.
func underscored(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, name)
}

// noncedTool reports whether name is a nonce's hex digits between opens and closes:
// a tool of a server its runner named with one.
func noncedTool(name, opens, closes string) bool {
	rest, opened := strings.CutPrefix(name, opens)
	nonce, closed := strings.CutSuffix(rest, closes)
	return opened && closed && len(nonce) == sessionNonceLen && strings.Trim(nonce, "0123456789abcdef") == ""
}
