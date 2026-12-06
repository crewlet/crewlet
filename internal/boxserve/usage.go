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

// CgroupRoot is where a box pod's container sees its own cgroup v2
// accounting, under the cgroup namespace its runtime gives it.
const CgroupRoot = "/sys/fs/cgroup"

// cgroupFileBytes bounds one read of an accounting file: cpu.stat, the
// longest, is a handful of short lines.
const cgroupFileBytes = 4 << 10

// CgroupUsage is what a box has used, read from its cgroup v2 accounting
// under one root (ADR-0194): the most memory it held (memory.peak, else the
// highest memory.current sampled) and the highest CPU rate over each
// [boxproto.UsageCPUWindow] between samples (cpu.stat's usage_usec). A file
// it cannot read or parse is a value it does not report, never an error.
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

// Sample reads the accounting once: memory.current toward the highest seen,
// and usage_usec, closing the CPU window once it has run its span.
func (u *CgroupUsage) Sample() {
	current, memOK := u.read("memory.current")
	usec, cpuOK := u.cpuUsec()
	at := u.now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if memOK {
		u.memory = max(u.memory, current)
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
// nothing could be read.
func (u *CgroupUsage) Usage() *boxproto.Usage {
	u.Sample()
	peak, peakOK := u.read("memory.peak")
	u.mu.Lock()
	defer u.mu.Unlock()
	out := boxproto.Usage{MemoryPeakBytes: u.memory, CPUPeakMillicores: u.cpuPeak}
	if peakOK {
		out.MemoryPeakBytes = max(out.MemoryPeakBytes, peak)
	}
	if out == (boxproto.Usage{}) {
		return nil
	}
	return &out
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

// cpuUsec is cpu.stat's usage_usec.
func (u *CgroupUsage) cpuUsec() (int64, bool) {
	raw, ok := u.file("cpu.stat")
	if !ok {
		return 0, false
	}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	for lines.Scan() {
		if value, found := strings.CutPrefix(lines.Text(), "usage_usec "); found {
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
