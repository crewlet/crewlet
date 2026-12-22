package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// PlacedRecord is where a box lists, under its home, the files its run placed
// where a link of the home may lead out of the box, `<sha256> <path under the
// home>` a line, each listed before it is there: the seat's sessions a harness
// searches in a store the box may share with a person (internal/sandbox/executor's
// qwendream.go). The run's end removes them, and the next run's clear what a
// killed one left.
const PlacedRecord = metaName + "/placed"

// placedRecordMax bounds what is read of a [PlacedRecord]: the run's to rewrite.
const placedRecordMax = 64 << 10

// placingSuffix ends the name a placed file is written under until it is whole.
const placingSuffix = ".placing"

// sweepPlaced removes, as a DIRECT box is reclaimed, what its run placed and was
// killed before it removed: the box's record of them goes with the box, and no
// later run would know them. Only a file whose bytes are the ones listed goes
// (one still being written, by its name): the list is the run's to rewrite, and
// a listed path may lead into a person's own files. NEVER A CONTAINER'S OR A
// POD'S: its links are the box's own to resolve, not this host's, and nothing it
// places leaves it. A teardown's, so what stays is logged, and what it cannot
// see behind a link, which may be back once the box is gone.
func sweepPlaced(l boxLayout) {
	record, err := readHomeFile(l, filepath.FromSlash(PlacedRecord), PlacedRecord, placedRecordMax)
	if err != nil {
		localLog.Warn("local_sandbox_placed_unread", "sandbox_id", l.id, "error", err.Error())
		return
	}
	for line := range strings.Lines(string(record)) {
		sum, rel, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		at := filepath.Join(l.home(), filepath.FromSlash(rel))
		err := removePlaced(at, sum)
		if _, statErr := os.Stat(filepath.Dir(at)); err == nil && statErr != nil && throughLink(l.home(), filepath.Dir(filepath.FromSlash(rel))) {
			err = fmt.Errorf("its directory cannot be reached, so it may stand there still: %w", statErr)
		}
		if info, statErr := os.Lstat(at + placingSuffix); err == nil && statErr == nil && info.Mode().IsRegular() {
			err = os.Remove(at + placingSuffix)
		}
		if err != nil {
			localLog.Warn("local_sandbox_placed_left", "sandbox_id", l.id, "path", at, "error", err.Error())
		}
	}
}

// throughLink reports whether the directory rel, below home, is reached through a
// link.
func throughLink(home, rel string) bool {
	for ; rel != "."; rel = filepath.Dir(rel) {
		if info, err := os.Lstat(filepath.Join(home, rel)); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// removePlaced removes the regular file at whose SHA-256 is sum, and leaves
// another one standing; none there is nothing to do.
func removePlaced(at, sum string) error {
	info, err := os.Lstat(at)
	if absent(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: it is %s", ErrNotRegularFile, info.Mode().Type())
	}
	f, err := os.Open(at)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return fmt.Errorf("its bytes are not the ones the run placed")
	}
	return os.Remove(at)
}
