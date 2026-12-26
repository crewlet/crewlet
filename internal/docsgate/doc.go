// Package docsgate holds the repository's prose to the files it points at: every
// relative link in a markdown page names a file that exists, every `#anchor`
// names a heading the target page actually carries, and every page under
// docs/ is reachable from docs/index.md.
//
// # Why prose needs a gate
//
// docs/ is published at docs.crewlet.com and its index is the site's
// navigation, so a page the index does not list is a page the site cannot
// build, and a link whose target was renamed is a dead link a stranger follows.
// Nothing compiles markdown. Before this package existed, links and anchors in
// this tree were checked by nobody: a heading renamed in one commit broke every
// `page.md#old-heading` elsewhere with no symptom until somebody clicked it, and
// a rename sweep that ended "grep the old name and finish at zero hits" could
// not grep an anchor, because the anchor is a SLUG of the heading rather than
// the heading's own text.
//
// # The slug is GitHub's
//
// An anchor is resolved the way GitHub renders it — the heading's rendered
// text, lower-cased, with every character that is not a letter, a mark, a
// digit, a connector (`_`), a space or a hyphen removed, and each space turned
// into a hyphen; a repeated heading takes `-1`, `-2`, … in document order. That
// rule is what a reader on github.com gets, which is where CONTRIBUTING.md,
// every pull request and every package doc send people. A private
// approximation (collapsing runs of hyphens, say) would pass anchors that are
// dead on the renderer everybody reads this tree on, so the rule is written
// out once (internal/enginedocs' Anchor) and pinned by a table of headings.
//
// # A generated part is not a reader's on GitHub
//
// Three reference pages commit their prose and a marker where a generated table
// goes (internal/reference). TestEveryGeneratedPageIsPlacedOnce holds each
// marker to one the docs site's build takes. The links the generated part renders
// are checked as the page's own, but an anchor to one of its headings is
// refused: the heading exists on the docs site and nowhere on github.com.
//
// # What it reads, and what it deliberately does not
//
// Every markdown page on disk in THIS tree, as [internal/sourcetree] defines
// it — so never VCS metadata, a `node_modules` or a nested checkout under
// `.claude/worktrees/`, whose copies of these pages are at another commit and
// would report its dead links as this tree's — outside build output (`dist/`),
// the built dashboard and the dashboard's own markdown RENDERING
// FIXTURES (dashboard/src/test/markdown), which are hostile input on purpose.
// On disk rather than tracked, for sourcetree's reason: a page nobody has
// added yet is still the page the commit that adds it publishes. A link
// inside a fenced block or an inline code span is an example rather than a
// link and is not followed. An absolute URL is not fetched: whether a third
// party's page still exists is not a property of this tree, and a gate that
// fails on somebody else's outage is one that gets skipped.
//
// The dashboard's own addresses (`#/worklet/ENG-42`) and every pointer at a
// dashboard-design.md heading (which lives mostly in code) are held by the
// dashboard's suite, dashboard/src/app/links.test.ts, against the route resolver itself —
// this package cannot evaluate a route, and a second copy of the route table
// here would be the drift the table's own gate exists to prevent.
//
// # An inventory is held to the code it lists
//
// A few pages list a set the code defines, and a reader trusts the list
// exactly when it is complete: the coordination store's buckets are listed in
// architecture.md's coordination KV table, in coordination.md's diagram, slot
// table and retention table, and counted in deployment.md, where an operator
// sizes an external broker's account. TestEveryCoordinationBucketIsInEveryInventory
// reads the buckets from internal/coord/kv's own source (every `...Suffix`
// constant, the fleet store's being the ones OpenFleet names) and holds each
// inventory to them both ways, because the atlas's buckets and the uploads
// bucket each shipped missing from one of them with nothing to notice.
//
// # A refusal that sends a reader to a page is held to it
//
// The engine doesn't change every setting of a node's file: some take a procedure, and
// the refusal names the page and heading that has its steps (internal/config's
// SettingRule.How), for a person to open and for Ask Crewlet to read.
// TestEverySettingsProcedureIsWritten holds each to a heading there is.
//
// # What publishes the pages is held to what it waits for
//
// docs-publish.yml asks the docs site to rebuild after other workflows, which
// GitHub matches by name and reports nothing when none matches.
// TestEveryWorkflowTheDocsWaitForExists holds each name to one file's `name:`, and
// TestADocsRunThatDoesNothingCancelsNothing holds the two places that say which of
// their runs count to one condition.
//
// # The instructions every agent loads stay small
//
// CLAUDE.md is in the context of every Claude Code session and subagent that
// works in this tree, and every later request of that context sends it again,
// so its size is paid on every request anybody makes here. At 67 KB it was some
// 23k tokens of each agent's starting context. What only some changes need lives
// where only they load it: a rule under .claude/rules/, which loads with the
// first file its paths name, or a skill under .claude/skills/, which loads when
// used. TestTheAlwaysLoadedInstructionsStayWithinTheirBudget holds CLAUDE.md to
// its budget; TestEveryRuleLoadsOnlyWithTheFilesItNames holds each rule to its
// own, refuses a rule with no paths (it would load at launch, outside the
// budget) and a pattern that names no file (its rule would never load), and
// requires each pattern's twin under .claude/worktrees/*/, where Claude Code
// keeps the worktrees a session works through; TestEverySkillSaysWhenToUseIt
// holds a skill's description to the length Claude Code shows; and
// TestCLAUDEMDNamesEveryRuleAndSkill holds CLAUDE.md's table of them to
// .claude/ both ways.
//
// The package is test-only: this file is its documentation and the gates are
// its tests.
package docsgate
