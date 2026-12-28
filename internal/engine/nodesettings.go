package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A NODE'S OWN SETTINGS FILE SAYS, and whether the engine may change it. Only a process on the node's
// machine can read it, so whichever node is asked passes the question on as it does an order (fleetnodes.go): to
// the node's engine, or where that is down, to what stands in for it.

// SettingsFile is the file a node's process goes by.
type SettingsFile struct {
	File *settingsfile.File
	// Flags is what the node's command line gives in place of the file, and Over puts that over what was read
	// of it.
	Flags config.FlagSettings
	Over  func(*config.Bootstrap) error
	// CheckStart says whether the node would start by the settings file at the path given, "" for its own, as the
	// program its next start is from finds without starting it: nil where it would, an [*engineparent.WouldFail] where it
	// wouldn't, and any other error where that couldn't be asked. A restart is judged by it too. Nil is a node nothing
	// starts again, and holds nothing up.
	CheckStart func(ctx context.Context, file string) error
	// Keep has the process settle the change that it tries, which stays from then on. An engine's alone.
	Keep func() error
}

// NodeSettings is a node's settings, as its own process says them.
type NodeSettings struct {
	Node string `json:"node"`
	// Tag tells all that is said here from whatever the node says once any of it is another, and is what a change
	// made from it names ([SettingsChange.Base]). It is made of what a reader is shown, and so tells nothing more:
	// that a credential in the file is another one now, under the same mask, it doesn't say.
	Tag string `json:"tag"`
	// File is where they are, on the node's machine.
	File string `json:"file"`
	// Settings is what the file gives now, in its own shape: a ${VAR} by its name, a credential masked. nil
	// where it can't be read.
	Settings map[string]any `json:"settings"`
	// Effective is every setting the node runs with, by path, and what gives it. For a node whose engine is
	// down it is what the next one would run with, and empty where that couldn't start.
	Effective []config.SettingInForce `json:"effective"`
	// Change is the last one that was made in the file through the engine, and what became of it, nil for none.
	Change *settingsfile.Change `json:"change,omitempty"`
	// Refusal is why the engine changes nothing in the file, nil where it does.
	Refusal *SettingsRefusal `json:"refusal,omitempty"`
}

// SettingsRefusalCode is what keeps a node's settings file from being changed through the engine.
type SettingsRefusalCode string

const (
	// SettingsManaged is a file that a tool writes (`node.managed_by`).
	SettingsManaged SettingsRefusalCode = "managed"
	// SettingsUnreadable is a file that can't be read as it is now.
	SettingsUnreadable SettingsRefusalCode = "unreadable"
	// SettingsUnwritable is a file that the node's process can't put another in the place of.
	SettingsUnwritable SettingsRefusalCode = "unwritable"
	// SettingsShared is a file that other nodes of the machine go by too.
	SettingsShared SettingsRefusalCode = "shared"
	// SettingsChanging is a file whose last change an engine of the node is trying: it hasn't got to work with it
	// yet, and hasn't failed to, or nobody has had it keep that yet.
	SettingsChanging SettingsRefusalCode = "changing"
	// SettingsEdited is a file that was edited since the node started: nothing says that the node runs with
	// what it holds, which is what a change is taken back to.
	SettingsEdited SettingsRefusalCode = "edited"
	// SettingsUndecided is a file of which that couldn't be told.
	SettingsUndecided SettingsRefusalCode = "undecided"
	// SettingsByHand is a file written so that only a person can make this one change in it. Another change of the
	// same file may well be made, so reading the settings never answers it.
	SettingsByHand SettingsRefusalCode = "by_hand"
)

// SettingsRefusal is why the engine changes nothing in a node's settings file.
type SettingsRefusal struct {
	Code SettingsRefusalCode `json:"code"`
	// Tool is what writes the file, and Nodes who else goes by it.
	Tool  string   `json:"tool,omitempty"`
	Nodes []string `json:"nodes,omitempty"`
	// Detail is what the machine said of it.
	Detail string `json:"detail,omitempty"`
	// AtWork is that the node is at work with its last change, which waits to be kept ([settingsfile.Change.KeepBy]).
	AtWork bool `json:"at_work"`
}

