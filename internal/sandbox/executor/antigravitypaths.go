package executor

// AgyHome is Antigravity CLI's own directory in the box home: its settings,
// its conversations and each conversation's brain. ANTIGRAVITY_CONFIG_REL_DIR
// and ANTIGRAVITY_EXECUTABLE_DATA_DIR are unset for the harness
// ([agySwitchesOff]), so this is where 1.5.30 keeps them.
func (p Paths) AgyHome() string { return p.AgyGemini() + "/antigravity-cli" }

// AgyGemini holds Antigravity CLI's customization root and its own
// directory. Its agents/ and each of its plugins' agents/ define agents a run
// may start as, though neither its hooks.json nor its mcp_config.json loads
// (measured on 1.5.30), so its agents are held to the run's ([agyHome]).
func (p Paths) AgyGemini() string { return p.Home + "/.gemini" }

// AgyBuiltin is where Antigravity CLI 1.5.30 writes what it ships at a home's
// first start, its builtin plugins (swarm) among them, and leaves it as later
// starts find it: a file added to a shipped plugin there loads (measured, an
// mcp_config.json), so its plugins are held to the run's names ([agyHome]).
func (p Paths) AgyBuiltin() string { return p.AgyHome() + "/builtin" }

// AgyCustomizations is Antigravity CLI's global customization root: the
// home's hooks.json, mcp_config.json, rules and skills, which a run loads as
// a person's session does (measured on 1.5.30). Its rules and skills are the
// seat's memory; its two configs are held to the run's names ([agyHome]) and
// never kept.
func (p Paths) AgyCustomizations() string { return p.AgyGemini() + "/config" }

// AgyHooksConfig is the home's hooks.json under [Paths.AgyCustomizations],
// named apart so the memory sweep holds the seat's rules and skills off it
// (TestNoMemoryScopeIsASessionPathPlanSettingsOrLogin).
func (p Paths) AgyHooksConfig() string { return p.AgyCustomizations() + "/hooks.json" }

// AgyServersConfig is the home's mcp_config.json, as [Paths.AgyHooksConfig].
func (p Paths) AgyServersConfig() string { return p.AgyCustomizations() + "/mcp_config.json" }

// AgyConversations is where Antigravity CLI keeps each conversation, one
// SQLite file named for its id, which `--resume` continues from whatever
// directory the run starts in (measured on 1.5.30).
func (p Paths) AgyConversations() string { return p.AgyHome() + "/conversations" }

// AgyBrain is where Antigravity CLI keeps a conversation's working files: its
// transcript.jsonl under .system_generated/logs, its artifacts and its
// subagents' conversations.
func (p Paths) AgyBrain() string { return p.AgyHome() + "/brain" }

// AgyGiven is where a run records, a file per conversation named for its id,
// the checkouts that conversation was ever given as roots, an absolute path a
// line ([agyGiven]): beside its store, so it is packed with it, since a
// resume loads every root its conversation was ever given (measured on
// 1.5.30). Crewlet's own: agy names no such directory.
func (p Paths) AgyGiven() string { return p.AgyHome() + "/" + agyGivenDir }

// AgyGivenStaged records the name, in [Paths.AgyGiven], of the file a run writes
// its roots to before its conversation has an id ([agyStageRoots]), of one shape
// ([agyStagedShape]).
func (p Paths) AgyGivenStaged() string { return p.WorkDir() + "/agy-given-staged" }

// AgyLogs is where each Antigravity CLI process writes a log of its own, named
// for the second it started (measured on 1.5.30).
func (p Paths) AgyLogs() string { return p.AgyHome() + "/log" }

// AgyStage is the run directory's files as WriteConfig writes them: the
// standing instructions (AGENTS.md) and `.agents/` with the run's MCP servers
// and hooks, copied into a fresh run directory before each start
// ([agyRunDir]). A session the run starts in a continued one's place takes
// [Paths.AgyStageFresh]'s instead.
func (p Paths) AgyStage() string { return p.WorkDir() + "/agy-stage" }

// AgyStageFresh is [Paths.AgyStage] for a session a continuing run's script
// starts of its own, wired to its own token ([agySessionGate]).
func (p Paths) AgyStageFresh() string { return p.WorkDir() + "/agy-stage-fresh" }

