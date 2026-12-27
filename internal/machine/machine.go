// Package machine measures what this node runs on: its processors, its memory,
// the volumes it writes to, its network, how much of the time work waits for
// them, and what of it all Crewlet itself uses ([Meter]). Each node measures
// itself and says it on its status record (internal/coord), which the fleet's
// readers read.
//
// # What the node may use
//
// The figures are what THIS NODE may use. Held to less CPU or memory than its
// machine has, as a container or a service can be, it reads its own share, judged
// for each apart ([CPU.Limited], [Memory.Limited]): off the control group that
// sets the limit, whose processes all count against it, wherever in the hierarchy
// it stands. The machine's own would say of a full container that it has room.
//
// WHAT OTHERS CAN USE TOO IS MEASURED WITH THEIR USE OF IT, since that is what is
// left of it: a volume, the network, the processors a node is pinned to, and the
// memory it could still have ([Memory.Available]).
//
// # Not measured is not zero
//
// A figure this machine cannot give is ABSENT, never zero and never a guess: a
// zero reads as a machine doing nothing. Which are missing depends on the
// platform (macOS counts no pressure, and says no disk's traffic without a
// framework this binary does not link), the kernel (pressure can be switched
// off) and the filesystem (one on no disk of this machine has no counters).
//
// # A rate needs two looks
//
// The kernel counts CPU time, bytes and waiting since it started. So a [Meter]
// keeps its last look, and each reading's rates cover the time since: an
// average over the whole interval, which a burst between two readings cannot
// hide from. Its first reading has none. What crossed the network and the disks
// in that time is handed out as bytes too ([Since]), which a counter adds up:
// a rate read once a minute says nothing of the rest of it.
//
// # What Crewlet uses
//
// The engine, and each box one of its agents' runs or a check works in, are
// measured beside the machine ([Crewlet]), so that what else runs on it can be
// told from them. Their owner counts them ([Counted]: internal/sandbox's
// MachineUse); this package makes the counts figures. A box on a cluster is a pod
// on a machine of its own, and in none of them.
//
// A run is followed from reading to reading, and what it used in all is handed out
// once it is over ([RunUse]): what the next of its agent's may need. The most
// memory, since a run that finds none dies; and the processors on average, since
// one that finds them busy is only slower.
//
// # What runs on it
//
// With what the machine is busy is asked of it ([ReadPrograms], ADR-3876), and is
// in no [Reading]: it takes two listings of every process, and what a process calls
// itself is no label of a gauge. The processes are watched for a moment and told as
// programs, each by whose it is. BY ITS NAME, NEVER ITS COMMAND, whose arguments can
// hold a secret. And WHAT ISN'T SHOWN IS SAID ([Unseen]): a list without the program
// that fills the machine would send whoever reads it to look elsewhere.
//
// # What is kept of it
//
// A reading is gone with the next one. What a machine did is kept summed up by the
// minute ([Summary]), on the Advisor's log (internal/advisordomain's Machines), so
// that it can still be read when the machine itself cannot.
package machine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"
)

// Reading is what the machine was doing when a [Meter] read it. Every part and
// figure it could not measure is absent. Its JSON is what a node's status
// record, the API and the health tools all carry.
type Reading struct {
	At       time.Time `json:"at"`
	CPU      *CPU      `json:"cpu,omitempty"`
	Memory   *Memory   `json:"memory,omitempty"`
	Volumes  []Volume  `json:"volumes,omitempty"`
	Network  *Network  `json:"network,omitempty"`
	Pressure *Pressure `json:"pressure,omitempty"`
	Crewlet  *Crewlet  `json:"crewlet,omitempty"`
	System   System    `json:"system,omitzero"`
}

// CPU is the processors the node may use and what of them is busy.
type CPU struct {
	// Cores is how many the node may use, a fraction where a quota on its time
	// makes it one, and Limited whether that is less than its machine has.
	Cores   float64 `json:"cores"`
	Limited bool    `json:"limited"`

	// Used is how many of them were busy: what counted against the quota, or
	// anyone's use of the processors where none is set.
	Used *float64 `json:"used,omitempty"`

	// IOWait is the share of those processors' time, 0 to 1, they stood idle
	// with work waiting for a disk, and Steal the share their host gave to other
	// virtual machines. Absent under a quota, whose count is told neither.
	IOWait *float64 `json:"iowait,omitempty"`
	Steal  *float64 `json:"steal,omitempty"`

	// LoadAverage is how much work was running or waiting to, averaged over
	// 1, 5 and 15 minutes. The machine's alone: absent where Limited.
	LoadAverage *[3]float64 `json:"load_average,omitempty"`
}

