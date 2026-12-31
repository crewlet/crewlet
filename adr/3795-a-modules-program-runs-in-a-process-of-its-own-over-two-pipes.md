# ADR-3795: A module's program runs in a process of its own, over two pipes

- **Status:** accepted
- **Authority:** `internal/module/host`
- **Enforced-by:**
  - `internal/module/host.TestAProgramEndsOnlyItsOwnRun`
  - `internal/module/host.TestAProgramThatNeverCallsIsEndedWithItsProcess`
  - `internal/module/host.TestAWorkerThatLiesIsEnded`
  - `internal/module/host.TestAWorkerThatTakesTooMuchIsEnded`
  - `internal/module/host.TestAWorkerBehindItsWalls`
  - `internal/module/host.TestTheRequestsOfOneRunGoSideBySide`
  - `internal/module/host/native.TestTheEngineDoesNotImportIt`
  - `internal/module/host.TestAWorkerThatRootStarts`
- **Measured:** a 12 MB Go program written as the engine's own vendor clients are, in a release build on two cores. Compiling it takes 4.9 s and 217 MiB, once on each node. Its first answer takes 0.48 s where no process of it runs. After that an event of 10 KB takes 24 ms (p95 41 ms), and twenty requests to a vendor that takes 100 ms take 0.21 s. Loaded, it holds 76 MiB, and 7 MiB more for each run that waits.
- **Cost-when-tried:** the same program inside the calling process answered 2 ms sooner a run. Twenty requests of 100 ms took 2.1 s through an imported function and 0.17 s over the pipes. Fifteen bytes that say they hold 268 million functions had the runtime ask for a gigabyte, and Go ends a process that is refused memory. A process behind Landlock alone still opened a socket and listened on it. With the runtime's own way to end a run, a list of 4.9 MB took 6.2 s to read and not 1.8 s.
- **Tag-status:** unreleased

## The decision

A module can bring a program for what its definition cannot say. Whoever installs it
has not read it, so the engine runs it as one that would do harm.

**The program is WebAssembly**, a command for WASI preview 1. One build runs on every
node, and the runtime hands it no file, no socket and no variable.

**The runtime is wazero**, which is written in Go. The engine has no cgo in any release
it builds, and this keeps it so.

**It runs in a process of its own**, the engine's binary started as a worker, one for
each program. A runtime that turns a stranger's bytes into machine code will have a
fault some day, and it is then one in a process that holds nothing.

**The process puts up its own walls** before it runs any of the module's code. On Linux
it gives up files, sockets, starting programs, and root's rights where the engine has any.
On macOS it gives up nothing, so a program there has WebAssembly and the process alone. A
node on macOS runs programs all the same and says so: it is what people develop on, and
refusing would have them run the program with no wall at all.

**A run that is over ends at its program's next call**, to read, write, wait or look at
the clock, and the others in the process go on. A program that computes on without a call
is ended with its process, and the other runs of the same module with it.

**The engine and the program talk over the program's standard input and output**, a line
of JSON at a time: a question, the calls the program makes meanwhile, and an answer. So
any language can write one, a program has many calls under way at once, and the same
program runs as an ordinary process while somebody is writing it.

**The program is one file**, and is handed no other and no argument. So one in Python or
JavaScript carries its interpreter and its script, and one in Python its standard library
too, compiled ahead: with the library's source, an event took 1.3 s. Both fit in the one
file. A tool that reads 200 KB in two requests takes 13 ms in JavaScript, a file of
1.4 MB made by Javy, and 40 ms in Python, one of 27 MB made by py2wasm.

## Why the obvious alternatives are wrong

**Inside the engine's process** saves a process and 2 ms a run. A fault in what the
runtime compiled then ends the engine. So does a program that asks its compiler for more
memory than there is, and nothing in the same process can stop a compile that never ends.

**A runtime whose compiler is fuzzed without a pause**, Wasmtime, still published two
critical faults in it on 4 December 2026
([1](https://github.com/bytecodealliance/wasmtime/security/advisories/GHSA-wpp4-fx5c-2pjv),
[2](https://github.com/bytecodealliance/wasmtime/security/advisories/GHSA-grwg-pjfq-cww7)).
No runtime is the last wall, and Go reaches that one through cgo and a library for each
platform.

**A native program**, as Terraform's plugins are, answers ten times faster. The process's
walls would be its only ones, macOS has none of them, and its author would build it for
every platform. It stays as the way to run a program while writing it.

**A function for each call, imported into the program**, is what WebAssembly offers. The
program stands still until it returns, so a pass over twenty accounts asks for one after
another. Each language would bind the functions its own way, too.

**The runtime's own way to end a run** ends any program alone, one that never calls too.
wazero has the compiled code ask at each turn of each loop whether the run is over, by a
call to Go, and all that programs compute takes three times as long for the sake of one
that hangs. [A check inside the compiled code](https://github.com/wazero/wazero/pull/2533)
waits upstream.

**An instance kept from one run to the next** saves its start, some 30 ms. What one run
leaves behind would be there for the next, which may be another agent's.

**Landlock alone** is what a process can hold itself to with the least code. It knows
files and TCP. A socket for UDP is neither, nor is one for multipath TCP, which Go's own
listener opens. It also holds one thread and what that starts, and a Go program has
several from its first moment. Hence the system call filter beside it, and a worker that
starts itself again.

**bubblewrap, or a container for each module**, has to be on the host, or needs rights
that an engine in a container does not have. What a process gives up by itself needs
neither.

**macOS's own `sandbox-exec`** would be a wall there. Apple has deprecated it and
documents none of the rules it takes, so an update could change what it holds without a
word.

## What this does not decide

How a definition names its program, who calls it and what for. Which hosts a request may
go to and what signs it. What a person installing a module is told.
