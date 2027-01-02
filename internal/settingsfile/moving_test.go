package settingsfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/settingsfile"
)

// A MOVE OUTLIVES THE PROCESS THAT BEGAN IT: the next one of the node finds what it is in the middle of, and another node of the same file
// doesn't.
func TestWhatANodeIsInTheMiddleOfIsThereForItsNextProcess(t *testing.T) {
	t.Parallel()
	at := filepath.Join(t.TempDir(), "crewlet.yaml")
	write(t, at, was)
	file := settingsAt(t, filepath.Dir(at), "crewlet.yaml")
	if raw, err := file.Moving("a"); raw != nil || err != nil {
		t.Fatalf("a node that is in the middle of nothing finds %q, %v", raw, err)
	}
	for _, said := range []string{"one", "two"} {
		if err := file.SetMoving("a", []byte(said)); err != nil {
			t.Fatal(err)
		}
		next := settingsAt(t, filepath.Dir(at), "crewlet.yaml")
		if raw, err := next.Moving("a"); string(raw) != said+"\n" || err != nil {
			t.Errorf("the next process finds %q, %v, want %q", raw, err, said)
		}
		if raw, err := next.Moving("b"); raw != nil || err != nil {
			t.Errorf("another node finds %q, %v, want nothing", raw, err)
		}
	}
	if is, err := os.Stat(filepath.Join(filepath.Dir(at), ".crewlet.yaml@a.moving")); err != nil || is.Mode().Perm() != 0o600 {
		t.Errorf("it lies there as %v (%v), want it read by the node's own user alone", is, err)
	}
	for range 2 { // Taken away twice is taken away.
		if err := file.SetMoving("a", nil); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := file.Moving("a"); raw != nil || err != nil {
		t.Errorf("once it is over the node finds %q, %v", raw, err)
	}
}

// THE FILE BECOMES ANOTHER FOR GOOD: as readable as it was, with nothing beside it to put back, and a change that was on trial is over.
func TestAFileThatBecomesAnotherStaysThat(t *testing.T) {
	t.Parallel()
	at, file := changing(t) // It holds is, which no engine was started with yet.
	trying, _ := follows(t, file, at, (*settingsfile.File).Begin)
	const then = "# Ours.\nnode:\n  id: a\nstore:\n  path: elsewhere.db\n"
	if err := trying.Become("a", []byte(was), []byte(then)); !errors.Is(err, settingsfile.ErrEdited) {
		t.Errorf("over a text that the file doesn't hold it is replaced with %v, want ErrEdited", err)
	}
	lies(t, at, is, ".before-tried", ".change")
	if err := trying.Become("a", []byte(is), []byte(then)); err != nil {
		t.Fatal(err)
	}
	lies(t, at, then, ".before-tried", ".change")
	next, change := follows(t, trying, at, (*settingsfile.File).Begin)
	if string(next.Text()) != then || change == nil || change.State != settingsfile.ChangeOverwritten {
		t.Errorf("the next process starts with %q, its last change being %+v, want the file as it became", next.Text(), change)
	}
	lies(t, at, then, ".change")
}
