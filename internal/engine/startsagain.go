package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/version"
)

// WHETHER THIS NODE WOULD START AGAIN, which a restart is judged by when it is asked for
// and again right before the node goes, beside whether the fleet can spare it (nodeorder.go;
// ADR-3395). A node whose file was half edited, or whose next release reads it another way,
// is told so while it still runs.
//
// WHAT ONLY A START CAN TELL, IT DOESN'T: its store, its log file and its ports are this
// process's until it has gone ([Options.CheckStart]).

// startsAgainWait is how long the check of the next start may take: a process that reads the
// node's files, for some 30 ms and with 11 MiB of its own on a small server, and where Vault
// keeps the keyring, a sign-in there and a request for each key.
const startsAgainWait = 10 * time.Second

// WouldNotStart is a restart refused because the node wouldn't come back from it.
type WouldNotStart struct {
	Node string `json:"node"`
	// Reason is what its next start would fail at, as the release that would make it says.
	Reason string `json:"reason"`
	// Installed is that release, where it is another than the one that runs.
	Installed string `json:"installed,omitempty"`
}

func (w *WouldNotStart) Error() string { return "engine: " + w.Why() }

// Why is why it wouldn't, in a sentence's words.
func (w *WouldNotStart) Why() string {
	with := ""
	if w.Installed != "" {
		with = " with " + w.Installed + ", the release installed now"
	}
	return w.Node + " wouldn't start again" + with + ": " + w.Reason
}

// startsAgain is nil where this node's next start would be one, as far as that can be told
// beside it, and a [*WouldNotStart] where it wouldn't; any other error is one that couldn't
// be asked.
func (e *Engine) startsAgain(ctx context.Context) error {
	if e.checkStart == nil {
		return nil
	}
	before, err := e.settingsFile.goesBackTo(e.id)
	switch {
	case err != nil:
		return fmt.Errorf("engine: what the next start of %s goes by: %w", e.id, err)
	case before != nil:
		return e.startsWith(ctx, before)
	}
	return e.startsBy(ctx, "")
}

// goesBackTo is what the file held before the change that this engine tries, which its next start puts back, and nil where
// the file stays as it is.
func (s *SettingsFile) goesBackTo(node string) ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	last, err := s.File.Change(node)
	if err != nil || last == nil || last.State != settingsfile.ChangeTrying {
		return nil, err
	}
	before, err := s.File.Proven(node)
	if err != nil {
		return nil, err
	}
	return before.Text(), nil
}

// startsWith is [Engine.startsAgain] once the node's settings file holds text.
func (e *Engine) startsWith(ctx context.Context, text []byte) error {
	if e.checkStart == nil {
		return nil
	}
	return e.settingsFile.File.Staged(e.id, text, func(path string) error { return e.startsBy(ctx, path) })
}

// startsBy is [Engine.startsAgain] by the settings file at staged, "" for the node's own. What the check says of a staged
// one, it says of the node's.
func (e *Engine) startsBy(ctx context.Context, staged string) error {
	if e.checkStart == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, startsAgainWait)
	defer cancel()
	err := e.checkStart(ctx, staged)
	if fails, ok := errors.AsType[*engineparent.WouldFail](err); ok {
		reason := fails.Reason
		if staged != "" {
			reason = strings.ReplaceAll(reason, staged, e.settingsFile.File.Path())
		}
		would := &WouldNotStart{Node: e.id, Reason: textcut.Within(reason, nodeDetailMax)}
		if fails.Version != version.String() {
			would.Installed = fails.Version
		}
		return would
	}
	if err != nil {
		return fmt.Errorf("engine: ask whether %s would start again: %w", e.id, err)
	}
	return nil
}
