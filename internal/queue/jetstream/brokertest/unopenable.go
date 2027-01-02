package brokertest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
)

// Unopenable makes every message file of stream, in the store a test's broker
// keeps under storeDir, fail to open until mend: a server out of file handles, or
// whose disk or mount fails it, that runs on and answers.
//
// WHAT THE SERVER HAS IN MEMORY OR OPEN IT STILL SERVES, so a case that needs a
// message unread starts its broker again on the store first. What it read since
// goes here: it holds a file's contents by a weak pointer once a read is done
// (filestore.go, finishedWithCache), which a collection of this process drops.
func Unopenable(t testing.TB, storeDir, stream string) (mend func()) {
	t.Helper()
	return loop(t, messageDir(t, storeDir, stream))
}

// UnopenableLog is [Unopenable] for the raft log of the one replicated stream that broker
// keeps, for a broker that has no file of it open ([LogFiles]): it closes the log at the next
// entry. One that has a file open goes on writing to it, and never notices.
func UnopenableLog(t testing.TB, storeDir string) (mend func()) {
	t.Helper()
	return loop(t, logDir(t, storeDir))
}

// UnopenableSnapshots is [Unopenable] for the snapshots of that log. A broker stopped
// meanwhile takes none, so its log keeps every entry since the last one, as after a kill.
func UnopenableSnapshots(t testing.TB, storeDir string) (mend func()) {
	t.Helper()
	return loop(t, filepath.Join(filepath.Dir(logDir(t, storeDir)), "snapshots"))
}

// LogFiles is the files of that log and how long each is. A broker that starts opens none of
// them to write before the first entry, unless the log holds nothing after its last snapshot:
// then it begins a new file at once, and has that open (nats-server, setupLastSnapshot and
// purgeLocked). A stop takes a snapshot of all that was applied, so the log it leaves is empty
// wherever the member had applied the last entry. Where the files are the same after a start
// as while the broker was stopped, it has none open.
func LogFiles(t testing.TB, storeDir string) map[string]int64 {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(logDir(t, storeDir), "*.blk"))
	if err != nil || len(files) == 0 {
		t.Fatalf("brokertest: the stream's log is in %q (%v), want one file at least", files, err)
	}
	sizes := make(map[string]int64, len(files))
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatalf("brokertest: read the stream's log: %v", err)
		}
		sizes[filepath.Base(file)] = info.Size()
	}
	return sizes
}

// LogEmptied is whether the log of a raft group that a stopped broker keeps under storeDir
// holds no entry. What is left of an emptied one is a mark of 30 bytes, a record's head and
// checksum; an entry has a content too.
func LogEmptied(t testing.TB, storeDir, group string) bool {
	t.Helper()
	const mark = 30
	pattern := filepath.Join(filepath.Dir(filepath.Dir(logDirs(storeDir))), group, "msgs", "*.blk")
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("brokertest: %s names %v (%v), want one file at least", pattern, files, err)
	}
	return !slices.ContainsFunc(files, func(file string) bool {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatalf("brokertest: read a stream's log: %v", err)
		}
		return info.Size() > mark
	})
}

// logDirs is the pattern of where a broker keeps its replicated streams' raft logs.
func logDirs(storeDir string) string {
	return filepath.Join(storeDir, "jetstream", "$SYS", "_js_", "S-*", "msgs")
}

// logDir is where the broker with its store under storeDir keeps the raft log of its one
// replicated stream.
func logDir(t testing.TB, storeDir string) string {
	t.Helper()
	pattern := logDirs(storeDir)
	found, err := filepath.Glob(pattern)
	if err != nil || len(found) != 1 {
		t.Fatalf("brokertest: %s names %v (%v), want the log of one stream", pattern, found, err)
	}
	return found[0]
}

// UnwritableVote has the broker with its store under storeDir unable to write its next vote for a
// leader of the cluster's list of streams, until mend: it writes that list no more until it starts
// again, whatever becomes of its disk. It votes once the member that leads the list stops.
func UnwritableVote(t testing.TB, storeDir string) (mend func()) {
	t.Helper()
	vote := filepath.Join(storeDir, "jetstream", "$SYS", "_js_", "_meta_", "tav.idx.tmp")
	if err := os.Symlink(filepath.Base(vote), vote); err != nil {
		t.Fatalf("brokertest: link %s to itself: %v", vote, err)
	}
	mend = sync.OnceFunc(func() {
		if err := os.Remove(vote); err != nil {
			t.Errorf("brokertest: remove the link: %v", err)
		}
	})
	t.Cleanup(mend)
	return mend
}

