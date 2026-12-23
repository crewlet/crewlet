package machine

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/sys/unix"
)

// files is what the kernel keeps under /, by path. A text beginning with "->"
// is a link to what follows.
type files map[string]string

// with is f with more over it, and without each path more gives as "-".
func (f files) with(more files) files {
	out := maps.Clone(f)
	for name, text := range more {
		if text == "-" {
			delete(out, name)
			continue
		}
		out[name] = text
	}
	return out
}

func (f files) tree() fs.FS {
	m := fstest.MapFS{}
	for name, text := range f {
		if to, link := strings.CutPrefix(text, "->"); link {
			m[name] = &fstest.MapFile{Data: []byte(to), Mode: fs.ModeSymlink | 0o777}
			continue
		}
		m[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return m
}

// metal is a machine of four processors and 16 GiB with one disk, a network
// card, a bridge and a container's end of a pair, whose process is in a
// control group that limits nothing.
var metal = files{
	"proc/stat": "cpu  1000 100 500 8000 200 50 50 100 700 0\ncpu0 1 0 0 0\ncpu1 1 0 0 0\ncpu2 1 0 0 0\n" +
		"cpu3 1 0 0 0\nintr 12345 0 9\nctxt 99\nbtime 1767225600\nprocesses 7\n",
	"proc/loadavg": "0.52 1.25 2.00 3/900 4242\n",
	"proc/meminfo": "MemTotal:       16777216 kB\nMemFree:         1048576 kB\nMemAvailable:   12582912 kB\n" +
		"SwapTotal:       2097152 kB\nSwapFree:        1572864 kB\nHugePages_Total:       0\n",
	"proc/pressure/cpu":    "some avg10=0.00 avg60=0.00 avg300=0.00 total=1000000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
	"proc/pressure/memory": "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
	"proc/pressure/io":     "some avg10=0.00 avg60=0.00 avg300=0.00 total=500000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=9\n",
	"proc/diskstats": "   7       0 loop0 9 0 9 9 0 0 0 0 0 9 9\n" +
		" 259       0 nvme0n1 100 0 5000 50 100 0 9000 50 0 60 100 0 0 0 0 0 0\n" +
		" 259       2 nvme0n1p2 90 0 4000 50 90 0 8000 50 0 60 100 0 0 0 0 0 0\n",
	"proc/net/dev": "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo: 999999 1 0 0 0 0 0 0 999999 1 0 0 0 0 0 0\n" +
		"  eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n" +
		"docker0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\nveth12: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n",
	"sys/class/net/eth0/device":      "",
	"sys/class/net/docker0/bridge/x": "",
	"sys/class/net/veth12/master/x":  "",
	// Every processor the machine could be given, more than it has.
	"proc/self/status":                    "Name:\tcrewlet\nCpus_allowed:\tffff\nCpus_allowed_list:\t0-15\nMems_allowed_list:\t0\n",
	"proc/self/cgroup":                    "0::/system.slice/crewlet.service\n",
	"proc/self/mountinfo":                 rootMount + "30 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
	"proc/sys/kernel/osrelease":           "6.8.0-45-generic\n",
	"etc/os-release":                      "NAME=\"Debian GNU/Linux\"\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\n",
	unlimited + "cpu.max":                 "max 100000\n",
	unlimited + "memory.max":              "max\n",
	unlimited + "cpu.stat":                "usage_usec 77\nuser_usec 70\n",
	unlimited + "memory.current":          "4096\n",
	"sys/fs/cgroup/cpuset.cpus.effective": "0-3\n",
}

const (
	unlimited = "sys/fs/cgroup/system.slice/crewlet.service/"
	fourIdle  = "cpu0 1 0 0 0\ncpu1 1 0 0 0\ncpu2 1 0 0 0\ncpu3 1 0 0 0\n"
	rootMount = "23 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw\n"
	gib       = int64(1) << 30
)

// inPod is metal as a process sees it from a pod held to 1.5 processors and
// 2 GiB: the limits on the group above its own, whose files its mount shows.
var inPod = metal.with(files{
	"proc/self/cgroup":             "0::/pod/crewlet\n",
	"sys/class/net/eth0/device":    "-",
	"proc/net/dev":                 "h\nh\n    lo: 999999 1 0 0 0 0 0 0 999999 1 0 0 0 0 0 0\n  eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n",
	"sys/fs/cgroup/pod/cpu.max":    "150000 100000\n",
	"sys/fs/cgroup/pod/memory.max": "2147483648\n",
	"sys/fs/cgroup/pod/cpu.stat":   "usage_usec 1000000\nuser_usec 900000\nsystem_usec 100000\nnr_periods 9\n",
	// Half a gigabyte of what the whole group holds is files and slabs that
	// are given back.
	"sys/fs/cgroup/pod/memory.current": "1610612736\n",
	"sys/fs/cgroup/pod/memory.stat": "anon 700\nfile 1100\ninactive_file 134217728\nactive_file 268435456\n" +
		"slab_reclaimable 134217728\nslab_unreclaimable 9\n",
	"sys/fs/cgroup/pod/memory.swap.max":        "0\n",
	"sys/fs/cgroup/pod/memory.swap.current":    "0\n",
	"sys/fs/cgroup/pod/cpu.pressure":           "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0 avg60=0 avg300=0 total=0\n",
	"sys/fs/cgroup/pod/memory.pressure":        "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0 avg60=0 avg300=0 total=0\n",
	"sys/fs/cgroup/pod/io.pressure":            "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0 avg60=0 avg300=0 total=0\n",
	"sys/fs/cgroup/pod/crewlet/cpu.max":        "max 100000\n",
	"sys/fs/cgroup/pod/crewlet/memory.max":     "max\n",
	"sys/fs/cgroup/pod/crewlet/cpu.stat":       "usage_usec 5\n",
	"sys/fs/cgroup/pod/crewlet/memory.current": "4096\n",
})

// stats answers a volume for each path, as StatVolume does.
func stats(by map[string]VolumeStat) func(string) (VolumeStat, error) {
	return func(dir string) (VolumeStat, error) {
		st, ok := by[dir]
		if !ok {
			return VolumeStat{}, syscall.EIO
		}
		return st, nil
	}
}

// ext4 is a volume of 100 GiB, 60 of them used and 5 kept for root.
func ext4(dir string, dev uint64) VolumeStat {
	return VolumeStat{Path: dir, Dev: dev, Block: 4096, Blocks: 100 * uint64(gib) / 4096, Free: 40 * uint64(gib) / 4096,
		Available: 35 * gib}
}

// meterOf is a meter of what tree says each time it is asked, 10 s apart, the
// node keeping its store on the root volume.
func meterOf(tree func() fs.FS) *Meter {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	volumes := newVolumes(stats(map[string]VolumeStat{"/data": ext4("/data", unix.Mkdev(259, 2))}))
	return &Meter{dirs: func() []Dir { return []Dir{{HoldsStore, "/data"}} }, now: func() time.Time { return at },
		uses: func(context.Context) (Counted, error) { at = at.Add(10 * time.Second); return Counted{}, nil },
		look: func(dirs []Dir) (look, error) {
			return (&kernel{root: tree(), volumes: volumes}).look(dirs)
		}}
}

// readTwice is the reading of after, 10 s from one of before.
func readTwice(t *testing.T, before, after files) Reading {
	t.Helper()
	trees := []fs.FS{before.tree(), after.tree()}
	m := meterOf(func() fs.FS {
		next := trees[0]
		trees = trees[1:]
		return next
	})
	if _, _, err := m.Read(t.Context()); err != nil {
		t.Fatalf("the first reading: %v", err)
	}
	r, _, err := m.Read(t.Context())
	if err != nil {
		t.Fatalf("the second reading: %v", err)
	}
	return r
}

// A MACHINE OF ITS OWN READS WHOLE: every figure off the file that holds it,
// guests' time counted once, loopback and what stands on a card left out, and
// the control group's own count, which limits nothing here, read for nothing.
func TestAMachineOfItsOwnReadsWhole(t *testing.T) {
	t.Parallel()
	got := readTwice(t, metal, metal.with(files{
		// 4000 more ticks: 1000 busy (400 of them a guest's, counted in user
		// already), 2600 idle, 200 waiting for a disk, 200 stolen.
		"proc/stat": "cpu  1600 150 750 10600 400 100 100 300 1100 0\ncpu0 1 0 0 0\ncpu1 1 0 0 0\ncpu2 1 0 0 0\n" +
			"cpu3 1 0 0 0\nbtime 1767225600\n",
		"proc/pressure/cpu":    "some avg10=0.00 avg60=0.00 avg300=0.00 total=3500000\nfull avg10=0 avg60=0 avg300=0 total=0\n",
		"proc/pressure/io":     "some avg10=0.00 avg60=0.00 avg300=0.00 total=600000\nfull avg10=0 avg60=0 avg300=0 total=0\n",
		"proc/diskstats":       " 259       0 nvme0n1 1 0 90000 1 1 0 90000 1 0 1 1\n 259       2 nvme0n1p2 1 0 24000 1 1 0 8000 1 0 1 1\n",
		"proc/net/dev":         strings.ReplaceAll(metal["proc/net/dev"], ": 1000 1 0 0 0 0 0 0 2000 ", ": 51000 1 0 0 0 0 0 0 12000 "),
		unlimited + "cpu.stat": "usage_usec 999999999\n",
	}))
	want := Reading{
		At: got.At,
		CPU: &CPU{Cores: 4, Used: new(1.0), IOWait: new(0.05), Steal: new(0.05),
			LoadAverage: &[3]float64{0.52, 1.25, 2}},
		Memory: &Memory{Total: 16 * gib, Used: 4 * gib, Available: 12 * gib, SwapTotal: new(2 * gib), SwapUsed: new(gib / 2)},
		Volumes: []Volume{{Mount: "/", Holds: []Holding{HoldsStore}, Total: 100 * gib, Used: 60 * gib, Free: 35 * gib,
			Read: new(int64(20000 * sector / 10)), Written: new(int64(0))}},
		Network:  &Network{In: 5000, Out: 1000},
		Pressure: &Pressure{CPU: new(0.25), Memory: new(0.0), IO: new(0.01)},
		System: System{OS: "Debian GNU/Linux 12 (bookworm)", Kernel: "Linux 6.8.0-45-generic", Arch: runtime.GOARCH,
			BootedAt: time.Unix(1767225600, 0).UTC()},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read %s\nwant %s", text(t, got), text(t, want))
	}
}

// A NODE HELD TO LESS THAN ITS MACHINE READS ITS OWN SHARE, off the group that
// sets the limit, wherever above it that stands: the machine's figures would
// say of a full container that it has room. What only the machine has, its
// load and its iowait, is left out beside them.
//
// Mutation: read the process's own group, and a pod's other containers are
// nobody's; read the machine's, and 1.5 processors are 4.
func TestANodeHeldToLessThanItsMachineReadsItsOwnShare(t *testing.T) {
	t.Parallel()
	got := readTwice(t, inPod, inPod.with(files{
		"proc/stat":                         "cpu  9000 0 0 8000 0 0 0 0 0 0\n" + fourIdle + "btime 1767225600\n",
		"sys/fs/cgroup/pod/cpu.stat":        "usage_usec 13000000\nuser_usec 1\n",
		"sys/fs/cgroup/pod/cpu.pressure":    "some avg10=0.00 avg60=0.00 avg300=0.00 total=8000000\nfull avg10=0 avg60=0 avg300=0 total=0\n",
		"sys/fs/cgroup/pod/memory.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=1000000\nfull avg10=0 avg60=0 avg300=0 total=0\n",
		"proc/pressure/cpu":                 "some avg10=0.00 avg60=0.00 avg300=0.00 total=99000000\nfull avg10=0 avg60=0 avg300=0 total=0\n",
		"proc/net/dev":                      "h\nh\n    lo: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n  eth0: 2000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n",
	}))
	if want := (&CPU{Cores: 1.5, Limited: true, Used: new(1.2)}); !reflect.DeepEqual(got.CPU, want) {
		t.Errorf("its processors read as %s, want %s", text(t, got.CPU), text(t, want))
	}
	if want := (&Memory{Total: 2 * gib, Used: gib, Available: gib, Limited: true, SwapTotal: new(int64(0)),
		SwapUsed: new(int64(0))}); !reflect.DeepEqual(got.Memory, want) {
		t.Errorf("its memory read as %s, want %s", text(t, got.Memory), text(t, want))
	}
	if want := (&Pressure{CPU: new(0.8), Memory: new(0.1), IO: new(0.0)}); !reflect.DeepEqual(got.Pressure, want) {
		t.Errorf("its waiting read as %s, want its own group's %s", text(t, got.Pressure), text(t, want))
	}
	// No interface in it has a device, so its one end of a pair is its network.
	if want := (&Network{In: 100}); !reflect.DeepEqual(got.Network, want) {
		t.Errorf("its network read as %s, want %s", text(t, got.Network), text(t, want))
	}
}

// WHAT IS LIMITED IS JUDGED FOR EACH APART: a node held in memory alone reads
// the machine's processors, and one held in processors alone its memory.
func TestWhatIsLimitedIsJudgedForEachApart(t *testing.T) {
	t.Parallel()
	memoryAlone := inPod.with(files{"sys/fs/cgroup/pod/cpu.max": "max 100000\n"})
	got := readTwice(t, memoryAlone, memoryAlone.with(files{"proc/stat": "cpu  2000 100 500 9000 200 50 50 100 0 0\n" +
		fourIdle}))
	if got.CPU.Limited || got.CPU.Cores != 4 || *got.CPU.Used != 2 || got.CPU.LoadAverage == nil || !got.Memory.Limited {
		t.Errorf("a node held in memory alone read %s and %s", text(t, got.CPU), text(t, got.Memory))
	}
	cpuAlone := inPod.with(files{"sys/fs/cgroup/pod/memory.max": "max\n"})
	got = readTwice(t, cpuAlone, cpuAlone)
	if !got.CPU.Limited || got.CPU.Cores != 1.5 || got.Memory.Limited || got.Memory.Total != 16*gib {
		t.Errorf("a node held in processors alone read %s and %s", text(t, got.CPU), text(t, got.Memory))
	}
}

// THE PROCESSORS A NODE MAY USE ARE THE FEWEST LEFT TO IT, by a quota on its
// time on either hierarchy, or by which it may run on; what leaves it all the
// machine has does not limit it. A QUOTA'S USE IS ITS GROUP'S, and that of
// processors it is pinned to is everybody's on them, which is what is left.
//
// Mutation: count a pinned node by its own group, and processors its boxes keep
// full beside it read as idle; by the machine, and one busy elsewhere is its.
func TestTheProcessorsANodeMayUse(t *testing.T) {
	t.Parallel()
	mayRunOn := func(list string) files { return files{"proc/self/status": "Cpus_allowed_list:\t" + list + "\n"} }
	// In 1000 ticks each: half busy; all of it, by what the node has no part in;
	// a quarter and waiting for a disk; and three with its host taking some.
	const later = "cpu  2500 0 0 1200 150 0 0 150 0 0\ncpu0 501 0 0 500\ncpu1 1001 0 0 0\n" +
		"cpu2 251 0 0 600 150 0 0 0\ncpu3 751 0 0 100 0 0 0 150\n"
	const v1Mounts = rootMount + "41 37 0:33 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n" +
		"42 37 0:34 / /sys/fs/cgroup/cpuset rw - cgroup cgroup rw,cpuset\n"
	v1 := metal.with(files{"proc/self/mountinfo": v1Mounts, "proc/self/cgroup": "3:cpuset:/docker/a\n2:cpu,cpuacct:/docker/a\n",
		"sys/fs/cgroup/cpu,cpuacct/docker/a/cpu.cfs_quota_us":  "50000\n",
		"sys/fs/cgroup/cpu,cpuacct/docker/a/cpu.cfs_period_us": "100000\n",
		"sys/fs/cgroup/cpu,cpuacct/docker/a/cpuacct.usage":     "1000000000\n",
		"sys/fs/cgroup/cpuset/docker/a/cpuset.effective_cpus":  "0-3\n"})
	for name, tc := range map[string]struct {
		tree  files
		later files
		want  CPU
	}{
		"the processors it is pinned to": {
			tree:  metal.with(mayRunOn("0,2-3")),
			later: files{"proc/stat": later, unlimited + "cpu.stat": "usage_usec 99\n"},
			want:  CPU{Cores: 3, Limited: true, Used: new(1.5), IOWait: new(0.05), Steal: new(0.05)},
		},
		"a pin on one that is off": {
			tree:  metal.with(mayRunOn("1,9")),
			later: files{"proc/stat": later},
			want:  CPU{Cores: 1, Limited: true, Used: new(1.0), IOWait: new(0.0), Steal: new(0.0)},
		},
		"a quota under the pin": {
			tree:  inPod.with(mayRunOn("1,3")),
			later: files{"proc/stat": later, "sys/fs/cgroup/pod/cpu.stat": "usage_usec 1000000\n"},
			want:  CPU{Cores: 1.5, Limited: true, Used: new(0.0)},
		},
		"a quota over the pin": {
			tree:  inPod.with(mayRunOn("1")),
			later: files{"proc/stat": later, "sys/fs/cgroup/pod/cpu.stat": "usage_usec 9000000\n"},
			want:  CPU{Cores: 1, Limited: true, Used: new(1.0), IOWait: new(0.0), Steal: new(0.0)},
		},
		"a /proc/stat drawn for its container, numbered from 0": {
			tree:  metal.with(mayRunOn("1-2")).with(files{"proc/stat": "cpu  0 0 0 0\ncpu0 0 0 0 0\ncpu1 0 0 0 0\n"}),
			later: files{"proc/stat": "cpu  500 0 0 1500\ncpu0 500 0 0 500\ncpu1 0 0 0 1000\n"},
			want: CPU{Cores: 2, Used: new(0.5), IOWait: new(0.0), Steal: new(0.0),
				LoadAverage: &[3]float64{0.52, 1.25, 2}},
		},
		"a quota past the machine": {
			tree: inPod.with(files{"sys/fs/cgroup/pod/cpu.max": "6400000 100000\n"}),
			want: CPU{Cores: 4, LoadAverage: &[3]float64{0.52, 1.25, 2}},
		},
		"a v1 quota, its use under a controller of its own": {
			tree:  v1,
			later: files{"sys/fs/cgroup/cpu,cpuacct/docker/a/cpuacct.usage": "4000000000\n"},
			want:  CPU{Cores: 0.5, Limited: true, Used: new(0.3)},
		},
		"no quota on v1": {
			tree: v1.with(files{"sys/fs/cgroup/cpu,cpuacct/docker/a/cpu.cfs_quota_us": "-1\n"}),
			want: CPU{Cores: 4, LoadAverage: &[3]float64{0.52, 1.25, 2}},
		},
		"a group nothing counts": {
			tree: metal.with(files{unlimited + "cpu.max": "200000 100000\n", unlimited + "cpu.stat": "-"}),
			want: CPU{Cores: 2, Limited: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := readTwice(t, tc.tree, tc.tree.with(tc.later))
			if !reflect.DeepEqual(*got.CPU, tc.want) {
				t.Errorf("read %s, want %s", text(t, got.CPU), text(t, tc.want))
			}
		})
	}
}

// WHOSE WAITING IS COUNTED IS WHOSE LIMIT IT IS: of a node pinned by a group it
// shares with its boxes, that group's, though its own repeats the list; of one
// pinned by itself, its own group's. Where that is v1's, which counts none, it is
// nobody's, never the machine's.
//
// Mutation: take the first group held to as few, and boxes waiting beside the
// engine for its two processors wait unseen.
func TestAPinnedNodesWaitingIsOfWhatIsPinned(t *testing.T) {
	t.Parallel()
	const slice = "sys/fs/cgroup/system.slice/"
	pinned := metal.with(files{"proc/self/status": "Cpus_allowed_list:\t0-1\n",
		unlimited + "cpu.pressure": waitedFor(0), slice + "cpu.pressure": waitedFor(0),
		unlimited + "io.pressure": waitedFor(0), slice + "io.pressure": waitedFor(0)})
	waited := files{unlimited + "cpu.pressure": waitedFor(1), slice + "cpu.pressure": waitedFor(4),
		unlimited + "io.pressure": waitedFor(2), slice + "io.pressure": waitedFor(5),
		"proc/pressure/cpu": waitedFor(10), "proc/pressure/io": waitedFor(10)}
	for name, tc := range map[string]struct {
		pin     files
		cpu, io float64
	}{
		"by its slice":              {files{slice + "cpuset.cpus.effective": "0-1\n", unlimited + "cpuset.cpus.effective": "0-1\n"}, 0.4, 0.5},
		"by itself":                 {files{slice + "cpuset.cpus.effective": "0-3\n", unlimited + "cpuset.cpus.effective": "0-3\n"}, 0.1, 0.2},
		"where no group has a list": {nil, 0.1, 0.2},
	} {
		tree := pinned.with(tc.pin)
		got := readTwice(t, tree, tree.with(waited))
		if want := (&Pressure{CPU: &tc.cpu, Memory: new(0.0), IO: &tc.io}); !reflect.DeepEqual(got.Pressure, want) {
			t.Errorf("pinned %s it waited %s, want %s", name, text(t, got.Pressure), text(t, want))
		}
	}
	v1 := pinned.with(files{"proc/self/mountinfo": rootMount + "42 37 0:34 / /sys/fs/cgroup/cpuset rw - cgroup cgroup rw,cpuset\n",
		"proc/self/cgroup": "3:cpuset:/docker/a\n", "sys/fs/cgroup/cpuset/docker/a/cpuset.effective_cpus": "0-1\n"})
	if got := readTwice(t, v1, v1.with(waited)).Pressure; !reflect.DeepEqual(got, &Pressure{Memory: new(0.0)}) {
		t.Errorf("pinned by a v1 group it waited %s, want no figure but the machine's for memory", text(t, got))
	}
}

// waitedFor is a pressure file that has counted some work waiting for so many
// seconds.
func waitedFor(seconds int) string {
	return fmt.Sprintf("some avg10=0.00 avg60=0.00 avg300=0.00 total=%d\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
		seconds*1_000_000)
}

// WHAT CAN STILL BE HAD IS THE LEAST ANYTHING ABOVE THE NODE LEAVES, not the rest
// of its own limit: a slice its units share, and the machine, run out first.
//
// Mutation: take the rest of the least limit, and a node beside full ones says it
// has room for a run that the kernel ends.
func TestTheMemoryANodeCanStillHaveIsTheLeastLeftAboveIt(t *testing.T) {
	t.Parallel()
	mib := func(n int64) string { return fmt.Sprintf("%d\n", n<<20) }
	const slice = "sys/fs/cgroup/system.slice/"
	unit := metal.with(files{unlimited + "memory.max": mib(8192), unlimited + "memory.current": mib(1024)})
	for name, tc := range map[string]struct {
		tree files
		left int64
	}{
		"its own limit": {unit, 7168 << 20},
		"a slice its units share": {unit.with(files{slice + "memory.max": mib(10240), slice + "memory.current": mib(10140),
			slice + "memory.stat": "inactive_file 41943040\n"}), 140 << 20},
		"a slice already past its limit": {unit.with(files{slice + "memory.max": mib(10240),
			slice + "memory.current": mib(10241)}), 0},
		"a machine full around it": {unit.with(files{"proc/meminfo": "MemTotal: 16777216 kB\nMemAvailable: 524288 kB\n"}),
			512 << 20},
	} {
		got := readTwice(t, tc.tree, tc.tree).Memory
		if want := (Memory{Total: 8192 << 20, Used: 1024 << 20, Available: tc.left, Limited: true}); got == nil ||
			got.Total != want.Total || got.Used != want.Used || got.Available != want.Available || !got.Limited {
			t.Errorf("under %s it read %s, want %s", name, text(t, got), text(t, want))
		}
	}
}

// ZFS'S COPIES OF ITS FILES CAN BE HAD BACK, all but the least it keeps: the
// kernel counts none of them as available, and they can be half the machine.
func TestZFSCopiesOfItsFilesAreAvailable(t *testing.T) {
	t.Parallel()
	const stats = "proc/spl/kstat/zfs/arcstats"
	arc := func(size, least int64) string {
		return fmt.Sprintf("13 1 0x01 147 39984 5208211573 104833146917\nname                            type data\n"+
			"hits                            4    99\nsize                            4    %d\n"+
			"c_min                           4    %d\narc_meta_used                   4    7\n", size, least)
	}
	for name, tc := range map[string]struct {
		text string
		left int64
	}{"most of it": {arc(3*gib, gib), 14 * gib}, "none past the least it keeps": {arc(gib, 3*gib), 12 * gib},
		"no more than there is": {arc(9*gib, gib), 16 * gib}} {
		tree := metal.with(files{stats: tc.text})
		if got := readTwice(t, tree, tree).Memory; got.Available != tc.left || got.Used != 16*gib-tc.left {
			t.Errorf("%s: read %s, want %d available", name, text(t, got), tc.left)
		}
	}
	r, _, err := meterOf(metal.with(files{stats: "size 4 lots\n"}).tree).Read(t.Context())
	if err == nil || !strings.Contains(err.Error(), "/"+stats) || r.Memory == nil || r.Memory.Available != 12*gib {
		t.Errorf("with counts it cannot read: %s, %v; want the kernel's own figure and /%s named", text(t, r.Memory), err, stats)
	}
}

// EACH BYTE THAT CROSSED THE NETWORK COUNTS ONCE, however the interfaces are
// stacked: a card under one that stands for it, two bound into one, and in a
// container, which has none, a tunnel over the way out or containers of its own.
//
// Mutation: count every interface with a device, and an Azure machine's traffic
// is doubled; every one without, and a pod's is, whose other container is a VPN.
func TestEachByteOnTheNetworkCountsOnce(t *testing.T) {
	t.Parallel()
	// Each interface by what /sys says of it: "8>21" is number 8, whose other
	// end is 21.
	type link struct{ name, says string }
	card, inBridge, bridge := "device/x", "master/bridge/x", "bridge/x"
	for name, tc := range map[string]struct {
		links []link
		want  []string
	}{
		"a card's own function under it": {[]link{{"eth0", card}, {"enP1s1", card + " master/device/x"}}, []string{"eth0"}},
		"two cards bound into one": {[]link{{"bond0", "7>7"}, {"eth0", card + " master/x"}, {"eth1", card + " master/x"}},
			[]string{"eth0", "eth1"}},
		"a machine's bridge and tunnel": {[]link{{"tun0", "9>9"}, {"docker0", bridge}, {"veth1", inBridge + " 5>2"},
			{"eth0", card + " 2>2"}}, []string{"eth0"}},
		"a container with a tunnel":   {[]link{{"tailscale0", "3>3"}, {"eth0", "2>45"}}, []string{"eth0"}},
		"a container on two networks": {[]link{{"eth0", "8>21"}, {"net1", "9>2"}}, []string{"eth0", "net1"}},
		"a container that runs containers": {[]link{{"docker0", bridge}, {"veth1", inBridge + " 5>2"}, {"eth0", "2>45"},
			{"veth2", inBridge + " 7>2"}}, []string{"eth0"}},
		"a rootless container that does": {[]link{{"tap0", "2>2"}, {"podman0", bridge}, {"veth1", inBridge + " 5>2"}},
			[]string{"tap0"}},
		"a container on a bridge of its own": {[]link{{"br0", bridge}, {"eth0", inBridge + " 2>45"}}, []string{"br0"}},
		"one that says nothing of itself":    {[]link{{"eth0", ""}}, []string{"eth0"}},
		"no network but its own":             {nil, nil},
	} {
		tree := files{"proc/net/dev": "h\nh\n    lo: 9 0 0 0 0 0 0 0 9 0 0 0 0 0 0 0\n"}
		for _, link := range tc.links {
			tree["proc/net/dev"] += "  " + link.name + ": 100 0 0 0 0 0 0 0 1 0 0 0 0 0 0 0\n"
			for _, says := range strings.Fields(link.says) {
				dir := "sys/class/net/" + link.name + "/"
				if number, end, numbered := strings.Cut(says, ">"); numbered {
					tree[dir+"ifindex"], tree[dir+"iflink"] = number+"\n", end+"\n"
				} else {
					tree[dir+says] = ""
				}
			}
		}
		var l look
		if err := (&kernel{root: tree.tree()}).network(&l); err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(l.links)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: counted %v, want %v", name, got, tc.want)
		}
	}
}

// watching is a tree that calls opened with the name of each file as it is opened.
type watching struct {
	fs.FS
	opened func(name string)
}

func (w watching) Open(name string) (fs.File, error) {
	w.opened(name)
	return w.FS.Open(name)
}

// THE COUNTERS ARE READ WHEN THE READING IS TIMED, after whatever wait its volumes
// cost: read before one, they would be divided by time they did not cover.
//
// Mutation: read the processors first, and a mount whose server is gone makes the
// node read an eighth less busy than it was, and then an eighth more.
func TestTheCountersAreReadAfterTheVolumes(t *testing.T) {
	t.Parallel()
	answered := false
	volumes := newVolumes(func(dir string) (VolumeStat, error) { return ext4(dir, 1), nil })
	stat := volumes.stat
	volumes.stat = func(dir string) (VolumeStat, error) { answered = true; return stat(dir) }
	counters := map[string]bool{}
	tree := watching{inPod.tree(), func(name string) {
		if !answered {
			t.Errorf("/%s was read before the volumes", name)
		}
		counters[name] = true
	}}
	if _, err := (&kernel{root: tree, volumes: volumes}).look([]Dir{{HoldsStore, "/data"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"proc/stat", "proc/net/dev", "proc/diskstats", "sys/fs/cgroup/pod/cpu.stat",
		"sys/fs/cgroup/pod/cpu.pressure"} {
		if !counters[name] {
			t.Errorf("premise: /%s was never read", name)
		}
	}
}

// A CONTAINER ON THE v1 HIERARCHY READS ITS MEMORY as its limit is reached:
// what its groups hold, less the files they would drop, both counted with those
// below. Its swap, which v1 counts with its memory, is not told.
func TestAV1ContainersMemoryIsItsGroups(t *testing.T) {
	t.Parallel()
	held := metal.with(files{
		"proc/self/mountinfo":                        rootMount + "41 37 0:33 /docker/a /sys/fs/cgroup/memory ro - cgroup cgroup rw,memory\n",
		"proc/self/cgroup":                           "4:memory:/docker/a\n",
		"sys/fs/cgroup/memory/memory.limit_in_bytes": "1073741824\n",
		"sys/fs/cgroup/memory/memory.usage_in_bytes": "805306368\n",
		"sys/fs/cgroup/memory/memory.stat": "inactive_file 7\nactive_file 7\ntotal_inactive_file 134217728\n" +
			"total_active_file 134217728\n",
	})
	got := readTwice(t, held, held)
	if want := (&Memory{Total: gib, Used: gib / 2, Available: gib / 2, Limited: true}); !reflect.DeepEqual(got.Memory, want) {
		t.Errorf("read %s, want %s", text(t, got.Memory), text(t, want))
	}
	if got.Pressure == nil || got.Pressure.Memory != nil || got.Pressure.IO != nil || got.Pressure.CPU == nil {
		t.Errorf("its waiting read as %s, want the machine's for a processor alone: v1 counts none of its own",
			text(t, got.Pressure))
	}
}

// A CONTAINER'S SWAP is its own limit, or all its machine has where it is given
// none.
func TestAContainersSwapIsWhatItMayUse(t *testing.T) {
	t.Parallel()
	for most, total := range map[string]int64{"max\n": 2 * gib, "1073741824\n": gib, "99999999999999\n": 2 * gib} {
		tree := inPod.with(files{"sys/fs/cgroup/pod/memory.swap.max": most, "sys/fs/cgroup/pod/memory.swap.current": "4096\n"})
		if got := readTwice(t, tree, tree).Memory; got.SwapTotal == nil || *got.SwapTotal != total || *got.SwapUsed != 4096 {
			t.Errorf("a swap limit of %q read as %s, want %d of which 4096 used", most, text(t, got), total)
		}
	}
}

// A VOLUME'S DISK IS FOUND BY ITS DEVICE'S NUMBER, or, on a filesystem with a
// number of its own, by what it is mounted from, through the link a mapped
// device is. One mounted from no disk of this machine has no traffic, which is
// not a traffic of zero, and it is named by its deepest mount.
func TestAVolumesDiskIsFoundByNumberOrByName(t *testing.T) {
	t.Parallel()
	mounts := rootMount +
		"31 23 0:45 /@data /srv rw - btrfs /dev/mapper/vg-data rw\n" +
		"32 23 0:50 / /mnt/nfs rw - nfs4 filer:/export rw\n" +
		"33 23 0:51 / /mnt/sub rw - btrfs /dev/nvme0n1p3 rw\n" +
		"34 31 0:52 / /srv/database rw - tmpfs tmpfs rw\n"
	disks := func(sectors string) string {
		return " 259 2 nvme0n1p2 1 0 " + sectors + " 1 1 0 0 1 0 1 1\n 253 0 dm-0 1 0 " + sectors + "0 1 1 0 0 1 0 1 1\n" +
			" 259 3 nvme0n1p3 1 0 " + sectors + "00 1 1 0 0 1 0 1 1\n"
	}
	tree := metal.with(files{"proc/self/mountinfo": mounts, "dev/mapper/vg-data": "->../dm-0", "proc/diskstats": disks("0")})
	at := map[string]VolumeStat{"/data": ext4("/data", unix.Mkdev(259, 2)), "/srv/data": ext4("/srv/data", 45),
		"/mnt/nfs/b": ext4("/mnt/nfs/b", 50), "/mnt/sub/s": ext4("/mnt/sub/s", 51), "/srv/database/t": ext4("/srv/database/t", 52)}
	trees := []fs.FS{tree.tree(), tree.with(files{"proc/diskstats": disks("10")}).tree()}
	m := meterOf(nil)
	m.dirs = func() []Dir {
		return []Dir{{HoldsStore, "/data"}, {HoldsStream, "/srv/data"}, {HoldsBackups, "/mnt/nfs/b"}, {HoldsBoxes, "/mnt/sub/s"},
			{HoldsTemp, "/srv/database/t"}}
	}
	volumes := newVolumes(stats(at))
	m.look = func(dirs []Dir) (look, error) {
		k := &kernel{root: trees[0], volumes: volumes}
		trees = trees[1:]
		return k.look(dirs)
	}
	if _, _, err := m.Read(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _, err := m.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	type seen struct {
		mount string
		read  int64 // -1 for no figure
	}
	var read []seen
	for _, v := range got.Volumes {
		s := seen{mount: v.Mount, read: -1}
		if v.Read != nil {
			s.read = *v.Read
		}
		read = append(read, s)
	}
	want := []seen{{"/", 512}, {"/srv", 5120}, {"/mnt/nfs", -1}, {"/mnt/sub", 51200}, {"/srv/database", -1}}
	if !reflect.DeepEqual(read, want) {
		t.Errorf("read %+v, want %+v", read, want)
	}
}

// WHAT THIS KERNEL DOES NOT KEEP IS ABSENT AND NO ERROR: no pressure files, no
// disk of the volume's, no os-release, no network. The rest reads.
//
// Mutation: read a missing file as zeros, and a node whose kernel counts no
// waiting is drawn as one where nothing ever waits.
func TestWhatTheKernelDoesNotKeepIsAbsent(t *testing.T) {
	t.Parallel()
	bare := metal.with(files{"proc/pressure/cpu": "-", "proc/pressure/memory": "-", "proc/pressure/io": "-",
		"proc/diskstats": "-", "proc/net/dev": "-", "etc/os-release": "-", "proc/loadavg": "-",
		"proc/sys/kernel/osrelease": "-", "proc/self/cgroup": "-"})
	got := readTwice(t, bare, bare)
	want := Reading{At: got.At, CPU: &CPU{Cores: 4}, Memory: got.Memory,
		Volumes: []Volume{{Mount: "/", Holds: []Holding{HoldsStore}, Total: 100 * gib, Used: 60 * gib, Free: 35 * gib}},
		System:  System{Arch: runtime.GOARCH, BootedAt: time.Unix(1767225600, 0).UTC()}}
	if !reflect.DeepEqual(got, want) || got.Memory == nil {
		t.Errorf("read %s\nwant %s, with its memory", text(t, got), text(t, want))
	}
}

// refusing is a tree one of whose files answers err.
type refusing struct {
	fs.FS
	name string
	err  error
}

func (r refusing) Open(name string) (fs.File, error) {
	if name == r.name {
		return nil, &fs.PathError{Op: "open", Path: name, Err: r.err}
	}
	return r.FS.Open(name)
}

// PRESSURE SWITCHED OFF IS PRESSURE NOT KEPT: the kernel shows its files and
// refuses to read them, on every reading, for as long as it runs.
func TestPressureSwitchedOffIsNotAnError(t *testing.T) {
	t.Parallel()
	m := meterOf(func() fs.FS { return refusing{inPod.tree(), "sys/fs/cgroup/pod/cpu.pressure", syscall.EOPNOTSUPP} })
	for range 2 {
		r, _, err := m.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if r.Pressure != nil && r.Pressure.CPU != nil {
			t.Errorf("read %s, want no figure for a processor", text(t, r.Pressure))
		}
	}
}

// ONE FIGURE THAT DOES NOT READ COSTS ITSELF AND IS NAMED: the rest of the
// reading stands. A limit that does not read costs every figure it decides
// whose it is, how long work waited among them, since the machine's in its place
// would say a full container has room.
//
// Mutation: take a limit that does not read for none, and a container held back
// all day says nothing in it ever waits.
func TestAFigureThatDoesNotReadCostsItselfAndIsNamed(t *testing.T) {
	t.Parallel()
	// Whether r says how long work waited: for a processor, memory or a disk.
	waits := func(r Reading, what int) bool {
		p := r.Pressure
		return p != nil && []*float64{p.CPU, p.Memory, p.IO}[what] != nil
	}
	for name, tc := range map[string]struct {
		file, text string
		lost       func(Reading) bool
	}{
		"load":      {"proc/loadavg", "a b c\n", func(r Reading) bool { return r.CPU != nil && r.CPU.LoadAverage == nil }},
		"processor": {"proc/stat", "cpu one two\n", func(r Reading) bool { return r.CPU != nil && r.CPU.Used == nil }},
		"disk":      {"proc/diskstats", "259 2 nvme0n1p2 x\n", func(r Reading) bool { return r.Volumes[0].Read == nil }},
		"network":   {"proc/net/dev", "h\nh\n eth0: x\n", func(r Reading) bool { return r.Network == nil }},
		"pressure":  {"proc/pressure/io", "none\n", func(r Reading) bool { return r.Pressure == nil || r.Pressure.IO == nil }},
		"memory":    {"proc/meminfo", "MemTotal: 16777216 kB\n", func(r Reading) bool { return r.Memory == nil }},
		"the limit on its processors": {path.Join(unlimited, "cpu.max"), "lots\n",
			func(r Reading) bool { return r.CPU == nil && !waits(r, 0) && !waits(r, 2) }},
		"the processors it may run on": {"proc/self/status", "Cpus_allowed_list:\tsome\n",
			func(r Reading) bool { return r.CPU == nil && !waits(r, 0) && !waits(r, 2) }},
		"the limit on its memory": {path.Join(unlimited, "memory.max"), "lots\n",
			func(r Reading) bool { return r.Memory == nil && !waits(r, 1) && !waits(r, 2) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := meterOf(metal.with(files{tc.file: tc.text}).tree)
			for range 2 {
				r, _, err := m.Read(t.Context())
				if err == nil || !strings.Contains(err.Error(), "/"+tc.file) {
					t.Errorf("answered %v, want an error naming /%s", err, tc.file)
				}
				if !tc.lost(r) {
					t.Errorf("read %s, want that figure absent", text(t, r))
				}
				if len(r.Volumes) != 1 || r.System.Kernel == "" {
					t.Errorf("read %s, want the rest of it", text(t, r))
				}
			}
		})
	}
}
