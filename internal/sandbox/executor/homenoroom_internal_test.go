package executor

import (
	"fmt"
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
// box's home, named, and the file given back; closed during the run, everything stays, its end and the
// next launch from that home fail saying which file and why, until a look finds the directory open again. By the home's own path and by a link to it.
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
						for who, look := range map[string]string{"its end": s.putBack(), "the next launch's clear": "che=1 chl=1; " + s.putBack()} {
							code, said := h.runs(look)
							if code == 0 || readAt(h.target) != theirs+server || len(h.kept()) != 0 || !strings.Contains(said, s.live+" was not put back: "+h.target) ||
								!strings.Contains(said, "could not be written") || !strings.Contains(said, "looked at again") {
								t.Fatalf("closed during the run, %s exited %d saying %q, the file reading %q, want all as it stood, and the file and why", who, code, said, readAt(h.target))
							}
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

// A LINK A FILE WAS SAVED OVER, ITS DIRECTORY GONE SINCE, HOLDS NO RUN UP, nor a home that shares the settings file: a text that no
// longer reads is kept beside that file then, named, the file given back, and nothing made where the directory was.
//
// Mutation, red: look for a place beside the link's path and in the box's home alone.
func TestASaveOverALinkWhoseDirectoryIsGoneStopsNoRun(t *testing.T) {
	t.Parallel()
	helper := hostNoteHelper(t)
	const own, theirs = "a = 1\n", "a = 5\nb = \n"
	const server = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.%d123456789abcdef.c2VhdA\"\n"
	for name, c := range map[string]struct {
		goes  func(h *placedHome, dir string)
		early bool // the third run starts before the second ends
	}{
		"gone":                            {goes: func(h *placedHome, dir string) { h.do(os.RemoveAll(dir)) }},
		"gone, another run starting":      {goes: func(h *placedHome, dir string) { h.do(os.RemoveAll(dir)) }, early: true},
		"gone with what it lay in":        {goes: func(h *placedHome, dir string) { h.do(os.RemoveAll(filepath.Dir(dir))) }},
		"a file in the directory's place": {goes: func(h *placedHome, dir string) { h.do(os.RemoveAll(dir)); putAt(h.t, dir, "mine\n") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: argv, root: root, own: own, target: root + "/elsewhere/tool.toml"}
				putAt(t, h.target, own)
				program := t.TempDir() + "/helper"
				writeHostProgram(t, program, helper, 0o700)
				var runs [3]homeSettings
				for i := range runs {
					box := fmt.Sprintf("box%d", i)
					h.live = fmt.Sprintf("%s/home%d/.tool/config.toml", root, i)
					linkTo(t, h.target, h.live)
					runs[i] = h.settingsOf(box, root+"/holds/"+box+"/config.toml")
					runs[i].harness, runs[i].helper = "codex", program
				}
				said := "" // by every step from the directory's going on
				does := func(cmd, what string, i int) {
					code, words := h.runs(cmd)
					if said += words; code != 0 {
						t.Fatalf("the %s of run %d exited %d saying %q", what, i+1, code, words)
					}
				}
				starts := func(i int) {
					s, p := runs[i], Paths{Home: root + "/" + runs[i].box, Box: runs[i].box}
					does(holdHomeShell(s.live, s.held, s.box, s.settle()), "hold", i)
					putAt(t, p.LaunchedSettings(), own+fmt.Sprintf(server, i))
					does(launchedStands(s, p)+"ownhome", "launch", i)
				}
				ends := func(i int) { does(runs[i].putBack(), "end", i) }
				starts(0)
				starts(1)
				h.savedOver(runs[0].live, theirs+fmt.Sprintf(server, 0))
				ends(0)
				dir := filepath.Dir(runs[0].live)
				c.goes(h, dir)
				was, _ := os.Stat(dir)
				said = ""
				if c.early {
					starts(2)
				}
				ends(1)
				if !c.early {
					if readAt(h.target) != own {
						t.Fatalf("with no run left the file reads %q, want their own; said %q", readAt(h.target), said)
					}
					starts(2)
				}
				ends(2)
				if readAt(h.target) != own {
					t.Errorf("the file reads %q, want their own; said %q", readAt(h.target), said)
				}
				beside, err := filepath.Glob(h.target + heldAside + "-*")
				if h.do(err); len(beside) != 1 || !strings.HasPrefix(readAt(beside[0]), theirs) || strings.Contains(readAt(beside[0]), "0123456789") || !strings.Contains(said, beside[0]) {
					t.Errorf("beside the file are %q, want theirs without the run's token, named; said %q", beside, said)
				}
				if is, _ := os.Stat(dir); (is == nil) != (was == nil) || is != nil && is.IsDir() {
					t.Errorf("a directory was made where theirs had gone")
				}
			})
		})
	}
}
