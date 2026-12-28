package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	wasys "github.com/tetratelabs/wazero/sys"

	"github.com/crewlet/crewlet/internal/textcut"
)

// programFile is a program in its folder. What the runtime compiles of it is beside
// it.
const programFile = "program.wasm"

// program is a module's program, ready to run.
type program struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
}

// load reads the program in s.dir and compiles it, or reads what an earlier load of
// the same runtime compiled. It refuses a program that could never run.
func load(ctx context.Context, s settings) (*program, error) {
	wasm, err := os.ReadFile(filepath.Join(s.dir, programFile))
	if err != nil {
		return nil, fmt.Errorf("reading the program: %w", err)
	}
	if got := sha256.Sum256(wasm); hex.EncodeToString(got[:]) != s.digest {
		return nil, fmt.Errorf("the program in %s has SHA-256 %x, want %s", s.dir, got, s.digest)
	}
	// Both kinds begin alike, and a component's fifth byte says it is no module.
	if component := []byte("\x00asm\x0d\x00\x01\x00"); bytes.HasPrefix(wasm, component) {
		return nil, errors.New("the program is a WebAssembly component: build it as a module for WASI preview 1 (wasip1)")
	}
	cache, err := wazero.NewCompilationCacheWithDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("opening the compiled form's folder: %w", err)
	}
	// Compiled or not at all: this runtime's interpreter is what it falls back to
	// where it cannot compile, some fifty times slower. And WITHOUT ITS OWN CHECK for a
	// run that is over, WithCloseOnContextDone, for which the compiled code calls Go at
	// every loop ([input.endIfOver] is in its place).
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler().
		WithCompilationCache(cache).
		WithMemoryLimitPages(uint32(s.memory>>16)). //nolint:gosec // a cap the engine chose
		// Go's own reader of it is not made for one somebody wrote to harm it.
		WithDebugInfoEnabled(false))
	if err = provide(ctx, runtime); err != nil {
		return nil, fmt.Errorf("loading WASI: %w", err)
	}
	compiled, err := runtime.CompileModule(experimental.WithCompilationWorkers(ctx, s.cpus), wasm)
	if err != nil {
		return nil, fmt.Errorf("the program does not compile: %w", err)
	}
	const wasi = wasi_snapshot_preview1.ModuleName
	provided := runtime.Module(wasi).ExportedFunctionDefinitions()
	for _, f := range compiled.ImportedFunctions() {
		if module, name, _ := f.Import(); module != wasi || provided[name] == nil {
			return nil, fmt.Errorf("the program needs the function %s of %s, and there is only WASI preview 1 (%s)",
				name, module, wasi)
		}
	}
	if len(compiled.ImportedMemories()) > 0 {
		return nil, errors.New("the program wants its memory from outside: it has to bring its own")
	}
	if compiled.ExportedFunctions()["_start"] == nil || compiled.ExportedMemories()["memory"] == nil {
		return nil, errors.New("the program is a library: build it as a command, which exports _start and its memory")
	}
	return &program{runtime: runtime, compiled: compiled}, nil
}

// maxFault bounds what is told of why the runtime ended an instance: the reason, and
// the calls that led there.
const maxFault = 2 << 10

// run runs the program once, in an instance of its own, until it ends, or calls its host
// once the run is over.
func (p *program) run(ctx context.Context, in *input, out output) (end ending) {
	var said ends
	defer func() {
		// The runtime panics where an instance's first memory cannot be had.
		if fault := recover(); fault != nil {
			end.Fault = textcut.Within(fmt.Sprintf("the runtime gave it up: %v", fault), maxFault)
		}
		end.Said = said.String()
	}()
	config := wazero.NewModuleConfig().WithName("").WithArgs("module").
		WithStdin(in).WithStdout(written{in, out}).WithStderr(written{in, &said}).
		WithRandSource(rand.Reader).WithNanosleep(in.nap).WithOsyield(in.endIfOver).
		WithWalltime(in.walltime, wasys.ClockResolution(time.Microsecond)).WithNanotime(in.nanotime, 1)
	ctx = context.WithValue(ctx, inputKey{}, in)
	instance, err := p.runtime.InstantiateModule(
		experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(allocate)), p.compiled, config)
	if instance != nil {
		defer func() { _ = instance.Close(ctx) }()
	}
	var exit *wasys.ExitError
	switch {
	case errors.As(err, &exit):
		end.Exit = exit.ExitCode()
	case err != nil:
		end.Fault = textcut.Within(err.Error(), maxFault)
	}
	return end
}
