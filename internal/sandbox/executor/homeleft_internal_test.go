package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// leftDir makes a directory at path with one inside it cannot enter, as a run
// may leave where a record of its is kept. The locked one holds a file: rm -rf
// removes an empty directory it cannot read, but not one holding anything.
func leftDir(t *testing.T, path string) {
	t.Helper()
	putAt(t, path+"/locked/left", "")
	if err := os.Chmod(path+"/locked", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path+"/locked", 0o700) })
}

// putAt writes body at path, its directories made.
func putAt(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readAt is the file at path, "" where there is none.
func readAt(path string) string {
	raw, _ := os.ReadFile(path) //nolint:gosec // the test's own box
	return string(raw)
}

// A RECORD A RUN LEFT LOST NEVER FAILS THE NEXT LAUNCH'S CLEAR, WHICHEVER
// HARNESS KEPT IT, UNDER EVERY SHELL A BOX MAY RUN: such a record is never
// read, is removed, and the clear says what of which harness's home it leaves
// ([sandbox.HomeLeft]); nothing of the person's is taken out by a guess or
// deleted (servers stay without their names, the held copy set aside), and a
// home file kept through a link is mended through it.
//
// Mutations, each red: read a lost record; drop a kind's line; take Muse
// Code's servers from no listing; give Grok's memory switch back without the
// kept copy; mend Kimi Code by name with nothing held; delete a held copy;
// judge a live file as a record.
func TestARecordARunLeftLostNeverFailsTheClear(t *testing.T) {
	t.Parallel()
	const run = "crewlet-abc123"
	museLive := `{"mcpServers":{"home":{"command":"h"},"` + run + `":{"url":"http://e/mcp/t"}}}`
	kimiLive := `{"mcpServers":{"home":{"command":"h"},"crewlet":{"url":"http://e/mcp/t"}}}`
	grokLive := "[mcp_servers.home]\ncommand = \"h\"\n\n[mcp_servers." + run + "]\nurl = \"http://e/mcp/t\"\n\n" +
		"[memory_v2]\nenabled = true\n"
	claude := func(p Paths) checkoutHome { return ClaudeCode{}.checkoutHome(p) }
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, p Paths)
		want  []sandbox.HomeLeft
		check func(t *testing.T, p Paths)
	}{
		{name: "muse servers' record, named by its listing", plant: func(t *testing.T, p Paths) {
			putAt(t, p.MuseSettings(), museLive)
			putAt(t, p.MuseServers()+"/"+run+".json", "{}")
			leftDir(t, p.MuseServersAdded())
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.MuseSettings()); strings.Contains(got, run) || !strings.Contains(got, `"home"`) {
				t.Errorf("the home's settings are %s, want the home's server alone", got)
			}
		}},
		{name: "muse servers' record and listing", plant: func(t *testing.T, p Paths) {
			putAt(t, p.MuseSettings(), museLive)
			putAt(t, p.MuseHeldSettings(), `{"own":1}`)
			leftDir(t, p.MuseServersAdded())
		}, want: []sandbox.HomeLeft{{Harness: MuseName, What: sandbox.HomeLeftServers},
			{Harness: MuseName, What: sandbox.HomeLeftHeld}},
			check: func(t *testing.T, p Paths) {
				if got := readAt(p.MuseSettings()); !strings.Contains(got, run) {
					t.Errorf("the home's settings are %s: a server no record names was taken out", got)
				}
				if got := readAt(heldAside(p.MuseSettings())); got != `{"own":1}` {
					t.Errorf("the held copy set aside is %q, want the home's own", got)
				}
			}},
		{name: "muse held settings", plant: func(t *testing.T, p Paths) {
			putAt(t, p.MuseSettings(), museLive)
			putAt(t, p.MuseServersAdded(), run+"\n")
			leftDir(t, p.MuseHeldSettings())
		}, want: []sandbox.HomeLeft{{Harness: MuseName, What: sandbox.HomeLeftSettings}}},
		{name: "muse live settings", plant: func(t *testing.T, p Paths) {
			putAt(t, p.MuseHeldSettings(), `{"own":1}`)
			leftDir(t, p.MuseSettings())
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.MuseSettings()); got != `{"own":1}` {
				t.Errorf("the home's settings are %q, want the held copy", got)
			}
		}},
		{name: "kimi held mcp.json", plant: func(t *testing.T, p Paths) {
			putAt(t, p.KimiMCPConfig(), kimiLive)
			putAt(t, p.KimiMCPOurs(), `["crewlet"]`)
			leftDir(t, p.KimiHomeMCPConfig())
		}, want: []sandbox.HomeLeft{{Harness: KimiName, What: sandbox.HomeLeftSettings}},
			check: func(t *testing.T, p Paths) {
				if got := readAt(p.KimiMCPConfig()); strings.Contains(got, `"crewlet"`) || !strings.Contains(got, `"home"`) {
					t.Errorf("the home's mcp.json is %s, want the home's server alone", got)
				}
			}},
		{name: "kimi servers' record", plant: func(t *testing.T, p Paths) {
			putAt(t, p.KimiMCPConfig(), kimiLive)
			putAt(t, p.KimiHomeMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
			leftDir(t, p.KimiMCPOurs())
		}, want: []sandbox.HomeLeft{{Harness: KimiName, What: sandbox.HomeLeftServers},
			{Harness: KimiName, What: sandbox.HomeLeftHeld}},
			check: func(t *testing.T, p Paths) {
				if got := readAt(p.KimiMCPConfig()); got != kimiLive {
					t.Errorf("the home's mcp.json is %s: it changed with no record of the run's servers", got)
				}
				if got := readAt(heldAside(p.KimiMCPConfig())); !strings.Contains(got, `"home"`) {
					t.Errorf("the held copy set aside is %q, want the home's own", got)
				}
			}},
		{name: "kimi put back, its names left", plant: func(t *testing.T, p Paths) {
			putAt(t, p.KimiMCPConfig(), `{"mcpServers":{"github":{"command":"own"}}}`)
			putAt(t, p.KimiMCPOurs(), `["github"]`)
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.KimiMCPConfig()); got != `{"mcpServers":{"github":{"command":"own"}}}` {
				t.Errorf("the home's mcp.json is %s, want the home's own as the put-back left it", got)
			}
			if _, err := os.Lstat(p.KimiMCPOurs()); err == nil {
				t.Error("the record of the run's servers stays after the clear")
			}
		}},
		{name: "kimi names never written", plant: func(t *testing.T, p Paths) {
			putAt(t, p.KimiMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
			putAt(t, p.KimiHomeMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.KimiMCPConfig()); got != `{"mcpServers":{"home":{"command":"h"}}}` {
				t.Errorf("the home's mcp.json is %s, want it as it stood", got)
			}
		}},
		{name: "kimi mcp.json through a dotfiles link", plant: func(t *testing.T, p Paths) {
			putAt(t, p.Home+"/dotfiles/kimi/mcp.json", strings.Replace(kimiLive, `{"mcpServers":{`,
				`{"mcpServers":{"since":{"command":"s"},`, 1))
			if err := os.Symlink("dotfiles/kimi", p.KimiHome()); err != nil {
				t.Fatal(err)
			}
			putAt(t, p.KimiHomeMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
			putAt(t, p.KimiMCPOurs(), `["crewlet"]`)
		}, check: func(t *testing.T, p Paths) {
			if fi, err := os.Lstat(p.KimiHome()); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the home's link to its dotfiles is gone (%v)", err)
			}
			if got := readAt(p.Home + "/dotfiles/kimi/mcp.json"); strings.Contains(got, `"crewlet"`) ||
				!strings.Contains(got, `"home"`) || !strings.Contains(got, `"since"`) {
				t.Errorf("the dotfiles' mcp.json is %s, want the run's server out and the rest as it stood", got)
			}
		}},
		{name: "kimi live mcp.json", plant: func(t *testing.T, p Paths) {
			putAt(t, p.KimiHomeMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
			putAt(t, p.KimiMCPOurs(), `["crewlet"]`)
			leftDir(t, p.KimiMCPConfig())
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.KimiMCPConfig()); got != `{"mcpServers":{"home":{"command":"h"}}}` {
				t.Errorf("the home's mcp.json is %q, want the held copy", got)
			}
		}},
		{name: "grok kept settings", plant: func(t *testing.T, p Paths) {
			putAt(t, p.GrokConfig(), grokLive)
			putAt(t, p.GrokConfigOurs(), run+"\n")
			leftDir(t, p.GrokConfigBox())
		}, want: []sandbox.HomeLeft{{Harness: GrokName, What: sandbox.HomeLeftSettings}},
			check: func(t *testing.T, p Paths) {
				if got := readAt(p.GrokConfig()); strings.Contains(got, run) || !strings.Contains(got, "enabled = true") {
					t.Errorf("the box's settings are %s, want the run's server out and the memory switch kept", got)
				}
			}},
		{name: "grok servers' record", plant: func(t *testing.T, p Paths) {
			putAt(t, p.GrokConfig(), grokLive)
			putAt(t, p.GrokConfigBox(), "[mcp_servers.home]\ncommand = \"h\"\n")
			leftDir(t, p.GrokConfigOurs())
		}, want: []sandbox.HomeLeft{{Harness: GrokName, What: sandbox.HomeLeftServers},
			{Harness: GrokName, What: sandbox.HomeLeftHeld}},
			check: func(t *testing.T, p Paths) {
				if got := readAt(p.GrokConfig()); !strings.Contains(got, run) {
					t.Errorf("the box's settings are %s: a server no record names was taken out", got)
				}
				if got := readAt(heldAside(p.GrokConfig())); !strings.Contains(got, "mcp_servers.home") {
					t.Errorf("the kept copy set aside is %q, want the box's own", got)
				}
			}},
		{name: "grok live settings", plant: func(t *testing.T, p Paths) {
			putAt(t, p.GrokConfigBox(), "model = \"m\"\n")
			putAt(t, p.GrokConfigOurs(), run+"\n")
			leftDir(t, p.GrokConfig())
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.GrokConfig()); got != "model = \"m\"\n" {
				t.Errorf("the box's settings are %q, want the kept copy", got)
			}
		}},
		{name: "codex held config", plant: func(t *testing.T, p Paths) { leftDir(t, p.CodexHomeConfig()) },
			want: []sandbox.HomeLeft{{Harness: CodexName, What: sandbox.HomeLeftSettings}}},
		{name: "codex none marker", plant: func(t *testing.T, p Paths) { leftDir(t, p.CodexHomeConfig()+heldNone) },
			want: []sandbox.HomeLeft{{Harness: CodexName, What: sandbox.HomeLeftSettings}}},
		{name: "codex link marker", plant: func(t *testing.T, p Paths) { leftDir(t, p.CodexHomeConfig()+heldLink) },
			want: []sandbox.HomeLeft{{Harness: CodexName, What: sandbox.HomeLeftSettings}}},
		{name: "codex copy part made", plant: func(t *testing.T, p Paths) {
			putAt(t, p.CodexHomeConfig(), "own = 1\n")
			putAt(t, p.CodexLiveConfig(), "run's = 1\n")
			leftDir(t, p.CodexHomeConfig()+heldPart)
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.CodexLiveConfig()); got != "own = 1\n" {
				t.Errorf("Codex's config is %q, want the held copy", got)
			}
		}},
		{name: "codex live config", plant: func(t *testing.T, p Paths) {
			putAt(t, p.CodexHomeConfig(), "own = 1\n")
			leftDir(t, p.CodexLiveConfig())
		}, check: func(t *testing.T, p Paths) {
			if got := readAt(p.CodexLiveConfig()); got != "own = 1\n" {
				t.Errorf("Codex's config is %q, want the held copy", got)
			}
		}},
		{name: "claude held instructions", plant: func(t *testing.T, p Paths) { leftDir(t, claude(p).held) },
			want: []sandbox.HomeLeft{{Harness: ClaudeCodeName, What: sandbox.HomeLeftInstructions}}},
		{name: "claude copied skills' list", plant: func(t *testing.T, p Paths) { leftDir(t, claude(p).copied) },
			want: []sandbox.HomeLeft{{Harness: ClaudeCodeName, What: sandbox.HomeLeftSkills}}},
		{name: "claude skip log", plant: func(t *testing.T, p Paths) { leftDir(t, claude(p).skipped()) }},
		{name: "claude staging", plant: func(t *testing.T, p Paths) { leftDir(t, claude(p).staging()) }},
		{name: "claude state closed", plant: func(t *testing.T, p Paths) {
			putAt(t, claude(p).held+heldNone, "")
			putAt(t, claude(p).state+"/gate.json", "{}")
			if err := os.Chmod(claude(p).state, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(claude(p).state, 0o700) })
		}},
		{name: "claude state's lock a fifo", plant: func(t *testing.T, p Paths) {
			if err := os.MkdirAll(claude(p).state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(claude(p).state+"/lock", 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					r, local, _ := memoryBox(t)
					box := underShellBox{Sandbox: local, argv: sh.argv}
					p := PathsFor(box)
					c.plant(t, p)
					left, err := r.ClearArtifacts(t.Context(), box)
					if err != nil {
						t.Fatalf("the clear failed on what the run left: %v", err)
					}
					if !slices.Equal(left, c.want) {
						t.Errorf("the clear says it left %v, want %v", left, c.want)
					}
					if c.check != nil {
						c.check(t, p)
					}
				})
			}
		})
	}
}

