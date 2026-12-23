package procgroup

import (
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// usage is the calls libSystem says what a process uses by: looked up and never
// linked against, as [responsibleFor] is.
type usage struct {
	// numer over denom is how many nanoseconds one tick of the kernel's own clock
	// takes, which it counts CPU time in: 1 on Intel, near 42 on Apple silicon.
	numer, denom uint32

	ask func(pid, flavor int32, info unsafe.Pointer) int32
}

// usageCalls looks them up once.
var usageCalls = sync.OnceValues(func() (*usage, error) {
	u := &usage{}
	var timebase func(info *[2]uint32) int32
	for name, call := range map[string]any{"proc_pid_rusage": &u.ask, "mach_timebase_info": &timebase} {
		at, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return nil, fmt.Errorf("procgroup: this macOS has no %s: %w", name, err)
		}
		purego.RegisterFunc(call, at)
	}
	var base [2]uint32
	if code := timebase(&base); code != 0 || base[0] == 0 || base[1] == 0 {
		return nil, fmt.Errorf("procgroup: mach_timebase_info answered %d, and %d over %d", code, base[0], base[1])
	}
	u.numer, u.denom = base[0], base[1]
	return u, nil
})

// rusageV1 is <sys/resource.h>'s rusage_info_v1, the figures nothing here reads
// left unnamed. Its times are in ticks of the kernel's own clock.
type rusageV1 struct {
	_                      [16]byte // uuid
	user, system           uint64
	_                      [5]uint64 // wakeups, pageins, wired and resident bytes
	footprint              uint64
	_                      [2]uint64 // when it started and exited
	childUser, childSystem uint64
	_                      [4]uint64 // its children's wakeups, pageins and life
}

// rusageInfoV1 is RUSAGE_INFO_V1.
const rusageInfoV1 = 1

// system is libSystem's calls.
func system() (processes, error) { return usageCalls() }

// marked is [processes.marked], of this user's processes that have not exited: of one
// that has, the kernel says nothing even before its parent waits for it.
func (u *usage) marked(name string, values map[string]bool) (scanned, map[int]string, error) {
	procs, err := table()
	if err != nil {
		return nil, nil, err
	}
	marked := map[int]string{}
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if p.Zombie {
			delete(procs, pid)
			continue
		}
		if value := valueIn(environment(pid, until), name); values[value] {
			marked[pid] = value
		}
	}
	return procs, marked, nil
}

// read is what the kernel counts of one process, false once it has exited.
func (u *usage) read(pid int) (rusageV1, bool, error) {
	var info rusageV1
	if code := u.ask(int32(pid), rusageInfoV1, unsafe.Pointer(&info)); code != 0 { //nolint:gosec // a pid
		if p, found, err := Inspect(pid); err != nil || !found || p.Zombie {
			return rusageV1{}, false, err
		}
		return rusageV1{}, false, fmt.Errorf("proc_pid_rusage answered %d", code)
	}
	return info, true, nil
}

// cpu is pid's own and its ended children's. THE KERNEL FORGETS THE CHILDREN'S once
// pid becomes another program, in what its own wait reports as well: XNU gives an exec
// a new record and copies none of it. So a shell that ran one command and became the
// next reads short, never long.
func (u *usage) cpu(pid int) (time.Duration, bool, error) {
	info, there, err := u.read(pid)
	return counted(info.user+info.system+info.childUser+info.childSystem, uint64(u.numer), uint64(u.denom)), there, err
}

// memory is pid's footprint, what the kernel charges it for: what it holds for
// itself, compressed or not, and no copy of a file.
func (u *usage) memory(pid int) (int64, error) {
	info, _, err := u.read(pid)
	return int64(info.footprint), err //nolint:gosec // bytes of memory
}

func (u *usage) inspect(pid int) (Process, bool, error) {
	p, found, err := Inspect(pid)
	return p, found && !p.Zombie, err
}
