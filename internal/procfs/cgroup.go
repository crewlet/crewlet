package procfs

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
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
	v2, v1, err := own(root, controller)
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

// own is the group /proc/self/cgroup says this process is in on the v2
// hierarchy, and on the v1 one that carries controller, each "" for none.
func own(root fs.FS, controller string) (v2, v1 string, err error) {
	data, err := fs.ReadFile(root, "proc/self/cgroup")
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading /proc/self/cgroup: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			continue
		}
		id, rest, ok := strings.Cut(line, ":")
		controllers, group, ok2 := strings.Cut(rest, ":")
		if !ok || !ok2 || !strings.HasPrefix(group, "/") {
			return "", "", fmt.Errorf("/proc/self/cgroup's line %q is not hierarchy:controllers:path", line)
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
