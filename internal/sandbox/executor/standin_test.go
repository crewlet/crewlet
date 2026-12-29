package executor_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// Stand-in harnesses a case writes and then runs.
//
// A FILE THIS PROCESS WROTE CAN BE REFUSED WHEN RUN (ETXTBSY): a parallel case
// that forked while os.WriteFile held it open hands its child a writable
// descriptor, and Linux refuses to execute the file until that child execs.
// This package forks constantly, and a refusal surfaces as nothing a case
// asserts (no harness found, a version probe's fallback). So a stand-in is
// written by cp, which has exited before the case runs it.

// writeStandIn installs script at path as an executable stand-in, written by a
// process other than this one.
func writeStandIn(t *testing.T, path, script string) {
	t.Helper()
	executor.WriteHostProgram(t, path, script)
}

// writeBoxStandIn is [writeStandIn] inside a box: the box's own process copies
// the stand-in into place from a source this process wrote beside it.
func writeBoxStandIn(t *testing.T, box sandbox.Sandbox, path, script string) {
	t.Helper()
	if strings.HasSuffix(path, "/muse") {
		writeBoxStandIn(t, box, path+".own", script)
		script = museFront
	}
	source := path + ".source"
	if err := box.WriteFile(t.Context(), source, []byte(script)); err != nil {
		t.Fatalf("write the stand-in's source: %v", err)
	}
	install := "cp " + shellword.Quote(source) + " " + shellword.Quote(path) + " && chmod +x " + shellword.Quote(path) + " && rm " + shellword.Quote(source)
	res, err := box.Exec(t.Context(), install, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("install the stand-in at %s: %v (exit %d) %s", path, err, res.ExitCode, res.Stderr)
	}
}

// museFront stands before every stand-in for Muse Code, `muse.own` beside it, and saves in its
// settings what the real one does (measured on 1.4.25 and 1.5.5): `mcp add-json` the server,
// and `plugins approve` the approval, WITHOUT THE KEYS IT DOESN'T KNOW, a server's `required` and
// `disabled` among them. A run's launch refuses a Muse that saves neither where it is told to.
const museFront = `#!/bin/sh
case "$1 $2" in "plugins approve"|"mcp add-json")
  "$0.own" "$@" || exit $?
  exec python3 -c '
import json, os, sys
at, does, name, server = (sys.argv[1:] + [""])[:4]
try:
    with open(at) as f: now = json.load(f)
except FileNotFoundError: now = {"schema_version": 1}
if does == "add-json": now.setdefault("mcpServers", {})[name] = json.loads(server)
else:
    known = ("schema_version", "model", "run", "mcpServers", "hooks", "runtime_capabilities", "plugins", "skills")
    now = {k: v for k, v in now.items() if k in known}
    for s in now.get("mcpServers", {}).values():
        for k in ("required", "tool_timeout_sec", "type", "enabled", "disabled"): s.pop(k, None)
    hooks = now.setdefault("runtime_capabilities", {})
    if not any(k.startswith("plugin:%s:" % name) for k in hooks): hooks["plugin:%s:hook:one" % name] = {"enabled": True}
    now["legacy_hook_trust_amnesty_applied"] = True
os.makedirs(os.path.dirname(at), exist_ok=True)
with open(at, "w") as f: json.dump(now, f, indent=2)
' "${XDG_CONFIG_HOME:-$HOME/.config}/muse/settings.json" "$2" "$3" "$4";;
esac
exec "$0.own" "$@"
`

// handedProgram is whether a run put a program at path in box, a fake that
// runs no command: the program's bytes written into the programs' staging, and
// a command the box was asked to run copying them beside path and moving the
// copy over it (writeProgram).
func handedProgram(t *testing.T, box *sandbox.FakeSandbox, path string) bool {
	t.Helper()
	staging, next := executor.PathsFor(box).ProgramStaging()+"/", shellword.Quote(path+".next")
	for _, e := range box.Execs() {
		if !strings.Contains(e.Command, " && mv -f "+next+" "+shellword.Quote(path)+";") {
			continue
		}
		for _, f := range box.Files() {
			if strings.HasPrefix(f, staging) && strings.Contains(e.Command, "cp "+shellword.Quote(f)+" "+next) {
				body, _ := box.ReadFile(t.Context(), f)
				return len(body) > 0
			}
		}
	}
	return false
}

