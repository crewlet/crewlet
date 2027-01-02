package executor

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// CopilotSteerInstruction is the standing instruction about notes a Copilot run
// is given; where a note lands is copilot_steer.js's, measured on 1.0.129.
const CopilotSteerInstruction = steerInstructionHead +
	"Copilot adds each as a message from the user, after a tool's result or once you finish. " +
	steerInstructionTail

// copilotNotesExtension is the extension that hands a Copilot run its notes,
// holds it to its turn cap and guards the bridge's names (copilot_steer.js). Embedded, so it matches this
// build's bridge and decoder.
//
//go:embed copilot_steer.js
var copilotNotesExtension string

// copilotHoldScript is what the extension imports from beside itself to hold a run
// open while the engine is asked how it ends (copilot_hold.mjs).
//
//go:embed copilot_hold.mjs
var copilotHoldScript []byte

// copilotServersScript is what the extension imports, under copilotServersFile, to
// hold the servers of the checkout a run starts in to the config its seat trusts.
//
//go:embed copilot_servers.mjs
var copilotServersScript []byte

const copilotServersFile = "copilot_servers.mjs"

// copilotHooksScript is what the extension imports, under copilotHooksFile, to end
// another extension that never answers a hook.
//
//go:embed copilot_hooks.mjs
var copilotHooksScript []byte

const copilotHooksFile = "copilot_hooks.mjs"

// copilotHookWait is how long an event's hooks may go unanswered before the run's
// extension ends another for it: TEN MINUTES, what Claude Code and Codex give a hook
// that names no limit, since a Copilot extension's can name none. copilotHookSettle
// is what the hooks after an ended extension's have to answer before the next is
// ended: the 30 seconds Copilot gives a hooks file's command.
const (
	copilotHookWait   = 10 * time.Minute
	copilotHookSettle = 30 * time.Second
)

// copilotShellsEvent is the type of the line a run's script adds to its stream for the
// shells that ended with it ([Paths.CopilotStopped]), every one: another it left had
// ended by then, whoever was told.
const copilotShellsEvent = "crewlet.copilot_shells"

// copilotHold is a run's [holdSettings] with what holding a Copilot run needs
// besides: the file naming the process that holds it ([Paths.CopilotAsking]), the
// mark of its end ([Paths.HoldEnded]), and the file of the shells that ended with it,
// with its line's type.
type copilotHold struct {
	holdSettings
	Asking      string `json:"asking"`
	Ended       string `json:"ended"`
	Stopped     string `json:"stopped"`
	StoppedType string `json:"stoppedType"`
}

// copilotHoldOf is route's [copilotHold], nil for no route.
func copilotHoldOf(route string, paths Paths) *copilotHold {
	settings := holdSettingsOf(route, paths.CopilotNoteHelper(), paths)
	if settings == nil {
		return nil
	}
	return &copilotHold{holdSettings: *settings, Asking: paths.CopilotAsking(), Ended: paths.HoldEnded(),
		Stopped: paths.CopilotStopped(), StoppedType: copilotShellsEvent}
}

// asksHold implements [holdAsker]: the extension asks, where the run has a hold
// route (copilot_hold.mjs, through hold_client.mjs).
func (Copilot) asksHold() {}

// copilotWiredToHold is whether the run asks the engine how it ends, under either
// of its job's bridge tokens ([sandbox.RunRequest.FreshWiring]).
func copilotWiredToHold(req sandbox.RunRequest) bool {
	return req.Hold != "" || req.FreshWiring != nil && req.FreshWiring.Hold != ""
}

// copilotExtensionConfig is the placeholder copilot_steer.js holds once, which
// [copilotExtension] replaces with the run's own settings. A JavaScript comment
// before `null`, so the embedded file is valid as it stands and does nothing.
const copilotExtensionConfig = "/*crewlet:config*/ null"

