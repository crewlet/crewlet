package machine

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
)

// VolumeStat is the volume a directory is on, as [StatVolume] reads it.
type VolumeStat struct {
	// Path is the directory read, its links resolved: the one asked about, or
	// where that is not made yet the nearest above it that is.
	Path string

	// Dev is the device's id (st_dev), and FSID the filesystem's (f_fsid),
	// zero where it gives none, which is no id at all.
	Dev  uint64
	FSID [2]int32

	// Blocks is the volume's size and Free what is unused of it, both in
	// blocks of Block bytes; a filesystem of none (proc, sysfs) holds no space.
	Block        int64
	Blocks, Free uint64

	// Available is the bytes an unprivileged process may still write, as this
	// one is: less than Free where some is kept for root.
	Available int64

	// Mount is where the volume is mounted, "" where the kernel says that
	// elsewhere (Linux, in /proc/self/mountinfo).
	Mount string
}

// bytes is the volume's size and what is free of it.
func (st VolumeStat) bytes() (size, free float64) {
	return float64(st.Blocks) * float64(st.Block), float64(st.Free) * float64(st.Block)
}

// FreeBytes is what this process may still write on the volume dir is on, or
// will be made on: every judgement of room in the engine asks here, so two of
// them weigh one volume alike. The bytes AVAILABLE, never the free ones, which
// count what only root can reach, and in the blocks the filesystem counts in
// ([VolumeStat]), which are not always the ones it likes to be read in.
func FreeBytes(dir string) (int64, error) {
	st, err := StatVolume(dir)
	return st.Available, err
}

// volumeWait is how long a reading waits for its volumes: past what a disk
// under load takes to answer a statfs (tens of milliseconds), and well inside
// the interval between two readings.
const volumeWait = 2 * time.Second

// volumes reads the volumes directories are on, each on a goroutine of its own
// and none waited for past [volumeWait]: a network mount whose server is gone
// holds the call for as long as it is gone, and nothing can interrupt it. A
// directory still held so is not asked about again until its call returns, so
// a dead mount costs one goroutine, never one more a reading.
type volumes struct {
	stat func(dir string) (VolumeStat, error)

	mu   sync.Mutex
	held map[string]bool
}

func newVolumes(stat func(string) (VolumeStat, error)) *volumes {
	return &volumes{stat: stat, held: map[string]bool{}}
}

// volumeAnswer is the volume of dir, or why it was not read.
type volumeAnswer struct {
	dir  string
	stat VolumeStat
	err  error
}

// read is the volume of each path in dirs, those not read left out, and what
// went wrong with each of them, in the paths' order: one failure is the same
// error every time.
func (v *volumes) read(dirs []Dir) (map[string]VolumeStat, error) {
	// Room for every answer, so one that comes late is left behind, never held.
	answers := make(chan volumeAnswer, len(dirs))
	waiting, failed := map[string]bool{}, map[string]error{}
	for _, dir := range dirs {
		switch {
		case waiting[dir.Path] || failed[dir.Path] != nil:
			// Two things kept in one directory are one question.
		case v.hold(dir.Path):
			waiting[dir.Path] = true
			go func() {
				st, err := v.stat(dir.Path)
				v.release(dir.Path)
				answers <- volumeAnswer{dir: dir.Path, stat: st, err: err}
			}()
		default:
			failed[dir.Path] = unanswered(dir.Path)
		}
	}
	read := map[string]VolumeStat{}
	limit := time.NewTimer(volumeWait)
	defer limit.Stop()
	for len(waiting) > 0 {
		select {
		case a := <-answers:
			delete(waiting, a.dir)
			if a.err != nil {
				failed[a.dir] = a.err
				continue
			}
			read[a.dir] = a.stat
		case <-limit.C:
			for dir := range waiting {
				failed[dir] = unanswered(dir)
			}
			clear(waiting)
		}
	}
	errs := make([]error, 0, len(failed))
	for _, dir := range slices.Sorted(maps.Keys(failed)) {
		errs = append(errs, failed[dir])
	}
	return read, errors.Join(errs...)
}

func unanswered(dir string) error {
	return fmt.Errorf("the volume of %s has not answered, as one mounted from a server that is gone does not", dir)
}

// hold takes dir for a read, false where an earlier one has not returned.
func (v *volumes) hold(dir string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.held[dir] {
		return false
	}
	v.held[dir] = true
	return true
}

func (v *volumes) release(dir string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.held, dir)
}

// filed is one volume, the read that found it, and where that is mounted and from
// which disk, "" for none this machine has.
type filed struct {
	Volume
	stat     VolumeStat
	at, disk string
}

// drift is how far apart two reads of one filesystem are taken to be, as a part
// of its size: a hundredth, past what one that shares its space with others (ZFS)
// moves by between them.
const drift = 0.01

// has reports whether a directory read as st, mounted from disk, is on f. ONE
// DEVICE IS ONE VOLUME, however many mounts show it, and so is one disk where each
// part of its filesystem has a device number (btrfs's subvolumes). But a directory
// held to a quota (XFS's and ext4's projects) reads as a filesystem of the same
// device with a size and room of its own, which is what whatever is kept there has.
func (f filed) has(st VolumeStat, disk string) bool {
	if f.stat.Dev != st.Dev && (disk == "" || f.disk != disk) {
		return false
	}
	size, free := f.stat.bytes()
	otherSize, otherFree := st.bytes()
	most := drift * max(size, otherSize)
	return math.Abs(size-otherSize) <= most && math.Abs(free-otherFree) <= most
}

// byVolume is dirs' volumes, each once with everything the node keeps on it, in
// the order dirs first names them. where says where a read's volume is mounted
// and from which disk. A filesystem of no blocks holds nothing and is left out.
func byVolume(dirs []Dir, read map[string]VolumeStat, where func(VolumeStat) (mount, disk string)) []filed {
	var out []filed
	for _, dir := range dirs {
		st, ok := read[dir.Path]
		if !ok || st.Blocks == 0 {
			continue
		}
		mount, disk := where(st)
		at := slices.IndexFunc(out, func(f filed) bool { return f.has(st, disk) })
		if at < 0 {
			out = append(out, filed{stat: st, at: mount, disk: disk, Volume: Volume{Mount: mount,
				Total: int64(st.Blocks) * st.Block, Free: st.Available,
				Used: int64(st.Blocks-min(st.Free, st.Blocks)) * st.Block}})
			at = len(out) - 1
		}
		if !slices.Contains(out[at].Holds, dir.Holds) {
			out[at].Holds = append(out[at].Holds, dir.Holds)
		}
	}
	for i, v := range slices.Clone(out) {
		// The mount's name is the whole volume's. One held to a quota there goes by
		// its own directory, and so do two that nothing says is the whole.
		if slices.ContainsFunc(out, func(f filed) bool {
			return f.stat.Path != v.stat.Path && f.at == v.at && f.Total >= v.Total
		}) {
			out[i].Mount = v.stat.Path
		}
	}
	return out
}
