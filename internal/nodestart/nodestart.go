// Package nodestart is what one start of a node leaves for the next, in files beside the
// node's store and named after it, and which process keeps the node meanwhile. A store in
// memory has nothing beside it: such a node leaves nothing and never ran before.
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
// BOTH GO WITH THE NODE where it is to have another store ([Files.Take]): it is the same one, and its boxes are its own.
//
// WHO KEEPS THE NODE: its engine or, while that can't start, its caretaker, one process at
// a time. The store's own lock doesn't say so: a command that works offline takes that one
// too, for the moment it needs it, and has to be able to beside a caretaker.
//
// AND WHICH PROCESS LAST HELD LEASES FOR IT, which one that crashed left standing and the next
// one gives back (internal/engine's lastholder.go). NEVER WHILE THAT ONE MAY RUN YET, or an agent
// would be at work twice. It is gone for certain where this process has the very lock that it
// had to its end: the same file, since a copy of a node that runs has another, on the same boot
// of the machine, since a clone of the whole machine is on another ([Kept.LastHolder]).
package nodestart

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// What each file's name adds to the store's.
const (
	startedSuffix = ".started"
	engineSuffix  = ".engine-id"
	keeperSuffix  = ".keeper"
	holderSuffix  = ".holder"
)

// Files is where one node keeps them.
type Files struct{ store string }

// Beside is the files of the node whose store is at store.
func Beside(store string) Files { return Files{store: store} }

// nowhere reports whether the node's store is in memory.
func (f Files) nowhere() bool { return f.store == "" || strings.HasPrefix(f.store, ":memory:") }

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

// Take has the node go on beside f with what it left beside from, which stays there: that it has run, and its engine's id, whatever
// was drawn beside f already. Nothing of it is the store's.
func (f Files) Take(from Files) error {
	if f.nowhere() || from.nowhere() || f == from {
		return nil
	}
	id, _, err := from.EngineID()
	if err != nil {
		return err
	}
	if err = hostbox.ReplaceFile(f.store+engineSuffix, strings.NewReader(id.String()+"\n")); err != nil {
		return fmt.Errorf("nodestart: keep this engine's id beside its next store: %w", err)
	}
	ran, err := from.HasRun()
	if err != nil || !ran {
		return err
	}
	return f.Started()
}

// Remove removes what a node left here, once it has gone on beside another store ([Files.Take]).
func (f Files) Remove() error {
	if f.nowhere() {
		return nil
	}
	var errs []error
	for _, suffix := range []string{startedSuffix, engineSuffix, keeperSuffix, holderSuffix} {
		if err := os.Remove(f.store + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("nodestart: remove what the node left beside its last store: %w", err))
		}
	}
	return errors.Join(errs...)
}

// ErrKept reports that another process keeps the node.
var ErrKept = errors.New("this node runs already")

// Kept is a node that this process has taken, until it lets it go or ends, however it ends.
type Kept struct {
	files Files
	// lock is the keeper's, nil for a node whose store is in memory.
	lock *flock.Lock
}

// Keep takes the node for this process. [ErrKept] names who has it.
func (f Files) Keep() (*Kept, error) {
	if f.nowhere() {
		return &Kept{files: f}, nil
	}
	lock, err := flock.Try(f.store + keeperSuffix)
	if held, ok := errors.AsType[*flock.HeldError](err); ok {
		return nil, fmt.Errorf("%w: %s keeps it. Stop that one first, or give this node a store of its own (store.path)",
			ErrKept, held.Holder)
	}
	if err != nil {
		return nil, fmt.Errorf("nodestart: take this node: %w", err)
	}
	return &Kept{files: f, lock: lock}, nil
}

// Release lets the node go. Safe on nil, and twice.
func (k *Kept) Release() {
	if k != nil {
		k.lock.Release()
	}
}

// Holder is a process that held leases for a node.
type Holder struct {
	// Process is what the fleet knows it by (internal/incarnation), empty for none.
	Process string
	// Gone is its having ended for certain. Where it is false nothing is known: it may run on
	// another machine, or this one was started again since.
	Gone bool
}

// holderRecord is a [Holder] as its file has it. Fields are only ever added.
type holderRecord struct {
	Process string `json:"process"`
	// Lock is the keeper's lock that it had ([Kept.lockID]).
	Lock string `json:"lock"`
}

// LastHolder is who last held leases for this node, as that process wrote down ([Kept.Holds]).
func (k *Kept) LastHolder() (Holder, error) {
	if k.files.nowhere() {
		return Holder{}, nil
	}
	path := k.files.store + holderSuffix
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Holder{}, nil
	}
	if err != nil {
		return Holder{}, fmt.Errorf("nodestart: read who last held leases for this node: %w", err)
	}
	var last holderRecord
	if err := json.Unmarshal(raw, &last); err != nil {
		return Holder{}, fmt.Errorf("nodestart: %s names no process: %w", path, err)
	}
	// A LOCK THAT CAN'T BE NAMED PROVES NOTHING, and keeps nobody from being told who it was.
	lock, unnamed := k.lockID()
	return Holder{Process: last.Process, Gone: unnamed == nil && last.Lock == lock}, nil
}

// Holds writes down that process holds leases for this node from now on. BEFORE IT TAKES THE
// FIRST: one it took unwritten would stand for its whole time if it crashed.
func (k *Kept) Holds(process string) error {
	if k.files.nowhere() {
		return nil
	}
	record := holderRecord{Process: process}
	lock, unnamed := k.lockID()
	if unnamed == nil {
		record.Lock = lock
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("nodestart: write who holds leases for this node: %w", err)
	}
	if err := hostbox.ReplaceFile(k.files.store+holderSuffix, strings.NewReader(string(raw)+"\n")); err != nil {
		return fmt.Errorf("nodestart: write who holds leases for this node: %w", err)
	}
	return nil
}

// lockID names the keeper's lock that this process has: the boot of the machine it is on, and the
// file by its device and inode there.
func (k *Kept) lockID() (string, error) {
	boot, err := procgroup.Boot()
	if err != nil {
		return "", err
	}
	info, err := k.lock.Stat()
	if err != nil {
		return "", err
	}
	file, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.ErrUnsupported
	}
	return fmt.Sprintf("%s:%d:%d", boot, file.Dev, file.Ino), nil
}
