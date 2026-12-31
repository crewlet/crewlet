package main

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// THE HOOK COUNTS EVERY RECORDED MUSE SESSION'S STEPS AS THE ENGINE DOES: each
// session record gzipped under internal/sandbox/executor's testdata/muse counts
// to the steps its steps.txt row states, the table the engine's cap count is
// held to, so the two counts agree on every recording; every row has its
// record.
//
// Mutation: count a compaction's summaries, or read a trace by another
// event's kind, and a recording goes red.
func TestTheHookCountsEveryRecordedMuseSessionsStepsAsTheEngineDoes(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "sandbox", "executor", "testdata", "muse")
	table, err := os.ReadFile(filepath.Join(root, "steps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for l := range strings.Lines(string(table)) {
		name, n, _ := strings.Cut(strings.TrimSpace(l), " ")
		want, err := strconv.Atoi(n)
		if err != nil || strings.HasPrefix(name, "#") {
			continue
		}
		read++
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Errorf("%s has a row in steps.txt and no recording: %v", name, err)
			continue
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(zr)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		record, pointer := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "pointer")
		write(t, record, string(raw))
		write(t, pointer, record+"\n0\n")
		if n, _, err := newMuseStepCount(pointer, filepath.Join(dir, "child-lines")).made(); n != want || err != nil {
			t.Errorf("%s: the hook counted %d (%v), want its %d steps", name, n, err, want)
		}
	}
	if read == 0 {
		t.Fatalf("steps.txt under %s holds no row", root)
	}
}
