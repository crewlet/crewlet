//go:build unix

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A NODE MAKES ITS BOXES IN ITS ENGINE'S NAME AND SAYS THE ONES IT LEAVES: as it
// starts, and with its sweep once a day has passed. Beside an id drawn at this start
// they are said as boxes that may be its own from before.
//
// NOT PARALLEL: it reads the process's log.
//
// Mutations, each red: build the cells with no engine; wait for the first sweep; give
// the sweep no such job; never tell that the id is new.
func TestANodeSaysTheBoxesItLeavesOnItsHost(t *testing.T) {
	logs := &syncBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	root := t.TempDir()
	before := uuid.New()
	old, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: root,
		Engine: func() (uuid.UUID, error) { return before, nil }})
	if err != nil {
		t.Fatal(err)
	}
	left, err := old.Create(t.Context(), sandbox.Spec{TurnID: "t-before"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { left.Close(context.Background()) })

	e := newSandboxNode(t, parseCompany(t, fmt.Sprintf(`
name: Nimbus
providers:
  sandbox:
    local: {state_dir: %q}
    default_run_in: direct
roles:
  - name: Founder
    handle: founder
    kind: human
`, root)))
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	said := func(when string, want int) {
		t.Helper()
		got := 0
		for line := range strings.Lines(logs.String()) {
			if !strings.Contains(line, "sandbox_boxes_of_another_engine") {
				continue
			}
			got++
			if !strings.Contains(line, before.String()) || !strings.Contains(line, "drew its engine id at this start") {
				t.Errorf("%s it says %s", when, line)
			}
		}
		if got != want {
			t.Errorf("%s the box of another engine was said %d times, want %d", when, got, want)
		}
	}
	said("once the node started,", 1)
	sweep := jobNamed(t, e.maintenanceJobs(), "sandbox_boxes_left").Run
	if _, err := sweep(t.Context(), time.Now().Add(25*time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}
	said("a day later", 2)

	id, err := e.boxOwner.host.id()
	if err != nil || id == uuid.Nil {
		t.Fatalf("the engine goes by %v, %v", id, err)
	}
	cell, err := e.sandboxManager().Provider(sandbox.Direct)
	if err != nil {
		t.Fatal(err)
	}
	box, err := cell.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(context.Background()) })
	made, err := os.ReadFile(filepath.Join(root, "boxes", box.ID(), "records", "maker.json"))
	if err != nil || !strings.Contains(string(made), id.String()) {
		t.Errorf("a box of the node records %s, %v; want engine %v", made, err, id)
	}
}
