package sandbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/flock"
)

// A KEPT BOX'S HOME IS SEALED AND RESTORED INTO A NEW BOX ON A LOCAL CELL:
// sealed whole where its cell makes no cached home, its work and its links
// come back in a new box of the same setup, and the restore's staging is gone
// once it ends. A delta on a cell that makes no cached home, or an archive
// whose head is not its row's, is refused and leaves no box.
//
// Mutation: restore over a home the archive's head does not match, accept a
// delta here, or leave the staging behind, and this goes red.
func TestAKeptBoxsHomeIsSealedAndRestoredIntoANewBox(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	spec := Spec{TurnID: "t2", Placement: Direct}
	box, _, err := local.CreateProvisioned(t.Context(), spec, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	writeHome(t, box, "repo/main.go", "package main\n")
	if err := os.Symlink("repo/main.go", filepath.Join(box.Home(), "main")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := local.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	var sealed bytes.Buffer
	home, err := local.SealBox(t.Context(), box.ID(), &sealed)
	if err != nil || home.Base != executorkeep.BoxBaseWhole || home.BaseKey != "" {
		t.Fatalf("SealBox = %+v, %v; want the home sealed whole", home, err)
	}
	row := executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t2", Base: home.Base}

	next := Spec{TurnID: "t3", Placement: Direct}
	restored, err := local.RestoreBox(t.Context(), next, nil, row, bytes.NewReader(sealed.Bytes()))
	if err != nil {
		t.Fatalf("RestoreBox: %v", err)
	}
	if restored.ID() == box.ID() {
		t.Fatal("the sealed home was restored into the box it was sealed from")
	}
	if got, err := os.ReadFile(filepath.Join(restored.Home(), "repo/main.go")); err != nil ||
		string(got) != "package main\n" {
		t.Errorf("the restored home's work = %q, %v", got, err)
	}
	if target, err := os.Readlink(filepath.Join(restored.Home(), "main")); err != nil || target != "repo/main.go" {
		t.Errorf("the restored home's link = %q, %v; want it as it was", target, err)
	}
	if entries, err := os.ReadDir(filepath.Join(local.root, restoring)); err != nil || len(entries) != 0 {
		t.Errorf("the restore left its staging: %v (%v)", entries, err)
	}

	before, _ := local.RunBoxes(t.Context())
	for name, tc := range map[string]struct {
		row  executorkeep.BoxArchiveRow
		want error
	}{
		"a delta on a cell with no cached home": {row: executorkeep.BoxArchiveRow{Turn: "t4",
			Base: executorkeep.BoxBaseDelta, BaseKey: "k"}, want: ErrBoxBaseMismatch},
		"a head not its row's": {row: executorkeep.BoxArchiveRow{Turn: "t4", Base: executorkeep.BoxBaseWhole,
			BaseKey: "k"}, want: errUntarRefused},
	} {
		_, err := local.RestoreBox(t.Context(), Spec{TurnID: "t4", Placement: Direct}, nil, tc.row,
			bytes.NewReader(sealed.Bytes()))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: RestoreBox = %v, want %v", name, err, tc.want)
		}
	}
	if after, _ := local.RunBoxes(t.Context()); len(after) != len(before) {
		t.Errorf("a refused restore left a box: %d boxes, %d before", len(after), len(before))
	}
}

// A RESTORE'S STAGING IS SWEPT ONCE NO RESTORE HOLDS IT: a restore that ended
// with its process leaves its turn's staging, which the next collection of the
// node's cached homes (at boot, and at every revision) removes, never one a
// live restore holds the lock of.
//
// Mutation: sweep a held staging, or none, and this goes red.
func TestARestoresStagingIsSweptOnceNoRestoreHoldsIt(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	dir := filepath.Join(local.root, restoring)
	for _, turn := range []string{"left", "held"} {
		if err := os.MkdirAll(filepath.Join(dir, turn, boxHomeDir), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, turn, boxHomeDir, "f"), []byte("x"), 0o400); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	held, err := flock.Try(filepath.Join(dir, "held.lock"))
	if err != nil {
		t.Fatalf("flock: %v", err)
	}
	defer held.Release()
	local.CollectHomes(nil)
	if _, err := os.Lstat(filepath.Join(dir, "left")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a staging no restore holds stayed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "held")); err != nil {
		t.Errorf("a staging a live restore holds was swept: %v", err)
	}
}
