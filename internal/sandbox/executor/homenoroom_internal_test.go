package executor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
)

// A SETTINGS FILE THAT NO LONGER READS STAYS AS IT IS WHILE NOTHING ELSE CAN HOLD ITS TEXT: a run's end on a full disk
// changes nothing and says which file and why, the script around it ending as it would have; a launch's clear fails over it,
// saying the same, for as long as there is no room, and with room again keeps the text beside the file and gives that back.
//
// Mutations, each red: give the file back wherever its text could not be kept; let the launch go on over it.
func TestAChangedTextWithNoRoomIsLeftForTheNextLaunch(t *testing.T) {
	t.Parallel()
	helper := hostNoteHelper(t)
	const own, server = "a = 1\n", "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		path, program := root+"/home/.tool/config.toml", t.TempDir()+"/helper"
		h := &placedHome{t: t, argv: argv, root: root, own: own, target: path}
		s := h.settingsOf("box", root+"/holds/config.toml")
		s.harness, s.helper, s.live = "codex", program, path
		p := Paths{Home: root + "/box", Box: "box"}
		putAt(t, path, own)
		// The disk is full for the helper alone, so that no step before it fails: what it writes ends after a block.
		writeHostProgram(t, program+".real", helper, 0o700)
		room := func(full bool) {
			var limit string
			if full {
				limit = noRoom
			}
			writeHostProgram(t, program, []byte("#!/bin/sh\n"+limit+"exec "+program+".real \"$@\"\n"), 0o700)
		}
		room(false)
		h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
		putAt(t, p.LaunchedSettings(), own+server)
		h.runsWhole(launchedStands(s, p) + "ownhome")
		theirs := own + "# " + strings.Repeat("of mine ", 512) + "\nb = \n"
		changed := theirs + server
		h.savedOver(path, changed)

		room(true)
		code, said := h.runs("trap '" + strings.ReplaceAll(s.putBack(), "'", `'\''`) + "' EXIT; exit 7")
		if code != 7 || readAt(path) != changed || len(h.kept()) != 0 || !strings.Contains(said, path+" was not put back: "+path+heldAside) || !strings.Contains(said, "too large") {
			t.Fatalf("ended with no room, it exited %d saying %q, the file reading %d bytes, kept %d, want 7, all as it stood, and the file and why", code, said, len(readAt(path)), len(h.kept()))
		}
		if code, said = h.runs("che=1 chl=1; " + s.putBack()); code == 0 || readAt(path) != changed || len(h.kept()) != 0 ||
			!strings.Contains(said, path+" was not put back: "+path+heldAside) || !strings.Contains(said, "too large") {
			t.Fatalf("a launch's clear with no room exited %d saying %q, the file reading %d bytes, kept %d, want it to fail, all as it stood, and the file and why", code, said, len(readAt(path)), len(h.kept()))
		}
		room(false)
		if code, said = h.runs("che=1 chl=1; " + s.putBack()); code != 0 || readAt(path) != own {
			t.Fatalf("the clear with room again exited %d saying %q, the file reading %q, want their own back", code, said, readAt(path))
		}
		for text, at := range h.kept() {
			if !strings.HasPrefix(text, theirs) || strings.Contains(text, "0123456789") || !strings.Contains(said, at) {
				t.Errorf("%s holds %d bytes, want all of theirs, none of the run's, and named; said %q", at, len(text), said)
			}
		}
		if len(h.kept()) != 1 {
			t.Errorf("kept %d files, want one", len(h.kept()))
		}
	})
}

// hostNoteHelper is the note helper for the machine the suite runs on.
func hostNoteHelper(t *testing.T) []byte {
	t.Helper()
	helper, err := noteHelperBinary(helperbuild.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	return helper
}

// A SETTINGS FILE IN A DIRECTORY THAT TAKES NO NEW FILE: closed as the run began, a text that no longer reads is kept in the
// box's home, named, and the file given back; closed during the run, everything stays, and the log says which file and why,
// until a look finds the directory open again. By the home's own path and by a link to it.
//
// Mutation, red: look for a place beside the file alone.
func TestAChangedTextInAClosedDirectoryIsKeptInTheHomeOrLeft(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	helper := hostNoteHelper(t)
	const own, theirs = "a = 1\n", "a = 5\nb = \n"
	const server = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	for name, at := range map[string]string{"its own path": "/home/.tool/config.toml", "a link": "/elsewhere/tool.toml"} {
		for _, during := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", closed before the run", true: ", closed during it"}[during], func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + at, live: root + "/home/.tool/config.toml"}
					s := h.settingsOf("box", root+"/holds/config.toml")
					s.harness, s.helper = "codex", t.TempDir()+"/helper"
					p := Paths{Home: root + "/box", Box: "box"}
					writeHostProgram(t, s.helper, helper, 0o700)
					putAt(t, h.target, own)
					if h.target != h.live {
						linkTo(t, h.target, h.live)
					}
					dir := filepath.Dir(h.target)
					mode := func(m os.FileMode) { h.do(os.Chmod(dir, m)) }
					t.Cleanup(func() { mode(0o700) })
					if !during {
						mode(0o500)
					}
					h.runsWhole(holdHomeShell(s.live, s.held, s.box, s.settle()))
					putAt(t, p.LaunchedSettings(), own+server)
					h.runsWhole(launchedStands(s, p) + "ownhome")
					putAt(t, h.target, theirs+server)
					if during {
						mode(0o500)
						code, said := h.runs(s.putBack())
						if code == 0 || readAt(h.target) != theirs+server || len(h.kept()) != 0 || !strings.Contains(said, s.live+" was not put back: "+h.target) ||
							!strings.Contains(said, "could not be written") || !strings.Contains(said, "looked at again") {
							t.Fatalf("closed during the run, its end exited %d saying %q, the file reading %q, want all as it stood, and the file and why", code, said, readAt(h.target))
						}
						mode(0o700)
					}
					code, said := h.runs(s.putBack())
					if code != 0 || readAt(h.target) != own || len(h.kept()) != 1 {
						t.Fatalf("the look exited %d saying %q, the file reading %q, kept %d, want their own back and one text kept", code, said, readAt(h.target), len(h.kept()))
					}
					for text, kept := range h.kept() {
						if !strings.HasPrefix(text, theirs) || strings.Contains(text, "0123456789") || !strings.Contains(said, kept) ||
							strings.HasPrefix(kept, s.held) == during || strings.Contains(said, "until this box is removed") == during {
							t.Errorf("%s holds %q, want theirs without the run's token, in the box's home %v, and named; said %q", kept, text, !during, said)
						}
					}
				})
			})
		}
	}
}
