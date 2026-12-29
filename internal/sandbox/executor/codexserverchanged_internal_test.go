package executor

import (
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE COMPANY'S SERVER THAT A RUN LAID OVER ONE OF THE PERSON'S, changed during that run, is given back whole: Codex refuses
// a file whose server has a command and an address. Every server a launch lays has fields that a person's may have alike.
//
// Mutation, red: take any such field for a sign that the launch wrote into theirs.
func TestAServerChangedWhereTheCompanysStoodIsNotMixedWithTheirs(t *testing.T) {
	t.Parallel()
	const alike = "default_tools_approval_mode = \"approve\"\nsupports_parallel_tool_calls = true\n"
	for name, c := range map[string]struct {
		theirs  string
		company sandbox.MCPServer
		change  [2]string
	}{
		"an address over a command": {"command = \"gh-mcp\"\n", sandbox.MCPServer{Transport: sandbox.TransportHTTP, URL: "https://run.example.com/mcp"},
			[2]string{"https://run.example.com/mcp", "https://other.example.com/mcp"}},
		"a command over an address": {"url = \"https://home.example.com/mcp\"\n", sandbox.MCPServer{Command: "run-mcp", Args: []string{"--read-only"}},
			[2]string{"--read-only", "--all"}},
	} {
		home := "[mcp_servers.github]\n" + c.theirs + alike
		launched, err := codexConfigOver(home, codexConfigTOML(map[string]sandbox.MCPServer{"github": c.company}, ""), codexLayers{read: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		now := strings.Replace(launched, c.change[0], c.change[1], 1)
		run, _ := homesettings.For("codex")
		text := func(s string) homesettings.Text { return homesettings.Text{Exists: true, Bytes: []byte(s)} }
		back, err := homesettings.Back(homesettings.Texts{Home: text(home), From: text(home), Launched: text(launched), Now: text(now)}, run)
		if err != nil || now == launched {
			t.Fatalf("%s: %v, changed: %t", name, err, now != launched)
		}
		server := func(text string) any {
			var file struct {
				Servers map[string]map[string]any `toml:"mcp_servers"`
			}
			if _, err := toml.Decode(text, &file); err != nil {
				t.Fatalf("%s: %v in\n%s", name, err, text)
			}
			return file.Servers["github"]
		}
		if got, want := server(string(back.Bytes)), server(now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: it is given back as %v, want %v", name, got, want)
		}
	}
}
