//go:build linux

package executor

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A RUN'S LEASE OUTLASTS A BOX AT ITS PROCESS LIMIT, UNDER EVERY SHELL A BOX MAY
// RUN: the shell keeping it gives up where it can't start a process (dash and
// busybox's at the first, bash and mksh after some tries). It then begins again
// as the same process, by the same mark, so once the limit is past the lease is
// renewed, there was never a second one, and it still ends with its script,
// or as it is told to.
//
// Mutations, each red: let it end there; begin it again once it was told to
// end, or its script ended.
func TestARunsLeaseOutlastsAProcessLimit(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, how := range []string{"its script ends", "it is told to end"} {
			t.Run(how, func(t *testing.T) {
				t.Parallel()
				leaseOutlastsTheLimit(t, argv, how == "it is told to end")
			})
		}
	})
}

// leaseOutlastsTheLimit is one run of [TestARunsLeaseOutlastsAProcessLimit], whose
// refresher is told to end while its script runs, or left to end with it.
func leaseOutlastsTheLimit(t *testing.T, argv []string, told bool) {
	t.Helper()
	p, entry, script := refresherUnder(t, argv, "")
	// It says each time its shell gives up, which starts no process.
	went := filepath.Join(t.TempDir(), "went")
	const again = `[ -n "$hrz" ] || exec `
	if strings.Count(script, again) != 1 {
		t.Fatal("the refresher begins again some other way, so the case can't tell when")
	}
	script = strings.Replace(script, again, `[ -n "$hrz" ] || : > "`+went+`"; `+again, 1)
	cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], "-c", script+"read -r over\n")...) //nolint:gosec // the case's own shell
	over, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	until := func(what string, is func() bool) {
		t.Helper()
		giveUp := time.After(2 * time.Minute) //fixedwait:liveness
		for !is() {
			select {
			case <-giveUp:
				t.Fatalf("not in two minutes: %s", what)
			case <-time.After(20 * time.Millisecond): //fixedwait:liveness
			}
		}
	}
	until("the refresher runs", func() bool { return readAt(p.HeldRefresh()) != "" })
	mark := readAt(p.HeldRefresh())
	id, nonce, _ := strings.Cut(mark, " ")
	pid, err := strconv.Atoi(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(refreshers(nonce)) != 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	var before unix.Rlimit
	if err = unix.Prlimit(pid, unix.RLIMIT_NPROC, nil, &before); err != nil {
		t.Fatal(err)
	}
	if err = unix.Prlimit(pid, unix.RLIMIT_NPROC, &unix.Rlimit{Cur: 1, Max: before.Max}, nil); err != nil {
		t.Fatal(err)
	}
	until("the shell gives up at the limit", func() bool { _, none := os.Stat(went); return none == nil })
	aged(t, entry, time.Hour)
	lapsed, err := os.Stat(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err = unix.Prlimit(pid, unix.RLIMIT_NPROC, &before, nil); err != nil {
		t.Fatal(err)
	}
	until("the lease is renewed past the limit", func() bool {
		info, none := os.Stat(entry)
		return none == nil && !info.ModTime().Equal(lapsed.ModTime())
	})
	if got := refreshers(nonce); len(got) != 1 || got[0] != pid || readAt(p.HeldRefresh()) != mark {
		t.Errorf("the lease is kept by %d, marked %q; want %d alone, marked %q", got, readAt(p.HeldRefresh()), pid, mark)
	}
	if told {
		err = syscall.Kill(pid, syscall.SIGTERM)
	} else {
		err = over.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	// ITS SCRIPT IS GONE ONCE IT IS WAITED FOR: one that only ended still answers.
	if !told {
		if _ = cmd.Wait(); !cmd.ProcessState.Exited() {
			t.Fatalf("the script did not end by itself: %s", cmd.ProcessState)
		}
	}
	until("the refresher ends, its mark with it", func() bool {
		return len(refreshers(nonce)) == 0 && readAt(p.HeldRefresh()) == ""
	})
}

// refreshers is each process the refresher nonce names runs as, less what it
// started, which has its command line until it runs its own.
func refreshers(nonce string) []int {
	found := map[int]int{}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		line, err := os.ReadFile(dir + "/cmdline")
		if err != nil || !strings.Contains(string(line), "\x00-refresh-nonce\x00"+nonce+"\x00") {
			continue
		}
		status, err := os.ReadFile(dir + "/status")
		if err != nil {
			continue
		}
		_, parent, _ := strings.Cut(string(status), "\nPPid:\t")
		parent, _, _ = strings.Cut(parent, "\n")
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err != nil {
			continue
		}
		found[pid], _ = strconv.Atoi(parent)
	}
	var own []int
	for pid, parent := range found {
		if _, started := found[parent]; !started {
			own = append(own, pid)
		}
	}
	return own
}
