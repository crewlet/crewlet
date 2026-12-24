package executor

import (
	"crypto/sha256"
	"encoding/hex"
)

// CopilotHome is the directory a Copilot run keeps its state in, pinned as
// COPILOT_HOME ([Copilot.Pins]): the box home's `.copilot`, where the harness
// keeps it by default and where a local box is seeded with the entry's login
// (`config.json`'s copilotTokens and authTokens). Its sessions are under
// `session-state/`, and the run's own settings, standing instructions and
// extension are written there ([Copilot.WriteConfig]), the one place Copilot
// reads each from.
func (p Paths) CopilotHome() string { return p.Home + "/.copilot" }

// CopilotConfig is the home's config.json: the login Copilot signs in from and
// the state it keeps itself, the folders it trusts among them, which every
// start sets ([copilotRepoConfig]).
func (p Paths) CopilotConfig() string { return p.CopilotHome() + "/config.json" }

// CopilotSettings is the home's user-level settings file, which the run reads
// as the home has it and Copilot saves the run's `--experimental` into, put
// back as the home had it once the run ends ([Copilot.homeRestore]).
func (p Paths) CopilotSettings() string { return p.CopilotHome() + "/settings.json" }

// CopilotInstructions is where a Copilot run's standing instructions are
// written, the home's own and its checkouts' sections after them
// ([Copilot.checkoutHome]): Copilot appends this file to its own system prompt
// after its tool list and before the repository's instructions, and renders it
// afresh on every resume (measured on 1.0.129), so a continued run is told by
// its own launch. The home's file is held and put back.
func (p Paths) CopilotInstructions() string { return p.CopilotHome() + "/copilot-instructions.md" }

// CopilotHeldInstructions is the home's own [Paths.CopilotInstructions], held
// while the run's stand in their place ([holdHome], [Copilot.homeRestore]).
func (p Paths) CopilotHeldInstructions() string { return p.WorkDir() + "/copilot-home-instructions.md" }

// CopilotHeldSettings is the home's own [Paths.CopilotSettings], held while
// Copilot's save of the run's `--experimental` stands in it ([holdHome],
// [Copilot.homeRestore]).
func (p Paths) CopilotHeldSettings() string { return p.WorkDir() + "/copilot-home-settings.json" }

// CopilotExtension is the directory of the run's notes extension
// (copilot_steer.js), written as extension.mjs where the run reads notes, has
// a turn cap or a bridge to guard, and removed where it has none of them. ITS
// NAME IS THE BOX'S OWN: Copilot loads every extension of the home, which may be a
// link other boxes' runs share, so no box replaces or removes another's, and each
// is idle in any run but its own ([copilotExtensionVar]).
func (p Paths) CopilotExtension() string {
	return p.CopilotExtensions() + "/" + copilotExtensionName + "-" + p.copilotTag()
}

// CopilotExtensions is the home's extensions, a directory each.
func (p Paths) CopilotExtensions() string { return p.CopilotHome() + "/extensions" }

// CopilotExtensionLeased names the run's extension for its script to keep live, and a
// dead run's to go by ([copilotLeasedExtension]).
func (p Paths) CopilotExtensionLeased() string {
	return p.WorkDir() + "/copilot-extension" + stagingRecord
}

// copilotTag is the box's own part of its extension's name: twelve hex digits of its
// id's SHA-256, whatever the id holds.
func (p Paths) copilotTag() string {
	sum := sha256.Sum256([]byte(p.Box))
	return hex.EncodeToString(sum[:6])
}

// CopilotAsking is the file naming the process that holds a run open, its pid and
// its start, while it does (copilot_hold.mjs), so the run's script ends no run
// the engine holds ([copilotAsking]).
func (p Paths) CopilotAsking() string { return p.WorkDir() + "/copilot-asking" }

// CopilotStopped is the line of the shells that ended with a held run, which its
// script adds to its stream ([copilotShellsEvent]).
func (p Paths) CopilotStopped() string { return p.WorkDir() + "/copilot-stopped.json" }

// CopilotSessionDir is session's directory under the run's home: its
// `events.jsonl`, the conversation, and `session.db`, the sql tool's tables,
// which a pack never takes ([copilotPack]).
func (p Paths) CopilotSessionDir(session string) string {
	return p.CopilotHome() + "/" + copilotSessionState + "/" + session
}

// CopilotExtensionFresh is where a continuing run's extension is written a
// second time, wired to the job's other notes route, for a session its script
// starts in the continued one's place ([sandbox.RunRequest.FreshWiring]), which
// the script moves over the extension's file where it starts one and removes
// where it continues ([copilotSessionGate]). Beside the run's other artefacts,
// never in the extension's directory, which Copilot reads.
func (p Paths) CopilotExtensionFresh() string { return p.WorkDir() + "/copilot-extension-fresh.mjs" }

// CopilotNotesState is the file the run's notes extension keeps its requests
// counted, its cursor and the notes it sent in (copilot_steer.js), so that one
// Copilot restarts in the session (extensions_reload) resumes them. Beside the
// run's other artefacts, cleared before every run ([Copilot.artifactFiles]).
func (p Paths) CopilotNotesState() string { return p.WorkDir() + "/copilot-notes-state.json" }

