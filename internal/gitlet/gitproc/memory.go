package gitproc

import (
	"cmp"
	"fmt"
	"runtime"

	"github.com/crewlet/crewlet/internal/nodememory"
)

// The transfer lane is bounded by memory, not cores (package doc, "Slots:
// three lanes, each sized by what it spends"): a container with a memory limit
// and no CPU limit sees every core of its host, so a lane sized by cores alone
// admits transfers its memory cannot hold (64 cores and 16 GiB: 256 transfers
// that could hold 56 GiB).
//
// The node's memory is the least of its physical memory and every cgroup
// limit above the process (internal/nodememory). Where it cannot be read New
// refuses: a lane guessed from nothing is the OOM this prevents. The pool reads
// it once, its lanes being fixed for its life; a budget holder rereads it
// ([Pool.ReadMemory]) to follow a container resized in place.

// CoreMemory is the memory a Gitlet node is taken to have for each core of its
// git pool (the read lane's slots): the shape every memory figure of the
// node's git lanes is held inside.
//
// 2 GiB, the least a vCPU is sold with (compute-optimised shapes), so lanes
// sized to fit it fit every shape a Gitlet node runs on. A shape, not a
// reading: a node with less a core runs only the transfers its memory backs
// (TransferShare).
const CoreMemory int64 = 2 << 30

// TransferShare is how much of a node's memory backs each transfer of the
// transfer lane's default: a core's CoreMemory shared among its
// TransfersPerProcess transfers, 512 MiB.
const TransferShare = CoreMemory / TransfersPerProcess

// TransferMemory is the most one transfer is taken to hold when nothing about
// its repository is known: what a node keeps back for each transfer admitted.
//
// 224 MiB, so four a core stay under 896 MiB: the delta window
// (pack.windowMemory, twice the blob limit, 100 MiB at the defaults), the
// base cache (core.deltaBaseCacheLimit, 96 MiB, again per thread lent to a
// receive-pack, and loans never reach the read lane's width) and the object
// list of ~120 000 objects at TransferBytesPerObject. A lane cannot know a
// larger repository, so whoever does charges its objects. pack.windowMemory
// caps only the window's entries: a search over whole max_blob_bytes blobs
// holds ~74 MiB more (compact's BenchmarkCompact; CompactWindowBytes), but a
// transfer sends its packs' deltas as stored, so this figure stands.
const TransferMemory int64 = 224 << 20

// ReadMemory is what one read-lane slot is taken to hold: what a node keeps
// back for each (internal/nodebudget's ReadLane), as the lane admits a slot a
// core whatever the memory.
//
// 128 MiB, measured (peak anonymous memory, git 2.56): over crewlet's history
// cut at its newest commit within 100 000 objects (81 696), diff --stat across
// the whole tree held 105 MiB, grep 37 and rev-list --objects 28, rounded up a
// fifth. The base differs from TransferMemory's 120 000-object list: a read
// walks a tree, not an object list. It grows with the tree: 146-171 MiB at
// 543 000 objects, as a transfer's does past TransferMemory.
const ReadMemory int64 = 128 << 20

// TransferBytesPerObject is the memory one transfer of a whole repository (a
// clone's pack-objects) holds for every object in the repository's packs,
// past what TransferMemory covers.
//
// 240 bytes, measured (internal/gitlet/cache's BenchmarkMidx,
// memory/step=clone-walk, git 2.43's peak anonymous memory): a clone walking
// a repository with no bitmap held 670 MiB over 2.97 million objects and
// 132 MiB over 296 000, about 200 bytes an object over a fixed ~75 MiB,
// rounded up a fifth.
// A bitmap needs less, but the walk is the figure: the largest repositories
// are those whose bitmap a node cannot hold. Mapped pack pages are not
// counted: the kernel reclaims them under pressure rather than killing anybody.
const TransferBytesPerObject = 240

// defaultTransfers is the TRANSFER lane's size when Options.MaxTransfers is 0
// on a pool of cores read slots over memory bytes, the node's less what
// Options.Reserve keeps: TransfersPerProcess a core, and no more than one for
// every TransferShare of the memory, and at least one, since a node with no
// transfer serves no clone, so a node whose reserve takes its memory runs one.
func defaultTransfers(cores, memory int64) int64 {
	return min(TransfersPerProcess*cores, max(1, memory/TransferShare))
}

// resolveMemory is what New sizes the lanes by: the node's memory, read now by
// read (Options.ReadMemory, nodememory.Read but in the suite).
func resolveMemory(read nodememory.Reader) (nodememory.Memory, error) {
	m, err := read()
	if err == nil && m.Bytes <= 0 {
		err = fmt.Errorf("it read as %d bytes from %s", m.Bytes, m.From)
	}
	if err != nil {
		return nodememory.Memory{}, fmt.Errorf("gitproc: the node's memory could not be read, and the transfer lane "+
			"is sized by it (a transfer holds up to %d bytes, and %d an object of its repository): %w",
			TransferMemory, TransferBytesPerObject, err)
	}
	return m, nil
}

// resolveReserve is what o.Reserve keeps of a node of memory bytes and
// readSlots read slots: nothing without one, and a refusal for a negative
// answer, which would size the lanes past the memory read.
func resolveReserve(o Options, memory int64, readSlots int) (int64, error) {
	if o.Reserve == nil {
		return 0, nil
	}
	kept := o.Reserve(memory, readSlots)
	if kept < 0 {
		return 0, fmt.Errorf("gitproc: Options.Reserve kept %d bytes of a node of %d: what the node keeps "+
			"beside Gitlet is never negative", kept, memory)
	}
	return kept, nil
}