// Cores is how many processors this node may use, as a reading says them
// ([CPU.Cores]), for what has to know before the first one.
func Cores() (float64, error) {
	now, err := newLook()(nil)
	if now.stands.CPU == nil {
		return 0, fmt.Errorf("machine: counting the processors this node may use: %w", err)
	}
	return now.stands.CPU.Cores, nil
}

// Memory is the memory the node may use, in bytes.
type Memory struct {
	Total int64 `json:"total_bytes"`
	// Used is what of it cannot be had back without ending or swapping
	// something: a file cache the kernel drops when asked is not in it.
	Used int64 `json:"used_bytes"`
	// Available is what the node may still take: the rest of Total, or less where
	// the machine, or a limit further up that others count against, has less left.
	Available int64 `json:"available_bytes"`
	// Limited is whether a limit sets Total, not the machine.
	Limited bool `json:"limited"`

	// SwapTotal is zero on a machine with no swap, absent where it is not told.
	SwapTotal *int64 `json:"swap_total_bytes,omitempty"`
	SwapUsed  *int64 `json:"swap_used_bytes,omitempty"`
}

// Volume is one filesystem the node writes to.
type Volume struct {
	// Mount is where it is mounted, or the directory held to a quota of its own
	// on a volume listed besides, and Holds what the node keeps on it.
	Mount string    `json:"mount"`
	Holds []Holding `json:"holds"`

	// Total is its size, Used what is taken, and Free what this process may
	// still write: less than the rest where some is kept for root.
	Total int64 `json:"total_bytes"`
	Used  int64 `json:"used_bytes"`
	Free  int64 `json:"free_bytes"`

	// Read and Written are bytes a second, by everything on its disk.
	Read    *int64 `json:"read_bytes_per_second,omitempty"`
	Written *int64 `json:"written_bytes_per_second,omitempty"`
}

// Network is what crossed the machine's network, in bytes a second.
type Network struct {
	In  int64 `json:"in_bytes_per_second"`
	Out int64 `json:"out_bytes_per_second"`
}

// Pressure is the share of the time, 0 to 1, that some work stood waiting for
// a processor, for memory, or for a disk.
type Pressure struct {
	CPU    *float64 `json:"cpu,omitempty"`
	Memory *float64 `json:"memory,omitempty"`
	IO     *float64 `json:"io,omitempty"`
}

// Since is what happened between a reading and the one before: the bytes behind its
// rates, which crossed the network and which each disk moved, absent where it has
// no rate, and what each run used that was over in that time.
type Since struct {
	Network *Bytes
	Disks   []Disk
	Over    []RunUse
}

// Disk is what one disk read and wrote, and everything the node keeps on it:
// each once, though two volumes may be on it.
type Disk struct {
	Holds []Holding
	Bytes
}

// Bytes is how many moved each way: into the machine and out of it, or read off
// a disk and written to it.
type Bytes struct{ In, Out uint64 }

// System is what the machine runs: a container's own OS on its machine's
// kernel, and since when the machine has been up.
type System struct {
	OS       string    `json:"os,omitempty"`
	Kernel   string    `json:"kernel,omitempty"`
	Arch     string    `json:"arch,omitempty"`
	BootedAt time.Time `json:"booted_at,omitzero"`
}

// Holding is what a node keeps in a directory it writes to: a closed set, so a
// gauge may be labelled by it.
type Holding string

// What a node keeps.
const (
	// HoldsStore is the node's database files, HoldsSnapshots its snapshots of
	// them, and HoldsStream its member of the embedded broker.
	HoldsStore     Holding = "store"
	HoldsSnapshots Holding = "snapshots"
	HoldsStream    Holding = "stream"
	// HoldsGitCache is a Gitlet node's copies of the repositories.
	HoldsGitCache Holding = "git_cache"
	// HoldsBoxes is the boxes its agents' runs work in, and HoldsHarnesses the
	// harnesses' own homes: their sign-ins and conversations.
	HoldsBoxes     Holding = "boxes"
	HoldsHarnesses Holding = "harnesses"
	// HoldsBackups is where its backups are written: its own schedule's, and those
	// the operate listener is asked for.
	HoldsBackups Holding = "backups"
	// HoldsTemp is the system's temporary directory, where answers and uploads
	// are spooled.
	HoldsTemp Holding = "temp"
)