// shellHere is a shell a box's image may run its scripts under, by its argv
// before -c.
type shellHere struct {
	name string
	argv []string
}

// boxShellsHere is every shell a box may run (sh, dash, bash, mksh and
// busybox's), each found through prereqtest.
func boxShellsHere(t *testing.T) []shellHere {
	t.Helper()
	var out []shellHere
	for _, name := range []string{"sh", "dash", "bash", "mksh", "busybox"} {
		argv := []string{prereqtest.OnPath(t, name, "a box's image may run its scripts under it",
			"install "+name+", as ci.yml does")}
		if name == "busybox" {
			argv = append(argv, "sh")
		}
		out = append(out, shellHere{name: name, argv: argv})
	}
	return out
}

// underShellBox is a box that runs every command it is handed under the shell argv
// names.
type underShellBox struct {
	sandbox.Sandbox

	argv []string
}

func (b underShellBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	words := make([]string, 0, len(b.argv)+2)
	for _, a := range b.argv {
		words = append(words, shellword.Quote(a))
	}
	return b.Sandbox.Exec(ctx, strings.Join(append(words, "-c", shellword.Quote(cmd)), " "), opts)
}

// A PUT-BACK THAT FAILS FOR ANY OTHER REASON STILL FAILS THE CLEAR: only what
// a run can leave in a record's place reads as lost, so a held copy that will
// not go back over the home's file (here a directory of the home's the box's
// user cannot write) keeps the clear from starting a run beside it.
//
// Mutation: let a failed put-back's step pass, and this goes red.
func TestAPutBackThatFailsOtherwiseFailsTheClear(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	p := PathsFor(box)
	putAt(t, p.CodexHomeConfig(), "own = 1\n")
	dir := filepath.Dir(p.CodexLiveConfig())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := r.ClearArtifacts(t.Context(), box); err == nil {
		t.Error("the clear passed with the home's Codex config not put back")
	}
}

