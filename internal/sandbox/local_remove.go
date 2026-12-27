package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// How a local box's files are deleted, and what a caller does where some stay.

// ErrBoxFilesLeft is a [Provider.Kill] or a [Sandbox.Close] that ended the box
// and could not delete all of its files: another user's, say. Its record went
// with the rest, so no sweep finds the box again and the orphan reaper tries
// what is left ([Local.reapOrphans]).
//
// A BOX THAT IS OVER, to whoever holds a record of it ([EndBox]): most of its
// home is deleted, so no job may continue in it, and another kill may never do
// better.
var ErrBoxFilesLeft = errors.New("sandbox: the box ended, but not all of its files could be deleted")

// EndBox kills box through p, for a caller that settles a record of the box by
// the answer. Nil is a box that is over: its record is closed, and the room it
// held is free. ONE THAT LEFT FILES IS OVER TOO ([ErrBoxFilesLeft]), and is
// said here, since its record kept for another try would hand a next job a
// half-deleted home, or hold an ending open for good over files this process
// may never delete. Any other error is a box that may still run, its record
// with it.
func EndBox(ctx context.Context, p Provider, box string) error {
	err := p.Kill(ctx, box)
	if errors.Is(err, ErrBoxFilesLeft) {
		log.WarnContext(ctx, "sandbox_box_files_left", "sandbox_id", box, "error", err.Error(),
			"detail", "nothing runs in the box and nothing continues in it; this node tries to delete "+
				"what is left again as it makes later boxes")
		return nil
	}
	return err
}

// removeBox deletes a box's directory and everything in it; an error is
// [ErrBoxFilesLeft], naming the directory and the first file that stayed.
//
// A DIRECTORY WITHOUT WRITE PERMISSION IS OPENED FIRST where one held the
// deletion up, as Go makes every directory of its module cache: nobody but
// root may delete a file in one.
//
// NO LINK LEADS IT INTO ANOTHER BOX, one swapped in as it works included:
// [os.Root.RemoveAll] follows none, and the directories are opened through the
// root of this box alone ([openBoxDirs]).
func removeBox(l boxLayout) error {
	boxTally.Forget(l.id)
	boxes, err := os.OpenRoot(filepath.Dir(l.root))
	if absent(err) {
		return nil
	}
	if err == nil {
		defer func() { _ = boxes.Close() }()
		name := filepath.Base(l.root)
		if err = boxes.RemoveAll(name); err != nil {
			openBoxDirs(boxes, name, l.opening)
			err = boxes.RemoveAll(name)
		}
	}
	if err != nil {
		return fmt.Errorf("%w: what is left in %s has to be deleted by a user who may: %w", ErrBoxFilesLeft, l.root, err)
	}
	return nil
}

// discardBox is [removeBox] where nobody is answered: what stays is said here.
func discardBox(l boxLayout) bool {
	err := removeBox(l)
	if err != nil {
		saysUnremoved(l, err)
	}
	return err == nil
}

// saysUnremoved logs that files of a box that ended stay.
func saysUnremoved(l boxLayout, err error) {
	localLog.Warn("local_sandbox_not_removed", "sandbox_id", l.id, "path", l.root, "error", err.Error())
}

// openBoxDirs is [openDirs] over the box named name in boxes, through a root of
// the box's own: through boxes, the directory holding every box, a link in this
// one could lead into its neighbour's. The box's name may have become such a
// link too, so what was opened is held to what the name is.
func openBoxDirs(boxes *os.Root, name string, opening func(dir string)) {
	if opening != nil {
		opening(name)
	}
	// A box's own mode ([hostbox.DirMode]), so it changes nothing of a
	// neighbour a link here names.
	_ = boxes.Chmod(name, hostbox.DirMode)
	box, err := boxes.OpenRoot(name)
	if err != nil {
		return
	}
	defer func() { _ = box.Close() }()
	opened, err := box.Lstat(".")
	if err != nil {
		return
	}
	if named, err := boxes.Lstat(name); err != nil || !os.SameFile(opened, named) {
		return
	}
	openDirs(box, ".", opening)
}

// removeTree removes name and all beneath it through root, a directory without
// write permission included; one already gone is no error. A link is removed,
// never followed. root is one no process but this one writes, or one no link
// may lead out of ([openDirs]).
func removeTree(root *os.Root, name string) error {
	if root.RemoveAll(name) == nil {
		return nil
	}
	openDirs(root, name, nil)
	return root.RemoveAll(name)
}

// openDirs gives this user every directory at and beneath name back to write
// in, best effort: the removal that follows says what stays. It changes modes
// and nothing else, so a directory swapped for a link as it works costs at most
// the mode of another directory within root. opening, nil in production,
// observes each directory about to be opened.
//
// NOT [fs.WalkDir] OVER THE ROOT: its names must be UTF-8, which a checkout's
// need not be. And opened as a directory, or a pipe swapped in would hold the
// open for good.
func openDirs(root *os.Root, name string, opening func(dir string)) {
	if opening != nil {
		opening(name)
	}
	_ = root.Chmod(name, 0o700)
	dir, err := root.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return
	}
	entries, _ := dir.ReadDir(-1)
	_ = dir.Close()
	for _, e := range entries {
		if e.IsDir() {
			openDirs(root, filepath.Join(name, e.Name()), opening)
		}
	}
}
