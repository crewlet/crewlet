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

	// snapshotsDir and snapshotName are nats-server's, beside a raft log's own blocks.
	snapshotsDir, snapshotName = "snapshots", "snap.%d.%d"

	// noEntry is the length of a raft log's block that holds none: a server that compacts all of it
	// leaves the number of the last one, in 30 bytes (nats-server 2.15.4, filestore.go,
	// writeTombstone). An entry takes that much beside what it says.
	noEntry = 30

	// snapshotTakes is how much later than its content a snapshot may be written: what came in
	// between is behind it in the log, in a block that is older than the snapshot's file. A slow disk
	// takes seconds, and a minute too much costs a copy of a block written in it.
	snapshotTakes = time.Minute
)

// Started is what [BeforeStart] did.
type Started struct {
	// Copied is how many blocks it copied, of Bytes in all.
	Copied int
	Bytes  int64
	// Given is what it gave up for want of room.
	Given Given
}

// BeforeStart ends each set at what the copy held at its last look ([Sets.Settle]), and replaces by copies the
// names of the blocks that the member's server may cut in place as it starts. logOf is where the server
// keeps the log of a raft group.
//
// ITS LAST BLOCK ALWAYS, for the server goes on with that. THE OTHERS BY THE LOG, not by how the server
// stopped: one that is stopped cleanly has all of it in its snapshot, and so has a killed one for each stream
// that nothing was written to since. A BLOCK THAT IS A COPY ALREADY STAYS ONE, so a server that crashes over
// and over takes the room once. What the blocks lose later than this, a name never shows. NO LOG IS NOT AN EMPTY
// ONE: the group may be called another name since the look, so all of the set is copied then.
//
// WHERE THE VOLUME LACKS ROOM, sets go first ([Sets.GiveWay]). What is left has the room of its copies, and
// where a disk is full all the same, a set that can't be copied goes: no name may show what the server does.
func BeforeStart(storeDir string, way Way, logOf func(group string) string) (Started, error) {
	s, err := Open(storeDir)
	errs := []error{err}
	var out Started
	out.Given, err = s.GiveWay(way)
	errs = append(errs, err)
	for _, stream := range s.Streams() {
		n, size, err := s.copies(stream, logOf(s.of[stream].Group), way.Live(stream))
		if NoRoom(err) {
			if err = s.GiveUp(stream, Copy{}); err == nil {
				out.Given.Streams = append(out.Given.Streams, stream)
				continue
			}
		}
		out.Copied, out.Bytes, errs = out.Copied+n, out.Bytes+size, append(errs, err)
	}
	return out, errors.Join(append(errs, s.Note())...)
}

// copies does for stream what [BeforeStart] says, and removes what a start that was killed left half copied.
func (s *Sets) copies(stream, log, live string) (blocks int, size int64, err error) {
	halves, err := filepath.Glob(filepath.Join(s.Blocks(stream), "*"+unfinished))
	for _, half := range halves {
		err = errors.Join(err, os.RemoveAll(half))
	}
	if err != nil {
		return 0, 0, fmt.Errorf("lastwhole: remove the half copied blocks of stream %s: %w", stream, err)
	}
	last, err := s.Settle(stream, live)
	if last > 0 {
		blocks = 1
	}
	if err != nil {
		return blocks, last, err
	}
	n, size, err := Own(s.Blocks(stream), log, live)
	if err != nil {
		err = fmt.Errorf("lastwhole: copy the last blocks of stream %s: %w", stream, err)
	}
	return blocks + n, last + size, err
}

// Own replaces by copies the names in dir of the blocks that a server which has them in live may cut in place as it starts:
// those written since the last snapshot in log, where that holds an entry since, or isn't there to tell.
func Own(dir, log, live string) (blocks int, size int64, err error) {
	open, err := holdsEntries(filepath.Join(log, BlocksDir))
	if err != nil || !open {
		return 0, 0, err
	}
	since, err := newest(filepath.Join(log, snapshotsDir))
	if err != nil {
		return 0, 0, err
	}
	kept, err := sizesIn(dir)
	if err != nil {
		return 0, 0, err
	}
	for name, held := range kept {
		if held.ModTime().Before(since.Add(-snapshotTakes)) {
			continue
		}
		copied, failed := ownBlock(filepath.Join(dir, name), filepath.Join(live, name), held.Size())
		if failed != nil {
			return blocks, size, failed
		}
		if copied > 0 {
			blocks, size = blocks+1, size+copied
		}
	}
	if blocks > 0 {
		err = hostbox.SyncDir(dir)
	}
	return blocks, size, err
}

// holdsEntries is whether the raft log whose blocks are in dir has any entry that its snapshot doesn't. One
// that isn't there may have.
func holdsEntries(dir string) (bool, error) {
	names, _, err := BlocksIn(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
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

// newest is when the last of the snapshots in dir was written, zero where there is none. ONLY A NAME THAT THE SERVER
// READS COUNTS (nats-server 2.15.4, raft.go, termAndIndexFromSnapFile): the half of one that it was killed over has an
// ending more, and is newer than the one it goes by.
func newest(dir string) (last time.Time, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	for _, e := range entries {
		var term, index uint64
		if _, err := fmt.Sscanf(e.Name(), snapshotName, &term, &index); err != nil || e.Name() != fmt.Sprintf(snapshotName, term, index) {
			continue
		}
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