// processesHeld is the most read slots, of most or fewer, whose lanes a node
// of memory bytes holds beside what it keeps for them (Options.Reserve, the
// read lane among it) and Options.Background: their transfers,
// Options.MaxTransfers where set and their default otherwise. Zero where not
// even one does. The largest is found from the top, as more slots can keep
// less: a node's box line gives way to Gitlet's shape (internal/nodebudget).
func processesHeld(o Options, memory int64, most int) (int, error) {
	for slots := most; slots >= 1; slots-- {
		kept, err := resolveReserve(o, memory, slots)
		if err != nil {
			return 0, err
		}
		transfers := int64(o.MaxTransfers)
		if transfers == 0 {
			transfers = defaultTransfers(int64(slots), max(0, memory-kept))
		}
		if kept+transfers*TransferMemory+o.Background <= memory {
			return slots, nil
		}
	}
	return 0, nil
}

// ProcessesHeld is the most read slots, of Options.MaxProcesses or, unset, of
// the cores, whose lanes the node's memory held as New read it, with
// Options.Background beside them; zero where not even one did. An unset
// MaxProcesses is sized to it, and at least one.
func (p *Pool) ProcessesHeld() int { return p.lanes.Held }

// Reserved is what New kept of the node's memory beside Gitlet before sizing
// the lanes (Options.Reserve), fixed for the pool's life as the lanes are.
func (p *Pool) Reserved() int64 { return p.lanes.Reserved }

// ReservedAt is what Options.Reserve keeps of a node of memory bytes: what the
// node would keep beside Gitlet given that memory, as a short node is told to
// have (internal/gitlet/cache's MemoryNeeded). Never negative.
func (p *Pool) ReservedAt(memory int64) int64 {
	return p.lanes.ReservedAt(memory)
}

// Memory is the node's memory as New read it, and what the pool's lanes were
// sized by.
func (p *Pool) Memory() nodememory.Memory { return p.lanes.Memory }

// Lanes is how New sized the pool's lanes.
func (p *Pool) Lanes() Lanes { return p.lanes }

// Lanes is how a pool's lanes are sized on the node's memory: what [New]
// sizes them by, and what [SizeLanes] answers alone, running nothing, for a
// node whose pool is not built (internal/engine's object store migration
// sizes the lines the node would keep on the target's backend).
type Lanes struct {
	// Memory is the node's memory as Options.ReadMemory read it, and Cores
	// the cores the lanes were sized for.
	Memory nodememory.Memory
	Cores  int
	// Reads is the read lane's slots, sized by ReadsBy (gitlet.max_processes,
	// memory or cores), and Transfers the transfer lane's.
	Reads     int64
	ReadsBy   string
	Transfers int64
	// Held is [Pool.ProcessesHeld], Reserved [Pool.Reserved].
	Held     int
	Reserved int64

	reserve func(memory int64, readSlots int) int64
}

// ReservedAt is [Pool.ReservedAt] of a pool sized as l.
func (l Lanes) ReservedAt(memory int64) int64 {
	if l.reserve == nil {
		return 0
	}
	return max(0, l.reserve(memory, int(l.Reads)))
}

// SizeLanes sizes the lanes of a pool of o as [New] does, without git.
func SizeLanes(o Options) (Lanes, error) {
	if o.MaxProcesses < 0 {
		return Lanes{}, fmt.Errorf("gitproc: gitlet.max_processes %d is negative: 0 is one a core", o.MaxProcesses)
	}
	if o.MaxTransfers < 0 {
		return Lanes{}, fmt.Errorf("gitproc: gitlet.max_transfers %d is negative: 0 is %d for each process slot",
			o.MaxTransfers, TransfersPerProcess)
	}
	if o.Cores < 0 || o.Background < 0 {
		return Lanes{}, fmt.Errorf("gitproc: Options.Cores %d and Options.Background %d are never negative",
			o.Cores, o.Background)
	}
	memory, err := resolveMemory(o.memoryReader())
	if err != nil {
		return Lanes{}, err
	}
	l := Lanes{Memory: memory, Cores: cmp.Or(o.Cores, runtime.GOMAXPROCS(0)), reserve: o.Reserve}
	if l.Held, err = processesHeld(o, memory.Bytes, cmp.Or(o.MaxProcesses, l.Cores)); err != nil {
		return Lanes{}, err
	}
	l.Reads, l.ReadsBy = int64(o.MaxProcesses), "gitlet.max_processes"
	if l.Reads == 0 {
		l.Reads, l.ReadsBy = int64(max(1, l.Held)), "memory"
		if l.Held == l.Cores {
			l.ReadsBy = "cores"
		}
	}
	if l.Reserved, err = resolveReserve(o, memory.Bytes, int(l.Reads)); err != nil {
		return Lanes{}, err
	}
	l.Transfers = int64(o.MaxTransfers)
	if l.Transfers == 0 {
		l.Transfers = defaultTransfers(l.Reads, max(0, memory.Bytes-l.Reserved))
	}
	return l, nil
}

// memoryReader is Options.ReadMemory, or nodememory.Read where it is unset.
func (o Options) memoryReader() nodememory.Reader {
	if o.ReadMemory == nil {
		return nodememory.Read
	}
	return o.ReadMemory
}

// ReadMemory is the node's memory now, read again as New read it
// (Options.ReadMemory). A budget holder (the cache's maintenance) rereads it
// rather than keeping New's, so a container resized in place is held to its
// new limit before a restart resizes the lanes.
func (p *Pool) ReadMemory() (nodememory.Memory, error) { return p.readMemory() }
