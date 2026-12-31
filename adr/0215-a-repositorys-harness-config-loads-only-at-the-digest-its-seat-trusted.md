# ADR-0215: A repository's harness config loads only at the digest its seat trusted

- **Status:** accepted
- **Authority:** `internal/repoconfig`
- **Enforced-by:**
  - `internal/sandbox/executor.TestARunAddsOnlyCheckoutsItsSeatTrusts`
  - `internal/sandbox/executor.TestAnAgyRunAddsOnlyItsTrustedCheckoutsUnderEveryShell`
  - `internal/sandbox/executor.TestAResumedAgyConversationNeverLoadsARootItsStartDoesNotAdd`
  - `internal/sandbox/executor.TestNoSwitchAnAntigravityRunSetsLoadsADirectorysConfig`
  - `internal/sandbox/executor.TestARunsTrustsReachTheHelperInTheShapeItReads`
  - `internal/notehelper.TestALaunchAddsOnlyTheCheckoutsItsSeatTrustsAtTheirDigest`
  - `internal/notehelper.TestALaunchWhoseTrustsWereNotReadAddsNoCheckout`
  - `internal/notehelper.TestACopilotRunStartsInItsFirstCheckoutTrustedAsItsSeatSaysNow`
  - `internal/notehelper.TestACopilotStartLeavesALinkedFilesFoldersToTheirOwners`
  - `internal/notehelper.TestACopilotRunIsRefusedAWorkspaceItsFileTrustsWithConfigOfItsOwn`
  - `internal/notehelper.TestTheCheckoutARunStartedInIsJudgedAgainDuringIt`
  - `internal/sandbox/executor.TestACopilotRunsServersLoseTheirTrustAsTheirFileChanges`
  - `internal/notehelper.TestAClaudeRunStartsInItsFirstCheckoutOnlyWhereTrusted`
  - `internal/notehelper.TestATrustedCheckoutThatTakesFromTheRunIsNotStartedIn`
  - `internal/notehelper.TestAChangedCheckoutComesInOnlyAtATrustedDigest`
  - `internal/notehelper.TestAFolderOfPluginsIsPartOfWhatItsSeatTrusts`
  - `internal/notehelper.TestAMarketplaceNoDigestCoversKeepsTheRunOut`
  - `internal/notehelper.TestAPluginFromAFolderNobodyTrustedEndsTheRun`
  - `internal/notehelper.TestOnlyTheCheckoutsOwnAgentIsJudged`
  - `internal/sandbox/executor.TestAClaudeRunEndsOnAPluginItsSeatDidNotTrust`
  - `internal/sandbox/executor.TestAClaudeRunStartsInItsCheckoutOnlyWhileItsSeatTrustsIt`
  - `internal/sandbox/executor.TestTheCheckoutARunStartsInDecidesNothingOfItsSignIn`
  - `internal/sandbox/executor.TestAChangeDuringAClaudeRunComesInAtATrustedDigestAlone`
  - `internal/sandbox/executor.TestWhatACheckoutMayNotDecideCoversEverySignInRoute`
  - `internal/copilottrust.TestAStartKeepsOnlyTheEntriesItsSeatTrustsNow`
  - `internal/copilottrust.TestAStartEditsOnlyItsWorkspacesEntriesOfAFileNotItsOwn`
  - `internal/sandbox/executor.TestACopilotRunTakesOutTheFolderItAddedToALinkedConfig`
  - `internal/sandbox/executor.TestACopilotRunIsPinnedToItsHomeAndTrustsByNoSwitch`
  - `internal/engine.TestATrustLoadsUnderTheKeyItWasFiledUnder`
  - `internal/engine.TestEverySpellingOfThisCompanysGitletIsRedirectedToItsName`
  - `internal/engine.TestALaunchWhoseTrustsCannotBeReadCarriesThemUnread`
  - `internal/sandbox.TestARunIsHandedItsTrustsWithEachGrantKeyedByItsID`
  - `internal/repoconfig.TestWalkRefusesWhatNoDigestCanStandFor`
  - `internal/sandbox/executor.TestACheckoutOverrulesNothingARunIsLaunchedWith`
  - `internal/sandbox/executor.TestTheCheckoutARunStartsInOverrulesNothingOfItsLaunch`
  - `internal/notehelper.TestACheckoutsSettingsDoNotMoveTheRunsSignIn`
  - `internal/sandbox/executor.TestNoShellIsAroundAHookOfTheRunsOwn`
  - `internal/notehelper.TestNoPluginDecidesWhichAgentARunIs`
  - `internal/sandbox/executor.TestAClaudeRunHasItsPluginsAndIsNoneOfTheirAgents`
- **Tag-status:** unreleased

## The decision

**A checkout's own harness config (its hooks, MCP servers, agents, plugins,
rules and skills) loads in a run only where the run's seat trusted that
repository's config at the digest the box reads at this start.** A seat
trusts with `trust_repository_config`, passing what the note helper's
`repo-config` command printed after the seat read the files; every start the
helper digests each checkout again, and a checkout whose key and digest are
not among the seat's trusts for the run's harness loads none of it. For every
runner, the checkouts a run loads config from are a subset of those trusted
at a matching digest; for Antigravity CLI, whose gate is a root, they are the
same set, less a checkout that declares the run's own hook or server by its
key, or a server named `crewlet`, or defines its agent, which is named and
not added. A trust
withdrawn, or a digest that moved, falls back to untrusted at the next start,
a resume included: agy resumes a conversation with every root it was ever
given, so a conversation given a root its start no longer adds is not
resumed, and the run starts a new one, saying so to the seat and in the run
report under its own loss, `roots_withheld`.

