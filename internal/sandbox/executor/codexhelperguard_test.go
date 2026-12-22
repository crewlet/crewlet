package executor_test

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX RUN'S GUARD JUDGES ITS HELPER'S END BY THE SERVER IT ENDED WITH,
// under every shell a box runs, the helper a zombie its shell has not reaped:
// a dial refused at the socket is the server's listener gone, its process
// running or not; no socket and the server over is gone too, at once or by the
// guard's second look; a dial taken, or one that cannot tell, is the helper
// lost, its turn interrupted; no socket beside a running server is lost too,
// the server stopped, since no socket leaves no turn to interrupt through.
//
// Mutations: read the helper or the server by `kill -0`; take a refused dial
// beside a running process for lost; drop the server's process from the
// reading; decide a missing socket at the first look; interrupt with no socket.
func TestACodexRunsGuardJudgesItsHelpersEndByItsServer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		alive                       int
		socket, running, overLater  bool
		ended, interrupted, stopped bool
		looks                       string
	}{
		"refused, its server running":                 {3, true, true, false, true, false, false, "1"},
		"no socket, its server over":                  {3, false, false, false, true, false, false, "1"},
		"no socket, its server over by a second look": {3, false, true, true, true, false, false, "2"},
		"no socket, its server running":               {3, false, true, false, false, false, true, "2"},
		"a dial taken":                                {0, true, true, false, false, true, false, "1"},
		"no telling":                                  {1, true, true, false, false, true, false, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				home, err := os.MkdirTemp("", "cg") //nolint:usetesting // t.TempDir's name-long path is past a socket's bound
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(home) })
				p := executor.Paths{Home: home}
				if err := os.MkdirAll(p.WorkDir(), 0o750); err != nil {
					t.Fatal(err)
				}
				if c.socket {
					l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p.CodexSocket(), Net: "unix"})
					if err != nil {
						t.Fatal(err)
					}
					l.SetUnlinkOnClose(false)
					_ = l.Close()
				}
				q := shellword.Quote
				rec := func(name string) string { return filepath.Join(home, name) }
				over := ""
				if c.overLater {
					// Ended on the second look, past the first look's reading of it.
					over = `[ "$n" != 1 ] || { s=$(cat ` + q(rec("apid")) + `); kill "$s"; i=0; until gone "$s" || [ "$i" -ge 500 ]; do sleep 0.01; i=$((i+1)); done; }; `
				}
				executor.WriteHostProgram(t, p.CodexNoteHelper(), "#!/bin/sh\n"+executor.GoneFunction+
					`case " $* " in *" -interrupt-once "*) : > `+q(rec("interrupted"))+`; exit 0;; `+
					`*" codex-alive "*) n=$(cat `+q(rec("looks"))+` 2> /dev/null || echo 0); echo $((n+1)) > `+q(rec("looks"))+`; `+
					over+`exit `+strconv.Itoa(c.alive)+`;; esac
exit 0
`)
				release := rec("release")
				if err := syscall.Mkfifo(release, 0o600); err != nil {
					t.Fatal(err)
				}
				server := `sh -c : & apid=$!; wait "$apid"`
				if c.running {
					server = `sleep 600 & apid=$!`
				}
				// The shell blocks in a builtin read, reaping nothing, so the helper
				// that exits at once stays a zombie, as under a run's `wait`; busybox
				// gives up the FIFO's open when the helper's SIGCHLD interrupts it,
				// so the read is tried again. Its `end` stands in for the run's,
				// recording what the guard stopped, each record renamed into place so
				// that one the case finds is whole; its trace is the failure's account.
				stopped, next := q(rec("stopped")), q(rec("stopped.next"))
				script := sh.prelude + "exec 2>> " + q(rec("trace")) + "; set -x\n" + executor.GoneFunction +
					`end() { { cat ` + stopped + ` 2> /dev/null; echo "$*"; } > ` + next + `; mv -f ` + next + ` ` + stopped +
					`; kill "$1" 2> /dev/null; }` + "\n" + server + "\necho \"$apid\" > " + q(rec("apid")) + "\n" +
					executor.CodexStartHelper(sandbox.RunRequest{Limits: sandbox.Limits{MaxTurns: 5}}, p) +
					"until read -r _ < " + q(release) + " 2> /dev/null; do [ -p " + q(release) + " ] || exit 1; done\n" +
					"kill \"$apid\" 2> /dev/null\nexit 0\n"
				argv := sh.argv
				if len(argv) == 0 {
					argv = []string{"sh"}
				}
				cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", script)...) //nolint:gosec // the script under test
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					f, err := os.OpenFile(release, os.O_WRONLY|syscall.O_NONBLOCK, 0)
					if err == nil {
						_, _ = f.WriteString("\n")
						_ = f.Close()
						_ = cmd.Wait()
						return
					}
					// No reader at this instant, between its tries: the shell is
					// stopped instead, and a running server it would have stopped
					// with it; one over, at the start, by the fake or by the guard's
					// own end, has a pid free.
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					if b, err := os.ReadFile(rec("apid")); err == nil && c.running && !c.overLater && !c.stopped {
						if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
							_ = syscall.Kill(pid, syscall.SIGKILL)
						}
					}
				})
				want, not := p.CodexHelperLost(), p.CodexHelperEnded()
				if c.ended {
					want, not = not, want
				}
				defer func() {
					if t.Failed() {
						trace, _ := os.ReadFile(rec("trace"))
						t.Logf("the script's trace:\n%s", trace)
					}
				}()
				waitForFile(t, want, "the guard's mark")
				// What the guard does after its mark: the interrupt, or the stop.
				if c.interrupted {
					waitForFile(t, rec("interrupted"), "the guard's interrupt")
				}
				if c.stopped {
					waitForFile(t, rec("stopped"), "the guard's stop")
					apid, _ := os.ReadFile(rec("apid"))
					if got, _ := os.ReadFile(rec("stopped")); string(got) != strings.TrimSpace(string(apid))+" again\n" {
						t.Errorf("the guard stopped %q, want the server, %s, again", got, apid)
					}
				}
				for _, path := range []string{not, rec("interrupted"), rec("stopped")} {
					unwanted := path == not || path == rec("interrupted") && !c.interrupted || path == rec("stopped") && !c.stopped
					if _, err := os.Stat(path); err == nil && unwanted {
						t.Errorf("the guard left %s too", filepath.Base(path))
					} else if err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				}
				if got, _ := os.ReadFile(rec("looks")); strings.TrimSpace(string(got)) != c.looks {
					t.Errorf("the guard dialled %q times, want %s", got, c.looks)
				}
			})
		})
	}
}
