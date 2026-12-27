// Package host runs the programs that modules bring. A program is WebAssembly that a
// company installed and nobody here has read, so it is run as one that would do harm:
// [Host.Run] asks it one question, does for it what the engine's side allows, returns
// its answer, and leaves nothing of the run behind. What the two say to each other is
// internal/module/host/protocol's. This package is how a program runs and what holds
// it. Why it is done this way, and what else was tried, is ADR-3795.
//
// # A process for each program
//
// A program runs in a worker, a process of its own: the engine's own binary started as
// `crewlet module-worker` ([WorkerCommand]), as dictation's recognizer is
// (internal/speech). A worker reads one program, compiled ahead ([Host.Prepare]), and
// runs it as often as it is asked, side by side. EACH RUN IS A FRESH INSTANCE: it
// begins with its question and nothing of the run before, so two agents' runs share
// nothing, and a program that breaks breaks one.
//
// The engine and a worker speak in frames over the worker's standard input and output
// (frames.go), each with a run's number and a piece of what that run reads or writes.
// The engine trusts none of it. A frame that says something it could not is a worker
// that is not to be trusted with the next, and ends it.
//
// A PROGRAM'S INPUT IS PULLED. A worker says that a run waits for input, and the engine
// then sends what there is, a line at most. So the engine knows at each moment whether
// a run computes or waits, which is what its clock goes by, and one that waits for
// something nobody owes it is ended at once.
//
// # What holds a program
//
// Each wall is there for what gets past the one before it.
//
//   - WEBASSEMBLY, on every platform. A program has a memory of its own and the
//     functions it is handed, which are WASI preview 1's. They reach its two pipes, its
//     standard error, a clock and random numbers, and no file, socket or variable. What
//     gets past is a fault in the machine code the runtime (wazero) makes of it.
//   - A PROCESS, on every platform. Three descriptors and the questions of its own
//     module's runs are all there is in it, and nothing of the engine's environment.
//     What ends it ends no other module's. But it runs as the engine's user, who can
//     read the engine's files and that environment.
//   - LANDLOCK, on Linux from 5.13 where it is switched on. Before the program is read
//     it leaves a worker this binary, the libraries that is linked to, and the program's
//     folder, to read. From 6.7 it also takes TCP, and from 6.12 signals to a process
//     outside. A process sets it for itself, so a container needs no right for it.
//   - SYSTEM CALL FILTERS, on every Linux. The first is set before the program is read
//     and takes sockets, of which Landlock knows one kind, and starting programs. The
//     second is set once it is loaded and leaves the thirty calls or so a Go program
//     computes with: nothing is opened, connected, started or signalled, and no memory
//     is made code. What gets past is a fault in how the kernel answers those.
//
// ON macOS THE LAST TWO ARE MISSING, and the host says so once
// (module_worker_unlocked). A fault in the runtime there is one in a process that can
// read what the engine's user can.
//
// A worker puts them up in this order. It gives up its descriptors, its core files and
// new privileges, goes behind Landlock, and starts its own binary again: Landlock holds
// the thread that asks and what that starts, Go has several threads from its first
// moment, and this binary cannot make a call on all of them ([syscall.AllThreadsSyscall]
// refuses one that loads C libraries), so only what is started again is held as a whole.
// Then it sets the first filter, loads its program, sets the second, tries whether a
// file and a socket are refused, and only then says that it has loaded. NO FILTER, NO
// RUN. A kernel without Landlock runs programs behind the filters alone, and the host
// says that too.
//
// # Compiling
//
// A program is compiled once on each node, by a process that does that and ends, into
// the folder its workers read. The folder is named by the program's SHA-256, beside the
// engine's native libraries ([nativelib.CacheRoot]), and has to be the engine's own: what
// is in it runs. A compiler reads what somebody else wrote and can take minutes over it,
// or all the memory there is, so it has a deadline and a cap, and it is behind Landlock
// and the first filter.
//
// What is kept can be damaged, or cleaned away under a running engine. Where a worker
// does not load, its program is prepared from nothing, once, before a run hears of it.
// What did not compile, or did not load then either, is not tried again for a while
// ([limits].again). What this node could not do, such as have the file or start a process,
// is not held against the program: the next run tries again.
//
// # Time
//
// A run has ten seconds of its own ([limits].own): from when it has its worker, less
// what it spends waiting for a call, so a program that asks a slow vendor thirty times is
// not slow. The whole is the caller's to bound, with its context. A run that is over is
// told to end, which a program that computes hears at its next loop or call, and where
// that takes more than [limits].grace its worker is ended.
//
// A worker's threads yield the processors to the engine's ([niceness]), so programs
// that compute without an end take what nobody else wants of them.
//
// # Memory
//
// A node keeps one line for all of it ([MemoryOf], internal/nodebudget). A run has its
// turn where the line has room for its cap, and for its worker where there is none yet,
// FIRST COME, FIRST SERVED. One exception: no module has more than half of the node's
// runs, so one that hangs in every run leaves the others theirs. Where there is no room,
// the idle worker used least recently is ended. One without a run for [limits].idle is
// ended whether there is or not. A program that once loaded leaves no room for a run is
// refused.
//
// A compile stands in the same queue, for [compileRoom] or, on a node that keeps less,
// for the whole line. What comes after it waits until it has that, and on such a node
// until it is done.
//
// A run's cap is on its WebAssembly memory. A program's tables, its call stack and what
// the runtime holds for it are outside that, so the kernel holds the process as a whole
// (RLIMIT_AS, on Linux) to what it had mapped once loaded, the caps of the runs it may
// have, and [spareRoom]. What goes past that ends the worker with every run in it, all of
// one module's. So a program that sets out to can hold more than the line has for it until
// its deadline, 1.1 GiB at the most with what its loading had mapped, and the kernel is
// told to end a worker before the engine.
//
// NOT COUNTED IN THE LINE is what the engine itself holds for a run, in its own heap: a
// line the program has yet to end, its calls and the pieces of their answers, 10 MiB at
// the most (internal/module/host/protocol), and what is kept of those answers by whoever
// answers its calls (internal/module/ask).
//
// # Measured
//
// With the release's build of this binary, in two cores of a build machine that others
// used too. "Lean" is a Go program with encoding/json and no more, 4.4 MB. "Full" is one
// written as the engine's own clients are, with net/http and ES256, 12.1 MB.
//
//	                                       lean      full
//	compiled, on two processors            1.7 s     4.8 s
//	  the most it held                     109 MiB   224 MiB
//	first answer, its worker not running   0.26 s    0.55 s
//	loaded, it holds                       34 MiB    77 MiB
//	one event of 10 KB, p50 and p95        19, 33    32, 47 ms
//	twenty requests of 100 ms              0.26 s    0.29 s
//	each more run waiting for a vendor     3 MiB     7 MiB
//
// Of a program of some hundred bytes a run takes 0.3 ms, and its worker, from nothing to
// its first answer, 111 ms: two starts of this binary at 45 ms each. The limits
// (limits.go) go by these.
package host