**A key is the one both sides compute.** A Gitlet repository is keyed
`gitlet:<id>` by the grant the run checked it out under, so a rename moves
nothing; any other by `git:<host>/<path>` of its `origin`
(`repoconfig.RemoteKey`). A trust a seat hands as a URL of this company's own
Gitlet is refused, naming the repository it checked out: a launch keys that
checkout by its id and never reads the URL's key, so the trust would answer
"trusted" and never load. A Gitlet repository cloned in the shell is not
granted, so it cannot be trusted until it is checked out with `code_checkout`.

**No switch forces a load.** For Antigravity CLI 1.5.30 a root is the only
thing that loads a directory's config, so the run adds a checkout with
`--add-dir` only where it is trusted, and passes neither `--project` nor
`--new-project`. agy's own trust question covers only its interactive start
directory and gates no headless start, so it gates nothing here. The run's
start directory stays its own run directory: starting in a checkout would
load that checkout whatever its trust.

**GitHub Copilot CLI starts in the run's first checkout, trusted or not.** The
config its trust gates is what Copilot loads there only in a trusted folder
(`repoconfig.Roots`), its hooks and `.mcp.json` servers among it; the
instructions, skills and agents Copilot reads there load either way. Its gate
is the folder's own entry in Copilot's `trustedFolders`, a list every start
sets to exactly what the seat's trust says then, whoever wrote it, where the
file lies in the box's own home. In a file not known to lie there, which a
person or another box may use too, a start decides the entries at or below its
workspace alone, and its run takes out the folder it added; where an entry it
leaves trusts the checkout and the seat does not, the run starts in the
workspace, and where one trusts the workspace itself, outside a `direct` box,
and that holds config of its own, the run is refused. A start
that is a link to the workspace or a folder above it is trusted in no box,
since every checkout would be trusted with it. On a `direct` box, whose risk
is the person's, the entries outside the workspace and the start's own folder
stay beside it, and one above the workspace is honoured. Boxes that share a
mounted Copilot directory share the folders it trusts. No other checkout's
config loads.

**A Copilot run's servers are held to that digest until it ends**, since Copilot
reads a changed server file again during a run. The run's extension takes the
checkout's entry out at the first sign of a change and puts it back only on the
helper's clean yes to the digest as it then stands, by the trusts the run was
launched with. What the agent itself has Copilot reload (`extensions_reload`)
after switching a branch loads as that branch has it.

**Claude Code starts in the run's first checkout only where the seat trusts it.**
In print mode it asks nobody and loads all a directory it starts in holds
(measured on 2.1.358), so the start is its gate: anywhere else it is the
workspace, above every checkout, which loads none of their config. No setting
does instead: the folder's trust in Claude Code's own state gates nothing
there, so a start records it for the run alone, for what waits on it. A trusted
checkout that would take the run's own server, tools, hooks or memory from it is
not started in. A folder of the checkout's own that its settings add as a
marketplace of plugins is one of its roots, so the digest covers its plugins; one
whose plugins no root can cover keeps the run out. Claude Code's list of
marketplaces is the home's, not the checkout's, so a start puts the checkout's folder into
it for the run alone, and a run whose init event names a plugin from a folder the digest does not
cover is ended there. A remote marketplace's plugins do load as it has them: the
digest covers the settings that name it.

**A trust covers what a checkout loads, never where the run signs in nor what it is
launched with.** Claude Code lets a checkout's settings name an address, a key or a
proxy, and set any variable over the one the run was started with: its `PATH`, the
company's own, or one that has another model answer. So the run's own settings, which
come before them, name each of those the checkout does, with the value the run has
without it. What the launch gives counts in its vendor's own cloud too. What it says
nothing of is the checkout's to set, a program before every command line among it,
which the run's own hooks are started without.

**No plugin decides which agent a run is**, a trusted checkout's no more than the
seat's. Claude Code runs the main thread as the agent a plugin's own settings name,
whose list of tools takes the run's away for its whole session; it has deprecated that,
and its vendor's Cowork sessions ignore it. An agent that the checkout's settings name
counts, and one with fewer tools than the run's keeps the run out.

**A Claude Code run's checkout is held to its digest until it ends** by a hook
that Claude Code asks before it takes up a changed file: anything but the
helper's clean yes to the digest as it then stands keeps the change out. The
helper is asked once more right before the harness starts; what changes in the
moment between that and Claude Code's own first read is not seen.

**The run is told whose config did not load, and why.** An untrusted
checkout's instructions and skills are text, and still reach the run: handed
as rules and copies, or read by a harness that starts there. What a skill's own file names, its
hooks and commands, comes with the skill. A start whose trusts the coordination
store could not answer loads no checkout's config and says so, never reading
the silence as "trusts nothing". A config holding what no digest can stand for
(a link leaving its roots, a pipe or device, a path that is not UTF-8, or one
past the walk's bounds) is one no seat can trust.

**What the digest does not cover** is a script a hook or server runs from
outside the config's roots: that is repository code the run may execute
anyway, and the trust gates what the harness enables, as a person's folder
trust does.
