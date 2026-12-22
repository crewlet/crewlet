package machine

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/procfs"
)

// kernel reads the machine from the files Linux keeps under root: "/" in
// production, a fixture tree in a test.
type kernel struct {
	root    fs.FS
	volumes *volumes
}

func newLook() func([]Dir) (look, error) {
	return (&kernel{root: os.DirFS("/"), volumes: newVolumes(StatVolume)}).look
}

// look reads every figure, each apart: one that does not read costs its own
// part, named in the error, and never another's. THE VOLUMES FIRST: one whose
// server is gone is waited for, and every counter is to be read at the instant
// the [Meter] times the look by, just after.
func (k *kernel) look(dirs []Dir) (look, error) {
	l := look{disks: map[string]traffic{}}
	read, volumesErr := k.volumes.read(dirs)
	cpu, cpuErr := k.cpu(&l)
	memory, memoryErr := k.memory(&l)
	err := errors.Join(cpuErr, memoryErr, k.pressure(&l, cpu, memory), volumesErr, k.disks(&l, dirs, read),
		k.network(&l), k.system(&l))
	return l, err
}

// ---- processors ---------------------------------------------------------- //

// cpu reads the processors, and answers where waiting for them is counted.
//
// TWO THINGS HOLD A NODE TO FEWER THAN ITS MACHINE HAS, each with its own count.
// A QUOTA is time, spent by all of the group it is set on. A PIN is which
// processors, and anything else on the machine may run on them too, so what is
// left of them is read off the processors.
func (k *kernel) cpu(l *look) (waits, error) {
	all, each, booted, err := k.ticks()
	l.stands.System.BootedAt = booted
	pin, pinned, pinErr := k.pin(each)
	by, quota, held, quotaErr := procfs.Least(k.root, procfs.CPU, k.cpuQuota)
	if pinErr != nil || quotaErr != nil {
		// WHOSE FIGURES TO GIVE IS NOT KNOWN, so none are: the machine's, given
		// for a full container, would say it has room.
		return "", errors.Join(err, pinErr, quotaErr)
	}
	have := cmp.Or(pinned, len(each), runtime.NumCPU())
	if held && quota < float64(have) {
		l.stands.CPU = &CPU{Cores: round(quota, 100), Limited: true}
		spent, spentErr := k.cpuSpent(by)
		l.spent = spent
		return waitsOf(by), errors.Join(err, spentErr)
	}
	if pinned > 0 {
		l.stands.CPU, l.ticks = &CPU{Cores: float64(have), Limited: true}, pin
		in, inErr := k.pinnedIn(pinned)
		return in, errors.Join(err, inErr)
	}
	l.stands.CPU, l.ticks = &CPU{Cores: float64(have)}, all
	load, loadErr := k.loadAverage()
	l.stands.CPU.LoadAverage = load
	return machineWaits, errors.Join(err, loadErr)
}

// ticks is where CPU time went, all of the machine's and each online
// processor's by its number, and when the machine booted, off /proc/stat.
func (k *kernel) ticks() (all *cpuTicks, each map[int]cpuTicks, booted time.Time, unread error) {
	each = map[int]cpuTicks{}
	unread = k.lines("/proc/stat", func(line string) error {
		name, rest, _ := strings.Cut(line, " ")
		if name == "btime" {
			if at, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil && at > 0 {
				booted = time.Unix(at, 0).UTC()
			}
		}
		number, cpu := strings.CutPrefix(name, "cpu")
		if !cpu {
			return nil
		}
		n, err := counts(strings.Fields(rest))
		if err != nil || len(n) < 4 {
			return fmt.Errorf("/proc/stat's line %q does not say where the CPU time went", line)
		}
		// user nice system idle iowait irq softirq steal guest guest_nice,
		// guests' counted in user and nice already.
		n = append(n, make([]uint64, 8)...)
		t := cpuTicks{busy: n[0] + n[1] + n[2] + n[5] + n[6], idle: n[3], iowait: n[4], steal: n[7], split: true}
		if number == "" {
			all = &t
			return nil
		}
		at, err := strconv.Atoi(number)
		if err != nil {
			return fmt.Errorf("/proc/stat's line %q names no processor", line)
		}
		each[at] = t
		return nil
	})
	if unread != nil {
		return nil, nil, booted, unread
	}
	return all, each, booted, nil
}

