package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
)

// TestVerifyRestoreExitsNonZeroPastItsCadence is what turns a lapsed restore
// test into a failing check somebody's cron notices, rather than a paragraph
// in a runbook nobody read. The artefact is a real backup, verified and its
// store copies opened.
func TestVerifyRestoreExitsNonZeroPastItsCadence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	_, m, _ := takeTestBackup(t, root)

	// INSIDE THE CADENCE.
	var out strings.Builder
	if err := verifyRestore(t.Context(), root, root, 30*24*time.Hour, m.FinishedAt.Add(72*time.Hour), &out); err != nil {
		t.Fatalf("a three-day-old artefact was refused: %v", err)
	}
	// THE STORE COPY BY ITS ESTATE, as `crewlet backup` names it, opened.
	for _, want := range []string{"CREWLET_TRACKER_LOG", "STORE replicated",
		"opened store (replicated): integrity checked"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report never mentions %q:\n%s", want, out.String())
		}
	}

	// PAST IT.
	out.Reset()
	err := verifyRestore(t.Context(), root, root, 30*24*time.Hour, m.FinishedAt.Add(40*24*time.Hour), &out)
	if err == nil {
		t.Fatal("a forty-day-old artefact passed a thirty-day cadence — a lapsed " +
			"restore test that exits zero is a paragraph in a runbook")
	}
	if !strings.Contains(err.Error(), "replay window") {
		t.Errorf("the refusal does not say why the cadence matters: %v", err)
	}
}

// AN ARTEFACT THAT DOES NOT VERIFY FAILS THE CHECK, however new: a store copy
// damaged in place keeps its size, so only its digest tells.
func TestAnArtefactThatDoesNotVerifyFailsTheCheck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir, m, _ := takeTestBackup(t, root)
	path := filepath.Join(dir, m.Stores[0].File)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)/2] ^= 0xff
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err = verifyRestore(t.Context(), root, root, time.Hour, m.FinishedAt, &out)
	if !errors.Is(err, backup.ErrUnverified) {
		t.Fatalf("a damaged artefact = %v, want backup.ErrUnverified", err)
	}
}

// TestADirectoryWithNoManifestIsDebrisRatherThanABackup.
func TestADirectoryWithNoManifestIsDebrisRatherThanABackup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "half-finished"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := verifyRestore(t.Context(), root, root, time.Hour, time.Now().UTC(), &out)
	if err == nil {
		t.Fatal("a directory with no manifest was accepted as a backup")
	}
	if !strings.Contains(err.Error(), "debris") {
		t.Errorf("the refusal does not say what such a directory is: %v", err)
	}
}
