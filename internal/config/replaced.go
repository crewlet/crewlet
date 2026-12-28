package config

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/module"
)

// builtinReplaces is the vendor's own MCP servers that each of the engine's own
// integrations stands in the place of, as a module's file says it of a module.
var builtinReplaces = map[string][]module.Replaced{
	"google_ads": {{Title: "Google's Google Ads MCP server", Package: "google-ads-mcp"}},
	"google_analytics": {{Title: "Google's Analytics MCP server", Package: "analytics-mcp"},
		{Title: "Google's Analytics MCP server", Package: "google-analytics-mcp"}},
	"meta_ads": {{Title: "Meta's Ads MCP server", URL: "mcp.facebook.com/ads"}},
}

// validateReplacedServers refuses a vendor's own MCP server beside an integration that
// reaches the same accounts ([module.Replaced]): an agent with both goes around the caps,
// the decisions and its own scope (ADR-0170).
//
// AN ADMISSION RULE: an update of a module may name one more server, and a company that
// has it runs on until somebody changes its settings.
func (c *Company) validateReplacedServers() error {
	var p problems
	for _, kind := range slices.Sorted(maps.Keys(builtinReplaces)) {
		if c.Integrations.GrowthEnabled(kind) {
			checkReplaced(&p, c.MCPServers, kind, builtinReplaces[kind])
		}
	}
	for _, name := range c.Connections() {
		if d, read := c.Connected(name); read {
			checkReplaced(&p, c.MCPServers, name, d.Replaces)
		}
	}
	return p.err()
}

// checkReplaced refuses each of servers that is one the integration under that name
// stands in the place of.
func checkReplaced(p *problems, servers []MCPServer, integration string, replaces []module.Replaced) {
	for i, m := range servers {
		at := slices.IndexFunc(replaces, func(r module.Replaced) bool { return isReplaced(r, m.Launch()) })
		if at < 0 {
			continue
		}
		p.add(idx(field("mcp_servers"), i), ErrConflict, "the server %s is %s, which reaches the same accounts as "+
			"integrations.%s, around what needs an approval there and what each agent may reach; take the server out, "+
			"since agents use the integration's own tools", m.Name, replaces[at].Title, integration)
	}
}

// isReplaced reports l as the server r names, by the package it launches or by the
// host and the start of the path it is reached at.
func isReplaced(r module.Replaced, l catalogue.Launch) bool {
	if r.Package != "" {
		return l.Transport == catalogue.TransportStdio && slices.ContainsFunc(append([]string{l.Command}, l.Args...),
			func(word string) bool { return packageName(word) == r.Package })
	}
	host, prefix, _ := strings.Cut(r.URL, "/")
	return l.Transport == catalogue.TransportHTTP && catalogue.HostOf(l.URL) == host &&
		strings.HasPrefix(urlPath(l.URL), "/"+prefix)
}

// packageName is the package a launch word names, as its runner reads it:
// the path's last element, without a scope, a version pin, extras or a .git
// suffix, so `@vendor/analytics-mcp@1.2`, `analytics-mcp==0.3` and a git
// address of it all name analytics-mcp, and `my-analytics-mcp` does not.
func packageName(word string) string {
	name := strings.TrimSuffix(path.Base(strings.TrimSpace(word)), ".git")
	if i := strings.IndexAny(name, "@=<>~![ "); i > 0 {
		name = name[:i]
	}
	return name
}

func urlPath(raw string) string {
	_, rest, ok := strings.Cut(strings.TrimSpace(raw), "://")
	if !ok {
		return ""
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[i:]
	}
	return "/"
}