// pin is the processors this process may run on where they are fewer than each,
// added up, and how many; none where it may run on them all. The kernel keeps
// one list of them, whoever set it: a control group, or systemd's CPUAffinity and
// taskset, which no group says.
//
// FEWER, BY COUNT: a container that is shown a /proc/stat of its own (lxcfs) finds
// its processors numbered from 0 there and by the machine's numbers in its list,
// as many in both.
func (k *kernel) pin(each map[int]cpuTicks) (*cpuTicks, int, error) {
	var may string
	err := k.lines("/proc/self/status", func(line string) error {
		if list, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			may = strings.TrimSpace(list)
		}
		return nil
	})
	if err != nil || may == "" {
		return nil, 0, err
	}
	numbers, err := processors(may)
	if err != nil {
		return nil, 0, fmt.Errorf("/proc/self/status says this process may run on %q, not a list of processors", may)
	}
	if len(numbers) >= len(each) {
		return nil, 0, nil
	}
	sum, online := cpuTicks{of: may, split: true}, 0
	for _, n := range numbers {
		if t, there := each[n]; there {
			sum.busy, sum.idle = sum.busy+t.busy, sum.idle+t.idle
			sum.iowait, sum.steal = sum.iowait+t.iowait, sum.steal+t.steal
			online++
		}
	}
	return &sum, online, nil
}

// pinnedIn is where the waiting for the n processors this process is pinned to
// is counted: the outermost of its groups held to as few, since those below only
// inherit the list, and its own where no group is, the pin being the process's.
func (k *kernel) pinnedIn(n int) (waits, error) {
	groups, err := procfs.Groups(k.root, procfs.CPUSet)
	if err != nil {
		return "", err
	}
	var in waits
	for i, g := range groups {
		name := g.File("cpuset.cpus.effective", "cpuset.effective_cpus")
		list, _, err := procfs.Read(k.root, name)
		if err != nil {
			return "", err
		}
		held, err := processors(list)
		if err != nil {
			return "", fmt.Errorf("%s holds %q, not a list of processors", name, list)
		}
		if i == 0 || len(held) == n {
			in = waitsOf(g)
		}
	}
	return in, nil
}

// processors is the numbers a list of them (`0,2-3`) names, none for "".
func processors(list string) ([]int, error) {
	if list == "" {
		return nil, nil
	}
	var out []int
	for part := range strings.SplitSeq(list, ",") {
		first, last, ranged := strings.Cut(part, "-")
		if !ranged {
			last = first
		}
		from, err := strconv.Atoi(first)
		to, lastErr := strconv.Atoi(last)
		if err != nil || lastErr != nil || from < 0 || to < from {
			return nil, fmt.Errorf("%q is no range of processors", part)
		}
		for n := from; n <= to; n++ {
			out = append(out, n)
		}
	}
	return out, nil
}

// cpuQuota is how many processors' time g may use, false where it may use any.
func (k *kernel) cpuQuota(g procfs.Group) (float64, bool, error) {
	name := g.File("cpu.max", "cpu.cfs_quota_us")
	text, there, err := procfs.Read(k.root, name)
	if err != nil || !there {
		return 0, false, err
	}
	if !g.V2 {
		// v1 writes the period in a file of its own.
		period, kept, periodErr := procfs.Read(k.root, path.Join(g.Dir, "cpu.cfs_period_us"))
		if periodErr != nil || !kept {
			return 0, false, periodErr
		}
		text += " " + period
	}
	quota, period, _ := strings.Cut(text, " ")
	if quota == "max" || quota == "-1" {
		return 0, false, nil
	}
	q, err := strconv.ParseUint(quota, 10, 64)
	p, periodErr := strconv.ParseUint(strings.TrimSpace(period), 10, 64)
	if err != nil || periodErr != nil || q == 0 || p == 0 {
		return 0, false, fmt.Errorf("%s holds %q, not a quota and its period", name, text)
	}
	return float64(q) / float64(p), true, nil
}