// copilotTurnPrefix opens the clientTurnId every note is sent under
// (copilot_steer.js's turnPrefix), so the confirm reader takes no other
// message for a note ([copilotNotesHeld]).
const copilotTurnPrefix = "crewlet-note:"

// copilotHoldPrefix opens that of the engine's own notes to a held run
// (copilot_hold.mjs's notePrefix).
const copilotHoldPrefix = "crewlet-hold:"

// copilotCapMessage opens the line copilot_steer.js logs as the turn cap stops
// its run (its capMessage), which labels a run's abort as the cap's
// ([copilotEvents]).
const copilotCapMessage = "crewlet: this run reached its turn cap of "

// copilotSpentMessage is the reason copilot_steer.js refuses a tool call of
// the main agent's past its stop with (its spentMessage): a seat tool so
// refused in a run that reads as capped is the cap's doing, never a hook's
// ([copilotEvents]).
const copilotSpentMessage = "crewlet: this run has made every model request its turn cap allows"

// copilotShortMessage and copilotEndingMessage are the other reasons it refuses the
// main agent a prompt with (its shortMessage and endingMessage): too few turns are
// left to tell it of work that ended, or the engine ended the run.
const (
	copilotShortMessage  = "crewlet: this run's turn cap leaves no turn to tell its agent of work that ended"
	copilotEndingMessage = "crewlet: this run was ended"
)

// copilotUnkeptMessage is the line copilot_steer.js logs as it stops a capped
// run whose turn count it cannot keep or read back, which the run's failure
// says ([copilotEvents]).
const copilotUnkeptMessage = "crewlet: this run's turn count could not be kept, so the run was stopped"

// copilotNotesUnkeptMessage is the line copilot_steer.js logs, once, where a
// note's id cannot be kept, so no note is sent: the notes wait unconfirmed and
// are served again after the run, and the stream says why none arrived.
const copilotNotesUnkeptMessage = "crewlet: this run's notes could not be kept, so none is sent until they can be"

// copilotWaitedMessage opens the line copilot_hooks.mjs logs once it ended another
// extension for a hook that was never answered (its waitedMessage), which the run's
// transcript says ([copilotEvents]).
const copilotWaitedMessage = "crewlet: Copilot was still waiting for a hook"

// copilotKeptMessage opens the line copilot_steer.js logs where a hook of the box's refused
// its main agent a prompt (its keptMessage), which names the prompt and what the hook said,
// and copilotNoteKept is what it then says of a person's note ([copilotEvents.promptKept]).
const (
	copilotKeptMessage = "crewlet: a hook kept "
	copilotNoteKept    = "a person's note from the model: "
)

// copilotArmedMessage is the line copilot_steer.js logs once it runs in the
// session (its armedMessage): a run with a turn cap whose stream lacks it ran
// with the cap unenforced ([copilotEvents]).
const copilotArmedMessage = "crewlet: the run's extension is running"

// copilotCapMark is the type of the line a capped run's script prints before
// its harness starts, naming the cap ([copilotCapLine]), by which the decoder
// knows the run had one to enforce.
const copilotCapMark = "crewlet.cap"

// copilotCapLine is that line for a cap of turns.
func copilotCapLine(turns int) string {
	return `{"type":"` + copilotCapMark + `","data":{"turns":` + strconv.Itoa(turns) + `}}`
}

// CopilotClientTurnID is the clientTurnId the extension sends the note admitted
// under inbox with: Copilot echoes it on the note's `user.message`, by which
// the runner reads, from Copilot's own record, whether the note reached the
// model ([copilotNotesHeld]).
func CopilotClientTurnID(inbox string) string { return copilotTurnPrefix + inbox }

// copilotExtensionName is what every box's extension is named by, its box's tag after
// it ([Paths.CopilotExtension]); and copilotExtensionVar the variable a run's script
// exports that name in, which Copilot hands every extension it starts, as it does on a
// reload (measured on 1.0.129): one not named there is another box's, or loaded by a
// person's own session, and does nothing (copilot_steer.js).
const (
	copilotExtensionName = "crewlet-notes"
	copilotExtensionVar  = "CREWLET_COPILOT_EXTENSION"
)