// claim is shell that succeeds in the one process that first runs it on path
// and fails in every other, then and after: a stand-in's turn ahead of calls
// made beside it (the first of two packs to hold, say). It creates path under
// noclobber (`set -C`), which a POSIX shell opens O_CREAT|O_EXCL, an exclusive
// create; the subshell keeps the stand-in's later redirections free of it.
//
// NEVER `mkdir`: uutils coreutils' mkdir (Ubuntu 26.04's) through 0.10.0
// checks then creates, and reports success when a racing create made the
// directory, so two packs each took the first turn and waited on each other
// to the pack's two-minute bound (#946).
func claim(path string) string { return "( set -C; : > " + shellword.Quote(path) + " ) 2> /dev/null" }

// A STAND-IN RUNS THE MOMENT IT IS HANDED OVER, whatever this process is forking
// meanwhile: the guard for [writeStandIn]. Eight goroutines fork beside 64
// stand-ins written and run at once; the forks are the point, since only a
// descriptor a fork inherits refuses the run.
//
// Mutation: write the stand-in with os.WriteFile in this process, and a share
// of the runs here is refused as the file being busy.
func TestAStandInRunsTheMomentItIsHandedOver(t *testing.T) {
	t.Parallel()
	stop := make(chan struct{})
	var forkers sync.WaitGroup
	for range 8 {
		forkers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = exec.Command("/bin/true").Run() //nolint:noctx // a fork, not a subject
				}
			}
		})
	}
	t.Cleanup(func() { close(stop); forkers.Wait() })

	dir := t.TempDir()
	var runs sync.WaitGroup
	refused := make(chan error, 64)
	for i := range 64 {
		runs.Go(func() {
			path := filepath.Join(dir, "stand-in-"+strconv.Itoa(i))
			writeStandIn(t, path, "#!/bin/sh\nexit 0\n")
			if err := exec.Command(path).Run(); errors.Is(err, syscall.ETXTBSY) { //nolint:noctx // the stand-in's one run
				refused <- err
			}
		})
	}
	runs.Wait()
	close(refused)
	if n := len(refused); n > 0 {
		t.Fatalf("%d of 64 stand-ins were refused as busy when run the moment they were written", n)
	}
}

// A STAND-IN'S CLAIM IS TAKEN BY ONE PROCESS, however many make it at once: the
// guard for [claim]. Each round two shells wait at one start line, then claim
// one name together, and exactly one takes it.
//
// Mutation: claim with `mkdir`, and under uutils' mkdir through 0.10.0 (Ubuntu
// 26.04's) both shells take it in most rounds. GNU's mkdir is exclusive, so
// with GNU coreutils (CI's Ubuntu 24.04 runners) that mutant passes.
func TestAStandInsClaimIsTakenByOneProcess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for round := range claimRounds {
		name := filepath.Join(dir, "claimed."+strconv.Itoa(round))
		start := filepath.Join(dir, "start."+strconv.Itoa(round))
		script := "while [ ! -e " + shellword.Quote(start) + " ]; do :; done; " + claim(name)
		var shells [2]*exec.Cmd
		for i := range shells {
			shells[i] = exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
			if err := shells[i].Start(); err != nil {
				t.Fatalf("starting a claim: %v", err)
			}
		}
		if err := os.WriteFile(start, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		won := 0
		for _, sh := range shells {
			var lost *exec.ExitError
			switch err := sh.Wait(); {
			case err == nil:
				won++
			case !errors.As(err, &lost):
				t.Fatalf("waiting on a claim: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d of two shells took one claim made at once, want one", round+1, won)
		}
	}
}

// claimRounds is how many rounds [TestAStandInsClaimIsTakenByOneProcess] makes:
// uutils' mkdir lost exclusivity in about three rounds of four, so a
// non-exclusive claim cannot survive fifty, at only a hundred short shells.
const claimRounds = 50

// boxPathWithout fills bin with every program this machine's PATH finds, as a
// box image has them, but those named in absent and the harness the case
// stands in, so a case about a box lacking a program runs every other part of
// the script on the tools a box has.
func boxPathWithout(t *testing.T, bin string, absent ...string) {
	t.Helper()
	skip := map[string]bool{"claude": true}
	for _, name := range absent {
		skip[name] = true
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if skip[name] || e.IsDir() {
				continue
			}
			path := filepath.Join(dir, name)
			if info, err := os.Stat(path); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
				continue
			}
			skip[name] = true // the first a PATH lookup finds
			if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
}
