package sandbox_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A BOX WHOSE HOME IS FIXED HAS ITS HOME THERE, AND IS THE ONLY ONE: a command
// naming the path reaches the files the backend writes, a second box is
// refused rather than sharing the first one's files, and a fixed home is only
// a clean absolute path of the direct cell.
//
// Mutation: keep the home under the box root, or allow a second box, and this
// fails.
func TestABoxWhoseHomeIsFixedHasItThereAndIsTheOnlyOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: filepath.Join(dir, "state"),
		Home: home})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	ctx := t.Context()
	box, err := local.Create(ctx, sandbox.Spec{Placement: sandbox.Direct, TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if box.Home() != home {
		t.Errorf("home %q, want %q", box.Home(), home)
	}
	if err := box.WriteFile(ctx, home+"/note", []byte("here")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if res, err := box.Exec(ctx, "cat "+home+"/note", sandbox.ExecOptions{}); err != nil || res.Stdout != "here" {
		t.Errorf("a command naming the home = %+v, %v; want the file the backend wrote", res, err)
	}
	if _, err := local.Create(ctx, sandbox.Spec{Placement: sandbox.Direct, TurnID: "turn-2"}); err == nil ||
		!strings.Contains(err.Error(), "already holds a box") {
		t.Errorf("a second box = %v, want it refused", err)
	}
	for _, opts := range []sandbox.LocalOptions{
		{Placement: sandbox.Container, Image: "box:1", StateDir: dir, Home: home},
		{Placement: sandbox.Direct, StateDir: dir, Home: "relative/home"},
		{Placement: sandbox.Direct, StateDir: dir, Home: home + "/../home"},
	} {
		if _, err := sandbox.NewLocal(opts); err == nil || !strings.Contains(err.Error(), "fixed path") {
			t.Errorf("NewLocal(%+v) = %v, want the fixed home refused", opts, err)
		}
	}
}
