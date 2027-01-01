package executor

import "github.com/crewlet/crewlet/internal/sandbox"

// QwenDir is where Qwen Code keeps its settings and sessions: the box home's
// `.qwen`, which only QWEN_HOME moves, and the wrapper unsets it
// ([QwenCode.Output]).
func (p Paths) QwenDir() string { return p.Home + "/.qwen" }

// QwenMemoryDir is where the run has Qwen Code keep its managed memory, its
// user root `memories` and each project's `projects/<key>`: a directory of
// its own under the home, named by QWEN_CODE_MEMORY_BASE_DIR, so the scope
// the carry reads holds no chat, usage record or setting, which stay in
// [Paths.QwenDir] (measured on 0.28.4, s0-qwen18). A launch may name another
// ([memoryStore.Move]).
func (p Paths) QwenMemoryDir() string { return p.Home + "/" + qwenMemoryDir }

// QwenSettings is the run's settings file ([qwenSettings]), Qwen Code's
// system tier (QWEN_CODE_SYSTEM_SETTINGS_PATH, [QwenCode.Pins]): read after
// the home's and the working directory's own settings, which it overrides key
// by key while their MCP servers, hooks and skill directories stay beside the
// run's.
func (p Paths) QwenSettings() string { return p.WorkDir() + "/qwen-settings.json" }

// QwenTrusted is the list of the directories a run's Qwen Code trusts
// ([QwenCode.Pins]), which the run's helper writes before it starts it, but in a
// repository's checkout: all of the box (qwen_helper.mjs, trustStart).
func (p Paths) QwenTrusted() string { return p.WorkDir() + "/qwen-trusted-folders.json" }

// qwenExtensionsDir is where a run's helper has Qwen Code install the extensions the box
// lacks, each in a home of its own, before it puts them in their place
// ([qwenExtensionsBring]).
func (p Paths) qwenExtensionsDir() string { return p.WorkDir() + "/qwen-extensions" }

// qwenPointSettings is the system settings the box's Qwen Code is asked under where it
// compacts ([qwenPointKept]), before the run's own are written.
func (p Paths) qwenPointSettings() string { return p.WorkDir() + "/qwen-point-settings.json" }

// QwenSystemDefaults is Crewlet's defaults for a run ([qwenDefaults]), Qwen
// Code's system-defaults tier, below the home's and the working directory's
// settings, which outrank it key by key: the file 0.28.4 reads beside its
// system tier where QWEN_CODE_SYSTEM_DEFAULTS_PATH names none (measured). A
// box that names its own, the helper writes it here under the box's keys.
func (p Paths) QwenSystemDefaults() string { return p.WorkDir() + "/system-defaults.json" }

// QwenSkills is where a run's own skills are written, a directory each
// ([qwenSkillName]): a directory of the run's that the settings name in
// `skills.directories`, apart from the home's own skills directory, which
// Qwen Code would list at the same level whatever the run wrote.
func (p Paths) QwenSkills() string { return p.WorkDir() + "/qwen-skills" }

// QwenHelper is the helper the run's script starts as its harness and its
// skill hook runs ([qwenHelperScript]).
func (p Paths) QwenHelper() string { return p.WorkDir() + "/qwen-helper.mjs" }

// QwenHelperConfig is what the helper reads: the servers to wait for and the
// routes, so no token is on a command line or in any process's environment.
func (p Paths) QwenHelperConfig() string { return p.WorkDir() + "/qwen-helper.json" }

// QwenRunStart is where the box's last run began in its session: the session's
// id and the count of its chat file's lines as the run started
// ([qwenScript]), which the run's notes are confirmed past ([qwenNotesHeld]),
// then a `kept <inbox id>` line for each note a hook kept from the model, which
// the helper adds and which is never confirmed ([qwenRunFrom]).
func (p Paths) QwenRunStart() string { return p.WorkDir() + "/qwen-run-start" }

// QwenNoteHelper is where a Qwen Code run's launch writes the note helper its
// checkout gate and checkouts' hook run ([QwenCode.checkoutHome]).
func (p Paths) QwenNoteHelper() string { return p.WorkDir() + "/qwen-notehelper" }

// QwenCheckouts is the run's checkout state ([QwenCode.checkoutHome]): the
// checkouts handed, the lock, the skip log and the hook's config, remade by
// every run.
func (p Paths) QwenCheckouts() string { return p.WorkDir() + "/qwen-checkouts" }

// QwenCheckoutLaunch is the run's checkout-launch config, which its launch
// writes ([qwenCheckouts]) and its script hands the note helper.
func (p Paths) QwenCheckoutLaunch() string { return p.WorkDir() + "/qwen-checkout-launch.json" }

// QwenCheckoutSections is where checkout-launch writes the checkouts'
// instructions, which the gate moves to [Paths.QwenContextFile]'s.
func (p Paths) QwenCheckoutSections() string { return p.WorkDir() + "/qwen-checkout-sections.md" }

// QwenInstructions is the directory the run's settings have Qwen Code read a context
// file from beside the home's and the working directory's ([qwenSettings]). THE RUN'S
// OWN, HOLDING THAT ONE FILE and an empty .git, without which Qwen Code reads the
// context files of the directories above it too (measured on 0.31.1).
func (p Paths) QwenInstructions() string { return p.WorkDir() + "/qwen-instructions" }

// QwenCheckoutSkills lists, a name a line, the checkouts' skills a run copied
// into the home's ~/.qwen/skills, so the run's end removes them and none of
// the home's, or the next run's gate where the run was killed first.
func (p Paths) QwenCheckoutSkills() string { return p.WorkDir() + "/qwen-checkout-skills" }

// QwenPlaced is the box's [sandbox.PlacedRecord], naming the chats a run placed
// for its dream ([qwenSearched]), which its end and the next run's clear remove
// ([qwenUnplace]), and its host where a direct box goes first.
func (p Paths) QwenPlaced() string { return p.Home + "/" + sandbox.PlacedRecord }

// QwenDreamNext is where a run's script writes the record of what the seat's
// dreams were handed ([qwenDreamFile]) before it takes that file's place.
func (p Paths) QwenDreamNext() string { return p.WorkDir() + "/qwen-dream.next" }

// QwenContextFile holds the path in [Paths.QwenInstructions] that Qwen Code reads a
// context file at, as the run's helper settles context.fileName before the checkout gate
// ([qwenCheckoutsGate]): empty where the setting names none there.
func (p Paths) QwenContextFile() string { return p.WorkDir() + "/qwen-context-file" }