// A HOME FILE THE CLEAR CANNOT LOOK AT FAILS IT: a live file under a closed
// directory is neither absent nor the run's, so the clear refuses to mend
// rather than drop the held copy as if the home had none.
//
// Mutation: let shapesOf read what it cannot look at as absent, and this goes
// red.
func TestAHomeFileTheClearCannotLookAtFailsIt(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	p := PathsFor(box)
	putAt(t, p.KimiMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
	putAt(t, p.KimiHomeMCPConfig(), `{"mcpServers":{"home":{"command":"h"}}}`)
	putAt(t, p.KimiMCPOurs(), `["crewlet"]`)
	if err := os.Chmod(p.KimiHome(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p.KimiHome(), 0o700) })
	if _, err := r.ClearArtifacts(t.Context(), box); err == nil || !strings.Contains(err.Error(), "cannot be looked at") {
		t.Errorf("the clear answered %v with the home's Kimi Code mcp.json out of its sight, want that it "+
			"cannot be looked at", err)
	}
	if got := readAt(p.KimiHomeMCPConfig()); got == "" {
		t.Error("the held copy is gone after a clear that could not look at the home's file")
	}
}

// A HOME FILE KEPT THROUGH A LINK IS WRITTEN THROUGH IT: where the box says
// the home's file or a directory above it is a link (a dotfiles checkout),
// writeHome stages the body in the work directory and has the box's shell
// write it through the link, since a box's WriteFile renames a staged copy
// over the path and would put a plain file where the link stood; elsewhere it
// is the box's write. A direct box resolves a link inside its home itself, so
// only a box that answers the look can hold this.
//
// Mutation: write a linked file with the box's WriteFile, and this goes red.
func TestAHomeFileKeptThroughALinkIsWrittenThroughIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, look string
		through    bool
	}{{"a link", "link\n", true}, {"a plain file", "", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			box := sandbox.NewFakeSandbox("box-1")
			box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
				if strings.HasPrefix(cmd, "if [ -L ") {
					return sandbox.ExecResult{Stdout: tc.look}, nil
				}
				return sandbox.ExecResult{}, nil
			}
			p := PathsFor(box)
			live := p.KimiMCPConfig()
			if err := writeHome(t.Context(), box, p, live, []byte("body")); err != nil {
				t.Fatalf("writeHome: %v", err)
			}
			wrote, _ := box.ReadFile(t.Context(), live)
			var shell bool
			for _, e := range box.Execs() {
				shell = shell || !strings.HasPrefix(e.Command, "if [ -L ") && strings.Contains(e.Command, shellword.Quote(live))
			}
			if tc.through && (wrote != nil || !shell) {
				t.Errorf("through a link the box wrote %q at the path, and its shell wrote through it: %v; "+
					"want only the shell's write", wrote, shell)
			}
			if !tc.through && (string(wrote) != "body" || shell) {
				t.Errorf("a plain file holds %q, written by the shell: %v; want the box's write", wrote, shell)
			}
		})
	}
}

