package startmode_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/startmode"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE NEXT START'S MODE IS THE LAST ONE ASKED FOR, and no longer there once it is
// forgotten, whatever was asked before it.
//
// Mutation: keep the first, or leave the file behind.
func TestTheNextStartRunsAsItWasLastAsked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	node := startmode.Beside(filepath.Join(dir, "crewlet.db"))
	asked := func(want statelog.MaintenanceMode) {
		t.Helper()
		if mode, err := node.Asked(); err != nil || mode != want {
			t.Fatalf("asked for %q (%v), want %q", mode, err, want)
		}
	}
	forget := func() {
		t.Helper()
		if err := node.Ask(""); err != nil {
			t.Fatal(err)
		}
	}
	asked("")
	forget()
	for _, mode := range []statelog.MaintenanceMode{statelog.ModeMaintenance, statelog.ModeSeal, statelog.ModeNormal} {
		if err := node.Ask(mode); err != nil {
			t.Fatal(err)
		}
		asked(mode)
	}
	// Read by the start and still there for the one after it, which this one may
	// have to be tried again as.
	asked(statelog.ModeNormal)
	forget()
	asked("")
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left beside the store: %v (%v), want nothing", left, err)
	}
}

// A FILE THAT NAMES NO MODE IS SAID, NOT GUESSED FROM: a newer release's mode after a
// downgrade, or an empty file, is neither normal nor nothing asked.
//
// Mutation: answer an unknown mode, or read it as none.
func TestAModeThisBuildDoesNotKnowIsAnError(t *testing.T) {
	t.Parallel()
	store := filepath.Join(t.TempDir(), "crewlet.db")
	node := startmode.Beside(store)
	if err := node.Ask(statelog.ModeSeal); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadDir(filepath.Dir(store))
	if err != nil || len(kept) != 1 {
		t.Fatalf("beside the store: %v (%v), want one file", kept, err)
	}
	file := filepath.Join(filepath.Dir(store), kept[0].Name())
	for _, content := range []string{"later\n", ""} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if mode, err := node.Asked(); err == nil {
			t.Errorf("%q read as %q, want an error", content, mode)
		}
	}
	// And a mode asked for after it stands again.
	if err := node.Ask(statelog.ModeMaintenance); err != nil {
		t.Fatal(err)
	}
	if mode, err := node.Asked(); err != nil || mode != statelog.ModeMaintenance {
		t.Errorf("asked for %q (%v) after it, want maintenance", mode, err)
	}
}
