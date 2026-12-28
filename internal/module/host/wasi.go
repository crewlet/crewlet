package host

import (
	"context"
	"encoding/binary"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// provide gives a runtime's programs WASI preview 1, with one thing that the runtime
// itself has for a file alone: AN INPUT THAT DOES NOT BLOCK, for a program that asks for
// one. Its read is told at once that nothing has come, and it waits with poll_oneoff,
// for its input and a time of its own together.
//
// Go asks for it as a program starts. Refused it, a goroutine that reads the answer to a
// request stops all the others until that has come, and every timer with them.
func provide(ctx context.Context, r wazero.Runtime) error {
	wasi := r.NewHostModuleBuilder(wasi_snapshot_preview1.ModuleName)
	wasi_snapshot_preview1.NewFunctionExporter().ExportFunctions(wasi)
	const i32 = api.ValueTypeI32
	for name, does := range map[string]func(*input, api.Memory, uint32, uint32) errno{
		"fd_fdstat_get":       (*input).stat,
		"fd_fdstat_set_flags": (*input).setFlags,
	} {
		wasi.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, m api.Module, stack []uint64) {
			in := ctx.Value(inputKey{}).(*input) //nolint:forcetypeassert // program.run puts it there
			stack[0] = uint64(does(in, m.Memory(), api.DecodeU32(stack[0]), api.DecodeU32(stack[1])))
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export(name)
	}
	_, err := wasi.Instantiate(ctx)
	return err
}

// inputKey finds a run's input in the context that its functions are called with.
type inputKey struct{}

// errno is how a call went, in WASI's numbers.
type errno uint32

const (
	went       errno = 0
	noFile     errno = 8
	badAddress errno = 21
	badFlags   errno = 28
	notHere    errno = 52
)

// What a descriptor says of itself. A run's three are character devices, as a terminal
// is, and nobody can seek in one.
const (
	characterDevice = 2
	rights          = 1<<1 | 1<<3 | 1<<6 | 1<<27 // to read, set flags, write and poll

	nonBlocking = 1 << 2
	inSync      = 1<<1 | 1<<3 | 1<<4 // three ways to write through to a disk
)

// stat is fd_fdstat_get.
func (i *input) stat(memory api.Memory, fd, at uint32) errno {
	if fd > 2 {
		return noFile
	}
	var says [24]byte
	says[0] = characterDevice
	if fd == 0 && i.atOnce {
		says[2] = nonBlocking
	}
	binary.LittleEndian.PutUint64(says[8:], rights)
	if !memory.Write(at, says[:]) {
		return badAddress
	}
	return went
}

// setFlags is fd_fdstat_set_flags. What a program writes is taken as it comes, so that
// always blocks, and says so.
func (i *input) setFlags(_ api.Memory, fd, flags uint32) errno {
	switch {
	case fd > 2:
		return noFile
	case flags&inSync != 0:
		return badFlags
	case fd > 0 && flags&nonBlocking != 0:
		return notHere
	case fd == 0:
		i.atOnce = flags&nonBlocking != 0
	}
	return went
}
