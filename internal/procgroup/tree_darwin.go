package procgroup

import (
	"errors"
	"fmt"
	"maps"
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
func Under(root Running) ([]Running, error) { return under(root, responsibleOrNone()) }

// responsibleOrNone is [responsibleFor]'s call, or where there is none one that
// names nobody.
func responsibleOrNone() func(int32) int32 {
	ask, err := responsibleFor()
	if err != nil {
		return func(int32) int32 { return 0 }
	}
	return ask
}

// Descendants is what is [Under] this process. ANOTHER USER'S IS NOT NAMED: the
// table is this user's alone, and no list of children says one is there.
func Descendants() ([]Listed, error) {
	self, err := Identify(os.Getpid())
	if err != nil {
		return nil, err
	}
	procs, err := table()
	if err != nil {
		return nil, err
	}
	var out []Listed
	for _, p := range procs.below(Running(self), responsibleOrNone()) {
		out = append(out, Listed{Running: p, Parent: procs[p.PID].Parent})
	}
	return out, nil
}

// hides is false: no listing here names a process [Hidden].
func hides(int) (bool, error) { return false, nil }

// under is [Under] asking ask who is responsible for each.
func under(root Running, ask func(int32) int32) ([]Running, error) {
	procs, err := table()
	if err != nil {
		return nil, err
	}
	return procs.below(root, ask), nil
}

// below is [under] on this table.
func (s scanned) below(root Running, ask func(int32) int32) []Running {
	all := s.with(s.tied(s.held(map[Running]bool{root: true}), ask))
	delete(all, root.PID)
	return s.living(all)
}

// tied is roots, and every process in the group of one of them or that one of
// them is responsible for.
func (s scanned) tied(roots map[int]bool, ask func(int32) int32) map[int]bool {
	all := maps.Clone(roots)
	for pid, p := range s {
		if roots[p.Group] || roots[int(ask(int32(pid)))] { //nolint:gosec // a pid
			all[pid] = true
		}
	}
	return all
}

// WithEnv is every living process of this user that was started with entry, a
// whole NAME=value, in its environment, and everything that descends from one.
//
// THE ENVIRONMENT IT WAS STARTED WITH, as its memory holds it: a process that
// cleared it for its children, or wrote over its own, is not found by it, save
// a shell importing it. An entry whose value is empty or holds '=' is refused
// ([ErrAmbiguousEntry]), as no reading tells it from two variables.
func WithEnv(entry string) ([]Running, error) {
	procs, roots, err := startedIn(entry)
	return procs.living(procs.with(roots)), err
}

// WithEnvBeside is [WithEnv] without beside and all that is [Under] one of
// those, which it adds to beside: one reading of the table, however many they
// are.
func WithEnvBeside(entry string, beside map[Running]bool) ([]Running, error) {
	procs, roots, err := startedIn(entry)
	spared := procs.with(procs.tied(procs.held(beside), responsibleOrNone()))
	return procs.without(procs.with(roots), spared, beside), err
}

// startedIn is the table, and the pids of what was started with entry.
func startedIn(entry string) (procs scanned, roots map[int]bool, err error) {
	want, err := newEnvEntry(entry)
	if err != nil {
		return nil, nil, err
	}
	procs, err = table()
	if err != nil {
		return nil, nil, err
	}
	roots = map[int]bool{}
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if !p.Zombie && want.in(environment(pid, until)) {
			roots[pid] = true
		}
	}
	return procs, roots, nil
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