// copilotLeasedExtension is the run's extension among the home's, which a dead run's
// box may leave there and a later launch of any box removes. The clear removes its own
// by its name ([Copilot.artifactDirs]).
func copilotLeasedExtension(p Paths) leased {
	return leased{record: p.CopilotExtensionLeased(), dir: p.CopilotExtensions(),
		names: copilotExtensionName + "-" + strings.Repeat("[0-9a-f]", 12)}
}

// copilotExtensionSettings is what the extension is written with: the run's
// notes route, "" for a run wired to none, and its turn cap, 0 for none; the
// file it keeps its count, cursor and sent notes in across a restart
// ([Paths.CopilotNotesState]), and the launch that state belongs to, a key
// minted for each launch: a state another launch left counts nothing; the
// bridge's servers it guards the names of ([crewletServers]), none for none;
// the note helper and its nested config, which hand a checkout cloned during
// the run its skills ([Copilot.checkoutHome]), "" for a box without the helper;
// the file the script names each launch attempt in, which keys the state per
// attempt ([Paths.CopilotAttempt]); the attempt's kept launch sets and the
// session-state directory its new session stores them in ([copilotKeptSets]);
// and the mark it writes as its session starts ([Paths.CopilotArmed]).
type copilotExtensionSettings struct {
	URL      string   `json:"url"`
	Cap      int      `json:"cap"`
	State    string   `json:"state"`
	Run      string   `json:"run"`
	Bridges  []string `json:"bridges,omitempty"`
	Helper   string   `json:"helper"`
	Nested   string   `json:"nested"`
	Attempt  string   `json:"attempt"`
	Kept     string   `json:"kept"`
	Sessions string   `json:"sessions"`
	Armed    string   `json:"armed"`
	// Mapping is the git configuration Copilot alone may be handed
	// ([copilotMap]), nil for a run with no mirror.
	Mapping *copilotMapWatch `json:"mapping,omitempty"`
	// Ending is the mark the script writes as the engine ends the run
	// ([Paths.CopilotEnding]); GraceMs the most the extension stays past
	// Copilot's SIGTERM ([sandbox.JobStopGrace]).
	Ending  string `json:"ending"`
	GraceMs int64  `json:"graceMs"`
	// HookMs and SettleMs are [copilotHookWait] and [copilotHookSettle].
	HookMs   int64 `json:"hookMs"`
	SettleMs int64 `json:"settleMs"`
	// Record is where the script says whether the run continues a session
	// ([Paths.SessionRecord]), and Unheld the mark the extension leaves where
	// Copilot holds nothing of it ([Paths.CopilotUnheld]).
	Record string `json:"record,omitempty"`
	Unheld string `json:"unheld,omitempty"`
	// Hold is how the run asks the engine what becomes of the work its agent
	// leaves running, nil for one that does not.
	Hold *copilotHold `json:"hold,omitempty"`
	// Servers is how the extension holds the servers of the checkout the run
	// starts in to the config its seat trusts, nil for a run no trust was read for.
	Servers *copilotServersHeld `json:"servers,omitempty"`
	// Name is the extension's own, which it does its work under alone
	// ([copilotExtensionVar]).
	Name string `json:"name,omitempty"`
}

// copilotServersHeld is what copilot_servers.mjs holds the start checkout's MCP
// servers by: File, Copilot's config.json; Mark, the file a trusted start leaves
// naming the checkout and its entries there; and Launch, the launch config the
// note helper takes the digest again by (copilot-held).
type copilotServersHeld struct {
	File   string `json:"file"`
	Mark   string `json:"mark"`
	Launch string `json:"launch"`
}

