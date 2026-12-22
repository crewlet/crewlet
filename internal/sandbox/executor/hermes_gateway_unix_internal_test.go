//go:build unix

package executor

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE GATEWAY'S STOP ENDS ITS WHOLE PROCESS GROUP AND ONLY A GATEWAY: run
// against a stand-in in a session of its own, a `gateway run` with a child in
// its group, whose pid file records its start time as Hermes's does, endgw
// sends the group SIGTERM and both go, the child saying it was signalled; a
// pid file naming another process, or the stand-in under another start time,
// is left alone.
//
// Mutation: signal the pid alone, or skip the identity check, and a row goes red.
func TestTheGatewaysStopEndsItsGroupAndOnlyAGateway(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	home := t.TempDir()
	paths := Paths{Home: home}
	if err := os.MkdirAll(paths.HermesHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	// The stand-in: a shell whose command line names the gateway, holding a
	// child in its group that says on fd 3 once its trap is set, then when
	// SIGTERM reaches it, and else exits after 30 s saying no more.
	said, tell, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	gw := exec.Command(sh, "-c", `sh -c 'trap "echo signalled >&3; exit 0" TERM; echo up >&3; sleep 30 & wait' & wait`, "gateway", "run")
	gw.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	gw.ExtraFiles = []*os.File{tell}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	_ = tell.Close()
	t.Cleanup(func() { _ = gw.Process.Kill(); _ = gw.Wait() })
	if _, err := io.ReadFull(said, make([]byte, len("up\n"))); err != nil {
		t.Fatalf("the gateway's child never came up: %v", err)
	}
	pid := gw.Process.Pid
	stale := exec.Command(sh, "-c", "sleep 300")
	if err := stale.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stale.Process.Kill(); _ = stale.Wait() })
	stop := func(named int, start string) {
		t.Helper()
		pidFile := `{"pid": ` + strconv.Itoa(named) + `, "kind": "hermes-gateway", "start_time": ` + start + `}`
		if err := os.WriteFile(paths.HermesGatewayPID(), []byte(pidFile), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sh, "-c", hermesStopGateway(paths, 5*time.Second)+"endgw")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("endgw: %v: %s", err, out)
		}
	}
	// A pid reused: another process, under a start time not the one recorded.
	stop(stale.Process.Pid, "1")
	if err := stale.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("endgw signalled a process that is no gateway: %v", err)
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		stop(pid, "1")
		if err := gw.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("endgw signalled a gateway its pid file records under another start time: %v", err)
		}
	}
	stop(pid, startTime(t, pid))
	done := make(chan error, 1)
	go func() { done <- gw.Wait() }()
	if err := <-done; err == nil {
		t.Fatal("the gateway stand-in exited cleanly; it was never signalled")
	}
	// Every writer of the pipe gone, its read ends: with the child's word, or
	// with nothing where the signal never reached the group.
	if heard, _ := io.ReadAll(said); string(heard) != "signalled\n" {
		t.Fatalf("the gateway's child heard %q, want SIGTERM through its group", heard)
	}
}

// WITH NO /proc, THE GATEWAY IS KNOWN BY ITS WHOLE PS LINE: a box with no
// /proc (a darwin box) reads the pid's command line off `ps -ww -o args= -p`,
// whole where a ps may cut it at the terminal's width, and a gateway whose
// `gateway run` comes past that width (a venv's python under a long home) is
// ended too; a process that is no gateway is left alone.
//
// Mutations: ps asked without -ww; any process taken for a gateway.
func TestWithNoProcTheGatewayIsKnownByItsWholePsLine(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	const probe = `[ -r /proc/"$gp"/stat ]`
	for name, c := range map[string]struct {
		args  string
		ended bool
	}{
		"a gateway": {args: "/usr/bin/python3 /home/user/.local/bin/hermes gateway run", ended: true},
		"a gateway, its line past 79 columns": {args: "/Users/someone/Library/Application Support/crewlet/b1/venv/bin/" +
			"python3 /Users/someone/Library/Application Support/crewlet/b1/venv/bin/hermes gateway run", ended: true},
		"no gateway": {args: "sleep 300"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := Paths{Home: t.TempDir()}
			if err := os.MkdirAll(paths.HermesHome(), 0o700); err != nil {
				t.Fatal(err)
			}
			gw := exec.CommandContext(t.Context(), sh, "-c", `trap 'exit 0' TERM; while :; do sleep 0.1; done`)
			gw.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := gw.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = gw.Process.Kill() })
			pid := strconv.Itoa(gw.Process.Pid)
			pidFile := `{"pid": ` + pid + `, "kind": "hermes-gateway", "start_time": 1}`
			if err := os.WriteFile(paths.HermesGatewayPID(), []byte(pidFile), 0o600); err != nil {
				t.Fatal(err)
			}
			// A ps that cuts at the terminal's width, 79 columns, unless asked
			// with -ww.
			bin := t.TempDir()
			ps := "#!/bin/sh\ncase \"$*\" in\n" +
				shellword.Quote("-ww -o args= -p "+pid) + ") printf '%s\\n' " + shellword.Quote(c.args) + " ;;\n" +
				shellword.Quote("-o args= -p "+pid) + ") printf '%s\\n' " + shellword.Quote(c.args) + " | cut -c 1-79 ;;\n" +
				"*) echo \"ps asked $*\" >&2; exit 2 ;;\nesac\n"
			writeHostProgram(t, filepath.Join(bin, "ps"), []byte(ps), 0o700)
			stop := hermesStopGateway(paths, 5*time.Second)
			if strings.Count(stop, probe) != 1 {
				t.Fatalf("endgw no longer reads /proc through %q:\n%s", probe, stop)
			}
			cmd := exec.CommandContext(t.Context(), sh, "-c", strings.Replace(stop, probe, "false", 1)+"endgw") //nolint:gosec // the script under test
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), "ps asked") {
				t.Fatalf("endgw: %v: %s", err, out)
			}
			// endgw returns once a process it ended is gone, so a kill now ends
			// only one it left running.
			_ = gw.Process.Kill()
			err = gw.Wait()
			left := false
			if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
				ws, ok := exit.Sys().(syscall.WaitStatus)
				left = ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL
			}
			if left == c.ended {
				t.Errorf("ps naming %q, endgw left the process running %v, want %v", c.args, left, !c.ended)
			}
		})
	}
}

// startTime is pid's start time as the kernel records it (/proc/<pid>/stat's
// 22nd field), as Hermes's pid file records it, or 0 where there is no /proc,
// where endgw reads the command line instead.
func startTime(t *testing.T, pid int) string {
	t.Helper()
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "0"
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	if len(fields) < 20 {
		t.Fatalf("/proc/%d/stat holds %d fields past its command", pid, len(fields))
	}
	return fields[19]
}
