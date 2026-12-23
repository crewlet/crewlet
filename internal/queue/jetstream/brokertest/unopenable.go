package brokertest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// UnopenableBlock is [Unopenable] for one file of stream's messages, its block'th
// from 1, every other one left as it is: a bad stretch of a disk.
func UnopenableBlock(t testing.TB, storeDir, stream string, block int) (mend func()) {
	t.Helper()
	return loop(t, filepath.Join(messageDir(t, storeDir, stream), fmt.Sprint(block, ".blk")))
}

// messageDir is where the broker with its store under storeDir keeps stream's
// messages.
func messageDir(t testing.TB, storeDir, stream string) string {
	t.Helper()
	pattern := filepath.Join(storeDir, "jetstream", "*", "streams", stream, "msgs")
	found, err := filepath.Glob(pattern)
	if err != nil || len(found) != 1 {
		t.Fatalf("brokertest: %s names %v (%v), want the one directory of the stream's messages", pattern, found, err)
	}
	return found[0]
}

// loop puts a link to itself where name was, until mend: an open of it, or of
// anything under it, fails for every user, root included, and never as "not
// exist", which nats-server takes for a lost block and drops its messages
// (filestore.go, loadBlock), another fault than this one.
func loop(t testing.TB, name string) (mend func()) {
	t.Helper()
	aside := name + ".aside"
	if err := os.Rename(name, aside); err != nil {
		t.Fatalf("brokertest: set %s aside: %v", name, err)
	}
	if err := os.Symlink(filepath.Base(name), name); err != nil {
		t.Fatalf("brokertest: link %s to itself: %v", name, err)
	}
	runtime.GC()
	mended := false
	mend = func() {
		t.Helper()
		if mended {
			return
		}
		mended = true
		if err := os.Remove(name); err != nil {
			t.Errorf("brokertest: remove the link: %v", err)
		}
		if err := os.Rename(aside, name); err != nil {
			t.Errorf("brokertest: put %s back: %v", name, err)
		}
	}
	t.Cleanup(mend)
	return mend
}
