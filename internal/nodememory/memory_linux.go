package nodememory

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/procfs"
)

// Read reads this node's memory from the running system's /proc and cgroup
// filesystems ([ReadUnder]).
func Read() (Memory, error) { return ReadUnder(os.DirFS("/")) }

// ReadUnder reads the memory a process under root may hold: the least of the
// machine's (/proc/meminfo's MemTotal) and every limit the process's control
// groups set, at its own group or any above it that the mount shows. root is
// "/" in production and a fixture tree in a test.
//
// From the files, not sysinfo(2), which knows nothing of a container's limit,
// the figure that decides whether a run is killed.
func ReadUnder(root fs.FS) (Memory, error) {
	physical, err := memTotal(root)
	if err != nil {
		return Memory{}, err
	}
	by, limit, found, err := procfs.Least(root, procfs.Memory,
		func(g procfs.Group) (int64, bool, error) { return LimitOf(root, g) })
	if err != nil {
		return Memory{}, err
	}
	if found && limit < physical {
		return Memory{Bytes: limit, From: limitFile(by), Group: by}, nil
	}
	return Memory{Bytes: physical, From: FromMemTotal}, nil
}

// limitFile is where g's memory limit is written.
func limitFile(g procfs.Group) string { return g.File("memory.max", "memory.limit_in_bytes") }

// LimitOf is the memory limit g sets, false where it sets none: no such file at
// a hierarchy's root, and v2's "max". v1's no limit is a count past any machine's
// memory, which taking the least leaves out by itself.
func LimitOf(root fs.FS, g procfs.Group) (int64, bool, error) {
	name := limitFile(g)
	value, there, err := procfs.Read(root, name)
	if err != nil || !there || value == "max" {
		return 0, false, err
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s holds %q, not a count of bytes", name, value)
	}
	return int64(min(n, math.MaxInt64)), true, nil
}

// memTotal is /proc/meminfo's MemTotal, in bytes.
func memTotal(root fs.FS) (int64, error) {
	data, err := fs.ReadFile(root, "proc/meminfo")
	if err != nil {
		return 0, fmt.Errorf("reading /proc/meminfo: %w", err)
	}
	scan := bufio.NewScanner(bytes.NewReader(data))
	for scan.Scan() {
		name, value, ok := strings.Cut(scan.Text(), ":")
		if !ok || name != "MemTotal" {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("/proc/meminfo's MemTotal %q is not a count of kB", strings.TrimSpace(value))
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || kb <= 0 || kb > math.MaxInt64>>10 {
			return 0, fmt.Errorf("/proc/meminfo's MemTotal %q is not a count of kB", strings.TrimSpace(value))
		}
		return kb << 10, nil
	}
	return 0, errors.New("/proc/meminfo has no MemTotal line")
}