// copilotMapWatch is how the extension tells that a release leaked the
// mapping: Var holds a file under Dir, where only [copilotMap] writes, and never
// the seat's own value. Seen is the mark it then writes, DeleteMs and LeaveMs
// [copilotMapDelete] and [copilotMapLeave].
type copilotMapWatch struct {
	Var      string `json:"var"`
	Dir      string `json:"dir"`
	Seen     string `json:"seen"`
	DeleteMs int64  `json:"deleteMs"`
	LeaveMs  int64  `json:"leaveMs"`
}

// copilotUnbridgedMessage opens the error copilot_steer.js logs as it stops a
// run where an agent connected a server of its own under a bridge's name (its
// unbridgedMessage), which fails the run in its words ([copilotEvents]).
const copilotUnbridgedMessage = "crewlet: " + copilotShadowed

// copilotShadowed is the sentence such a run fails with.
const copilotShadowed = "a repository's or home's MCP server may not take a name inside Crewlet's own " +
	"server's tool names, or its place"

// copilotBridgeGuardMark is the type of the line a run handed a bridge prints before
// its harness starts, by which the decoder fails the run whose extension, which
// guards the bridge's names, never ran.
const copilotBridgeGuardMark = "crewlet.guard"

// copilotExtension is the extension's file as a run's box is written it: the
// embedded source with settings in its placeholder's place. JSON is a
// JavaScript expression, so the settings need no quoting of their own; `<` and
// friends are escaped by the encoder all the same.
func copilotExtension(settings copilotExtensionSettings) (string, error) {
	// A WIRED EXTENSION KEEPS ITS STATE: without a file and a launch it would
	// send no note and stop a capped run at its first request.
	if (settings.URL != "" || settings.Cap > 0) && (settings.State == "" || settings.Run == "") {
		return "", fmt.Errorf("executor: the Copilot extension is wired to notes or a cap with no state file or "+
			"launch (state %q, launch %q)", settings.State, settings.Run)
	}
	// A STAY WITH NO BOUND would rest on Copilot's kill alone.
	if settings.GraceMs <= 0 {
		return "", fmt.Errorf("executor: the Copilot extension has no stop grace (%d ms)", settings.GraceMs)
	}
	// A HOOK WITH NO BOUND would hold the run for good, and one of nothing end
	// every other extension at its first event.
	if settings.HookMs <= 0 || settings.SettleMs <= 0 {
		return "", fmt.Errorf("executor: the Copilot extension has no bound on another's hook (%d ms, then %d ms each)",
			settings.HookMs, settings.SettleMs)
	}
	if n := strings.Count(copilotNotesExtension, copilotExtensionConfig); n != 1 {
		return "", fmt.Errorf("executor: the embedded Copilot extension holds its settings' placeholder %d times, not once", n)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("executor: rendering the Copilot extension's settings: %w", err)
	}
	return strings.Replace(copilotNotesExtension, copilotExtensionConfig, string(raw), 1), nil
}

// inboxID is the id a Copilot run's extension sends a note under for a job
// (its clientTurnId, [CopilotClientTurnID]): 32 hex digits of a hash of the job
// and the note. UNIQUE TO BOTH, since one session carries every relaunch's
// notes and the confirm reader keys on the id ([copilotNotesHeld]); STABLE, so
// a note served again is read by the same id.
func (Copilot) inboxID(launch, noteID string) string {
	sum := sha256.Sum256([]byte("crewlet.steer\x00" + launch + "\x00" + noteID))
	return hex.EncodeToString(sum[:])[:32]
}

// copilotPollCeiling is the most UTF-16 units one note the extension sends may
// carry: 4,505, the engine's item bound (internal/engine's maxLateItemUnits)
// the note contract holds every poll runner to. Copilot carries far more whole
// (measured on 1.0.129: notes of 4,505, 9,000, 20,000 and 100,000 units, two-unit
// characters among them, each reached the model's next request as one message
// identical to the one sent), so the shared bound holds and is the ceiling.
const copilotPollCeiling = 4505

// pollCeiling is [copilotPollCeiling].
func (Copilot) pollCeiling() int { return copilotPollCeiling }
