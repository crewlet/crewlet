// Package nodeshape says what a node of a given configuration holds memory
// for, as what its memory lines are computed from (internal/nodebudget): the
// executor's pools its roles run, its object store's buffers, its store's
// connections, and its Gitlet lanes.
//
// # Why it is apart from the engine
//
// Two callers need the same answer. The engine sizes the node it boots by it,
// and [MemoryReference] prints what nodes of ordinary shapes keep, for
// docs/reference/memory.md. A second copy of the rules would let the page state
// a node nobody runs, and the engine is no place for the one copy: everything
// that renders or checks a page imports internal/reference, which would then link
// the whole engine, and so would internal/gitlet/cache's suite, which holds the
// page to a real pool. So the pure part lives here and the engine adds what only a
// running process knows: its company's runs, its cores and how its memory is read.
//
// # What the reference page is for
//
// A figure a page states in prose is rewritten by every change that moves a
// memory line, in each page that states it, so two such changes conflict. The
// pages therefore name each line by its term and link the reference, and the
// figures are printed from the functions the node itself calls. The tests here
// hold both halves: a term a page links is one the reference prints, and a figure
// it prints does not come back to a page that gave it up.
//
// The generator reads no machine: every shape states its cores, so the page is
// the same wherever it is built.
package nodeshape

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/store"
)

// StateLogs is how many state logs a data node's replicated estate is opened
// for, each pinning one writer whose connection shares the page cache. The
// engine's register of domains is what opens it; a constant here because the
// register is the engine's, held to its length by internal/engine's
// TestTheStateLogsANodeIsSizedForAreTheRegisters.
const StateLogs = 14

// BoxReadsHeld is how many reads of the boxes on a node's host it makes at
// once for its peers: as many as its registration answered at once while the
// registration's own slots bounded them (queue.ConcurrentAnswers), so a host
// below that reads exactly as it did. What they hold in bytes is the node's
// answer budget's to bound: each collection holds its weight of it until its
// reply is written (internal/sandbox/executor's collectionWeight).
const BoxReadsHeld = queue.ConcurrentAnswers

// Node is what the memory lines of a node of profile, booted by boot on cores,
// with the company's files in files, are computed from, its page cache sized by its
// memory. The runs its company makes on its host ([nodebudget.Node.Runs]) are the
// caller's to add.
func Node(profile placement.NodeProfile, boot *config.Bootstrap, files []config.StoreObjects, cores int) nodebudget.Node {
	n := nodebudget.Node{Work: Work(profile, boot, files), Conns: connections(boot, cores), PageCacheSized: true}
	turns := node.TurnsAtOnce(boot.Node.MaxConcurrent)
	n.LiveAdvancesAtMost, n.LiveAdvancesAtMostBy = executor.LiveAdvancesAtMost(turns, cores)
	n.RestoresAtMost, n.RestoresAtMostBy = sandbox.RestoresAtMost(turns, cores)
	return n
}

// Work is what a node of profile runs of the executor's pools, which it
// keeps beside Gitlet before its git lanes and background budget are sized
// ([executor.NodeWork], whose package doc says why they are declared there):
// a node running seats hosts their boxes, collecting at its turns
// (node.max_concurrent) and reading them for its peers at [BoxReadsHeld], and
// seals and restores them where one of files is a bucket; one serving
// ingress answers people's transcript reads. Every node holds the buffers of
// each of files ([ObjectBuffers]), and a node copying its backups to a bucket
// holds that client's beside them ([BackupBuffers]).
//
// files IS EACH STORE THAT THE COMPANY'S FILES MAY BE IN, several while they are
// moved from one to another, and not only the one that boot names.
func Work(profile placement.NodeProfile, boot *config.Bootstrap, files []config.StoreObjects) executor.NodeWork {
	w := executor.NodeWork{PersonReads: profile.RunsIngress(), ObjectBuffers: BackupBuffers(boot)}
	bucket := false
	for _, store := range files {
		w.ObjectBuffers += ObjectBuffers(store)
		bucket = bucket || store.BackendOrDefault() == config.ObjectBackendS3
	}
	if profile.RunsSeats() {
		w.Boxes, w.Turns, w.PeerReads = true, node.TurnsAtOnce(boot.Node.MaxConcurrent), BoxReadsHeld
		w.Archives = bucket
	}
	return w
}

