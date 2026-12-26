//go:build unix

package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodestart"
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
	sweep := jobNamed(t, e.maintenanceJobs(), "sandbox_host_boxes").Run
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

// A NODE TENDS THE BOXES OF A CELL ITS COMPANY NO LONGER RUNS, the company with no
// providers.sandbox included: its poll takes the box of a run no row names, its sweep
// the one that names nothing, and another engine's stays. A box root that cannot be
// read stops no start: the node says so, and its next sweep takes up what is there.
//
// NOT PARALLEL: it sets the box root's variable and reads the process's log.
//
// Mutations, each red: look for left boxes only where a runtime is up; refuse the start
// for a root that does not list; look for them at the start alone; never reap in the
// sweep.
func TestANodeTendsTheBoxesOfACellItsCompanyDropped(t *testing.T) {
	logs := &syncBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	company := `
name: Nimbus
roles:
  - name: Founder
    handle: founder
    kind: human
`
	cellOf := func(t *testing.T, root string, id uuid.UUID) *sandbox.Local {
		t.Helper()
		cell, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: root,
			Engine: func() (uuid.UUID, error) { return id, nil }})
		if err != nil {
			t.Fatal(err)
		}
		return cell
	}
	boxIn := func(t *testing.T, root string, id uuid.UUID, spec sandbox.Spec) string {
		t.Helper()
		box, err := cellOf(t, root, id).Create(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { box.Close(context.Background()) })
		return filepath.Join(root, "boxes", box.ID())
	}
	lies := func(path string) bool { _, err := os.Stat(path); return err == nil }
	// The id the node's last engine drew, before this one starts.
	idOf := func(t *testing.T, o *Options) uuid.UUID {
		t.Helper()
		id, _, err := nodestart.Beside(o.Bootstrap.Store.Path).EngineID()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	t.Run("left before the start", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv(sandbox.BoxRootEnv, root)
		var run, crashed, theirs string
		e := newSandboxNodeWith(t, parseCompany(t, company), func(o *Options) {
			id := idOf(t, o)
			theirs = boxIn(t, root, uuid.New(), sandbox.Spec{TurnID: "t-theirs"})
			run = boxIn(t, root, id, sandbox.Spec{TurnID: "t-gone"})
			crashed = boxIn(t, root, id, sandbox.Spec{})
		})
		old := time.Now().Add(-2 * sandbox.DefaultHostGrace)
		for _, at := range []string{crashed, filepath.Join(crashed, "records", "alive")} {
			if err := os.Chtimes(at, old, old); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		if err := e.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitUntil(t, 30*time.Second, "the box of a run no row names to go", func() bool { return !lies(run) })
		if _, err := jobNamed(t, e.maintenanceJobs(), "sandbox_host_boxes").Run(t.Context(), time.Now(), time.Time{}); err != nil {
			t.Fatal(err)
		}
		if lies(crashed) {
			t.Error("the box a crash left with no run outlived the node's sweep")
		}
		if !lies(theirs) {
			t.Error("another engine's box went")
		}
	})

	t.Run("a root that cannot be read", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv(sandbox.BoxRootEnv, root)
		boxes := filepath.Join(root, "boxes")
		if err := os.WriteFile(boxes, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var id uuid.UUID
		e := newSandboxNodeWith(t, parseCompany(t, company), func(o *Options) { id = idOf(t, o) })
		if err := e.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if !strings.Contains(logs.String(), "sandbox_left_boxes_unread") {
			t.Error("the node did not say that it could not read its box root")
		}
		sweep := jobNamed(t, e.maintenanceJobs(), "sandbox_host_boxes").Run
		if _, err := sweep(t.Context(), time.Now(), time.Time{}); err == nil {
			t.Error("a sweep of a root that does not list answered no error")
		}
		if err := os.Remove(boxes); err != nil {
			t.Fatal(err)
		}
		run := boxIn(t, root, id, sandbox.Spec{TurnID: "t-gone"})
		if _, err := sweep(t.Context(), time.Now(), time.Time{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 30*time.Second, "the box to go once the root reads", func() bool { return !lies(run) })
	})
}
