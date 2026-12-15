package executor

// agyCheckouts is what Antigravity CLI 1.5.30 loads of a repository it is
// handed as an `--add-dir` root and of no other directory (measured): its
// AGENTS.md, then its GEMINI.md, then the always-on rules of `.agents/rules`
// (the helper's agy form), its skills, hooks and MCP servers. A run starts
// with every checkout a root ([agyRoots]), so the note helper hands only a
// checkout cloned during the turn, at the next request, its instructions
// alone: its skills, hooks and servers wait for the next start, a root then.
// No skill directory: a root's skills load where they are, so none is copied.
var agyCheckouts = checkoutSpec{Instructions: []checkoutSlot{{Names: []string{"AGENTS.md"}},
	{Names: []string{"GEMINI.md"}}, {Tree: &checkoutTree{Tree: ".agents/rules", Suffix: ".md", Form: checkoutFormAgy}}},
	Limit: checkoutUnlimited, FiringLimit: &agyFiringLimit}

// checkoutHome is where an Antigravity CLI run keeps its checkouts' state
// ([checkoutHome]): no home file and no skills, as each checkout is a root
// that loads its own ([agyRoots]); the launch records which, for agy-nested.
func (AntigravityCLI) checkoutHome(paths Paths) checkoutHome {
	return checkoutHome{state: paths.AgyCheckouts(), helper: paths.AgyNoteHelper(), launch: paths.AgyCheckoutLaunch(),
		sections: paths.AgyCheckoutSections(), copied: paths.AgyCheckoutCopied()}
}

// agyFiringLimit bounds the files one agy-nested firing hands, each counted
// with its frame. 1.5.30 adds a PreInvocation's system message to the output
// of the step before it, which kept 40,000 characters whole and cut one of
// 60,000 (measured); the notes' hook adds its own beside it, within
// [agyMessageBudget], so 28 KiB of framed files keeps both within the
// 40,000 measured whole. A file past what is left is named, to be read.
var agyFiringLimit = 28 << 10
