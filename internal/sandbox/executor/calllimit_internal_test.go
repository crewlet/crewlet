package executor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY HARNESS IS TOLD A SERVER'S CALL LIMIT, for a command as for an address, in its own setting and unit.
//
// Mutation: write any one harness's setting for an address alone.
func TestEveryHarnessIsToldAServersCallLimit(t *testing.T) {
	t.Parallel()
	const nonce = "abcd1234"
	written := func(v any, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		switch v := v.(type) {
		case string:
			return v
		case []byte:
			return string(v)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for transport, s := range map[string]sandbox.MCPServer{
		"command": {Name: "files", Transport: sandbox.TransportStdio, Command: "mcp-files", CallTimeout: 20 * time.Second},
		"address": {Name: "files", Transport: sandbox.TransportHTTP, URL: "https://mcp.example.com/mcp", CallTimeout: 20 * time.Second},
	} {
		servers := map[string]sandbox.MCPServer{"files": s}
		agy, _, agyErr := agyMCPConfig(servers, nonce)
		grok, grokErr := grokConfig(servers, nonce, "/rules", "", false)
		hermes, hermesErr := hermesOverlay(servers, false, nil)
		for harness, c := range map[string]struct{ text, limit string }{
			"Claude Code":     {written(claudeCodeMCP(s), nil), `"timeout":20000`},
			"Codex":           {codexConfigTOML(servers, ""), "tool_timeout_sec = 20\n"},
			"Qwen Code":       {written(qwenMCP(s), nil), `"timeout":20000`},
			"OpenCode":        {written(openCodeMCP(servers, &openCodeValueFiles{dir: "/values"}), nil), `"timeout":{"catalog":30000,"execution":20000,"startup":30000}`},
			"Copilot":         {written(copilotMCP(s), nil), `"timeout":20000`},
			"Grok Build":      {written(grok, grokErr), "tool_timeout_sec = 20\n"},
			"Muse Code":       {written(museMCP(s), nil), `"tool_timeout_sec":20`},
			"Kimi Code":       {written(kimiMCP(s), nil), `"toolTimeoutMs":20000`},
			"Hermes Agent":    {written(hermes, hermesErr), `"timeout":20`},
			"Pi":              {written(piMCP(s), nil), `"timeout":20`},
			"Antigravity CLI": {written(agy, agyErr), `"timeoutSeconds":20`},
		} {
			if !strings.Contains(c.text, c.limit) {
				t.Errorf("%s's entry for a server at a %s lacks %q:\n%s", harness, transport, c.limit, c.text)
			}
		}
	}
}
