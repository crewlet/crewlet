// Package settingsfile is a node's own settings file where it lies: the text its process was
// started with, the one that stands there now, whether that process could put another in its
// place, and what becomes of one that it did.
//
// # Who else goes by it
//
// Nodes of one machine may be started with one file, each with flags and variables of its own, and
// what was changed there for one of them the others would read at their next start. So every
// process that goes by a settings file keeps a lock of its own beside it, named after the file and
// its node ([File.Hold]), and one that is to change the file looks whose are held ([File.Others]).
// A LOCK, not a list: the kernel lets go of it when its process ends, however that ends. And ONE
// EACH, not one they share: it says who, and two that look at the same moment find each other.
//
// Beside the file, because that folder is what they have in common: each may have a store and a
// machine's temporary files of its own. Where a process can't write there it holds nothing, and
// couldn't replace the file either.
//
// # A change is tried
//
// A change that passes every rule can still keep the node from coming up: a port that is taken, a
// folder it can't write to, a broker that isn't there. So what the file held before lies beside it
// until an engine of the node has got to work with the change, and is put back where none does
// (ADR-3714; [File.Make], [File.Begin], [File.Kept]).
//
// THE NAME OF THE OLD TEXT SAYS HOW FAR THE CHANGE IS, as a boot loader counts its tries in the
// name of an entry: `.before` until an engine is started with the change, `.before-tried` from
// then on, and nothing once the change is settled. Each step is one rename or removal, done whole
// or not at all, on a full disk too. What was changed, by whom and what came of it is in
// `.change`, until the next one, and nothing hangs on that being written in time.
//
// UNTIL AN ENGINE IS STARTED WITH IT a change can be changed again, and stays one: what is put back
// is what the node got to work with last.
//
// ONE THAT MAY HAVE SHUT EVERYBODY OUT stays on trial while the node is at work with it, until somebody
// who got in has the node keep it (ADR-3733; [Asked.NeedsKeeping], [File.AwaitsKeeping]).
//
// NOTHING IS PUT BACK OVER AN EDIT: the record has the digests of the text before the change and
// after it, and where the file holds neither, somebody else wrote it.
//
// A COPY of the old text, not a second name for the old file. Not every file system has those, and
// an editor that still had the old file open would write into what is to be put back.
//
// # What a node is in the middle of
//
// A node whose data moves goes by its file until the data has moved, and by another one from then on (internal/engine's
// fleetgrowcarry.go). What it is to know of that at any start lies beside the file too ([File.Moving]), since that alone stays where it
// is: the store doesn't. And then the file is replaced for good ([File.Become]), with nothing to put back: what it held before names
// a store that the company has left.
//
// # What it doesn't see
//
// A node that reads the file and doesn't run now; and one on another machine, where a network
// file system doesn't carry locks across. Each finds the change at its next start and says what
// moved (`node_changed`).
package settingsfile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/hostbox"
)

// File is a node's settings file, as a process read it.
type File struct {
	// path is where it lies, and target the same less every link, empty for what is no file on a disk.
	path, target string
	text         []byte
	release      func()
	// unheld is why this process didn't get its lock, nil where it did or never asked for it.
	unheld error
	// mu is held over what lies beside the file of a change of it (change.go), and looking over a look at one that isn't
	// made ([File.Staged]), which can take seconds.
	mu, looking sync.Mutex
	// keepBy is [Change.KeepBy] of the change that this process tries. Under mu.
	keepBy time.Time
}

// Read reads the file at path.
func Read(path string) (*File, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if whole, err := filepath.Abs(path); err == nil {
		path = whole
	}
	target, _ := filepath.EvalSymlinks(path)
	return &File{path: path, target: target, text: text}, nil
}

// Path is where it lies, from the root of the machine's files.
func (f *File) Path() string { return f.path }

// Text is what it held as it was read, which nobody changes.
func (f *File) Text() []byte { return f.text }

// Now is the file as it is now, which its node's next start reads.
func (f *File) Now() (*File, error) { return Read(f.path) }

// Same reports whether f and other are one file that reads the same. Where the path is a link that was moved in
// between they are two, whatever the other one says. A nil one is no file.
func (f *File) Same(other *File) bool {
	return f != nil && other != nil && f.target == other.target && bytes.Equal(f.text, other.text)
}

const (
	// separator stands between the file's name and the node's in the name of a lock. No node's id
	// holds one ([config.ValidNodeID]).
	separator  = "@"
	lockSuffix = ".lock"
	// holdWait bounds the wait for this node's own lock: the process before this one lets go of it
	// as it ends, and one that looks who holds it does so for a moment.
	holdWait = 2 * time.Second
)

// lockPrefix is what the names of the locks of the file called name start with.
func lockPrefix(name string) string { return "." + name + separator }

// Hold has the others that go by the file see that node does, until [File.Release]. In a folder this
// process may not write to it holds nothing, and that is no failure: nobody changes the file there.
// ANYWHERE ELSE a process without its lock can't tell who else goes by the file, since each of two that
// look at the same moment counts on the other's, and changes nothing in it.
func (f *File) Hold(ctx context.Context, node string) error {
	if f.target == "" {
		return nil
	}
	dir, name := filepath.Split(f.target)
	release, err := hostbox.LockFile(ctx, dir+lockPrefix(name)+node+lockSuffix, holdWait, "another process of "+node)
	switch {
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):
		return nil
	case err != nil:
		f.unheld = fmt.Errorf("settingsfile: say that %s goes by %s: %w", node, f.path, err)
		return f.unheld
	}
	f.release, f.unheld = release, nil
	return nil
}

// Release lets go of what [File.Hold] took. Safe on nil, and twice.
func (f *File) Release() {
	if f == nil || f.release == nil {
		return
	}
	f.release()
	f.release = nil
}

// Others is the nodes besides node whose processes go by the file now.
func (f *File) Others(node string) ([]string, error) {
	if f.target == "" || f.unheld != nil {
		return nil, f.unheld
	}
	dir, name := filepath.Split(f.target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("settingsfile: who else goes by %s: %w", f.path, err)
	}
	var others []string
	for _, entry := range entries {
		other, isLock := strings.CutPrefix(entry.Name(), lockPrefix(name))
		other, ends := strings.CutSuffix(other, lockSuffix)
		if !isLock || !ends || other == node || strings.Contains(other, separator) {
			continue
		}
		held, err := flock.Held(dir + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("settingsfile: whether %s goes by %s too: %w", other, f.path, err)
		}
		if held {
			others = append(others, other)
		}
	}
	slices.Sort(others)
	return others, nil
}
