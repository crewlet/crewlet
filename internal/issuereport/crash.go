package issuereport

import (
	"io"
	"runtime"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/stacks"
)

// FatalKind is how a Go crash ended the process, read from the shape of the
// output the runtime wrote and the names of its own frames, never a value.
//
// NOT THE RUNTIME'S MESSAGE: a fatal error's `fatal error: ...` line is printed
// before the runtime starts copying its output to the crash file, so the file
// holds only the trace. A panic's first line is there, and is read for its kind.
type FatalKind string

// The ways a crash is read.
const (
	// FatalPanic is a panic nothing recovered.
	FatalPanic FatalKind = "panic"
	// FatalConcurrentMap is a map written while another goroutine used it.
	FatalConcurrentMap FatalKind = "concurrent_map"
	// FatalSyncMisuse is a lock or a wait group used against its contract.
	FatalSyncMisuse FatalKind = "sync_misuse"
	// FatalStackOverflow is a goroutine's stack past its limit.
	FatalStackOverflow FatalKind = "stack_overflow"
	// FatalNativeFault is a signal raised in native code, as the store driver's
	// engine is, or by memory the program did not own.
	FatalNativeFault FatalKind = "native_fault"
	// FatalDeadlock is every goroutine asleep.
	FatalDeadlock FatalKind = "deadlock"
	// FatalOther is any other fatal error the runtime raised.
	FatalOther FatalKind = "other"
)

var fatalKinds = []FatalKind{FatalPanic, FatalConcurrentMap, FatalSyncMisuse, FatalStackOverflow,
	FatalNativeFault, FatalDeadlock, FatalOther}

// maxCrashRead bounds what is read of a crash's output: the crashing goroutine is
// printed first, and a deadlock's every goroutine after it adds nothing a report
// may carry.
const maxCrashRead = 256 << 10

// crash is what a crash's output says, typed.
type crash struct {
	kind FatalKind
	// panicKind is a panic's kind, with [FatalPanic] alone.
	panicKind panics.Kind
	// frames are the crashing goroutine's module frames, innermost first: all
	// of them, since whether the crash is exposed reads every one.
	frames []panics.Frame
}

// readCrash reads a crash's output, false for one no report is made of: an
// empty file, a trace it cannot read, a signal another process sent, or a host
// running out of memory or threads, which no maintainer can mend.
func readCrash(r io.Reader) (crash, bool) {
	raw, err := io.ReadAll(io.LimitReader(r, maxCrashRead))
	if err != nil {
		return crash{}, false
	}
	return parseCrash(string(raw))
}

func parseCrash(text string) (crash, bool) {
	lines := strings.Split(text, "\n")
	start := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) != "" })
	if start < 0 {
		return crash{}, false
	}
	lines = lines[start:]
	printed := stacks.Read(text)
	if s, ok := signalOver(lines); ok {
		if s.sent(runtime.GOOS) {
			return crash{}, false
		}
		return s.crash(printed), true
	}
	var c crash
	switch first := lines[0]; {
	case strings.HasPrefix(first, "panic: "):
		c.kind, c.panicKind = FatalPanic, panics.KindOfMessage(strings.TrimPrefix(first, "panic: "))
	case strings.HasPrefix(first, "[signal "):
		c.kind = FatalNativeFault
	}
	var system, crashing *stacks.Stack
	for i := range printed {
		switch at := &printed[i]; {
		case at.System && system == nil:
			system = at
		case !at.System && at.State == stacks.Running && crashing == nil:
			crashing = at
		}
	}
	thrower := crashing
	if system != nil {
		thrower = system
	}
	if thrower != nil && hostExhausted(thrower.Functions) {
		return crash{}, false
	}
	if c.kind == "" {
		c.kind = fatalKindOf(system, crashing)
	}
	if crashing != nil {
		c.frames = crashing.Module
	}
	return c, true
}

// endingSignal is a signal that ended the process with no panic in between, as
// the runtime prints it over the stacks.
type endingSignal struct {
	name string
	// code is its si_code, which says where it came from.
	code string
	// native says it reached a thread running native code.
	native bool
}

// signalOver reads the lines over the stacks: the signal's name, where its thread
// stood with the code, and whether that was in native code. False for a crash
// that no signal ended.
func signalOver(lines []string) (endingSignal, bool) {
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "PC=") {
		return endingSignal{}, false
	}
	_, code, ok := strings.Cut(lines[1], " sigcode=")
	if !ok {
		return endingSignal{}, false
	}
	name, _, _ := strings.Cut(lines[0], ":")
	code, _, _ = strings.Cut(code, " ")
	return endingSignal{name: name, code: code,
		native: len(lines) > 2 && lines[2] == "signal arrived during cgo execution"}, true
}

// sent says that another process sent it, to be shown the stacks or to end this
// one: a SIGQUIT always, and any other whose code is 0 (SI_USER). A native
// library's own abort has that code on macOS too, so there one that reached
// native code is the library's.
func (s endingSignal) sent(goos string) bool {
	return s.name == "SIGQUIT" || s.code == "0" && (goos != "darwin" || !s.native)
}

// crash is the signal as one, at the goroutine whose thread it reached: the first
// printed, whatever its state, which in native code is a system call's.
func (s endingSignal) crash(printed []stacks.Stack) crash {
	c := crash{kind: FatalOther}
	if s.native {
		c.kind = FatalNativeFault
	}
	if len(printed) > 0 {
		c.frames = printed[0].Module
	}
	return c
}

// fatalKindOf reads a fatal error's kind from the runtime frames that raised it.
func fatalKindOf(system, crashing *stacks.Stack) FatalKind {
	switch {
	case system != nil && slices.Contains(system.Functions, "runtime.newstack"):
		return FatalStackOverflow
	case crashing == nil:
		return FatalDeadlock
	}
	switch innermost := firstOf(crashing.Functions); innermost {
	case "internal/runtime/maps.fatal":
		return FatalConcurrentMap
	case "internal/sync.fatal", "sync.fatal":
		return FatalSyncMisuse
	}
	return FatalOther
}

// hostExhausted reports a throw the host's memory or threads ran out under: the
// runtime frames between the throw and the first frame outside the runtime are an
// allocation's or a thread's.
func hostExhausted(functions []string) bool {
	for _, fn := range functions {
		if !strings.HasPrefix(fn, "runtime.") {
			return false
		}
		for _, mark := range []string{"mallocgc", "mcache", "mheap", "sysMap", "sysUsed", "sysAlloc",
			"persistentalloc", "Arena", "arena", "newosproc", "newm"} {
			if strings.Contains(fn, mark) {
				return true
			}
		}
	}
	return false
}

func firstOf(functions []string) string {
	if len(functions) == 0 {
		return ""
	}
	return functions[0]
}
