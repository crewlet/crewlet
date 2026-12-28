package module

import (
	"slices"
	"strings"
)

// Replaced is an MCP server of the vendor's own that reaches the accounts this module
// does: an entry of `replaces`. An agent with that server beside the connection would
// reach them around what the module asks an administrator for, and around its own level
// and scope, so the company has the one or the other (internal/config).
//
// It is known by Package or by URL, never both.
type Replaced struct {
	// Title is what a refusal calls it, such as "Acme's Tracker MCP server".
	Title string

	// Package is the name a local one is launched by, without a scope, a version or
	// whatever runs it.
	Package string

	// URL is a remote one's host and the start of its path, without a scheme.
	URL string
}

const maxReplaced = 8

func (a at) replaces() []Replaced {
	var out []Replaced
	a.list(maxReplaced, func(v at) {
		var one Replaced
		seen := v.object(keys{
			"title": func(v at) { one.Title = v.phrase(maxLabel) },
			"package": func(v at) {
				if one.Package = v.phrase(maxLabel); one.Package != "" && !isPackage(one.Package) {
					v.fail("must be the package's name alone, such as tracker-mcp, without its scope or version")
				}
			},
			"url": func(v at) {
				if one.URL = v.phrase(maxURL); one.URL != "" && !isHostAndPath(one.URL) {
					v.fail("must be a host and the start of a path, such as mcp.example.com/tracker, without a scheme")
				}
			},
		}, "title")
		switch {
		case v.isMapping() && seen["package"] == seen["url"]:
			v.fail("needs one of package, for a server that is launched, and url, for a remote one")
		case slices.ContainsFunc(out, func(o Replaced) bool { return o.Package == one.Package && o.URL == one.URL }):
			v.fail("is here twice")
		}
		out = append(out, one)
	})
	return out
}

// isPackage reports the name of a package as its registry writes one.
func isPackage(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
	}) && strings.Trim(s, ".-_") == s
}

// isHostAndPath reports a host written out, with a path after it or none.
func isHostAndPath(s string) bool {
	host, path, _ := strings.Cut(s, "/")
	return isHostName(host) && !strings.Contains(host, ":") && !strings.ContainsAny(path, " ?#\\%{}")
}
