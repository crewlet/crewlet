// Package nodestart is what one start of a node leaves for the next, in files beside the
// node's store and named after it, and which process keeps the node meanwhile. A store in
// memory has nothing beside it: such a node leaves nothing and never ran before.
//
// THE MODE THE NEXT START WAS ASKED TO RUN IN, for that start alone
// (statelog.MaintenanceMode). Whoever asked for a restart in maintenance wants the node
// back as its command line says at the start after. So the mode is not in what starts the
// node but in a file, which works the same below Crewlet's own parent process, under
// systemd and on Kubernetes, and none of them has to know of it. IT WINS OVER THE COMMAND
// LINE, `normal` over `-mode maintenance` included, and is forgotten once an engine has
// started in it. One that fails first leaves it for the next try: a node sent into
// maintenance doesn't come up at work because its first start failed.
//
// THAT AN ENGINE OF THE NODE HAS EVER STARTED. A node that has run is one the company
// counts on, so it goes on trying where its engine can't start (internal/engineparent). One
// that never has is being set up by somebody, who is to see the failure and not a wait.
//
// WHICH ENGINE IT IS among those that share a machine, an id drawn at the node's first
// start ([Files.EngineID]). Its name isn't one: every node is node-0 until it is given another,
// which has to cost nothing. And NOT IN THE STORE: a node that holds no data deletes that at
// each start, and one brought back from another's backup would be the other.
//
// WHO KEEPS THE NODE: its engine or, while that can't start, its caretaker, one process at
// a time. The store's own lock doesn't say so: a command that works offline takes that one
// too, for the moment it needs it, and has to be able to beside a caretaker.
package nodestart

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// What each file's name adds to the store's.
const (
	modeSuffix    = ".next-start-mode"
	startedSuffix = ".started"
	engineSuffix  = ".engine-id"
	keeperSuffix  = ".keeper"
)

// Files is where one node keeps them.
type Files struct{ store string }

// Beside is the files of the node whose store is at store.
func Beside(store string) Files { return Files{store: store} }

// nowhere reports whether the node's store is in memory.
func (f Files) nowhere() bool { return f.store == "" || strings.HasPrefix(f.store, ":memory:") }

// AskMode has the next start run in mode, and as its command line says for an empty one.
func (f Files) AskMode(mode statelog.MaintenanceMode) error {
	switch {
	case mode != "" && f.nowhere():
		return errors.New("nodestart: this node's store is in memory, so nothing is kept for its next start")
	case mode != "":
		if err := hostbox.ReplaceFile(f.store+modeSuffix, strings.NewReader(string(mode)+"\n")); err != nil {
			return fmt.Errorf("nodestart: keep the next start's mode: %w", err)
		}
	case !f.nowhere():
		if err := os.Remove(f.store + modeSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("nodestart: forget the next start's mode: %w", err)
		}
	}
	return nil
}

// AskedMode is the mode this start was asked to run in, empty where nobody asked. An error
// is a file that can't be read or names no mode this build knows.
func (f Files) AskedMode() (statelog.MaintenanceMode, error) {
	if f.nowhere() {
		return "", nil
	}
	raw, err := os.ReadFile(f.store + modeSuffix)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("nodestart: read the mode this start was asked for: %w", err)
	}
	mode := statelog.MaintenanceMode(strings.TrimSpace(string(raw)))
	if !mode.Valid() {
		return "", fmt.Errorf("nodestart: %s names %q, which is no mode this build knows", f.store+modeSuffix, mode)
	}
	return mode, nil
}

// Started records that an engine of this node has started.
func (f Files) Started() error {
	ran, err := f.HasRun()
	if err != nil || ran || f.nowhere() {
		return err
	}
	if err := hostbox.ReplaceFile(f.store+startedSuffix, strings.NewReader("")); err != nil {
		return fmt.Errorf("nodestart: record that this node has started: %w", err)
	}
	return nil
}

// HasRun reports whether an engine of this node has ever started.
func (f Files) HasRun() (bool, error) {
	if f.nowhere() {
		return false, nil
	}
	_, err := os.Stat(f.store + startedSuffix)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("nodestart: read whether this node has started before: %w", err)
	}
	return true, nil
}

// EngineID is the id this node's engines go by on their machine, and whether this call
// drew it: the first one does, and it is the same from then on. WRITTEN WHOLE AND SYNCED,
// name and all, before it is answered, since what is made under an id that is lost is
// nobody's. An error names the file and what to do. A file that names no id is one, never
// a reason to draw another, which would make strangers of what the node left on the
// machine. A store in memory gets another at each call, for its caller to keep.
func (f Files) EngineID() (id uuid.UUID, drawn bool, err error) {
	if f.nowhere() {
		return uuid.New(), true, nil
	}
	path := f.store + engineSuffix
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		id, drawn = uuid.New(), true
		if err = hostbox.ReplaceFile(path, strings.NewReader(id.String()+"\n")); err != nil {
			return uuid.Nil, false, fmt.Errorf("nodestart: keep this engine's id: %w: let the engine write %s", err, path)
		}
	case err != nil:
		return uuid.Nil, false, fmt.Errorf("nodestart: read this engine's id: %w: let the engine read %s", err, path)
	default:
		if id, err = uuid.Parse(strings.TrimSpace(string(raw))); err != nil || id == uuid.Nil {
			return uuid.Nil, false, fmt.Errorf("nodestart: %s names no engine id: put the one it held back, or delete "+
				"the file for a new one, and then the boxes this node left are yours to delete", path)
		}
	}
	// AT EVERY ASK: a start killed between the rename and this left the name unsynced.
	if err := hostbox.SyncDir(filepath.Dir(path)); err != nil {
		return uuid.Nil, drawn, fmt.Errorf("nodestart: keep %s: %w", path, err)
	}
	return id, drawn, nil
}

// ErrKept reports that another process keeps the node.
var ErrKept = errors.New("this node runs already")

// Keep takes the node for this process, until the release it answers or the process's end,
// however it ends. [ErrKept] names who has it.
func (f Files) Keep() (func(), error) {
	if f.nowhere() {
		return func() {}, nil
	}
	lock, err := flock.Try(f.store + keeperSuffix)
	if held, ok := errors.AsType[*flock.HeldError](err); ok {
		return nil, fmt.Errorf("%w: %s keeps it. Stop that one first, or give this node a store of its own (store.path)",
			ErrKept, held.Holder)
	}
	if err != nil {
		return nil, fmt.Errorf("nodestart: take this node: %w", err)
	}
	return lock.Release, nil
}
