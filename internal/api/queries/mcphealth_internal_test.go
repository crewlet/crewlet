package queries

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A REMOTE BOX IS WARNED OF WHAT IT CANNOT REACH OR START: an HTTP server on
// this host's loopback, which a box on another machine dials as written and
// never reaches, and a stdio server, which it starts from what its box service
// gives it, worded for that service rather than a container image. Mutation:
// warn for stdio alone, and the loopback server is reached by nobody unwarned.
func TestARemoteBoxIsWarnedOfAServerItCannotReach(t *testing.T) {
	t.Parallel()
	loopback := &config.MCPServer{Name: "intranet", Transport: config.TransportHTTP, URL: "http://127.0.0.1:9090/mcp"}
	public := &config.MCPServer{Name: "docs", Transport: config.TransportHTTP, URL: "https://mcp.example.com/mcp"}
	stdio := &config.MCPServer{Name: "files", Command: "files-mcp"}
	for _, tc := range []struct {
		name   string
		server *config.MCPServer
		cell   config.Placement
		says   string
	}{
		{"a loopback server from a remote box", loopback, config.PlacementRemote, "this host's loopback"},
		{"a stdio server in a remote box", stdio, config.PlacementRemote, "its box service makes"},
		{"a stdio server in a container", stdio, config.PlacementContainer, "from its own image"},
		{"a loopback server from a container", loopback, config.PlacementContainer, ""},
		{"a public server from a remote box", public, config.PlacementRemote, ""},
		{"a stdio server in a direct box", stdio, config.PlacementDirect, ""},
		{"a loopback server from a kubernetes box", loopback, config.PlacementKubernetes, "this host's loopback"},
		{"a stdio server in a kubernetes box", stdio, config.PlacementKubernetes, "providers.sandbox.kubernetes names"},
		{"a public server from a kubernetes box", public, config.PlacementKubernetes, ""},
	} {
		w, ok := placementWarning(tc.server, "swe", tc.cell)
		if ok != (tc.says != "") || !strings.Contains(w.Message, tc.says) {
			t.Errorf("%s: warned %v %q, want a warning saying %q", tc.name, ok, w.Message, tc.says)
		}
		if tc.cell == config.PlacementRemote && strings.Contains(w.Message, "its own image") {
			t.Errorf("%s: a remote box is told of its own image: %q", tc.name, w.Message)
		}
	}
}
