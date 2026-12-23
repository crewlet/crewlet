package procfs

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The controllers whose groups are asked for ([Groups]).
const (
	Memory  = "memory"
	CPU     = "cpu"
	CPUAcct = "cpuacct"
	CPUSet  = "cpuset"
)

// Group is one control group, where a mount shows it.
type Group struct {
	// Dir is the directory that shows it, an absolute path.
	Dir string
	// Name is the group's own path in its hierarchy, which on v1 is what ties
	// a group of one controller to the same group of another.
	Name string
	// V2 is whether its hierarchy is v2, which names its files otherwise.
	V2 bool
}

// File is the path of the group's file: v2 on the v2 hierarchy, v1 on a v1 one.
func (g Group) File(v2, v1 string) string {
	if g.V2 {
		return path.Join(g.Dir, v2)
	}
	return path.Join(g.Dir, v1)
}

// Groups is the groups of this process that a hierarchy carrying controller
// shows: on each such mount the process's own first, then each above it up to
// the mount's root. None on a kernel without control groups (no
// /proc/self/cgroup) or where no such hierarchy is mounted, since then nothing
// the process can see limits it.
func Groups(root fs.FS, controller string) ([]Group, error) {
	return groupsOf(root, "self", controller)
}

// GroupsOf is [Groups] for process pid, as the mounts of this one show them: none
// for a process there is none of.
func GroupsOf(root fs.FS, pid int, controller string) ([]Group, error) {
	return groupsOf(root, strconv.Itoa(pid), controller)
}

func groupsOf(root fs.FS, process, controller string) ([]Group, error) {
	v2, v1, err := own(root, process, controller)
	if err != nil || v2 == "" && v1 == "" {
		return nil, err
	}
	mounts, err := Mounts(root)
	if err != nil {
		return nil, err
	}
	var out []Group
	for _, m := range mounts {
		var name string
		isV2 := m.Type == "cgroup2"
		switch {
		case isV2:
			name = v2
		case m.Type == "cgroup" && slices.Contains(strings.Split(m.Super, ","), controller):
			name = v1
		}
		if name == "" {
			continue
		}
		// A group outside the mount's root is one this mount says nothing of.
		rel, shown := Under(name, m.Root)
		if !shown {
			continue
		}
		for dir := path.Join(m.Point, rel); ; dir, name = path.Dir(dir), path.Dir(name) {
			out = append(out, Group{Dir: dir, Name: name, V2: isV2})
			if dir == m.Point || dir == "/" {
				break
			}
		}
	}
	return out, nil
}

// own is the group /proc/<process>/cgroup says it is in on the v2 hierarchy, and
// on the v1 one that carries controller, each "" for none.
func own(root fs.FS, process, controller string) (v2, v1 string, err error) {
	name := path.Join("proc", process, "cgroup")
	data, err := fs.ReadFile(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading /%s: %w", name, err)
	}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			continue
		}
		id, rest, ok := strings.Cut(line, ":")
		controllers, group, ok2 := strings.Cut(rest, ":")
		if !ok || !ok2 || !strings.HasPrefix(group, "/") {
			return "", "", fmt.Errorf("/%s's line %q is not hierarchy:controllers:path", name, line)
		}
		switch {
		case id == "0" && controllers == "":
			v2 = group
		case slices.Contains(strings.Split(controllers, ","), controller):
			v1 = group
		}
	}
	return v2, v1, nil
}

// Least is the least limit read finds on this process's groups of controller
// ([Groups]) and the group that sets it, found false where none sets one. read
// answers false for a group with no limit of its own.
func Least[N cmp.Ordered](root fs.FS, controller string,
	read func(Group) (limit N, set bool, err error)) (by Group, least N, found bool, err error) {
	groups, err := Groups(root, controller)
	if err != nil {
		return Group{}, least, false, err
	}
	for _, g := range groups {
		limit, set, err := read(g)
		if err != nil {
			return Group{}, least, false, err
		}
		if set && (!found || limit < least) {
			by, least, found = g, limit, true
		}
	}
	return by, least, found, nil
}

// CPUTime is how long g's processes, and those of the groups below it, have had a
// processor, false where the group does not count it: on v1 [CPUAcct]'s alone do.
func (g Group) CPUTime(root fs.FS) (time.Duration, bool, error) {
	if g.V2 {
		usec, told, err := Sum(root, path.Join(g.Dir, "cpu.stat"), "usage_usec")
		return time.Duration(usec) * time.Microsecond, told, err
	}
	ns, told, err := Count(root, path.Join(g.Dir, "cpuacct.usage"))
	return time.Duration(ns), told, err
}

// Held is the bytes g's processes, and those of the groups below it, hold that
// cannot be had back without ending or swapping something: all that counts against
// its limit, less the files (and, where they are told, the slabs) the kernel drops
// before the limit ends anything. False where the group does not count it.
//
// BY THE MEASURE OF MemAvailable, so a container's figure means what a machine's
// does. A container runtime takes off only files read once (inactive_file), and
// says a container that keeps reading the same ones is full.
func (g Group) Held(root fs.FS) (int64, bool, error) {
	held, told, err := Count(root, g.File("memory.current", "memory.usage_in_bytes"))
	if err != nil || !told {
		return 0, false, err
	}
	gives := []string{"active_file", "inactive_file", "slab_reclaimable"}
	if !g.V2 {
		// The groups below it counted in, as its usage counts them.
		gives = []string{"total_active_file", "total_inactive_file"}
	}
	given, _, err := Sum(root, path.Join(g.Dir, "memory.stat"), gives...)
	if err != nil {
		return 0, false, err
	}
	return max(0, held-given), true, nil
}

// Read is the text of the file named by its absolute path, trimmed of the
// space around it, and false where there is none: a group without one of its
// hierarchy's files (its root holds no limit) says nothing by it.
func Read(root fs.FS, name string) (string, bool, error) {
	data, err := fs.ReadFile(root, strings.TrimPrefix(name, "/"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("reading %s: %w", name, err)
	}
	return strings.TrimSpace(string(data)), true, nil
}

// Lines hands each line of the file at name to read, which ends it with an
// error; none where there is no such file.
func Lines(root fs.FS, name string, read func(line string) error) error {
	text, there, err := Read(root, name)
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

// Sum adds up the counts the file at name gives keys, one `key count` a line, and
// whether it gives any.
func Sum(root fs.FS, name string, keys ...string) (int64, bool, error) {
	n, told := int64(0), false
	err := Lines(root, name, func(line string) error {
		key, value, _ := strings.Cut(line, " ")
		if !slices.Contains(keys, key) {
			return nil
		}
		v, err := Number(value)
		if err != nil {
			return fmt.Errorf("%s says %q, not a count", name, line)
		}
		n, told = n+v, true
		return nil
	})
	return n, told, err
}

// Count is the one number the file at name holds, false where there is none.
func Count(root fs.FS, name string) (int64, bool, error) {
	text, there, err := Read(root, name)
	if err != nil || !there {
		return 0, false, err
	}
	n, err := Number(text)
	if err != nil {
		return 0, false, fmt.Errorf("%s holds %q, not a count", name, text)
	}
	return n, true, nil
}

// Number is the count text is, one past what an int64 holds being the most it
// does: the kernel's own are 64 bits wide without a sign.
func Number(text string) (int64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return 0, err
	}
	if n > math.MaxInt64 {
		return math.MaxInt64, nil
	}
	return int64(n), nil
}
