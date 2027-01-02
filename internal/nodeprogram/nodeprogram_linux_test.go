package nodeprogram_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodeprogram"
)

// OVER HTTPS THE SCRIPT COMES AS IT WAS SENT, so the line is the short one. An address is one word of it whatever is in there.
//
// Mutation: leave the sum out over http as well, and the second is red.
func TestTheLineIsAsLongAsItHasToBe(t *testing.T) {
	t.Parallel()
	p, err := nodeprogram.Open(nodeprogram.Self)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if got, want := p.Line("https://crewlet.example.com", "a-b"), "curl -fsS https://crewlet.example.com/join.sh | sh -s -- a-b"; got != want {
		t.Errorf("the line is %s, want %s", got, want)
	}
	if got := p.Line("http://10.0.0.4:8000", "a-b"); !strings.Contains(got, "  join.sh' | sha256sum -c && sh join.sh a-b") {
		t.Errorf("the line is %s, want the script's sum in it", got)
	}
	if got := p.Line("https://crewlet.example.com/a b", "a-b"); !strings.Contains(got, " 'https://crewlet.example.com/a b/join.sh' ") {
		t.Errorf("the line is %s, want its address in one word", got)
	}
}

// A NODE GIVES WHAT IT RUNS, also once another release was installed in its place, and by no other name than its sum.
//
// Mutation: open the program when it is asked for, and it is red.
func TestANodeGivesWhatItRuns(t *testing.T) {
	t.Parallel()
	helper := filepath.Join(t.TempDir(), "notehelper-linux-amd64")
	if err := os.WriteFile(helper, []byte("of this release"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := nodeprogram.Open(nodeprogram.Self, helper)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	next := helper + ".next"
	if err := os.WriteFile(next, []byte("of the next one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, helper); err != nil {
		t.Fatal(err)
	}
	sum := sumsIn(t, p.Script(address))[1]
	for range 2 { // EACH READER HAS THE WHOLE OF IT.
		from, size, err := p.Program(sum)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(from); err != nil || string(got) != "of this release" || size != int64(len(got)) {
			t.Errorf("it gives %q of %d bytes (%v), want what it had as it was opened", got, size, err)
		}
	}
	if _, _, err := p.Program("crewlet"); !errors.Is(err, nodeprogram.ErrNone) {
		t.Errorf("asked by a name it answers %v, want none", err)
	}
}

// WHAT NO MACHINE COULD RUN IS NO PROGRAM TO GIVE, and is refused here and not on the new server.
func TestOnlyAProgramOfLinuxIsGiven(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "crewlet")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeprogram.Open(path); err == nil {
		t.Error("it opened a shell's script as the program")
	}
	if _, err := nodeprogram.Open(nodeprogram.Self, filepath.Join(t.TempDir(), "gone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a helper it says %v, want that it isn't there", err)
	}
}
