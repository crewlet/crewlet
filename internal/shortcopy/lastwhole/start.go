package lastwhole

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

const (
	// unfinished ends the name of a copy that isn't whole yet. No block is called so.
	unfinished = ".part"

	// snapshotsDir is nats-server's, beside a raft log's own blocks.
	snapshotsDir = "snapshots"

	// noEntry is the length of a raft log's block that holds none: a server that compacts all of it
	// leaves the number of the last one, in 30 bytes (nats-server 2.15.4, filestore.go,
	// writeTombstone). An entry takes that much beside what it says.
	noEntry = 30

	// snapshotTakes is how much later than its content a snapshot may be written: what came in
	// between is behind it in the log, in a block that is older than the snapshot's file. A slow disk
	// takes seconds, and a minute too much costs a copy of a block written in it.
	snapshotTakes = time.Minute
)

// BeforeStart replaces by copies the names of the blocks that the member's server may cut in place as it
// starts, and answers how many and how large. logOf is where the server keeps the log of a raft group,
// and liveOf its blocks of a stream.
//
// BY THE LOG, not by how the server stopped: one that is stopped cleanly has all of it in its
// snapshot, and so has a killed one for each stream that nothing was written to since. A BLOCK THAT IS A
// COPY ALREADY STAYS ONE, so a server that crashes over and over takes the room once. What the blocks
// lose later than this, a name never shows.
func BeforeStart(storeDir string, logOf, liveOf func(string) string) (blocks int, size int64, err error) {
	s, err := Open(storeDir)
	errs := []error{err}
	for stream, c := range s.of {
		n, bytes, err := s.part(stream, logOf(c.Group), liveOf(stream))
		if err != nil {
			errs = append(errs, fmt.Errorf("lastwhole: copy the last blocks of stream %s: %w", stream, err))
		}
		blocks, size = blocks+n, size+bytes
	}
	return blocks, size, errors.Join(errs...)
}

// part copies the blocks of stream's set that were written since the last snapshot in log, where that
// holds an entry since.
func (s *Sets) part(stream, log, live string) (blocks int, size int64, err error) {
	open, err := holdsEntries(filepath.Join(log, BlocksDir))
	if err != nil || !open {
		return 0, 0, err
	}
	since, err := newest(filepath.Join(log, snapshotsDir))
	if err != nil {
		return 0, 0, err
	}
	dir := s.Blocks(stream)
	names, _, err := BlocksIn(dir)
	if err != nil {
		return 0, 0, err
	}
	for _, name := range names {
		at := filepath.Join(dir, name)
		var held, is fs.FileInfo
		if held, err = os.Stat(at); err != nil {
			return blocks, size, err
		}
		is, err = os.Stat(filepath.Join(live, name))
		if errors.Is(err, fs.ErrNotExist) || err == nil && (!os.SameFile(is, held) || held.ModTime().Before(since.Add(-snapshotTakes))) {
			continue
		}
		if err == nil {
			err = os.RemoveAll(at + unfinished)
		}
		if err == nil {
			err = CopyBlock(at, at+unfinished)
		}
		if err == nil {
			err = os.Rename(at+unfinished, at)
		}
		if err != nil {
			return blocks, size, errors.Join(err, os.RemoveAll(at+unfinished))
		}
		blocks, size = blocks+1, size+held.Size()
	}
	if blocks > 0 {
		err = hostbox.SyncDir(dir)
	}
	return blocks, size, err
}

// holdsEntries is whether the raft log whose blocks are in dir has any entry that its snapshot doesn't. One
// that isn't there has none.
func holdsEntries(dir string) (bool, error) {
	names, _, err := BlocksIn(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return false, err
		}
		if info.Size() > noEntry {
			return true, nil
		}
	}
	return false, nil
}

// newest is when the last of the files in dir was written, zero where there is none.
func newest(dir string) (last time.Time, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return time.Time{}, err
		}
		if info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last, nil
}
