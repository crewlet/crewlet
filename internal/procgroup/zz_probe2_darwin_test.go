package procgroup

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
)

// A throwaway probe (do not merge): the whole layout of macOS's kern.procargs2
// readings of a process that keeps replacing its program, and of the readings
// that hold its path and arguments but not its entry. It logs and never fails
// on counts but once at its end, so that CI prints its lines.

var zzSysctl func(mib *int32, n uint32, old *byte, oldlen *uintptr, new *byte, newlen uintptr) int32
var zzErrno func() *int32

func zzLoad(t *testing.T) {
	at, err := purego.Dlsym(purego.RTLD_DEFAULT, "sysctl")
	if err != nil {
		t.Fatal(err)
	}
	purego.RegisterFunc(&zzSysctl, at)
	at, err = purego.Dlsym(purego.RTLD_DEFAULT, "__error")
	if err != nil {
		t.Fatal(err)
	}
	purego.RegisterFunc(&zzErrno, at)
}

// zzRead asks the size kern.procargs2 reports for pid, then reads it into a
// buffer of that size, as SysctlRaw does.
func zzRead(pid int) (size int, raw []byte, errno int32) {
	mib := [3]int32{1, 49, int32(pid)} // CTL_KERN, KERN_PROCARGS2
	var n uintptr
	if zzSysctl(&mib[0], 3, nil, &n, nil, 0) != 0 {
		return -1, nil, *zzErrno()
	}
	size = int(n)
	buf := make([]byte, n+1)
	got := n
	if zzSysctl(&mib[0], 3, &buf[0], &got, nil, 0) != 0 {
		return size, nil, *zzErrno()
	}
	return size, buf[:got], 0
}

// zzLayout is a reading's every section: argc, then each NUL-terminated word
// at its offset, a run of NULs as one item, and the last NUL's offset.
func zzLayout(size int, raw []byte) string {
	var b strings.Builder
	fmt.Fprintf(&b, "size=%d len=%d", size, len(raw))
	if len(raw) < 4 {
		return b.String() + " short"
	}
	fmt.Fprintf(&b, " argc=%d endsNUL=%v lastNUL=%d |", binary.NativeEndian.Uint32(raw), raw[len(raw)-1] == 0,
		strings.LastIndexByte(string(raw), 0))
	for i := 4; i < len(raw); {
		if raw[i] == 0 {
			j := i
			for j < len(raw) && raw[j] == 0 {
				j++
			}
			fmt.Fprintf(&b, " %d:<%d NUL>", i, j-i)
			i = j
			continue
		}
		j := i
		for j < len(raw) && raw[j] != 0 {
			j++
		}
		fmt.Fprintf(&b, " %d:%q", i, raw[i:j])
		if j == len(raw) {
			b.WriteString("<unterminated>")
		}
		i = j
		if i < len(raw) {
			i++ // the word's terminator
		}
	}
	return b.String()
}

func TestZZProbeMacOSReadingLayout(t *testing.T) {
	zzLoad(t)
	script := filepath.Join(t.TempDir(), "again")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec \"$0\"\n"), 0o700); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	entry := "CREWLET_PROCGROUP_LAYOUT=" + strconv.Itoa(os.Getpid())
	pid := marked(t, entry, "/bin/sh", script)
	size, raw, errno := zzRead(pid)
	t.Logf("PROBE first reading errno=%d %s", errno, zzLayout(size, raw))
	counts := map[string]int{}
	lengths := map[string]map[int]int{"with": {}, "without": {}}
	sizeIsLen, sizeNotLen := 0, 0
	var prevSize int
	var prevRaw []byte
	logged, sampled := 0, 0
	for i := range 100000 {
		size, raw, errno := zzRead(pid)
		if errno != 0 {
			counts["failed errno "+strconv.Itoa(int(errno))]++
			prevSize, prevRaw = size, nil
			continue
		}
		if size == len(raw) {
			sizeIsLen++
		} else {
			sizeNotLen++
		}
		env, whole := procargsEnvironment(raw)
		switch {
		case !whole:
			counts["torn"]++
		case slices.Contains(env, entry):
			counts["whole with the entry"]++
			lengths["with"][len(raw)]++
			if sampled < 3 || i%25000 == 0 {
				sampled++
				t.Logf("PROBE whole sample round %d: %s", i, zzLayout(size, raw))
			}
		default:
			counts["whole WITHOUT the entry"]++
			lengths["without"][len(raw)]++
			if logged < 12 {
				logged++
				nsize, nraw, nerrno := zzRead(pid)
				t.Logf("PROBE without #%d round %d BEFORE: %s", logged, i, zzLayout(prevSize, prevRaw))
				t.Logf("PROBE without #%d round %d THIS:   %s", logged, i, zzLayout(size, raw))
				t.Logf("PROBE without #%d round %d AFTER (errno %d): %s", logged, i, nerrno, zzLayout(nsize, nraw))
			}
		}
		prevSize, prevRaw = size, raw
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("PROBE count %q = %d", k, counts[k])
	}
	t.Logf("PROBE size equals length %d, differs %d", sizeIsLen, sizeNotLen)
	for _, kind := range []string{"with", "without"} {
		t.Logf("PROBE lengths %s the entry: %v", kind, lengths[kind])
	}
	_ = unsafe.Pointer(nil)
	t.Error("PROBE report: failed on purpose so its lines are printed, not a finding")
}