// CopilotGuardDir is the guard's scratch ([copilotGuardCommand]): a home of
// its own the box's Copilot is asked about, holding a copy of the home's
// settings.json, and what it said on stderr. Beside the run's other artefacts,
// never in the home, removed as each ask ends and by the clear.
func (p Paths) CopilotGuardDir() string { return p.WorkDir() + "/copilot-guard" }

// CopilotPoint is the scratch of the question where the box compacts
// ([Copilot.readBoxPoint]): a home of its own with the person's sign-in and
// settings, an empty directory to start in and the answer. Beside the run's
// other artefacts, removed as the question ends and by the clear.
func (p Paths) CopilotPoint() string { return p.WorkDir() + "/copilot-point" }

// CopilotSkills is the home's skills directory, which Copilot lists every
// `<dir>/SKILL.md` of at launch (measured on 1.0.129), where a run copies its
// checkouts' skills ([Copilot.checkoutHome]).
func (p Paths) CopilotSkills() string { return p.CopilotHome() + "/skills" }

// CopilotNoteHelper is the note helper a Copilot run hands its checkouts
// with (internal/notehelper), written at every launch.
func (p Paths) CopilotNoteHelper() string { return p.WorkDir() + "/copilot-notehelper" }

// CopilotRepo is the run's checkout state ([Copilot.checkoutHome]): the
// checkouts handed, the lock, the nested adapter's config and each launch
// attempt's directories and kept sets, remade by every run.
func (p Paths) CopilotRepo() string { return p.WorkDir() + "/copilot-repo" }

// CopilotCheckoutLaunch is the run's checkout-launch config, which its launch
// writes ([copilotCheckouts]) and its script hands the note helper.
func (p Paths) CopilotCheckoutLaunch() string { return p.WorkDir() + "/copilot-checkout-launch.json" }

// CopilotRepoInstructions is where a launch attempt's checkout sections are
// written, which the script writes after the home's own into
// [Paths.CopilotInstructions].
func (p Paths) CopilotRepoInstructions() string { return p.WorkDir() + "/copilot-repo-instructions.md" }

// CopilotRepoSkills lists, a name a line, the checkouts' skills a run copied
// into [Paths.CopilotSkills], so the run's restore and the next run remove
// them and none of the home's.
func (p Paths) CopilotRepoSkills() string { return p.WorkDir() + "/copilot-repo-skills" }

// CopilotTrustAdded records the folder a run's start added to a config.json not
// known to lie in the box's home, for the script's end, or the clear after a run
// that was killed, to take out ([copilotUntrust]).
func (p Paths) CopilotTrustAdded() string { return p.WorkDir() + "/copilot-trust-added.json" }

// CopilotRunInstructions is the run's standing instructions, which its script
// writes first into [Paths.CopilotInstructions], the home's own after them.
func (p Paths) CopilotRunInstructions() string { return p.WorkDir() + "/copilot-run-instructions.md" }

// CopilotAttempt is the file a run's script writes each launch attempt's
// number to before it starts Copilot, which the extension keys its state by
// ([copilotExtensionSettings]).
func (p Paths) CopilotAttempt() string { return p.WorkDir() + "/copilot-attempt" }

// CopilotStoreCheck is the run's copy of copilot_storecheck.mjs, which its
// script runs after a refused launch attempt ([copilotAttempts]).
func (p Paths) CopilotStoreCheck() string { return p.WorkDir() + "/copilot-storecheck.mjs" }

// CopilotExtensionOff is why the run's extension does no checkout work, a
// line its script adds to the run's skip log ([copilotExtensionOff]); absent
// where it does.
func (p Paths) CopilotExtensionOff() string { return p.WorkDir() + "/copilot-extension-off" }

// CopilotMemoryOff is the file a launch writes where the person's settings
// turn Copilot Memory off ([copilotMemoryOff]): the script then starts the
// run without --enable-memory. Its text names the file and the key.
func (p Paths) CopilotMemoryOff() string { return p.WorkDir() + "/copilot-memory-off" }

// CopilotMirror is the directory of the git configuration a launch attempt
// hands Copilot alone, under a name drawn for it ([copilotMap]).
func (p Paths) CopilotMirror() string { return p.WorkDir() + "/copilot-mirror" }

// CopilotMapSeen is the mark the run's extension writes where it holds the
// variable naming that configuration, which Copilot was to keep to itself
// ([copilotMapSeen]).
func (p Paths) CopilotMapSeen() string { return p.WorkDir() + "/copilot-map-seen" }

// CopilotSettingsAside is the file a launch writes where it holds the home's
// settings.json aside, Copilot applying none of it ([copilotSettingsAside]):
// the script says its text on the run's error stream.
func (p Paths) CopilotSettingsAside() string { return p.WorkDir() + "/copilot-settings-aside" }

// CopilotArmed is the mark the run's extension writes as its session starts,
// removed before every attempt: its absence says the extension never ran
// ([copilotAttempts]).
func (p Paths) CopilotArmed() string { return p.WorkDir() + "/copilot-armed" }

// CopilotUnheld is the mark the run's extension leaves where Copilot holds
// nothing of the session the run continues ([copilotUnheldEvent]).
func (p Paths) CopilotUnheld() string { return p.WorkDir() + "/copilot-unheld" }

// CopilotEnding is the mark the run's script writes as the engine ends the
// run, before it signals Copilot ([copilotEndHarness]): the extension stays
// past Copilot's SIGTERM to refuse the main agent's every prompt.
func (p Paths) CopilotEnding() string { return p.WorkDir() + "/copilot-ending" }