// AgyBrief is the brief as the one `stream-json` input line Antigravity CLI
// reads on stdin; AgyFreshBrief a fresh session's in a continued one's place.
func (p Paths) AgyBrief() string { return p.WorkDir() + "/agy-brief.jsonl" }

// AgyFreshBrief is [Paths.AgyBrief] for a session a continuing run's script
// starts of its own.
func (p Paths) AgyFreshBrief() string { return p.WorkDir() + "/agy-brief-fresh.jsonl" }

// AgyRefusedBrief is [Paths.AgyFreshBrief] told under roots_withheld
// ([sandbox.RunRequest.RefusedBrief]), handed where the script refuses the
// conversation for a root its start no longer adds ([agyGiven]).
func (p Paths) AgyRefusedBrief() string { return p.WorkDir() + "/agy-brief-refused.jsonl" }

// AgyTakeConfig is the note helper's take config ([takeConfig]), which every
// hook of the run reads; AgyTakeConfigFresh a fresh session's.
func (p Paths) AgyTakeConfig() string { return p.WorkDir() + "/agy-take.json" }

// AgyTakeConfigFresh is [Paths.AgyTakeConfig] for a session a continuing run's
// script starts of its own.
func (p Paths) AgyTakeConfigFresh() string { return p.WorkDir() + "/agy-take-fresh.json" }

// AgyAgent is the name of the run's agent, one line, drawn for each start
// ([agyAgentName]), which its script reads to name it in `--agent`.
func (p Paths) AgyAgent() string { return p.WorkDir() + "/agy-agent" }

// AgyNoteHelper is the note helper's build for the box (internal/notehelper),
// which every hook of the run runs by its path.
func (p Paths) AgyNoteHelper() string { return p.WorkDir() + "/agy-notehelper" }

// AgyCheckouts is the state checkout-launch writes for the run's checkouts
// ([checkoutHome]), remade by every start: the ones it started with, which the
// note helper's agy-nested firing hands nothing of; the roots it adds, and the
// rules and skill copies it hands the rest, which the script places
// ([agyRoots]).
func (p Paths) AgyCheckouts() string { return p.WorkDir() + "/agy-checkouts" }

// AgyCheckoutLaunch is the helper's checkout-launch config ([agyCheckouts]).
func (p Paths) AgyCheckoutLaunch() string { return p.WorkDir() + "/agy-checkout-launch.json" }

// AgyCheckoutSections is where checkout-launch would write the checkouts'
// instructions as one file, which it only removes: it hands each file as a
// rule of its own ([agyRoots]).
func (p Paths) AgyCheckoutSections() string { return p.WorkDir() + "/agy-checkout-sections" }

// AgyCheckoutCopied lists the skills the launch copied for the run's end to
// remove: none, as its copies are under [Paths.AgyCheckouts], which every
// start remakes ([agyCheckouts]).
func (p Paths) AgyCheckoutCopied() string { return p.WorkDir() + "/agy-checkout-copied" }

// AgyDenied is where the run's watch writes the refused tool it saw run, the
// script appending it to the stream once the harness is over ([agyWatch]).
func (p Paths) AgyDenied() string { return p.WorkDir() + "/agy-denied" }

// AgyAtRest is the record that the run's agent ended its turn with work still
// running, kept until its next request; AgyEnding the same one taken by the
// script that is ending the run, until the shells are gone ([agyOver]).
func (p Paths) AgyAtRest() string { return p.WorkDir() + "/" + agyRestName }

// agyRestName is that record's name, by which the script knows the run's own hooks
// among what agy runs ([agyShells]).
const agyRestName = "agy-at-rest"

// AgyTranscriptStart names a continued conversation's transcript and its lines
// at the launch, an earlier job's, which a Stop that asks passes over.
func (p Paths) AgyTranscriptStart() string { return p.WorkDir() + "/agy-transcript-start" }

// AgyEnding is [Paths.AgyAtRest] once the run is being ended.
func (p Paths) AgyEnding() string { return p.WorkDir() + "/agy-ending" }

// AgyFired is a capped run's record of its main-loop requests as each is sent,
// a newline for each PreInvocation its cap lets through, written by the note
// helper's agy-hook ([agyFiredCount]).
func (p Paths) AgyFired() string { return p.WorkDir() + "/agy-fired" }
