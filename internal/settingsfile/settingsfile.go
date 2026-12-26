// Package settingsfile is a node's own settings file where it lies: the text its process was
// started with, the one that stands there now, and whether that process could put another in its
// place.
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
		return fmt.Errorf("settingsfile: say that %s goes by %s: %w", node, f.path, err)
	}
	f.release = release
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
	if f.target == "" {
		return nil, nil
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
