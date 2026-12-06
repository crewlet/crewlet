package boxserve

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
)

// CgroupRoot is where a box pod's container sees its cgroup accounting,
// under the cgroup namespace its runtime gives it: v2's files at the root, or
// v1's controllers in directories under it (gVisor's default).
const CgroupRoot = "/sys/fs/cgroup"

// cgroupFileBytes bounds one read of an accounting file: memory.stat, the
// longest, is a few dozen short lines.
const cgroupFileBytes = 16 << 10

// CgroupUsage is what a box has used, read from its cgroup accounting under
// one root (ADR-0194): the highest working set sampled (memory in use less
// the inactive page cache, as the kubelet counts it, or the whole usage where
// the cgroup keeps no memory.stat) and the highest CPU rate over each
// [boxproto.UsageCPUWindow] between samples. It reads cgroup v2's files where
// they are and v1's otherwise. A file it cannot read or parse is a value it
// does not report, never an error.
type CgroupUsage struct {
	root string
	now  func() time.Time

	mu      sync.Mutex
	memory  int64
	cpuPeak int64
	// window is where the CPU window under way began; zero before a sample.
	window cpuSample
}

type cpuSample struct {
	at   time.Time
	usec int64
}

// NewCgroupUsage reads the accounting under root; now is the samples' clock,
// nil for time.Now.
func NewCgroupUsage(root string, now func() time.Time) *CgroupUsage {
	if now == nil {
		now = time.Now
	}
	return &CgroupUsage{root: root, now: now}
}

// Sample reads the accounting once: the working set toward the highest seen,
// and the CPU time used, closing the CPU window once it has run its span.
func (u *CgroupUsage) Sample() {
	working, memOK := u.workingSet()
	usec, cpuOK := u.cpuUsec()
	at := u.now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if memOK {
		u.memory = max(u.memory, working)
	}
	switch {
	case !cpuOK:
	case u.window.at.IsZero() || usec < u.window.usec:
		u.window = cpuSample{at: at, usec: usec}
	case at.Sub(u.window.at) >= boxproto.UsageCPUWindow:
		span := at.Sub(u.window.at).Microseconds()
		// Rounded up, so a window the box ran in at all reads above zero.
		rate := ((usec-u.window.usec)*1000 + span - 1) / span
		u.cpuPeak = max(u.cpuPeak, rate)
		u.window = cpuSample{at: at, usec: usec}
	}
}

// Usage is what the box has used so far, sampled once more; nil where
// nothing could be read. memory.peak is not read: it counts the page cache.
func (u *CgroupUsage) Usage() *boxproto.Usage {
	u.Sample()
	u.mu.Lock()
	defer u.mu.Unlock()
	out := boxproto.Usage{MemoryPeakBytes: u.memory, CPUPeakMillicores: u.cpuPeak}
	if out == (boxproto.Usage{}) {
		return nil
	}
	return &out
}

// workingSet is the memory the box holds less its inactive page cache, which
// the kernel reclaims before it ends anything: v2's memory.current and
// inactive_file, else v1's memory.usage_in_bytes and total_inactive_file. A
// cgroup with no memory.stat (gVisor's) reads as its whole usage.
func (u *CgroupUsage) workingSet() (int64, bool) {
	inUse, ok := u.read("memory.current")
	stat, inactiveKey := "memory.stat", "inactive_file"
	if !ok {
		inUse, ok = u.read("memory/memory.usage_in_bytes")
		stat, inactiveKey = "memory/memory.stat", "total_inactive_file"
	}
	if !ok {
		return 0, false
	}
	if inactive, found := u.stat(stat, inactiveKey); found {
		inUse = max(0, inUse-inactive)
	}
	return inUse, true
}

// cpuUsec is the CPU time the box has used, in microseconds: v2's cpu.stat
// usage_usec, else v1's cpuacct.usage, in nanoseconds.
func (u *CgroupUsage) cpuUsec() (int64, bool) {
	if usec, ok := u.stat("cpu.stat", "usage_usec"); ok {
		return usec, true
	}
	nsec, ok := u.read("cpuacct/cpuacct.usage")
	return nsec / 1000, ok
}

// read is the one non-negative integer an accounting file holds.
func (u *CgroupUsage) read(name string) (int64, bool) {
	raw, ok := u.file(name)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	return n, err == nil && n >= 0
}

// stat is the non-negative value of key in a flat-keyed file such as
// memory.stat or cpu.stat.
func (u *CgroupUsage) stat(name, key string) (int64, bool) {
	raw, ok := u.file(name)
	if !ok {
		return 0, false
	}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	for lines.Scan() {
		if value, found := strings.CutPrefix(lines.Text(), key+" "); found {
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			return n, err == nil && n >= 0
		}
	}
	return 0, false
}

func (u *CgroupUsage) file(name string) ([]byte, bool) {
	f, err := os.Open(filepath.Join(u.root, name))
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, cgroupFileBytes))
	return raw, err == nil
}
