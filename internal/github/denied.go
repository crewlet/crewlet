package github

import (
	"slices"
	"strings"
)

// Denied is what an agent's app must never hold.
//
// NOT WHAT LIMITS AN AGENT: a token is only minted with the seat's own list.
// This is what an INSTALLATION is checked against, since a manifest can be
// edited before submission and an operator can widen an installation
// afterwards, so the engine reports an app holding any of these rather than
// assuming its own manifest got created.
//
// Three groups, each a way to escape the seat's limits: administration (deleting a
// repository, dropping branch protection), secrets and variables (every
// credential the repository holds), and membership and organization settings
// (widening its own access).
var Denied = []string{
	"administration",
	"organization_administration",
	"organization_secrets",
	"organization_self_hosted_runners",
	"organization_user_blocking",
	"members",
	"organization_plan",
	"secrets",
	"actions_variables",
	"organization_actions_variables",
	"environments",
}

// Excess is the denied permissions an installation actually holds.
//
// Sorted, so two runs over one installation produce the same sentence and a
// status line does not change every pass.
func Excess(held map[string]string) []string {
	var out []string
	for _, name := range Denied {
		if level := strings.TrimSpace(held[name]); level != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
