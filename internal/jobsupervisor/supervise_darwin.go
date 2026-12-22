package jobsupervisor

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/ebitengine/purego"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// orphansComeBack is whether a process whose parent died is this one's child:
// XNU gives it to launchd, whoever its ancestors are.
const orphansComeBack = false

// near is nothing: an orphan is no child of this process here, and one read of
// the kernel's table lists them all.
var near func() ([]procgroup.Running, error)

// startedOver is this process's name once it made itself responsible for
// itself ([gather]), so one the kernel did not make so starts over once.
const startedOver = "crewlet-job-supervisor"

// setDisclaim names the attribute that makes a spawned process responsible for
// itself. No SDK header declares it, so it is looked up, as procgroup's call is.
const setDisclaim = "responsibility_spawnattrs_setdisclaim"

// available reports whether this macOS answers who is responsible for a
// process and lets one be responsible for itself; the error is which it does
// not.
func available() error {
	if _, err := procgroup.Responsible(os.Getpid()); err != nil {
		return err
	}
	if _, err := purego.Dlsym(purego.RTLD_DEFAULT, setDisclaim); err != nil {
		return fmt.Errorf("this macOS has no %s: %w", setDisclaim, err)
	}
	return nil
}

// gather makes this process the one the kernel holds responsible for the job:
// what it starts then names it, whatever becomes of its session, its parent or
// its environment ([procgroup.Under]). Responsibility is settled as a process
// is spawned, so this one is spawned again IN PLACE (POSIX_SPAWN_SETEXEC, which
// replaces the caller as exec does): the pid, the session and the streams the
// engine recorded and gave stay. It returns where that is done or cannot be.
func gather() error {
	if err := available(); err != nil {
		return err
	}
	self := os.Getpid()
	who, err := procgroup.Responsible(self)
	if err != nil || who == self {
		return err
	}
	if os.Args[0] == startedOver {
		return fmt.Errorf("pid %d is still responsible for this process", who)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := lowerFiles(); err != nil {
		return err
	}
	return startOver(exe, append([]string{startedOver}, os.Args[1:]...), os.Environ())
}

// lowerFiles puts back the open-file limit this process was started with. Go
// raised it for itself at start and puts it back in what os/exec starts, which
// is the only place it can be read; a spawn made around os/exec would hand the
// job the raised one.
func lowerFiles() error {
	out, err := exec.Command("/bin/sh", "-c", "ulimit -Sn").Output() //nolint:noctx // one builtin, before the job starts
	if err != nil {
		return fmt.Errorf("reading the open-file limit: %w", err)
	}
	soft, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return nil //nolint:nilerr // "unlimited", which no raise changed
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return fmt.Errorf("reading the open-file limit: %w", err)
	}
	limit.Cur = soft
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return fmt.Errorf("restoring the open-file limit: %w", err)
	}
	return nil
}

// spawnSetExec is POSIX_SPAWN_SETEXEC (sys/spawn.h).
const spawnSetExec = 0x0040

// startOver replaces this process with exe, responsible for itself. It returns
// only where it could not.
func startOver(exe string, argv, env []string) error {
	var (
		initAttr func(attr *uintptr) int32
		setFlags func(attr *uintptr, flags int16) int32
		disclaim func(attr *uintptr, on int32) int32
		spawn    func(pid *int32, path *byte, actions uintptr, attr *uintptr, argv, env **byte) int32
	)
	for name, fn := range map[string]any{"posix_spawnattr_init": &initAttr, "posix_spawnattr_setflags": &setFlags,
		setDisclaim: &disclaim, "posix_spawn": &spawn} {
		at, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return fmt.Errorf("this macOS has no %s: %w", name, err)
		}
		purego.RegisterFunc(fn, at)
	}
	path, err := syscall.BytePtrFromString(exe)
	if err != nil {
		return err
	}
	args, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return err
	}
	vars, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return err
	}
	// posix_spawnattr_t is one pointer, which init allocates.
	var attr uintptr
	if code := initAttr(&attr); code != 0 {
		return fmt.Errorf("posix_spawnattr_init: %w", syscall.Errno(code))
	}
	if code := setFlags(&attr, spawnSetExec); code != 0 {
		return fmt.Errorf("posix_spawnattr_setflags: %w", syscall.Errno(code))
	}
	if code := disclaim(&attr, 1); code != 0 {
		return fmt.Errorf("%s: %w", setDisclaim, syscall.Errno(code))
	}
	code := spawn(nil, path, 0, &attr, &args[0], &vars[0])
	runtime.KeepAlive(args)
	runtime.KeepAlive(vars)
	return fmt.Errorf("posix_spawn in place: %w", syscall.Errno(code))
}
