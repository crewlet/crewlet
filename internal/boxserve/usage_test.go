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
	if err := os.WriteFile(filepath.Join(string(d), name), []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (d cgroupDir) cpu(t *testing.T, usec int64) {
	t.Helper()
	d.write(t, "cpu.stat", "usage_usec "+strconv.FormatInt(usec, 10)+"\nuser_usec 1\nsystem_usec 1")
}

const mib = 1 << 20

// THE HELPER REPORTS WHAT ITS CGROUP SAYS THE BOX USED: memory.peak where the
// kernel keeps it, else the highest memory.current it sampled, and CPU as the
// highest average over each full window between samples, never a window cut
// short. A file it cannot read or parse reports nothing.
//
// Mutation: drop memory.peak, keep the latest memory.current rather than the
// highest, close a CPU window before its span, or average over the whole life,
// and this fails.
func TestTheHelperReportsWhatItsCgroupSaysTheBoxUsed(t *testing.T) {
	t.Parallel()
	dir := cgroupDir(t.TempDir())
	now := &clock{now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
	usage := boxserve.NewCgroupUsage(string(dir), now.Now)
	if got := usage.Usage(); got != nil {
		t.Fatalf("Usage with no accounting files = %+v, want none", got)
	}

	dir.write(t, "memory.current", strconv.Itoa(200*mib))
	dir.write(t, "memory.peak", strconv.Itoa(300*mib))
	dir.cpu(t, 0)
	usage.Sample()
	now.Add(30 * time.Second)
	dir.cpu(t, 15_000_000)
	usage.Sample()
	if got := usage.Usage(); got == nil || got.CPUPeakMillicores != 0 || got.MemoryPeakBytes != 300*mib {
		t.Fatalf("Usage half a window in = %+v, want memory.peak and no CPU yet", got)
	}
	now.Add(30 * time.Second)
	dir.cpu(t, 45_000_000)
	usage.Sample()
	now.Add(time.Minute)
	dir.cpu(t, 51_000_000)
	usage.Sample()
	got := usage.Usage()
	if got == nil || got.CPUPeakMillicores != 750 || got.MemoryPeakBytes != 300*mib {
		t.Fatalf("Usage after two windows = %+v, want 750 millicores, the busier window, and 300 MiB", got)
	}

	// A kernel that keeps no memory.peak: the highest memory.current sampled.
	if err := os.Remove(filepath.Join(string(dir), "memory.peak")); err != nil {
		t.Fatal(err)
	}
	dir.write(t, "memory.current", strconv.Itoa(400*mib))
	usage.Sample()
	dir.write(t, "memory.current", strconv.Itoa(100*mib))
	if got := usage.Usage(); got == nil || got.MemoryPeakBytes != 400*mib {
		t.Errorf("Usage without memory.peak = %+v, want the highest memory.current sampled", got)
	}

	garbled := cgroupDir(t.TempDir())
	garbled.write(t, "memory.peak", "max")
	garbled.write(t, "memory.current", "-5")
	garbled.write(t, "cpu.stat", "user_usec 10")
	if got := boxserve.NewCgroupUsage(string(garbled), now.Now).Usage(); got != nil {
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
	dir.write(t, "memory.peak", strconv.Itoa(512*mib))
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
