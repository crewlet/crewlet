package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A WALK UP ENDS AT "/" OR ".", each step the directory the last was in, under every shell a
// box may have and with no program started.
//
// Mutations, each red: leave a slash at the path's end, before the step or after it; take ""
// for the root's directory; take a bare name for its own directory.
func TestADirectoryIsFoundInTheShellItself(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for of, want := range map[string]string{
			"/a/b/c": "/a/b", "/a/b/": "/a", "/a//b": "/a", "/a": "/", "/a/": "/", "//a": "/", "/": "/", "//": "/",
			"a": ".", "a/b": "a", ".": ".", "/a b/*/c": "/a b/*", "/a/\xff": "/a", "/a\nb/c": "/a\nb", "/-n/!": "/-n",
		} {
			code, out, said := saidUnder(t, argv, "", "PATH=/none; "+dirUp+"dirup "+shellword.Quote(of)+`; echo "$dru|"`)
			if code != 0 || out != want+"|\n" {
				t.Errorf("dirup %q = %q (exit %d, %q), want %q", of, out, code, said, want)
			}
		}
	})
}

// EVERY WALK UP ENDS IN A BOX THAT CAN START NO dirname, and has found all it would with one:
// the directories a gate makes again for the home's file, the checkout above a start directory, the `.mcp.json` files Muse Code reads and its guard names, and the
// directories OpenCode reads plugins from. Under every sh a box may have, each held to two
// seconds of processor time, which a walk without an end uses up.
//
// Mutation: ask dirname for the next directory in any of the five, and its row goes red.
func TestEveryWalkUpEndsWithoutDirname(t *testing.T) {
	t.Parallel()
	const without = "ulimit -t 2; dirname() { return 1; }; "
	underEveryShell(t, func(t *testing.T, argv []string) {
		run := func(t *testing.T, dir, script string) (out, said string) {
			t.Helper()
			code, out, said := saidUnder(t, argv, "", without+"cd "+shellword.Quote(dir)+" || exit 1\n"+script)
			if code != 0 {
				t.Fatalf("the script ended with %d, saying %q", code, said)
			}
			return out, said
		}
		// A start directory two below its repository's root, a `.mcp.json` in each and above.
		nested := func(t *testing.T) (repo, start string) {
			t.Helper()
			top, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			repo = top + "/repo"
			start = repo + "/mid/start"
			if err = os.MkdirAll(start, 0o700); err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(repo+"/.git", 0o700); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{top, repo, repo + "/mid", start} {
				putAt(t, dir+"/.mcp.json", "{}")
			}
			return repo, start
		}
		t.Run("a home's file in directories made again", func(t *testing.T) {
			t.Parallel()
			h, agent, work := candidateHome(t, []string{"AGENTS.md"})
			live := agent + "/made/for it/AGENTS.md"
			h.agents = []string{live}
			// What the hold made is gone again before the gate writes.
			run(t, work, h.prepare()+"rm -rf "+shellword.Quote(agent+"/made")+"\n"+h.compose())
			if got := readAt(live); !strings.Contains(got, "REPO\n") {
				t.Errorf("the gate wrote %q, want the repository's section", got)
			}
		})
		t.Run("the checkout above a start directory", func(t *testing.T) {
			t.Parallel()
			repo, start := nested(t)
			reads := memoryReads{Version: "echo 1", Settings: func(Paths) []memorySettingsFile { return nil }}
			out, _ := run(t, start, memoryFactsCommand(Paths{Home: t.TempDir()}, start, reads, ":"))
			if !strings.Contains(out, "\x00G"+repo+"\x00") {
				t.Errorf("the facts read %q, want the checkout %s", out, repo)
			}
		})
		t.Run("the files Muse Code reads servers from", func(t *testing.T) {
			t.Parallel()
			repo, start := nested(t)
			out, _ := run(t, start, "git() { echo "+shellword.Quote(repo)+"; }\n"+museProjectFiles)
			if want := start + "/.mcp.json\n" + repo + "/mid/.mcp.json\n" + repo + "/.mcp.json\n"; out != want {
				t.Errorf("the files read %q, want %q", out, want)
			}
		})
		t.Run("the files Muse Code's guard names", func(t *testing.T) {
			t.Parallel()
			repo, start := nested(t)
			p := Paths{Home: t.TempDir()}
			session := p.MuseSessions() + "/2026/12/26/sess"
			if err := os.MkdirAll(session, 0o700); err != nil {
				t.Fatal(err)
			}
			putAt(t, p.MuseServersAdded(), "crewlet-abcdef\n")
			_, said := run(t, start, "git() { echo "+shellword.Quote(repo)+"; }; muse() { :; }; end() { :; }; s=sess endhalted= harness=$$\n"+
				museGuard(p, []string{"crewlet"})+
				`printf '%s\n' '{"kind":"model_request_configured"}' > `+shellword.Quote(session+"/session.jsonl")+"\nmuseguard\n")
			if want := start + "/.mcp.json, " + repo + "/mid/.mcp.json, " + repo + "/.mcp.json"; !strings.Contains(said, want) {
				t.Errorf("the guard said %q, want it to name %s", said, want)
			}
		})
		t.Run("the directories OpenCode reads plugins from", func(t *testing.T) {
			t.Parallel()
			repo, start := nested(t)
			p := Paths{Home: t.TempDir()}
			if err := os.MkdirAll(p.BinDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := programtest.WriteFile(p.BinDir()+"/opencode", []byte(`#!/bin/sh
case "$1" in
serve) trap 'exit 0' TERM
  echo 'server listening on http://127.0.0.1:4242'; echo 'server password pw'
  i=0; while [ "$i" -lt 600 ]; do sleep 0.1; i=$((i+1)); done ;;
*) echo '{"data":[]}' ;;
esac
`), 0o700); err != nil {
				t.Fatal(err)
			}
			times := openCodePointTimes()
			times.listen = time.Second
			out, _ := run(t, start, "HOME="+shellword.Quote(p.Home)+"; export HOME\n"+
				openCodePointScript(p, p.OpenCodePoint(), "", times))
			for _, dir := range []string{start, repo + "/mid", repo, "/"} {
				if !strings.Contains(out, "dir "+dir+"/.opencode\n") {
					t.Errorf("the read lists %q, want %s/.opencode in it", out, dir)
				}
			}
			if !strings.HasSuffix(out, "end\n") {
				t.Errorf("the read did not come to its end: %q", out)
			}
		})
	})
}