// ObjectBuffers is the most the object store that objects names holds in
// transfer buffers at once, on every node, which opens it.
func ObjectBuffers(objects config.StoreObjects) int64 {
	if objects.BackendOrDefault() == config.ObjectBackendS3 {
		return s3obj.BufferBytes
	}
	return natsobj.BufferBytes
}

// BackupBuffers is the most a node booted by boot holds of its own backups on their way
// to the bucket backup.offsite names, nothing where none go there.
func BackupBuffers(boot *config.Bootstrap) int64 {
	if !boot.BacksUp() || !boot.Backup.Offsite.On() {
		return 0
	}
	return s3obj.OneUploadBytes
}

// HeldLogs is how many state logs the replicated estate a node booted by boot
// holds is opened for: every one ([StateLogs]) on a data node, none elsewhere.
func HeldLogs(boot *config.Bootstrap) int {
	if !boot.Profile("").HoldsData() {
		return 0
	}
	return StateLogs
}

// connections is how many connections the store of a node booted by boot on
// cores holds across its files, which share its page cache.
func connections(boot *config.Bootstrap, cores int) int {
	readers := boot.Store.MaxOpenConns
	if readers <= 0 {
		readers = store.ReaderConns(cores)
	}
	return store.Options{MaxOpenConns: readers}.NodeConnections(HeldLogs(boot))
}

// GitOptions is the git pool of a Gitlet node configured as g, sized by what it
// keeps beside Gitlet, budget's lines at the live readings' first set, and its
// background work's floor, which an unset gitlet.max_processes leaves. How its
// memory and cores are read is the caller's to add.
func GitOptions(g config.Gitlet, budget nodebudget.Node) gitproc.Options {
	return gitproc.Options{MaxProcesses: g.MaxProcesses, MaxTransfers: g.MaxTransfers,
		Background: cache.MaintenanceFloor(),
		Reserve:    func(memory int64, reads int) int64 { return budget.Of(memory, reads).Kept() }}
}

// LinesBeside is the lines a Gitlet node of budget keeps beside lanes once they
// are sized: the readings and sets past the first come of what the lanes and
// the background's floor leave (nodebudget's package doc, "Gitlet's lanes come
// first").
func LinesBeside(budget nodebudget.Node, lanes gitproc.Lanes) nodebudget.Lines {
	return budget.WithSets(lanes.Memory.Bytes, int(lanes.Reads),
		lanes.Transfers*gitproc.TransferMemory+cache.MaintenanceFloor())
}

// Division is how a Gitlet node divides its memory: its lanes, the lines
// beside them, the serving share and what its background work has left.
type Division struct {
	Lanes gitproc.Lanes
	Lines nodebudget.Lines
	// Serving is kept for the broker, the engine's own heap and the store past
	// its page cache; Background is the budget, zero where the rest is past
	// the memory.
	Serving, Background int64
}

// Divide is how a Gitlet node of budget, configured as g, divides memory bytes
// on cores.
func Divide(budget nodebudget.Node, g config.Gitlet, memory int64, cores int) (Division, error) {
	o := GitOptions(g, budget)
	o.ReadMemory, o.Cores = nodememory.Fixed(memory), cores
	lanes, err := gitproc.SizeLanes(o)
	if err != nil {
		return Division{}, err
	}
	d := Division{Lanes: lanes, Lines: LinesBeside(budget, lanes)}
	kept := cache.MemoryReserve(int(lanes.Transfers), int(lanes.Reads), memory, d.Lines.Kept())
	d.Serving = kept - d.Lines.Kept() - lanes.Transfers*gitproc.TransferMemory
	d.Background = max(0, memory-kept)
	return d, nil
}

// Short is how far the node is short of its lines, its transfers and its
// background's floor: past zero it is refused at boot.
func (d Division) Short() int64 {
	return cache.FloorShortfall(d.Lanes.Memory.Bytes, d.Lines.Kept(), int(d.Lanes.Transfers))
}

// MostTransfers is the largest gitlet.max_transfers the node boots with.
func (d Division) MostTransfers() int64 {
	return cache.TransfersHeld(d.Lanes.Memory.Bytes, d.Lanes.Reserved)
}