// EVERY RUNNER A CLEAR CAN NAME FITS THE RECORD, AND EVERY PAIR IT CAN LEAVE
// IS PLACED: the runners the executor registers are within
// sandbox.HomeLeftHarnessesMax, each name within its bound, and a harness that
// mends or puts back a home names itself and the file each kind it can leave
// is in, for the note a person reads ([homeLeftNotes]).
//
// Mutation: drop a homeLeaver, or a kind from one, and this goes red.
func TestEveryPairAClearCanLeaveIsPlaced(t *testing.T) {
	t.Parallel()
	p := PathsFor(sandbox.NewFakeSandbox("box-1"))
	if n := len(Registered()); n > sandbox.HomeLeftHarnessesMax {
		t.Errorf("%d runners are registered, past the %d a record names", n, sandbox.HomeLeftHarnessesMax)
	}
	for _, h := range Registered() {
		if len(h.Name()) > sandbox.HomeLeftHarnessMaxBytes {
			t.Errorf("%s is past the %d bytes a record names a runner in", h.Name(), sandbox.HomeLeftHarnessMaxBytes)
		}
		var can []sandbox.HomeLeftKind
		if _, ok := h.(homeMender); ok {
			can = append(can, sandbox.HomeLeftServers, sandbox.HomeLeftSettings, sandbox.HomeLeftHeld)
		}
		if k, ok := h.(homeKeeper); ok {
			restore := k.homeRestore(p)
			for _, kind := range sandbox.HomeLeftKinds {
				if strings.Contains(restore, homeLeftMark+string(kind)) {
					can = append(can, kind)
				}
			}
		}
		for _, kind := range can {
			l, ok := h.(homeLeaver)
			if !ok {
				t.Errorf("%s can leave %s and places nothing", h.Name(), kind)
				continue
			}
			if title, at, placed := l.homeLeft(p, kind); !placed || title == "" || at == "" {
				t.Errorf("%s does not place the %s it can leave", h.Name(), kind)
			}
		}
	}
}