// FillDisk has the broker with its store under storeDir find its disk full at its next vote for a
// leader, of whichever stream or of their list, until mend: the server then switches all its
// streams off, by itself, until it starts again.
func FillDisk(t testing.TB, storeDir string) (mend func()) {
	t.Helper()
	groups, err := filepath.Glob(filepath.Join(storeDir, "jetstream", "$SYS", "_js_", "*", "msgs"))
	if err != nil || len(groups) == 0 {
		t.Fatalf("brokertest: %s holds no raft group (%v)", storeDir, err)
	}
	var votes []string
	mend = sync.OnceFunc(func() {
		for _, vote := range votes {
			// The server removes each one that it tried.
			if err := os.Remove(vote); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("brokertest: remove the link: %v", err)
			}
		}
	})
	t.Cleanup(mend)
	for _, msgs := range groups {
		vote := filepath.Join(filepath.Dir(msgs), "tav.idx.tmp")
		if err := os.Symlink("/dev/full", vote); err != nil {
			t.Fatalf("brokertest: link %s to a full device: %v", vote, err)
		}
		votes = append(votes, vote)
	}
	return mend
}

// UnopenableBlock is [Unopenable] for one file of stream's messages, its block'th
// from 1, every other one left as it is: a bad stretch of a disk.
func UnopenableBlock(t testing.TB, storeDir, stream string, block int) (mend func()) {
	t.Helper()
	return loop(t, blockFile(t, storeDir, stream, block))
}

// LoseBlock removes one file of stream's messages, its block'th from 1: a disk that
// came back without it. The server goes on without what it held.
func LoseBlock(t testing.TB, storeDir, stream string, block int) {
	t.Helper()
	if err := os.Remove(blockFile(t, storeDir, stream, block)); err != nil {
		t.Fatalf("brokertest: lose a message file: %v", err)
	}
	runtime.GC()
}

// HasBlock is whether stream's messages have their block'th file from 1.
func HasBlock(t testing.TB, storeDir, stream string, block int) bool {
	t.Helper()
	_, err := os.Stat(blockFile(t, storeDir, stream, block))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("brokertest: look for a message file: %v", err)
	}
	return err == nil
}

// KeepsBlock is [HasBlock] of a copy that may be taken anew just now: false while there is none.
func KeepsBlock(t testing.TB, storeDir, stream string, block int) bool {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(storeDir, "jetstream", "*", "streams", stream, "msgs", fmt.Sprint(block, ".blk")))
	if err != nil {
		t.Fatalf("brokertest: look for a message file: %v", err)
	}
	return len(found) == 1
}

// DamageBlock overwrites a page in the middle of one file of stream's messages, its
// block'th from 1, while the broker is stopped: started again, the server keeps what
// stands before that page and drops the rest of the file.
func DamageBlock(t testing.TB, storeDir, stream string, block int) {
	t.Helper()
	name := blockFile(t, storeDir, stream, block)
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("brokertest: read a message file: %v", err)
	}
	const page = 4096
	for i := len(raw) / 2; i < min(len(raw)/2+page, len(raw)); i++ {
		raw[i] ^= 0xff
	}
	if err := os.WriteFile(name, raw, 0o600); err != nil {
		t.Fatalf("brokertest: damage a message file: %v", err)
	}
}

// blockFile is the block'th file from 1 of stream's messages.
func blockFile(t testing.TB, storeDir, stream string, block int) string {
	t.Helper()
	return filepath.Join(messageDir(t, storeDir, stream), fmt.Sprint(block, ".blk"))
}

// messageDir is where the broker with its store under storeDir keeps stream's
// messages. NOTHING IS THERE FOR AN INSTANT as it empties the stream: it moves the
// messages away, and then what is left into their place (nats-server, purgeLocked).
func messageDir(t testing.TB, storeDir, stream string) string {
	t.Helper()
	pattern := filepath.Join(storeDir, "jetstream", "*", "streams", stream)
	found, err := filepath.Glob(pattern)
	if err != nil || len(found) != 1 {
		t.Fatalf("brokertest: %s names %v (%v), want the one directory of the stream", pattern, found, err)
	}
	return filepath.Join(found[0], "msgs")
}

// loop puts a link to itself where name was, until mend: an open of it, or of
// anything under it, fails for every user, root included, and never as "not
// exist", which nats-server takes for a lost block and drops its messages
// (filestore.go, loadBlock), another fault than this one. THE NAME IS MISSING AT NO
// INSTANT, as it goes and as it comes back ([swap]): a read the server makes just then
// would lose what the case still expects of it.
func loop(t testing.TB, name string) (mend func()) {
	t.Helper()
	aside := name + ".aside"
	if err := os.Symlink(filepath.Base(name), aside); err != nil {
		t.Fatalf("brokertest: make the link that takes the place of %s: %v", name, err)
	}
	if err := swap(name, aside); err != nil {
		t.Fatalf("brokertest: set %s aside: %v", name, err)
	}
	runtime.GC()
	mended := false
	mend = func() {
		t.Helper()
		if mended {
			return
		}
		mended = true
		if err := swap(name, aside); err != nil {
			t.Errorf("brokertest: put %s back: %v", name, err)
			return
		}
		if err := os.Remove(aside); err != nil {
			t.Errorf("brokertest: remove the link: %v", err)
		}
	}
	t.Cleanup(mend)
	return mend
}
