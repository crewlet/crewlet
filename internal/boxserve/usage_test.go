package boxserve_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
)

// cgroupDir stands in for a box's /sys/fs/cgroup.
type cgroupDir string

func (d cgroupDir) write(t *testing.T, name, value string) {
	t.Helper()
	path := filepath.Join(string(d), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// cgroupLayout is one hierarchy's files as a test writes them, and the most
// memory the test's samples read as: the working set where the layout keeps
// memory.stat, the whole usage where it does not.
type cgroupLayout struct {
	memory     func(d cgroupDir, t *testing.T, inUse, inactive int64)
	cpu        func(d cgroupDir, t *testing.T, usec int64)
	wantMemory int64
}

var cgroupLayouts = map[string]cgroupLayout{
	"kernel cgroup v2": {
		wantMemory: 300 * mib,
		memory: func(d cgroupDir, t *testing.T, inUse, inactive int64) {
			d.write(t, "memory.current", strconv.FormatInt(inUse, 10))
			d.write(t, "memory.stat", "anon 1\nactive_file 2\ninactive_file "+strconv.FormatInt(inactive, 10))
			// The peak counts the page cache, so it is never the reading.
			d.write(t, "memory.peak", strconv.FormatInt(inUse+900*mib, 10))
		},
		cpu: func(d cgroupDir, t *testing.T, usec int64) {
			d.write(t, "cpu.stat", "usage_usec "+strconv.FormatInt(usec, 10)+"\nuser_usec 1\nsystem_usec 1")
		},
	},
	"kernel cgroup v1": {
		wantMemory: 300 * mib,
		memory: func(d cgroupDir, t *testing.T, inUse, inactive int64) {
			d.write(t, "memory/memory.usage_in_bytes", strconv.FormatInt(inUse, 10))
			d.write(t, "memory/memory.stat", "inactive_file 7\ntotal_inactive_file "+strconv.FormatInt(inactive, 10))
			d.write(t, "memory/memory.max_usage_in_bytes", strconv.FormatInt(inUse+900*mib, 10))
		},
		cpu: func(d cgroupDir, t *testing.T, usec int64) {
			d.write(t, "cpuacct/cpuacct.usage", strconv.FormatInt(usec*1000, 10))
		},
	},
	// gVisor's default cgroup v1 keeps no memory.stat, so its page cache and
	// tmpfs count as use.
	"gVisor cgroup v1": {
		wantMemory: 900 * mib,
		memory: func(d cgroupDir, t *testing.T, inUse, _ int64) {
			d.write(t, "memory/memory.usage_in_bytes", strconv.FormatInt(inUse, 10))
		},
		cpu: func(d cgroupDir, t *testing.T, usec int64) {
			d.write(t, "cpuacct/cpuacct.usage", strconv.FormatInt(usec*1000, 10))
		},
	},
}

const mib = 1 << 20

// THE HELPER REPORTS WHAT ITS CGROUP SAYS THE BOX USED, in cgroup v2's files
// or v1's: the highest working set it sampled (memory in use less the
// inactive page cache) where the cgroup keeps memory.stat, the highest whole
// usage where it does not (gVisor), never a peak that counts the cache, and
// CPU as the highest average over each full window between samples. A file
// it cannot read or parse reports nothing.
//
// Mutation: read v2 alone, count the page cache where memory.stat says it,
// keep the latest sample rather than the highest, close a CPU window before
// its span, or average over the whole life, and this fails.
func TestTheHelperReportsWhatItsCgroupSaysTheBoxUsed(t *testing.T) {
	t.Parallel()
	for name, layout := range cgroupLayouts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := cgroupDir(t.TempDir())
			now := &clock{now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
			usage := boxserve.NewCgroupUsage(string(dir), now.Now)
			if got := usage.Usage(); got != nil {
				t.Fatalf("Usage with no accounting files = %+v, want none", got)
			}

			layout.memory(dir, t, 500*mib, 200*mib)
			layout.cpu(dir, t, 0)
			usage.Sample()
			now.Add(30 * time.Second)
			layout.memory(dir, t, 900*mib, 700*mib)
			layout.cpu(dir, t, 15_000_000)
			usage.Sample()
			if got := usage.Usage(); got == nil || got.CPUPeakMillicores != 0 || got.MemoryPeakBytes != layout.wantMemory {
				t.Fatalf("Usage half a window in = %+v, want %d MiB and no CPU yet", got, layout.wantMemory/mib)
			}
			now.Add(30 * time.Second)
			layout.cpu(dir, t, 45_000_000)
			usage.Sample()
			now.Add(time.Minute)
			layout.cpu(dir, t, 51_000_000)
			layout.memory(dir, t, 100*mib, 0)
			usage.Sample()
			got := usage.Usage()
			if got == nil || got.CPUPeakMillicores != 750 || got.MemoryPeakBytes != layout.wantMemory {
				t.Fatalf("Usage after two windows = %+v, want 750 millicores, the busier window, and %d MiB", got,
					layout.wantMemory/mib)
			}
		})
	}

	// No memory.stat: memory in use is all there is to read.
	bare := cgroupDir(t.TempDir())
	bare.write(t, "memory.current", strconv.Itoa(400*mib))
	if got := boxserve.NewCgroupUsage(string(bare), nil).Usage(); got == nil || got.MemoryPeakBytes != 400*mib {
		t.Errorf("Usage without memory.stat = %+v, want memory.current", got)
	}

	garbled := cgroupDir(t.TempDir())
	garbled.write(t, "memory.peak", strconv.Itoa(300*mib))
	garbled.write(t, "memory.current", "-5")
	garbled.write(t, "cpu.stat", "user_usec 10")
	garbled.write(t, "cpuacct/cpuacct.usage", "max")
	if got := boxserve.NewCgroupUsage(string(garbled), nil).Usage(); got != nil {
		t.Errorf("Usage of files that hold no reading = %+v, want none", got)
	}
}

// THE HELPER ANSWERS ITS BOX WITH WHAT IT USED, on the box's own route and
// behind the engine's token; a helper given no reader answers none.
//
// Mutation: answer the box's route without its usage, or with it where no
// reader was given, and this fails.
func TestTheHelpersBoxRouteCarriesWhatTheBoxUsed(t *testing.T) {
	t.Parallel()
	dir := cgroupDir(t.TempDir())
	dir.write(t, "memory.current", strconv.Itoa(512*mib))
	usage := boxserve.NewCgroupUsage(string(dir), nil)
	for name, c := range map[string]struct {
		opts boxserve.OneOptions
		want *boxproto.Usage
	}{
		"read":     {boxserve.OneOptions{Usage: usage.Usage}, &boxproto.Usage{MemoryPeakBytes: 512 * mib}},
		"not read": {boxserve.OneOptions{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newOneWith(t, c.opts)
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/boxes/box-0123456789ab", nil)
			req.Header.Set("Authorization", "Bearer the-token")
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var box boxproto.Box
			if err := json.NewDecoder(resp.Body).Decode(&box); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("GET box = %d, %v", resp.StatusCode, err)
			}
			if (box.Usage == nil) != (c.want == nil) || (c.want != nil && *box.Usage != *c.want) {
				t.Errorf("the box's usage = %+v, want %+v", box.Usage, c.want)
			}
		})
	}
}
