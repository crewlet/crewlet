# ADR-3795: A module's program runs in a process of its own, over two pipes

- **Status:** accepted
- **Authority:** `internal/module/host`
- **Enforced-by:**
  - `internal/module/host.TestAProgramEndsOnlyItsOwnRun`
  - `internal/module/host.TestAWorkerThatLiesIsEnded`
  - `internal/module/host.TestAWorkerThatTakesTooMuchIsEnded`
  - `internal/module/host.TestAWorkerBehindItsWalls`
  - `internal/module/host.TestTheRequestsOfOneRunGoSideBySide`
  - `internal/module/host/native.TestTheEngineDoesNotImportIt`
- **Measured:** a 12 MB Go program written as the engine's own vendor clients are, in a release build on two cores. Compiling it takes 4.8 s and 224 MiB, once on each node. Its first answer takes 0.55 s where no process of it runs. After that an event of 10 KB takes 32 ms (p95 47 ms), and twenty requests to a vendor that takes 100 ms take 0.29 s. Loaded, it holds 77 MiB, and 7 MiB more for each run that waits.
- **Cost-when-tried:** the same program inside the calling process answered 2 ms sooner a run. Twenty requests of 100 ms took 2.1 s through an imported function and 0.17 s over the pipes. Fifteen bytes that say they hold 268 million functions had the runtime ask for a gigabyte, and Go ends a process that is refused memory. A process behind Landlock alone still opened a socket and listened on it.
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
it gives up files, sockets and starting programs. On macOS it gives up nothing, so a
program there has WebAssembly and the process alone. A node on macOS runs programs all
the same and says so: it is what people develop on, and refusing would have them run the
program with no wall at all.

**The engine and the program talk over the program's standard input and output**, a line
of JSON at a time: a question, the calls the program makes meanwhile, and an answer. So
any language can write one, a program has many calls under way at once, and the same
program runs as an ordinary process while somebody is writing it.

**The program is one file**, and is handed no other and no argument. So one in Python or
JavaScript carries its interpreter and its script, and one in Python its standard library
too, compiled ahead: an event took 0.2 s with it so, and 1.3 s with its source. In
JavaScript one took 15 ms. Both were run over these pipes with the script as an argument
and Python's library in a folder. That they can be packed into the one file is not proven
yet.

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
