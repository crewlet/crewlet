package config

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
)

// A server is known by the package it launches, under any pin, or by its address, and one
// that only looks alike is left alone.
//
// Mutation: match a host or a package by substring, and a look-alike is refused.
func TestAVendorsOwnServerIsKnownHoweverItIsRun(t *testing.T) {
	t.Parallel()
	servers := []MCPServer{
		{Command: "uvx", Args: []string{"google-ads-mcp"}},
		{Transport: TransportHTTP, URL: "https://mcp.facebook.com/ads"},
		{Transport: TransportHTTP, URL: "https://mcp.facebook.com.example.net/ads"},
		{Transport: TransportHTTP, URL: "https://mcp.facebook.com/other"},
		{Command: "npx", Args: []string{"-y", "@vendor/analytics-mcp"}},
		{Command: "pipx", Args: []string{"run", "google-ads-mcp==0.3.1"}},
		{Command: "uvx", Args: []string{"--from", "git+https://github.com/example/google-ads-mcp.git", "run"}},
		{Command: "npx", Args: []string{"-y", "my-google-ads-mcp-proxy"}},
		{Command: "npx", Args: []string{"mcp.facebook.com/ads"}},
		{Transport: TransportHTTP, URL: "https://mcp.example.com/google-ads-mcp"},
	}
	var p problems
	checkReplaced(&p, servers, "ads", []module.Replaced{
		{Title: "Google's", Package: "google-ads-mcp"}, {Title: "Meta's", URL: "mcp.facebook.com/ads"}})
	got := strings.Join(problemPaths(p.err()), " ")
	if got != "mcp_servers[0] mcp_servers[1] mcp_servers[5] mcp_servers[6]" {
		t.Errorf("refused %q, want the one by any pin and the other at its address alone", got)
	}
}

// Every one of the engine's own is on the company document, by the name it has there.
//
// Mutation: misspell a key of builtinReplaces, and its servers are never refused.
func TestTheEnginesOwnIntegrationsThatReplaceAServerAreThere(t *testing.T) {
	t.Parallel()
	for kind, servers := range builtinReplaces {
		if !strings.Contains(" "+strings.Join(integrationKeys(), " ")+" ", " "+kind+" ") || len(servers) == 0 {
			t.Errorf("%s is no integration, or stands in no server's place", kind)
		}
	}
}
