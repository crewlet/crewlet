package host

import "time"

// MemoryOf is the line a node of memory bytes keeps for programs (internal/nodebudget):
// what all workers and a compile may hold at once.
func MemoryOf(memory int64) int64 { return min(max(memory/MemoryParts, leastMemory), mostMemory) }

// What a node gives its modules' programs. The package doc has what was measured.
const (
	// MemoryParts is how many parts of a node's memory the line is one of, where
	// neither bound sets it. A JUDGEMENT: a node of 8 GiB then has all there is use
	// for, and one of 4 GiB keeps an eighth and not a quarter.
	MemoryParts = 8

	// mostMemory is the eight runs a node has at once ([standard]), 576 MiB, in five
	// programs of the kind the engine's own clients would make, some 80 MiB each; or
	// a compile beside one such program with every run its module may have.
	mostMemory = 1 << 30

	// leastMemory is one such program with every run its module may have, some
	// 370 MiB, or a compile beside one such program with a run.
	leastMemory = 512 << 20

	// memoryCap is what one run may have. Ten thousand accounts of a vendor's are 3 MB
	// of JSON (protocol.MaxLine), which a Go program holds some ten times over while
	// it reads them.
	memoryCap = 64 << 20

	// beside is what a worker holds for one run past that: a result it has yet to
	// read, a line it writes, and the runtime's own.
	beside = 8 << 20

	// programRoom is what a worker is charged until it has loaded its program. The
	// largest measured, a Python written in Rust of 57 MB, took 228 MiB and then held
	// 156.
	programRoom = 256 << 20

	// compileRoom is what a compile may map at first. On two processors each of the catalog's
	// fourteen modules took 251 to 339 MiB. It leaves a node that keeps the least one loaded
	// program with a run, and one of 7 GiB the first start of a program that never ran there.
	compileRoom = 352 << 20

	// mostCompileRoom is what one has that this was too little for, or the whole line where
	// that is less. CPython's 33 MB took 435 MiB, and the 57 MB above 540. A Go program of
	// 52 MB, all of it code, would take 1.4 GiB, and is refused.
	mostCompileRoom = 640 << 20

	// spareRoom is what a worker may map past what it is charged: a heap in pieces of
	// 64 MiB, of which it holds a part, its threads' stacks, and a run's call stack at
	// its deepest, 192 MiB of those pieces while it is copied to grow.
	spareRoom = 256 << 20
)

// run is what one run is charged.
func (l limits) run() int64 { return l.memory + beside }

// standard are an engine's limits, on a node that keeps the most.
var standard = limits{
	// Two cores answer eight runs at once in 0.2 s each, and more at once would wait
	// for them holding memory. Half of them is the most a module has.
	runs: 8, each: 4,

	memory: memoryCap, program: programRoom, compile: compileRoom, mostCompile: mostCompileRoom, spare: spareRoom, line: mostMemory,

	// An event takes 30 ms, and one in a Python that compiles its own library first,
	// the slowest measured, 1.5 s. Three hundred pages of 500 KB, the most that a read
	// for the atlas comes to, take 55 s to read, and that has ten minutes in all. A run
	// that is over ends at its next call: two seconds is for a machine that has no
	// processor for it.
	own: 10 * time.Second, grace: 2 * time.Second,

	// Two processors compile in half the time of one. Four save a third of that again, and
	// need up to 80 MiB more, which the apps that go on meanwhile would not have (the package
	// doc, "Measured"). They are the engine's where it wants them: a compile gives way to it
	// ([walled.Niceness]).
	compilers: 2,

	// A start takes up to 0.7 s, which a module that hears something every few minutes
	// is not to pay each time.
	idle: 5 * time.Minute,

	// Both are for a machine that is short of everything: the slowest measured loaded
	// in 0.7 s and compiled in 15.
	loading: 30 * time.Second, compiling: 3 * time.Minute,

	// What did not compile once does not the next time either, unless the machine was
	// at fault.
	again: 5 * time.Minute,
}