// cpuSpent is the CPU time g's processes have used, nil where nothing counts it.
func (k *kernel) cpuSpent(g procfs.Group) (*counter, error) {
	if g.V2 {
		usec, there, err := k.sum(path.Join(g.Dir, "cpu.stat"), "usage_usec")
		if err != nil || !there {
			return nil, err
		}
		return &counter{of: g.Dir, ns: usec * uint64(time.Microsecond)}, nil
	}
	// v1 counts it under a controller of its own, whose hierarchy may be
	// another: the group of the same name there.
	groups, err := procfs.Groups(k.root, procfs.CPUAcct)
	if err != nil {
		return nil, err
	}
	for _, same := range groups {
		if same.V2 || same.Name != g.Name {
			continue
		}
		name := path.Join(same.Dir, "cpuacct.usage")
		text, there, err := procfs.Read(k.root, name)
		if err != nil || !there {
			return nil, err
		}
		ns, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s holds %q, not a count of nanoseconds", name, text)
		}
		return &counter{of: same.Dir, ns: ns}, nil
	}
	return nil, nil
}

// loadAverage is /proc/loadavg's three figures.
func (k *kernel) loadAverage() (*[3]float64, error) {
	text, there, err := procfs.Read(k.root, "/proc/loadavg")
	if err != nil || !there {
		return nil, err
	}
	var out [3]float64
	fields := strings.Fields(text)
	for i := range out {
		if i >= len(fields) {
			return nil, fmt.Errorf("/proc/loadavg holds %q, not three averages", text)
		}
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("/proc/loadavg holds %q, not three averages", text)
		}
		out[i] = v
	}
	return &out, nil
}

// ---- memory -------------------------------------------------------------- //

// memory reads the memory this node may hold, by the one reader its own lanes
// are sized by (internal/nodememory), and what of it is used and can still be
// had. It answers where waiting for memory is counted.
//
// WHAT CAN BE HAD IS THE LEAST ANYTHING ABOVE LEAVES: each limit on this process,
// not the lowest alone, since a group further up is shared; and the machine, which
// can be full around a container that holds little.
func (k *kernel) memory(l *look) (waits, error) {
	total, err := nodememory.ReadUnder(k.root)
	if err != nil {
		return "", err
	}
	in := machineWaits
	if !total.Machines() {
		in = waitsOf(total.Group)
	}
	info, err := k.meminfo()
	if err != nil {
		return in, err
	}
	left, told := info["MemAvailable"]
	if !told {
		return in, errors.New("/proc/meminfo has no MemAvailable line")
	}
	zfs, zfsErr := k.zfsGives()
	left = min(left+zfs, info["MemTotal"])
	if total.Machines() {
		l.stands.Memory = &Memory{Total: total.Bytes, Used: total.Bytes - left, Available: left,
			SwapTotal: field(info, "SwapTotal"), SwapUsed: swapUsed(info)}
		return in, zfsErr
	}
	m := &Memory{Total: total.Bytes, Available: min(left, total.Bytes), Limited: true}
	groups, err := procfs.Groups(k.root, procfs.Memory)
	if err != nil {
		return in, err
	}
	for _, g := range groups {
		limit, set, err := nodememory.LimitOf(k.root, g)
		if err != nil {
			return in, err
		}
		if !set || limit >= info["MemTotal"] {
			continue
		}
		used, err := k.groupMemory(g)
		if err != nil {
			return in, err
		}
		used = min(used, limit)
		m.Available = min(m.Available, limit-used)
		if g == total.Group {
			m.Used = used
		}
	}
	l.stands.Memory = m
	return in, errors.Join(zfsErr, k.groupSwap(total.Group, info, m))
}

