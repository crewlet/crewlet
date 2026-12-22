package executor

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// MUSE COUNTS EACH AGENT STEP OF EVERY RECORDED SESSION: the cap's count of each
// session record gzipped under testdata/muse is the steps its recording measured
// (testdata/muse/steps.txt, which the Stop hook's count is held to too), its
// traces, never a compaction's summary requests. Every record has its row, so
// one of a new release whose wording moved goes red.
//
// Mutation: count a compaction's summaries or its candidate events, or read a
// trace by a kind of another event, and a record goes red.
func TestMuseCountsEachAgentStepOfEveryRecordedSession(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "muse")
	table, err := os.ReadFile(filepath.Join(root, "steps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	steps := map[string]int{}
	for l := range strings.Lines(string(table)) {
		name, n, _ := strings.Cut(strings.TrimSpace(l), " ")
		if want, err := strconv.Atoi(n); err == nil && !strings.HasPrefix(name, "#") {
			steps[name] = want
		}
	}
	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl.gz") {
			return err
		}
		name, _ := filepath.Rel(root, path)
		name = filepath.ToSlash(name)
		seen[name] = true
		want, ok := steps[name]
		if !ok {
			t.Errorf("%s has no row in steps.txt: state the steps its recording measured", name)
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(zr)
		if err != nil {
			return err
		}
		c := &museTraceCount{}
		for line := range bytes.Lines(raw) {
			c.Line(bytes.TrimSuffix(line, []byte("\n")))
		}
		if c.requests() != want || c.undecided() != 0 {
			t.Errorf("%s: the cap's count read %d (%d undecided), want its %d steps", name, c.requests(),
				c.undecided(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range steps {
		if !seen[name] {
			t.Errorf("%s has a row and no recording", name)
		}
	}
}