// Holdings is every [Holding].
var Holdings = []Holding{HoldsStore, HoldsSnapshots, HoldsStream, HoldsGitCache, HoldsBoxes, HoldsHarnesses,
	HoldsBackups, HoldsTemp}

// Valid reports whether h is a holding this build names.
func (h Holding) Valid() bool { return slices.Contains(Holdings, h) }

// Dir is a directory the node writes to and what it keeps there.
type Dir struct {
	Holds Holding
	Path  string
}

// Meter measures this node's machine, each reading's rates covering the time
// since the one before. Safe for concurrent use.
type Meter struct {
	dirs func() []Dir
	uses func(context.Context) (Counted, error)
	now  func() time.Time
	look func(dirs []Dir) (look, error)

	mu   sync.Mutex
	last look
	runs following
}

// NewMeter is a meter of the machine this process runs on, of the volumes dirs
// are on, and of what uses says Crewlet has used of it. Both are asked at every
// reading, since a revision may move a directory and a run may have ended.
func NewMeter(dirs func() []Dir, uses func(context.Context) (Counted, error)) *Meter {
	return &Meter{dirs: dirs, uses: uses, now: time.Now, look: newLook()}
}

// Read measures the machine now. The reading stands whatever the error: that
// names each figure that ought to have read and did not, never one this
// platform or kernel has none of.
func (m *Meter) Read(ctx context.Context) (Reading, Since, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// FIRST, and timed on its own: a container runtime may take seconds to say.
	uses, usesErr := m.uses(ctx)
	usesAt := m.now()
	next, err := m.look(m.dirs())
	next.at = m.now()
	next.stands.At = next.at.UTC().Truncate(time.Millisecond)
	next.uses = counted{uses, usesAt}
	r, since := next.since(m.last)
	since.Over = m.runs.read(m.last.uses, next.uses)
	m.last = next
	return r, since, errors.Join(err, usesErr)
}

// look is one look at the machine: the figures that stand as read, and the
// counters whose movement since the look before gives the rest, each absent
// (nil) where this machine keeps none.
type look struct {
	at     time.Time
	stands Reading

	// ticks is where the time of the processors the node may run on went, and
	// spent what it used of a quota on its own.
	ticks *cpuTicks
	spent *counter
	// disks is bytes read and written by the volume's mount, links bytes in
	// and out by the interface's name.
	disks, links map[string]traffic
	// waited is how long some work waited: for a processor, for memory, for a
	// disk.
	waited [3]*counter
	// uses is what Crewlet had used.
	uses counted
}

// counter is a count of nanoseconds that only grows, and whose it is: a count
// of another control group, or of another disk, is not the same one later.
type counter struct {
	of string
	ns uint64
}

// traffic is bytes moved each way since the kernel began counting: in and out
// of an interface, read off and written to a disk.
type traffic struct {
	of      string
	in, out uint64
}

// cpuTicks is where some processors' time went, in the kernel's own unit: only
// each one's share of them all is read.
type cpuTicks struct {
	// of is which processors, "" for all the machine has.
	of string

	busy, idle, iowait, steal uint64
	// split is whether this kernel tells iowait and steal from the rest.
	split bool
}

// since is l as a reading, its rates over the time from before to l, and the
// bytes moved in it; neither where before is no look.
func (l look) since(before look) (Reading, Since) {
	r, moved := l.stands, Since{}
	r.Crewlet = l.uses.since(before.uses)
	elapsed := l.at.Sub(before.at)
	if before.at.IsZero() || elapsed <= 0 {
		return r, moved
	}
	if r.CPU != nil {
		cpu := *r.CPU
		cpu.busy(before, l, elapsed)
		r.CPU = &cpu
	}
	r.Volumes, moved.Disks = l.diskUse(before, elapsed)
	if b, ok := crossedAny(before.links, l.links); ok {
		moved.Network = &b
		r.Network = &Network{In: perSecond(b.In, elapsed), Out: perSecond(b.Out, elapsed)}
	}
	waits := Pressure{CPU: share(before.waited[0], l.waited[0], elapsed),
		Memory: share(before.waited[1], l.waited[1], elapsed), IO: share(before.waited[2], l.waited[2], elapsed)}
	if waits != (Pressure{}) {
		r.Pressure = &waits
	}
	return r, moved
}

