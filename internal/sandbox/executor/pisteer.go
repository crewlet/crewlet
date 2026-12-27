package executor

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// PiSteerInstruction is the standing instruction about notes a Pi run is
// given; where a note lands is pi_extension.mjs's, measured on 1.6.0.
const PiSteerInstruction = steerInstructionHead +
	"Pi adds each as a message of its own, after a step's tool results or once you finish. " +
	steerInstructionTail

// piExtensionSource is the extension every Pi run loads (pi_extension.mjs).
// Embedded, so it matches this build's bridge and decoder.
//
//go:embed pi_extension.mjs
var piExtensionSource string

// piHold is what the extension imports from beside itself: what the agent left
// running, and asking the engine what becomes of it (pi_hold.mjs), which
// imports [holdClient] from there in turn.
//
//go:embed pi_hold.mjs
var piHold []byte

// piExtensionConfig is the placeholder pi_extension.mjs holds once, which
// [piExtension] replaces with the run's own settings: a JavaScript comment
// before `null`, so the embedded file is valid as it stands and does nothing.
const piExtensionConfig = "/*crewlet:config*/ null"

// The custom types pi_extension.mjs records on the run's session, each a
// `custom` entry pi prints on its stream ([piEvents]) and never sends to the
// model, and the types of what it hands over, each a `custom_message`: a
// person's note, whose details carry its inbox id ([piNotesHeld]), and the
// engine's own note on what the agent left running (pi_hold.mjs).
const (
	piNoteType    = "crewlet-note"
	piHoldType    = "crewlet-hold"
	piArmedType   = "crewlet-armed"
	piCapType     = "crewlet-cap"
	piBridgeType  = "crewlet-bridge"
	piContextType = "crewlet-context"
	piBranchType  = "crewlet-branch"
)

// piExtensionSettings is what the extension is written with: the servers it
// registers and those that must offer a tool ([piRequired]), the seat's
// standing instructions, the notes route ("" for none), the turn cap (0 for
// none), the run's skill files by absolute path with the name each is listed
// under, and the skill route ("" for none).
type piExtensionSettings struct {
	Servers  []piServer        `json:"servers"`
	Required []string          `json:"required"`
	System   string            `json:"system,omitempty"`
	Notes    string            `json:"notes,omitempty"`
	Cap      int               `json:"cap,omitempty"`
	Skills   map[string]string `json:"skills,omitempty"`
	SkillURL string            `json:"skillURL,omitempty"`
	// Listed is whether the run hands pi skills of its own (`--skill`), which
	// pi lists only while read or bash is among its tools ([piUnlisted]).
	Listed bool `json:"listed,omitempty"`
	// MCPFiles is the mcp.json files whose entry would win over a server the
	// extension registers under its name ([piMCPFiles]); a relative one is the
	// working directory's.
	MCPFiles []string `json:"mcpFiles,omitempty"`
	// SettingsFiles is the settings files pi merges, the later winning
	// ([piSettingsFiles]), which the extension names a codemode mode from.
	SettingsFiles []string `json:"settingsFiles,omitempty"`
	// Checkouts is how the extension hands a checkout cloned during the run
	// its instructions and skills, nil where the box has no note helper.
	Checkouts *piNestedHand `json:"checkouts,omitempty"`
	// Sections is the file of the checkouts there at launch ([Paths.PiCheckoutSections]),
	// which the extension adds to Pi's context files behind AgentDir's own.
	Sections string `json:"sections,omitempty"`
	AgentDir string `json:"agentDir,omitempty"`
	// Record is where the script says which session the run continues
	// ([Paths.SessionRecord]), which the extension holds pi to.
	Record string `json:"record,omitempty"`
	// Hold is the run's way to ask the engine how it ends (pi_hold.mjs), nil for
	// a run that asks nothing.
	Hold *holdSettings `json:"hold,omitempty"`
	// Left is where the extension writes what the agent left running.
	Left piLeft `json:"left"`
}

// piLeft is where the extension writes the commands that end with the run, one
// line ([shellsSeen]) of the type it names, naming the first Max.
type piLeft struct {
	File string `json:"file"`
	Type string `json:"type"`
	Max  int    `json:"max"`
}

// piServer is one MCP server the extension registers: its name and the
// configuration `pi.registerMcpServer` takes ([piMCP]).
type piServer struct {
	Name   string         `json:"name"`
	Config map[string]any `json:"config"`
}

// piExtension is the extension's file as a run's box is written it: the
// embedded source with settings in its placeholder's place. JSON is a
// JavaScript expression, so the settings need no quoting of their own; `<` and
// friends are escaped by the encoder all the same.
func piExtension(settings piExtensionSettings) (string, error) {
	if n := strings.Count(piExtensionSource, piExtensionConfig); n != 1 {
		return "", fmt.Errorf("executor: the embedded Pi extension holds its settings' placeholder %d times, not once", n)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("executor: rendering the Pi extension's settings: %w", err)
	}
	return strings.Replace(piExtensionSource, piExtensionConfig, string(raw), 1), nil
}

// inboxID is the id a Pi run's extension hands a note over under for a job
// (the details of the note's custom message): 32 hex digits of a hash of the
// job and the note. UNIQUE TO BOTH, since one session carries every relaunch's
// notes and the confirm reader keys on the id ([piNotesHeld]); STABLE, so a
// note served again is read by the same id.
func (Pi) inboxID(launch, noteID string) string {
	sum := sha256.Sum256([]byte("crewlet.steer\x00" + launch + "\x00" + noteID))
	return hex.EncodeToString(sum[:])[:32]
}

// piPollCeiling is the most UTF-16 units one note the extension hands over may
// carry: 4,505, the engine's item bound (internal/engine's maxLateItemUnits) the
// note contract holds every poll runner to. Pi bounds no custom message (93,000
// units reached the model's request whole, measured on 1.6.0), so the shared
// bound holds and is the ceiling.
const piPollCeiling = 4505

// pollCeiling is [piPollCeiling].
func (Pi) pollCeiling() int { return piPollCeiling }
