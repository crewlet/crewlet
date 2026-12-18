package procgroup

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// XNU keeps, for every process, the process RESPONSIBLE for it: what started
// it, inherited across fork and exec whatever a process does to its session,
// its parent or its environment, until that process ends and each names itself.
// It is how the system attributes a helper to its app, and libSystem answers it
// through a call no SDK header declares. So the symbol is looked up and never
// linked against, and where a later macOS has dropped it [Under] is left with
// what the process table says.
const responsibleSymbol = "responsibility_get_pid_responsible_for_pid"

// responsibleFor looks the call up once.
var responsibleFor = sync.OnceValues(func() (func(int32) int32, error) { return lookUpResponsible(responsibleSymbol) })

func lookUpResponsible(symbol string) (func(int32) int32, error) {
	at, err := purego.Dlsym(purego.RTLD_DEFAULT, symbol)
	if err != nil {
		return nil, fmt.Errorf("this macOS has no %s: %w", symbol, err)
	}
	var ask func(int32) int32
	purego.RegisterFunc(&ask, at)
	return ask, nil
}

// Responsible is the pid of the process the kernel holds responsible for pid.
// [errors.ErrUnsupported] is a macOS that does not answer it.
func Responsible(pid int) (int, error) {
	ask, err := responsibleFor()
	if err != nil {
		return 0, fmt.Errorf("procgroup: %w: %w", errors.ErrUnsupported, err)
	}
	got := ask(int32(pid)) //nolint:gosec // a pid
	if got <= 0 {
		return 0, fmt.Errorf("procgroup: %w: no process is said to be responsible for pid %d", errors.ErrUnsupported, pid)
	}
	return int(got), nil
}

// Under is every living process of this user that root is responsible for,
// descends from root or is in its process group, root itself left out. The
// first holds only for a root responsible for itself (internal/jobsupervisor
// makes itself so), and only while it runs; without it a process that left the
// group and lost its parent is not listed. Nothing is under a root the table
// does not hold, or holds under another start: its pid may be a stranger's.
// One that ended while the table was read still lists its group ([settle]).
func Under(root Running) ([]Running, error) {
	ask, err := responsibleFor()
	if err != nil {
		ask = func(int32) int32 { return 0 }
	}
	return under(root, ask)
}

// under is [Under] asking ask who is responsible for each.
func under(root Running, ask func(int32) int32) ([]Running, error) {
	procs, err := table()
	if err != nil {
		return nil, err
	}
	if p, found := procs[root.PID]; !found || p.Start != root.Start {
		return nil, nil
	}
	pid := root.PID
	roots := map[int]bool{pid: true}
	for other, p := range procs {
		if p.Group == pid || int(ask(int32(other))) == pid { //nolint:gosec // a pid
			roots[other] = true
		}
	}
	all := procs.with(roots)
	delete(all, pid)
	return procs.living(all), nil
}

// WithEnv is every living process of this user that was started with entry, a
// whole NAME=value, in its environment, and everything that descends from one.
//
// THE ENVIRONMENT IT WAS STARTED WITH, as its memory holds it: a process that
// cleared it for its children, or wrote over its own, is not found by it, save
// a shell importing it. An entry whose value is empty or holds '=' is refused
// ([ErrAmbiguousEntry]), as no reading tells it from two variables.
func WithEnv(entry string) ([]Running, error) {
	want, err := newEnvEntry(entry)
	if err != nil {
		return nil, err
	}
	procs, err := table()
	if err != nil {
		return nil, err
	}
	roots := map[int]bool{}
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if !p.Zombie && want.in(environment(pid, until)) {
			roots[pid] = true
		}
	}
	return procs.living(procs.with(roots)), nil
}

// environment is the environment pid was started with ([readEnvironment]),
// read through kern.procargs2.
func environment(pid int, until time.Time) []string {
	return readEnvironment(func() ([]byte, error) { return unix.SysctlRaw("kern.procargs2", pid) },
		func() (Process, bool, error) { return Inspect(pid) }, until)
}

// table is every process of this user, read until it settles ([settle]).
func table() (scanned, error) { return settle(readTable) }

// readTable is one kern.proc.uid reading. XNU takes only the pids under its
// process-list lock and fills each record after releasing it (proc_iterate),
// so a process forked meanwhile is missing from it.
func readTable() (scanned, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Geteuid())
	if err != nil {
		return nil, fmt.Errorf("procgroup: sysctl kern.proc.uid: %w", err)
	}
	procs := make(scanned, len(all))
	for i := range all {
		procs[int(all[i].Proc.P_pid)] = processOf(&all[i])
	}
	return procs, nil
}