// diskUse is l's volumes with what their disks moved a second since before, and
// the bytes each disk did, once however many of the volumes are on it.
func (l look) diskUse(before look, elapsed time.Duration) ([]Volume, []Disk) {
	volumes := slices.Clone(l.stands.Volumes)
	var disks []Disk
	at := map[string]int{}
	for i := range volumes {
		v := &volumes[i]
		disk := l.disks[v.Mount]
		b, ok := crossed(before.disks[v.Mount], disk)
		if !ok {
			continue
		}
		v.Read, v.Written = new(perSecond(b.In, elapsed)), new(perSecond(b.Out, elapsed))
		n, seen := at[disk.of]
		if !seen {
			n = len(disks)
			at[disk.of], disks = n, append(disks, Disk{Bytes: b})
		}
		for _, what := range v.Holds {
			if !slices.Contains(disks[n].Holds, what) {
				disks[n].Holds = append(disks[n].Holds, what)
			}
		}
	}
	return volumes, disks
}

// busy sets what of c was used between two looks: by the count of a quota on it,
// or by where its processors' time went.
func (c *CPU) busy(before, after look, elapsed time.Duration) {
	if spent, ok := grew(before.spent, after.spent); ok {
		c.Used = new(round(float64(spent)/float64(elapsed), 100))
		return
	}
	a, b := before.ticks, after.ticks
	if a == nil || b == nil || a.of != b.of {
		return
	}
	// Each apart, never the totals: the kernel lets iowait fall back.
	busy, idle, iowait, steal := climbed(a.busy, b.busy), climbed(a.idle, b.idle),
		climbed(a.iowait, b.iowait), climbed(a.steal, b.steal)
	all := float64(busy + idle + iowait + steal)
	if all == 0 {
		return
	}
	c.Used = new(round(c.Cores*float64(busy)/all, 100))
	if b.split {
		c.IOWait, c.Steal = new(round(float64(iowait)/all, 1000)), new(round(float64(steal)/all, 1000))
	}
}

// crossedAny is what crossed the interfaces both looks saw, false where they
// share none: one that came between them, or whose count began again, has
// nothing to compare with.
func crossedAny(before, after map[string]traffic) (Bytes, bool) {
	var all Bytes
	seen := false
	for name, now := range after {
		if b, ok := crossed(before[name], now); ok {
			all.In, all.Out, seen = all.In+b.In, all.Out+b.Out, true
		}
	}
	return all, seen
}

// crossed is what moved each way between two counts of one thing, false where
// either is no count, they count different things, or the count began again.
func crossed(before, after traffic) (Bytes, bool) {
	if before.of == "" || before.of != after.of || after.in < before.in || after.out < before.out {
		return Bytes{}, false
	}
	return Bytes{In: after.in - before.in, Out: after.out - before.out}, true
}

// perSecond is n bytes over elapsed, a second.
func perSecond(n uint64, elapsed time.Duration) int64 { return int64(float64(n) / elapsed.Seconds()) }

// share is the part of elapsed a counter grew by, 0 to 1, nil where it did not
// count through it.
func share(before, after *counter, elapsed time.Duration) *float64 {
	ns, ok := grew(before, after)
	if !ok {
		return nil
	}
	return new(round(min(1, float64(ns)/float64(elapsed)), 1000))
}

// grew is how much a counter grew by, false where either look kept none, they
// count different things, or it began again.
func grew(before, after *counter) (uint64, bool) {
	if before == nil || after == nil || before.of != after.of || after.ns < before.ns {
		return 0, false
	}
	return after.ns - before.ns, true
}

// climbed is how much a count grew by, zero where it fell back.
func climbed(before, after uint64) uint64 {
	if after < before {
		return 0
	}
	return after - before
}

// round is v to the nearest 1/parts: a reading keeps no digits its measure
// does not have.
func round(v, parts float64) float64 { return math.Round(v*parts) / parts }