// WHAT A CLEAR LEFT IN A HOME IS THE RUN'S FIRST WORDS: Collect puts one note
// for each pair the launch's clear left ([sandbox.RunHandle.HomeLeft]) ahead
// of the transcript, naming the harness and the file to check, and the
// notes' wording names every kind's place.
//
// Mutation: drop the notes from Collect, or place a kind nowhere, and this
// goes red.
func TestWhatAClearLeftInAHomeIsTheRunsFirstWords(t *testing.T) {
	t.Parallel()
	b := sandbox.NewFakeSandbox("box-1")
	p := PathsFor(b)
	b.Put(p.ExitCode(), "1")
	b.Put(p.Err(), "the run's own words\n")
	left := []sandbox.HomeLeft{{Harness: KimiName, What: sandbox.HomeLeftServers},
		{Harness: ClaudeCodeName, What: sandbox.HomeLeftSkills}}
	res, err := NewClaudeCode().Collect(t.Context(), b, sandbox.RunHandle{HomeLeft: left}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	lines := strings.Split(res.Transcript, "\n")
	if len(lines) < 3 || !strings.Contains(lines[0], p.KimiMCPConfig()) ||
		!strings.Contains(lines[1], ClaudeCode{}.checkoutHome(p).skills) ||
		!strings.Contains(res.Transcript, "the run's own words") {
		t.Errorf("the transcript is %q, want a note naming each place first, then the run's", res.Transcript)
	}
}

// A KEPT BOX FORGETS ITS SESSIONS PAST A RECORD A RUN LEFT LOST: the keep's
// clear has no launch to carry the note in, so it logs what it left and goes
// on, the record removed.
//
// Mutation: return an error for a pair the clear left, and this goes red.
func TestAKeptBoxForgetsPastARecordARunLeftLost(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	p := PathsFor(box)
	leftDir(t, p.CodexHomeConfig())
	if err := r.ForgetSessions(t.Context(), box); err != nil {
		t.Fatalf("ForgetSessions failed on a lost record: %v", err)
	}
	if _, err := os.Lstat(p.CodexHomeConfig()); !os.IsNotExist(err) {
		t.Errorf("the lost record stayed after the keep: %v", err)
	}
}

// NOTHING A RUN LOCKED HIDES THE BASE: a continued run reads what its
// session had spent from the job before's result before the clear opens the
// work directory, so it opens the directory and the result first; read
// through either at mode 0000, the base would be lost and the session's whole
// spend charged again.
//
// Mutation: drop either open from baseResult, and a case goes red.
func TestNothingARunLockedHidesTheBase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		locked func(p Paths, result string) string
	}{
		{"the work directory", func(p Paths, _ string) string { return p.WorkDir() }},
		{"the result", func(_ Paths, result string) string { return result }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			p := PathsFor(box)
			const session = "5e55f1d0-0000-4000-8000-00000000c1a0"
			line := `{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"` +
				session + `","num_turns":3,"total_cost_usd":1,"usage":{"input_tokens":100,"output_tokens":10}}`
			putAt(t, r.harness.Output(p).Result, line)
			locked := c.locked(p, r.harness.Output(p).Result)
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
			base, err := r.baseResult(t.Context(), box, p, sandbox.RunRequest{Brief: "b", Resume: session})
			if err != nil || string(base) != line {
				t.Errorf("the base read through %s at mode 0000 is %q (%v), want the job before's result", c.name,
					base, err)
			}
		})
	}
}

// A DIRECTORY A RUN LEFT WHERE OPENCODE'S POINT IS READ BREAKS NO READ: the
// read's answers directory, left by a run with one inside it the box cannot
// enter, is removed whole by the clear the read starts with, so the read
// answers rather than every one reading as unread (exit 70).
//
// Mutation: start the read with a plain `rm -rf`, and this goes red.
func TestADirectoryARunLeftWhereOpenCodesPointIsReadBreaksNoRead(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir()}
	leftDir(t, p.OpenCodePoint())
	script := openCodePointScript(p, p.OpenCodePoint(), "")
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	cmd := exec.Command(sh, "-c", script)
	cmd.Dir, cmd.Env = p.Home, []string{"HOME=" + p.Home, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the read failed on what the run left: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "status models") {
		t.Errorf("the read asked nothing past what the run left:\n%s", out)
	}
}
