package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// takeTestBackup boots a node, takes a backup of it into a new directory under
// root through the engine's own wiring, stops the node, and answers the
// directory and its manifest.
func takeTestBackup(t *testing.T, root string) (string, backup.Manifest) {
	t.Helper()
	e := testEngine(t)
	svc, err := backup.New(e.BackupOptions())
	if err != nil {
		t.Fatalf("backup.New: %v", err)
	}
	dir := filepath.Join(root, "nightly")
	m, err := svc.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("take a backup: %v", err)
	}
	e.Stop(context.Background())
	return dir, m
}

// freshNodeConfig writes the Tier A of a node that has never run: its store
// and broker directories name nothing yet.
func freshNodeConfig(t *testing.T) (path, storePath string) {
	t.Helper()
	dir := brokertest.TempDir(t)
	storePath = filepath.Join(dir, "crewlet.db")
	body := fmt.Sprintf("node:\n  id: restored\nstore:\n  path: %s\n", storePath) +
		fixtureStream(dir) + fixtureKeyring
	path = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}
	return path, storePath
}

// `crewlet restore` NAMES WHAT IT NEEDS: the backup to restore.
func TestRestoreNeedsTheBackupDirectory(t *testing.T) {
	t.Parallel()
	cfg, _ := freshNodeConfig(t)
	_, stderr, err := cli(t, "restore", cfg)
	if err == nil || !strings.Contains(err.Error(), "-from") || !strings.Contains(stderr, "usage:") {
		t.Fatalf("restore with no backup = %v (%q), want a refusal naming -from", err, stderr)
	}
}

// `crewlet restore` VERIFIES, THEN RESTORES, THEN REFUSES TO RESTORE AGAIN: the
// dry run reports and writes nothing, the restore puts the store back and says
// what to do next, and a second restore onto the node it filled is refused,
// naming -force.
func TestRestoreDryRunsRestoresAndRefusesANodeThatHoldsACompany(t *testing.T) {
	t.Parallel()
	dir, m := takeTestBackup(t, t.TempDir())
	cfg, storePath := freshNodeConfig(t)

	stdout, _, err := cli(t, "restore", cfg, "-from", dir, "-dry-run")
	if err != nil {
		t.Fatalf("restore -dry-run: %v", err)
	}
	for _, want := range []string{"verified store (node)", "verified store (replicated)",
		fmt.Sprintf("verified %d stream snapshots", len(m.Streams)), "The backup verifies"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the dry run never says %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Fatalf("the dry run wrote %s (%v)", storePath, err)
	}

	stdout, _, err = cli(t, "restore", cfg, "-from", dir)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, want := range []string{"restored store (node)", "restored stream", "Restored",
		"crewlet iam invalidate-all"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the restore never says %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(storePath); err != nil {
		t.Fatalf("the restore put no store file at %s: %v", storePath, err)
	}

	_, _, err = cli(t, "restore", cfg, "-from", dir)
	if err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("a second restore onto the node = %v, want a refusal naming -force", err)
	}
}