// zfsGives is what ZFS would give back of the files it keeps in memory (its ARC),
// all but the least it holds on to: MemAvailable counts it as held, and it can be
// half of what a machine has. Zero without ZFS.
func (k *kernel) zfsGives() (int64, error) {
	const stats = "/proc/spl/kstat/zfs/arcstats"
	var size, least int64
	err := k.lines(stats, func(line string) error {
		// name type data, under two lines that head them.
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != "size" && f[0] != "c_min" {
			return nil
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return fmt.Errorf("%s says %q, not a count of bytes", stats, line)
		}
		if f[0] == "size" {
			size = n
		} else {
			least = n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return max(0, size-least), nil
}

// meminfo is /proc/meminfo's counts of kB, in bytes, by their names.
func (k *kernel) meminfo() (map[string]int64, error) {
	out := map[string]int64{}
	err := k.lines("/proc/meminfo", func(line string) error {
		name, value, _ := strings.Cut(line, ":")
		number, unit, _ := strings.Cut(strings.TrimSpace(value), " ")
		if kb, err := strconv.ParseInt(number, 10, 64); err == nil && unit == "kB" && kb >= 0 &&
			kb <= math.MaxInt64>>10 {
			out[name] = kb << 10
		}
		return nil
	})
	return out, err
}

func field(info map[string]int64, name string) *int64 {
	if v, told := info[name]; told {
		return &v
	}
	return nil
}

func swapUsed(info map[string]int64) *int64 {
	total, told := info["SwapTotal"]
	free, also := info["SwapFree"]
	if !told || !also {
		return nil
	}
	return new(max(0, total-free))
}

// groupMemory is what g's processes hold that cannot be had back without ending
// or swapping something: all that counts against its limit, less the files (and,
// where they are told, the slabs) the kernel drops before the limit ends anything.
//
// BY THE MEASURE OF MemAvailable, so a container's figure means what a machine's
// does. A container runtime takes off only files read once (inactive_file), and
// says a container that keeps reading the same ones is full.
func (k *kernel) groupMemory(g procfs.Group) (int64, error) {
	held, err := k.count(g.File("memory.current", "memory.usage_in_bytes"))
	if err != nil {
		return 0, err
	}
	gives := []string{"active_file", "inactive_file", "slab_reclaimable"}
	if !g.V2 {
		// The groups below it counted in, as its usage counts them.
		gives = []string{"total_active_file", "total_inactive_file"}
	}
	given, _, err := k.sum(path.Join(g.Dir, "memory.stat"), gives...)
	if err != nil {
		return 0, err
	}
	return max(0, held-int64(min(given, math.MaxInt64))), nil
}

// groupSwap sets the swap g may use and uses on m: its own limit, or the
// machine's whole where it has none. v1 counts it with the memory, and is not
// told apart here.
func (k *kernel) groupSwap(g procfs.Group, info map[string]int64, m *Memory) error {
	if !g.V2 {
		return nil
	}
	most, there, err := procfs.Read(k.root, path.Join(g.Dir, "memory.swap.max"))
	if err != nil || !there {
		return err
	}
	total := field(info, "SwapTotal")
	if most != "max" {
		limit, limitErr := strconv.ParseUint(most, 10, 64)
		if limitErr != nil {
			return fmt.Errorf("%s holds %q, not a count of bytes", path.Join(g.Dir, "memory.swap.max"), most)
		}
		if total == nil || limit < uint64(*total) {
			total = new(int64(min(limit, math.MaxInt64)))
		}
	}
	used, err := k.count(path.Join(g.Dir, "memory.swap.current"))
	if err != nil {
		return err
	}
	m.SwapTotal, m.SwapUsed = total, &used
	return nil
}

// ---- waiting ------------------------------------------------------------- //

// waits is where the kernel counts how long some work has waited: the machine's
// files, a control group's directory, or "" where whose waiting a node's is
// cannot be told, never the machine's in its place.
type waits string

const machineWaits waits = "/proc/pressure"

// waitsOf is g's own. v1 keeps none.
func waitsOf(g procfs.Group) waits {
	if !g.V2 {
		return ""
	}
	return waits(g.Dir)
}

// pressure reads how long some work has stood waiting: for processors and for
// memory where [kernel.cpu] and [kernel.memory] say it is counted, and for disks
// in the group that limits the node in either. None on a kernel that keeps no
// count, or has it switched off.
func (k *kernel) pressure(l *look, cpu, memory waits) error {
	disk := memory
	if disk == machineWaits {
		disk = cpu
	}
	var errs []error
	for i, of := range []struct {
		what string
		in   waits
	}{{"cpu", cpu}, {"memory", memory}, {"io", disk}} {
		if of.in == "" {
			continue
		}
		file := path.Join(string(of.in), of.what)
		if of.in != machineWaits {
			file += ".pressure"
		}
		usec, there, err := k.stalled(file)
		if err != nil {
			errs = append(errs, err)
		}
		if there {
			l.waited[i] = &counter{of: file, ns: usec * uint64(time.Microsecond)}
		}
	}
	return errors.Join(errs...)
}

// stalled is the microseconds file counts some work as having waited.
func (k *kernel) stalled(file string) (uint64, bool, error) {
	text, there, err := procfs.Read(k.root, file)
	if errors.Is(err, errors.ErrUnsupported) {
		return 0, false, nil // Built in, and switched off at boot.
	}
	if err != nil || !there {
		return 0, false, err
	}
	some, _, _ := strings.Cut(text, "\n")
	if _, total, told := strings.Cut(some, "total="); told && strings.HasPrefix(some, "some ") {
		if usec, err := strconv.ParseUint(strings.TrimSpace(total), 10, 64); err == nil {
			return usec, true, nil
		}
	}
	return 0, false, fmt.Errorf("%s holds %q, not how long some work waited", file, some)
}

// ---- disks --------------------------------------------------------------- //

// disks files the volumes dirs are on, as read, and what each one's disk has
// moved.
func (k *kernel) disks(l *look, dirs []Dir, read map[string]VolumeStat) error {
	mounts, mountsErr := procfs.Mounts(k.root)
	moved, movedErr := k.diskstats()
	for _, v := range byVolume(dirs, read, func(st VolumeStat) (mount, disk string) {
		over := mountOver(mounts, st.Path)
		return over.Point, k.deviceName(over.Source)
	}) {
		l.stands.Volumes = append(l.stands.Volumes, v.Volume)
		disk, known := moved[fmt.Sprintf("%d:%d", unix.Major(v.stat.Dev), unix.Minor(v.stat.Dev))]
		if !known {
			// A filesystem with a device number of its own (btrfs) names the
			// disk it is on as what it is mounted from.
			disk, known = moved[v.disk]
		}
		if known {
			l.disks[v.Mount] = disk
		}
	}
	return errors.Join(mountsErr, movedErr)
}

// mountOver is the mount that shows dir: the deepest point it is under, and of
// two at one point the later, which covers the other. Without a list, dir's own
// path stands for the point.
func mountOver(mounts []procfs.Mount, dir string) procfs.Mount {
	over := procfs.Mount{Point: dir}
	found := false
	for _, m := range mounts {
		if _, under := procfs.Under(dir, m.Point); under && (!found || len(m.Point) >= len(over.Point)) {
			over, found = m, true
		}
	}
	return over
}

// deviceName is the kernel's name for the disk at a device path, following the
// link a mapped one (/dev/mapper) is; "" for a source that is no device.
func (k *kernel) deviceName(source string) string {
	if !strings.HasPrefix(source, "/dev/") {
		return ""
	}
	if to, err := fs.ReadLink(k.root, strings.TrimPrefix(source, "/")); err == nil {
		return path.Base(to)
	}
	return path.Base(source)
}

// sector is what /proc/diskstats counts in, whatever the disk's own is.
const sector = 512

// diskstats is what each disk and partition has read and written, by its
// device number and by its name.
func (k *kernel) diskstats() (map[string]traffic, error) {
	out := map[string]traffic{}
	err := k.lines("/proc/diskstats", func(line string) error {
		// major minor name reads merged sectors ms writes merged sectors ms …
		f := strings.Fields(line)
		if len(f) < 10 {
			return fmt.Errorf("/proc/diskstats's line %q is not a disk's counts", line)
		}
		read, err := strconv.ParseUint(f[5], 10, 64)
		written, writtenErr := strconv.ParseUint(f[9], 10, 64)
		if err != nil || writtenErr != nil {
			return fmt.Errorf("/proc/diskstats's line %q is not a disk's counts", line)
		}
		disk := traffic{of: f[0] + ":" + f[1], in: read * sector, out: written * sector}
		out[disk.of], out[f[2]] = disk, disk
		return nil
	})
	return out, err
}

// ---- network ------------------------------------------------------------- //

// network reads what each interface to the world has carried, each byte once:
// the first of these kinds that there is any of.
//
//   - ONE WITH A DEVICE, which whatever crosses a bridge or a tunnel crosses too.
//     Not one under another with a device, as Azure's accelerated networking
//     stacks them, whose count holds both.
//   - ONE WHOSE OTHER END IS ELSEWHERE, as the one a container is given is (a
//     veth, a macvlan).
//   - A TUNNEL, all that a rootless container may have.
//   - A BRIDGE, with what stands on it left out.
func (k *kernel) network(l *look) error {
	kinds := [4]map[string]traffic{{}, {}, {}, {}}
	err := k.lines("/proc/net/dev", func(line string) error {
		name, rest, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "lo" {
			return nil // The two header lines, and loopback.
		}
		n, err := counts(strings.Fields(rest))
		if err != nil || len(n) < 9 {
			return fmt.Errorf("/proc/net/dev's line %q is not an interface's counts", line)
		}
		dir := path.Join("/sys/class/net", name)
		has := func(what string) bool {
			_, err := fs.Stat(k.root, strings.TrimPrefix(path.Join(dir, what), "/"))
			return err == nil
		}
		// Its own number, and its other end's: the same where it has none.
		index, _, indexErr := procfs.Read(k.root, path.Join(dir, "ifindex"))
		end, _, endErr := procfs.Read(k.root, path.Join(dir, "iflink"))
		kind := 2
		switch {
		case has("master/device"):
			return nil
		case has("device"):
			kind = 0
		case has("bridge"):
			kind = 3
		case has("master"):
			return nil
		case indexErr == nil && endErr == nil && index != end:
			kind = 1
		}
		kinds[kind][name] = traffic{of: name, in: n[0], out: n[8]}
		return nil
	})
	for _, links := range kinds {
		if l.links = links; len(links) > 0 {
			break
		}
	}
	return err
}

// ---- the system ---------------------------------------------------------- //

// system reads what this process's OS calls itself, and the kernel it runs on.
func (k *kernel) system(l *look) error {
	s := &l.stands.System
	s.Arch = runtime.GOARCH
	release, there, err := procfs.Read(k.root, "/proc/sys/kernel/osrelease")
	if there {
		s.Kernel = "Linux " + release
	}
	for _, name := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		readErr := k.lines(name, func(line string) error {
			if value, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				s.OS = strings.Trim(strings.TrimSpace(value), `"'`)
			}
			return nil
		})
		if s.OS != "" {
			break
		}
		err = errors.Join(err, readErr)
	}
	return err
}

// ---- files --------------------------------------------------------------- //

// lines hands each line of the file at name to read, which ends it with an
// error; none where there is no such file.
func (k *kernel) lines(name string, read func(line string) error) error {
	text, there, err := procfs.Read(k.root, name)
	if err != nil || !there {
		return err
	}
	for line := range strings.Lines(text) {
		if err := read(strings.TrimSuffix(line, "\n")); err != nil {
			return err
		}
	}
	return nil
}

// sum adds up the counts name's file gives keys, one `key count` a line, and
// whether it gives any.
func (k *kernel) sum(name string, keys ...string) (uint64, bool, error) {
	n, there := uint64(0), false
	err := k.lines(name, func(line string) error {
		key, value, _ := strings.Cut(line, " ")
		if !slices.Contains(keys, key) {
			return nil
		}
		v, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return fmt.Errorf("%s says %q, not a count", name, line)
		}
		n, there = n+v, true
		return nil
	})
	return n, there, err
}

// count is the one number the file at name holds.
func (k *kernel) count(name string) (int64, error) {
	text, there, err := procfs.Read(k.root, name)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if !there || err != nil {
		return 0, fmt.Errorf("%s holds %q, not a count", name, text)
	}
	return int64(min(n, math.MaxInt64)), nil
}

// counts is every one of fields as a count.
func counts(fields []string) ([]uint64, error) {
	out := make([]uint64, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}