func (r *SettingsRefusal) Error() string {
	return "engine: the settings file isn't changed: " + r.Why()
}

// Why is what keeps it from being changed, in a sentence's words.
func (r *SettingsRefusal) Why() string {
	switch r.Code {
	case SettingsManaged:
		return r.Tool + " writes the file, and would write over a change made here"
	case SettingsUnreadable:
		return "the file can't be read as it is now: " + r.Detail
	case SettingsUnwritable:
		return r.Detail
	case SettingsShared:
		return words.AndMore(r.Nodes, namesSaid) + oneOr(r.Nodes, " reads", " read") +
			" the same file, and would go by what is changed here as well"
	case SettingsChanging:
		if r.AtWork {
			return "the node is at work with its last change, and goes back to what it had unless somebody has it keep that"
		}
		return "the file was changed, and the node hasn't got to work with that yet"
	case SettingsEdited:
		return "the file was edited since the node started, so what it says now was never tried"
	case SettingsUndecided:
		return "whether the file can be changed couldn't be told: " + r.Detail
	case SettingsByHand:
		return "the way the file is written, only a person can make this change in it: " + r.Detail
	}
	return "the node, which runs another release, gives a reason that this one has no words for: " + string(r.Code)
}

// errNoSettingsFile is an engine that was given no file, as a test's is.
var errNoSettingsFile = errors.New("engine: this node was started with no settings file")

// settingsRead is a node's settings file as its process reads it now.
type settingsRead struct {
	says NodeSettings
	// lies is the file as it is now, and holds what that says, nil where it can't be read.
	lies  *settingsfile.File
	holds *config.NodeFile
}

// settingsReader is whose process reads a settings file: node's engine, which runs with what the file held as it started,
// or where that is down what stands in for it.
type settingsReader struct {
	node string
	runs bool
	// fleet is what somebody set for the whole fleet, as far as that process knows.
	fleet config.FleetSettings
}

// read is the file as by, whose process goes by it, reads it now.
func (s *SettingsFile) read(by settingsReader) (settingsRead, error) {
	node, runs := by.node, by.runs
	if s == nil {
		return settingsRead{}, errNoSettingsFile
	}
	out := NodeSettings{Node: node, File: s.File.Path(), Effective: []config.SettingInForce{}}
	file, unread := s.File.Now()
	var now *config.NodeFile
	if unread == nil {
		now, unread = config.ParseNodeFile(file.Text())
	}
	if unread == nil {
		out.Settings = now.Shown()
	}
	goes := s.File
	if !runs {
		goes = file
	}
	if goes != nil {
		held, err := config.InForce(goes.Text(), nil, s.Flags, s.Over)
		if err != nil && runs {
			return settingsRead{}, fmt.Errorf("engine: say what %s runs with: %w", node, err)
		}
		if len(held) > 0 {
			out.Effective = by.fleet.InForce(held)
		}
	}
	change, unknown := s.File.Change(node)
	out.Change = change
	if out.Refusal = s.refuses(node, now, unread); out.Refusal == nil {
		out.Refusal = passes(change, unknown, runs && !file.Same(s.File))
	}
	tag, err := out.tagged()
	if err != nil {
		return settingsRead{}, fmt.Errorf("engine: say what %s runs with: %w", node, err)
	}
	return settingsRead{says: tag, lies: file, holds: now}, nil
}

// tagged is s, which has no tag yet, with its own.
func (s NodeSettings) tagged() (NodeSettings, error) {
	whole, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	sum := sha256.Sum256(whole)
	s.Tag = hex.EncodeToString(sum[:])
	return s, nil
}

