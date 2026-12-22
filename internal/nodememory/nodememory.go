// Package nodememory reads the memory this node's processes may hold: the
// least of the machine's physical memory and every cgroup limit above the
// process (memory_linux.go), or the machine's on Darwin. It is the one reader,
// for every holder whose bound is a share of the node's memory: Gitlet's
// transfer lane and cache budget (internal/gitlet/gitproc).
//
// A figure that cannot be read is an error, never a guess: a bound guessed
// from nothing is the OOM it exists to prevent, and each caller decides what
// it does without one.
//
// A test declares the memory a node it boots is told it has on the context
// that boots it ([Declare]): a fixture's figure, so what Gitlet sizes and
// refuses is the case's and never the runner's (internal/engine's
// ErrUndeclaredCodeCache).
package nodememory

import (
	"context"

	"github.com/crewlet/crewlet/internal/procfs"
)

// Reader reads the memory this node's processes may hold: [Read], or a test's.
type Reader func() (Memory, error)

// Fixed is a [Reader] answering bytes whenever it is asked: a test's figure.
func Fixed(bytes int64) Reader {
	m := Memory{Bytes: bytes, From: "declared"}
	return func() (Memory, error) { return m, nil }
}

// Declare is ctx carrying read as how a node booted under it reads its
// memory, in place of its own: a test's figure, or one it lowers in place.
func Declare(ctx context.Context, read Reader) context.Context {
	return context.WithValue(ctx, declaredKey{}, read)
}

// Declared is the [Reader] [Declare] put on ctx, or nil.
func Declared(ctx context.Context) Reader {
	read, _ := ctx.Value(declaredKey{}).(Reader)
	return read
}

type declaredKey struct{}

// Memory is the memory this node's processes may hold, and From the file or
// call that bound it, which an operator reads to see why. Group is the control
// group that sets it, whose use counts against it (internal/machine), the zero
// Group where the memory is the machine's own.
type Memory struct {
	Bytes int64
	From  string
	Group procfs.Group
}

// The sources of a machine's own memory, as [Memory.From] names them where
// no limit above the node's process is less.
const (
	FromMemTotal  = "/proc/meminfo"
	FromHWMemsize = "sysctl hw.memsize"
)

// Machines is whether m is the machine's own memory, not a limit set above
// the node's process (a cgroup's, so its container's): what a node short of
// memory is given more of.
func (m Memory) Machines() bool { return m.From == FromMemTotal || m.From == FromHWMemsize }
