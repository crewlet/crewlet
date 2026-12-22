package programtest_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/programtest"
)

// NO CHILD IS FORKED WHILE A PROGRAM IS OPEN FOR WRITING, so none holds a copy
// of its descriptor when the case runs it. The name is a FIFO, which holds the
// write open: it opens only with a reader, and takes less than is written, so
// the program is open for writing from the case's own open until it reads.
//
// Mutation: write without the fork lock, and a fork is let in.
func TestNoChildIsForkedWhileAProgramIsWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "program")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	program := bytes.Repeat([]byte("#"), 1<<20)
	written := make(chan error, 1)
	go func() { written <- programtest.WriteFile(path, program, 0o700) }()
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	if syscall.ForkLock.TryLock() {
		syscall.ForkLock.Unlock()
		t.Error("a child could be forked while the program was open for writing")
	}
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, program) {
		t.Errorf("read %d bytes of the program (%v), want the %d written", len(got), err, len(program))
	}
	if err := <-written; err != nil {
		t.Errorf("writing the program: %v", err)
	}
}
