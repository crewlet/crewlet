package procfs_test

import (
	"errors"
	"io/fs"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/crewlet/crewlet/internal/procfs"
)

// tree is a filesystem of files, each at its path with its text.
func tree(files map[string]string) fs.FS {
	m := fstest.MapFS{}
	for name, text := range files {
		m[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return m
}

// A MOUNT IS READ WHOLE, its point and source unescaped, whatever optional
// fields stand before its type, and in the file's order: a later mount covers
// an earlier one at the same point. One made from nothing has an empty source.
//
// Mutation: take a run of spaces for one, and the mount from nothing is a line
// too short, which costs every limit on this process.
func TestEveryMountIsReadWhole(t *testing.T) {
	t.Parallel()
	got, err := procfs.Mounts(tree(map[string]string{"proc/self/mountinfo": "" +
		"22 1 8:1 / / rw,relatime shared:1 master:2 - ext4 /dev/sda1 rw,errors=remount-ro\n" +
		`31 22 0:45 /@data /srv/our\040data rw - btrfs /dev/mapper/vg-data rw,subvol=/@data` + "\n" +
		"40 22 0:51 / /scratch rw - tmpfs  rw,size=64k\n"}))
	if err != nil {
		t.Fatal(err)
	}
	want := []procfs.Mount{
		{Dev: "8:1", Root: "/", Point: "/", Type: "ext4", Source: "/dev/sda1", Super: "rw,errors=remount-ro"},
		{Dev: "0:45", Root: "/@data", Point: "/srv/our data", Type: "btrfs", Source: "/dev/mapper/vg-data",
			Super: "rw,subvol=/@data"},
		{Dev: "0:51", Root: "/", Point: "/scratch", Type: "tmpfs", Super: "rw,size=64k"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("read %+v, want %+v", got, want)
	}
	if none, err := procfs.Mounts(tree(nil)); err != nil || none != nil {
		t.Errorf("a kernel that lists no mounts read as %+v, %v; want none and no error", none, err)
	}
}

// THE GROUPS OF A CONTROLLER ARE THE PROCESS'S OWN AND EACH ABOVE IT that its
// mount shows, nearest first, on whichever hierarchy carries the controller; a
// group no mount shows, or a hierarchy without the controller, is none.
//
// Mutation: stop at the process's own group, and a limit two levels up is
// nobody's.
func TestTheGroupsAreTheProcesssOwnAndEachAboveIt(t *testing.T) {
	t.Parallel()
	const v2 = "30 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"
	const v1 = "41 37 0:33 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n" +
		"38 37 0:30 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"
	for name, tc := range map[string]struct {
		cgroup, mounts, controller string
		want                       []procfs.Group
	}{
		"v2, two levels down": {
			cgroup: "0::/kubepods/pod1\n", mounts: v2, controller: procfs.CPU,
			want: []procfs.Group{
				{Dir: "/sys/fs/cgroup/kubepods/pod1", Name: "/kubepods/pod1", V2: true},
				{Dir: "/sys/fs/cgroup/kubepods", Name: "/kubepods", V2: true},
				{Dir: "/sys/fs/cgroup", Name: "/", V2: true},
			},
		},
		"v1, the hierarchy that carries it": {
			cgroup: "4:memory:/m\n2:cpu,cpuacct:/docker/a\n0::/\n", mounts: v1, controller: procfs.CPUAcct,
			want: []procfs.Group{
				{Dir: "/sys/fs/cgroup/cpu,cpuacct/docker/a", Name: "/docker/a"},
				{Dir: "/sys/fs/cgroup/cpu,cpuacct/docker", Name: "/docker"},
				{Dir: "/sys/fs/cgroup/cpu,cpuacct", Name: "/"},
			},
		},
		"a mount of the container's own group": {
			cgroup: "0::/docker/abc/worker\n", controller: procfs.Memory,
			mounts: "30 23 0:26 /docker/abc /sys/fs/cgroup ro - cgroup2 cgroup2 rw\n",
			want: []procfs.Group{
				{Dir: "/sys/fs/cgroup/worker", Name: "/docker/abc/worker", V2: true},
				{Dir: "/sys/fs/cgroup", Name: "/docker/abc", V2: true},
			},
		},
		"a mount that does not show it": {
			cgroup: "0::/elsewhere\n", controller: procfs.Memory,
			mounts: "30 23 0:26 /docker/abc /sys/fs/cgroup ro - cgroup2 cgroup2 rw\n",
		},
		"a controller no hierarchy carries": {
			cgroup: "4:memory:/m\n", mounts: v1, controller: procfs.CPUSet,
		},
		"a kernel with no control groups": {controller: procfs.Memory, mounts: v2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"proc/self/mountinfo": tc.mounts}
			if tc.cgroup != "" {
				files["proc/self/cgroup"] = tc.cgroup
			}
			got, err := procfs.Groups(tree(files), tc.controller)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("read %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ANOTHER PROCESS'S GROUPS ARE ITS OWN, where this one's mounts show them, and a
// process there is none of has none.
//
// Mutation: read this process's whichever is asked for.
func TestTheGroupsOfAnotherProcessAreItsOwn(t *testing.T) {
	t.Parallel()
	root := tree(map[string]string{
		"proc/self/mountinfo": "30 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
		"proc/self/cgroup":    "0::/engine\n", "proc/42/cgroup": "0::/box\n",
	})
	got, err := procfs.GroupsOf(root, 42, procfs.Memory)
	want := []procfs.Group{{Dir: "/sys/fs/cgroup/box", Name: "/box", V2: true},
		{Dir: "/sys/fs/cgroup", Name: "/", V2: true}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("process 42's read %+v, %v; want %+v", got, err, want)
	}
	if none, err := procfs.GroupsOf(root, 43, procfs.Memory); err != nil || none != nil {
		t.Errorf("a process that is not there read %+v, %v; want none", none, err)
	}
}

// WHAT A GROUP USES IS IN ONE MEASURE ON BOTH HIERARCHIES: time in nanoseconds,
// and memory less what the kernel drops when asked, the groups below it counted
// in. A count it does not keep is not told, and one that does not read is an error.
//
// Mutation: read v1's own cache for its groups', or v2's microseconds as
// nanoseconds.
func TestWhatAGroupUsesIsInOneMeasure(t *testing.T) {
	t.Parallel()
	root := tree(map[string]string{
		"v2/cpu.stat": "usage_usec 7000000\nuser_usec 5\nnr_periods 0\n", "v2/memory.current": "100\n",
		"v2/memory.stat":   "anon 50\nfile 45\ninactive_file 30\nactive_file 15\nslab_reclaimable 5\n",
		"v1/cpuacct.usage": "7000000000\n", "v1/memory.usage_in_bytes": "100\n",
		"v1/memory.stat":     "inactive_file 1\nactive_file 1\ntotal_inactive_file 30\ntotal_active_file 20\n",
		"bad/cpu.stat":       "usage_usec lots\n",
		"bad/memory.current": "lots\n",
	})
	for _, g := range []procfs.Group{{Dir: "/v2", V2: true}, {Dir: "/v1"}} {
		had, counted, err := g.CPUTime(root)
		held, heldCounted, heldErr := g.Held(root)
		if had != 7*time.Second || !counted || err != nil || held != 50 || !heldCounted || heldErr != nil {
			t.Errorf("%s used %v (%t, %v) and %d bytes (%t, %v); want 7s and 50", g.Dir, had, counted, err, held,
				heldCounted, heldErr)
		}
	}
	none := procfs.Group{Dir: "/none", V2: true}
	_, counted, err := none.CPUTime(root)
	_, heldCounted, heldErr := none.Held(root)
	if counted || err != nil || heldCounted || heldErr != nil {
		t.Errorf("a group that counts nothing answered %t, %v and %t, %v", counted, err, heldCounted, heldErr)
	}
	if n, err := procfs.Number("18446744073709551615"); err != nil || n != math.MaxInt64 {
		t.Errorf("a count past an int64 read as %d, %v; want the most one holds", n, err)
	}
	bad := procfs.Group{Dir: "/bad", V2: true}
	_, _, err = bad.CPUTime(root)
	_, _, heldErr = bad.Held(root)
	if err == nil || heldErr == nil {
		t.Errorf("counts that do not read answered %v and %v, want errors", err, heldErr)
	}
}

// THE LEAST LIMIT NAMES THE GROUP THAT SETS IT, whose use is what counts
// against it; a group with none says nothing, and one unreadable limit is an
// error, never a looser one.
func TestTheLeastLimitNamesTheGroupThatSetsIt(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"proc/self/cgroup":          "0::/a/b\n",
		"proc/self/mountinfo":       "30 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
		"sys/fs/cgroup/a/b/pids":    "90\n",
		"sys/fs/cgroup/a/pids":      "40\n",
		"sys/fs/cgroup/unrelated":   "1\n",
		"sys/fs/cgroup/a/b/unusual": "x\n",
	}
	limit := func(file string) (procfs.Group, int, bool, error) {
		root := tree(files)
		return procfs.Least(root, procfs.Memory, func(g procfs.Group) (int, bool, error) {
			text, there, err := procfs.Read(root, g.File(file, file))
			if err != nil || !there {
				return 0, false, err
			}
			n, err := strconv.Atoi(text)
			return n, err == nil, err
		})
	}
	if by, n, found, err := limit("pids"); err != nil || !found || n != 40 || by.Dir != "/sys/fs/cgroup/a" {
		t.Errorf("the least of 90 and 40 read as %d by %q (%t), %v; want 40 by /sys/fs/cgroup/a", n, by.Dir, found, err)
	}
	if _, n, found, err := limit("absent"); err != nil || found {
		t.Errorf("a limit no group sets read as %d (%t), %v", n, found, err)
	}
	if _, _, found, err := limit("unusual"); err == nil || found {
		t.Errorf("a limit that does not read answered %t, %v; want its error", found, err)
	}
}

// WHAT THE KERNEL NEVER WRITES IS AN ERROR NAMING ITS FILE, and a file that
// cannot be read is one naming it too, where one that is not there says nothing.
func TestAnUnreadableFileIsNamed(t *testing.T) {
	t.Parallel()
	if _, err := procfs.Mounts(tree(map[string]string{"proc/self/mountinfo": "30 23 0:26 /\n"})); err == nil ||
		!strings.Contains(err.Error(), "/proc/self/mountinfo") {
		t.Errorf("half a mount read with %v", err)
	}
	if _, err := procfs.Groups(tree(map[string]string{"proc/self/cgroup": "nonsense\n"}), procfs.CPU); err == nil ||
		!strings.Contains(err.Error(), "/proc/self/cgroup") {
		t.Errorf("a line that names no group read with %v", err)
	}
	if _, there, err := procfs.Read(tree(nil), "/sys/fs/cgroup/cpu.max"); there || err != nil {
		t.Errorf("a file that is not there read as %t, %v", there, err)
	}
	_, _, err := procfs.Read(fstest.MapFS{"sys/fs/cgroup": &fstest.MapFile{Mode: fs.ModeDir}}, "/sys/fs/cgroup")
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "/sys/fs/cgroup") {
		t.Errorf("a file that cannot be read answered %v, want an error naming it", err)
	}
}

// A PATH IS UNDER A POINT BY WHOLE NAMES: /srv/database is not under /srv/data.
func TestAPathIsUnderAPointByWholeNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dir, point, rel string
		under           bool
	}{
		{"/srv/data/x", "/srv/data", "/x", true}, {"/srv/data", "/srv/data/", "/", true},
		{"/srv/database", "/srv/data", "", false}, {"/srv", "/", "/srv", true}, {"/", "/srv", "", false},
	} {
		if rel, under := procfs.Under(tc.dir, tc.point); rel != tc.rel || under != tc.under {
			t.Errorf("%s under %s = %q, %t; want %q, %t", tc.dir, tc.point, rel, under, tc.rel, tc.under)
		}
	}
}
