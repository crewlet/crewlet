package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// agyCheckouts is what Antigravity CLI 1.5.30 loads of a repository it is
// handed as an `--add-dir` root and of no other directory (measured): its
// AGENTS.md, then its GEMINI.md, then the always-on rules of each spelling's
// `rules` (the helper's agy form), its skills, hooks and MCP servers. A
// checkout is a root only at a digest its seat trusts ([agyRoots]), so the
// note helper hands every other checkout its instructions and skills at the
// launch, and one cloned during the turn its instructions at the next
// request: its skills, hooks and servers wait for the next start.
var agyCheckouts = checkoutSpec{Instructions: append([]checkoutSlot{{Names: []string{"AGENTS.md"}},
	{Names: []string{"GEMINI.md"}}}, agyRuleSlots()...), Limit: checkoutUnlimited, FiringLimit: &agyFiringLimit}

// agyRuleSlots is a tree slot for each spelling's `rules`, which a root loads
// alike (measured on 1.5.30).
func agyRuleSlots() []checkoutSlot {
	slots := make([]checkoutSlot, len(agyRootDirs))
	for i, dir := range agyRootDirs {
		slots[i] = checkoutSlot{Tree: &checkoutTree{Tree: dir + "/rules", Suffix: ".md", Form: checkoutFormAgy}}
	}
	return slots
}

// checkoutHome is where an Antigravity CLI run keeps its checkouts' state
// ([checkoutHome]): no home file and no skills directory, as the launch
// writes the roots, the rules and the skill copies it hands under the state
// and the script places them ([agyRoots]); the launch records which, for
// agy-nested.
func (AntigravityCLI) checkoutHome(paths Paths) checkoutHome {
	return checkoutHome{box: paths.Box, state: paths.AgyCheckouts(), helper: paths.AgyNoteHelper(), launch: paths.AgyCheckoutLaunch(),
		sections: paths.AgyCheckoutSections(), copied: paths.AgyCheckoutCopied()}
}

// agyRepoConfig is the launch's repoConfig ([checkoutRepoConfig]): the seat's
// trusts as the launch handed them, unread where it handed none or handed a
// read for another harness, so no checkout loads on a read that is not this
// harness's; the rule bound; the names no added checkout may declare or
// define: Crewlet's own server's and the run's servers, hook and agent; and
// the home, held to the run's own ([agyHome]).
func agyRepoConfig(req sandbox.RunRequest, paths Paths, servers []string, hook, agent string) *checkoutRepoConfig {
	rc := &checkoutRepoConfig{Harness: repoconfig.AntigravityCLI, Unread: true, RuleMax: agyRuleMax,
		Servers: append([]string{config.ToolServerName}, servers...), Hooks: []string{hook}, Agent: agent,
		Home: agyHome(paths, servers)}
	in := req.RepoConfig
	if in == nil || in.Harness != repoconfig.AntigravityCLI || in.Unread {
		return rc
	}
	rc.Unread, rc.Gitlet = false, in.Gitlet
	for _, t := range in.Trusted {
		rc.Trusted = append(rc.Trusted, checkoutTrust{RepoKey: t.RepoKey, Digest: t.Digest})
	}
	return rc
}

// agyHome is the box home whose config 1.5.30 loads at every start
// (measured): its customization root ([Paths.AgyCustomizations]) and the
// home's root directory in every spelling, each with its hooks.json,
// mcp_config.json, agents and plugins; the plugins alone of its own directory
// ([Paths.AgyHome]) and of its builtin one ([Paths.AgyBuiltin]); and the
// agents alone, their own and their plugins', of [Paths.AgyGemini] and
// [Paths.AgyHome]; held to the run's servers. The run directory, a root too,
// is made afresh for each start ([agyRunDir]).
func agyHome(paths Paths, servers []string) *checkoutRepoHome {
	rel := func(dir string) string { return strings.TrimPrefix(dir, paths.Home+"/") }
	return &checkoutRepoHome{Dir: paths.Home, Roots: append([]string{rel(paths.AgyCustomizations())}, agyRootDirs...),
		Plugins: []string{rel(paths.AgyHome()), rel(paths.AgyBuiltin())},
		Agents:  []string{rel(paths.AgyGemini()), rel(paths.AgyHome())}, Servers: servers}
}

// agyFiringLimit bounds the files one agy-nested firing hands, each counted
// with its frame. 1.5.30 adds a PreInvocation's system message to the output
// of the step before it, which kept 40,000 characters whole and cut one of
// 60,000 (measured); the notes' hook adds its own beside it, within
// [agyMessageBudget], so 28 KiB of framed files keeps both within the
// 40,000 measured whole. A file past what is left is named, to be read.
var agyFiringLimit = 28 << 10