// says is what by says of the file it goes by.
func (s *SettingsFile) says(by settingsReader) (NodeSettings, error) {
	is, err := s.read(by)
	return is.says, err
}

// passes is what keeps the file from being changed until the node is at work, or has started with it: its last change,
// which is being tried or can't be told, and that it is another than the node's engine was started with. That may be
// THAT CHANGE'S OWN DOING, while no engine was started with it: then it can be changed again.
func passes(last *settingsfile.Change, unknown error, another bool) *SettingsRefusal {
	switch {
	case unknown != nil:
		return untold(unknown)
	case last != nil && last.State == settingsfile.ChangeTrying:
		return &SettingsRefusal{Code: SettingsChanging, AtWork: !last.KeepBy.IsZero()}
	case another && (last == nil || last.State != settingsfile.ChangeUntried):
		return &SettingsRefusal{Code: SettingsEdited}
	}
	return nil
}

// untold is a file of which err keeps from telling whether it can be changed.
func untold(err error) *SettingsRefusal {
	return &SettingsRefusal{Code: SettingsUndecided, Detail: textcut.Within(err.Error(), nodeDetailMax)}
}

// refuses is what only somebody on the machine can put right of what keeps the file from being changed, which reads as
// now, or not at all for unread. IT COMES BEFORE what a restart does, or the node by itself.
func (s *SettingsFile) refuses(node string, now *config.NodeFile, unread error) *SettingsRefusal {
	if unread != nil {
		return &SettingsRefusal{Code: SettingsUnreadable, Detail: textcut.Within(unread.Error(), nodeDetailMax)}
	}
	if tool := now.ManagedBy(nil); tool != "" {
		return &SettingsRefusal{Code: SettingsManaged, Tool: tool}
	}
	err := s.File.Replaceable()
	if fixed, ok := errors.AsType[*settingsfile.Fixed](err); ok {
		return &SettingsRefusal{Code: SettingsUnwritable, Detail: fixed.Why}
	}
	if err != nil {
		return untold(err)
	}
	others, err := s.File.Others(node)
	switch {
	case err != nil:
		return untold(err)
	case len(others) > 0:
		return &SettingsRefusal{Code: SettingsShared, Nodes: others}
	}
	return nil
}

// settingsReader is this node's engine.
func (e *Engine) settingsReader() settingsReader {
	return settingsReader{node: e.id, runs: true, fleet: e.fleetSettingsRaised.set()}
}

// ownSettings is what this node says of its settings file.
func (e *Engine) ownSettings(context.Context) (NodeSettings, error) {
	return e.settingsFile.says(e.settingsReader())
}

// settingsReader is what stands in for the node's engine, which knows what somebody set for the whole fleet only where it
// reaches that.
func (n *DownNode) settingsReader(ctx context.Context) settingsReader {
	out := settingsReader{node: n.id}
	n.mu.Lock()
	fleet := n.fleet
	n.mu.Unlock()
	if fleet == nil || fleet.settings == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, placeWait)
	defer cancel()
	set, err := fleet.settings(ctx)
	if err == nil {
		out.fleet, err = config.ReadFleetSettings(set.Settings)
	}
	if err != nil {
		log.WarnContext(ctx, "down_node_fleet_settings_unread", "node", n.id, "error", err)
	}
	return out
}

// Settings is what the node says of its settings file while its engine is down.
func (n *DownNode) Settings(ctx context.Context) (NodeSettings, error) {
	return n.settings.says(n.settingsReader(ctx))
}

// nodeSaysSettings asks a node what its settings file says. It is no order ([NodeOps]): the node does nothing.
const nodeSaysSettings NodeOp = "settings"

// Settings is what node says of its own settings file.
func (f *FleetNodes) Settings(ctx context.Context, node string) (NodeSettings, error) {
	return saidBy(ctx, f, node, nodeRequest{Op: nodeSaysSettings}, func(r nodeReply) *NodeSettings { return r.Settings },
		f.e.ownSettings)
}
