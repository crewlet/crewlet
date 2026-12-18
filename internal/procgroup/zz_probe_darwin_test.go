package procgroup

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A throwaway probe (do not merge): what macOS's readings of a process that
// keeps replacing its program look like. It logs and never fails on counts.

func zzOldStartedWith(raw []byte) ([]string, bool) {
	if len(raw) < 4 {
		return nil, false
	}
	argc := int(binary.NativeEndian.Uint32(raw))
	path, rest, _ := bytes.Cut(raw[4:], []byte{0})
	words := strings.Split(string(bytes.TrimLeft(rest, "\x00")), "\x00")
	if len(path) == 0 || argc < 0 || argc > len(words) {
		return nil, false
	}
	return words[argc:], true
}

func zzTornKind(raw []byte) string {
	if len(raw) < 4 {
		return "short" + strconv.Itoa(len(raw))
	}
	path, _, found := bytes.Cut(raw[4:], []byte{0})
	switch {
	case !found:
		return "path-unterminated"
	case len(path) == 0:
		return "path-empty"
	}
	return "argc" + strconv.Itoa(int(binary.NativeEndian.Uint32(raw))) + "-args-cut"
}

func zzScript(t *testing.T, name string) (string, int) {
	script := filepath.Join(t.TempDir(), "again")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec \"$0\"\n"), 0o700); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	entry := "CREWLET_PROCGROUP_" + name + "=" + strconv.Itoa(os.Getpid())
	return entry, marked(t, entry, "/bin/sh", script)
}

func zzQuantiles(t *testing.T, what string, d []time.Duration) {
	if len(d) == 0 {
		t.Logf("PROBE %s n=0", what)
		return
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	t.Logf("PROBE %s n=%d p50=%v p99=%v max=%v", what, len(d), d[len(d)/2], d[len(d)*99/100], d[len(d)-1])
}

func TestZZProbeMacOSReadingsMidExec(t *testing.T) {
	entry, pid := zzScript(t, "PROBE")
	counts := map[string]int{}
	var gaps, tableGaps []time.Duration
	samples := 0
	for range 20000 {
		raw, err := unix.SysctlRaw("kern.procargs2", pid)
		switch {
		case err == nil:
			env, whole := startedWith(raw)
			oldEnv, oldWhole := zzOldStartedWith(raw)
			switch {
			case !whole:
				counts["procargs torn "+zzTornKind(raw)]++
				if oldWhole {
					counts["procargs torn, old parser whole, entry "+strconv.FormatBool(slices.Contains(oldEnv, entry))]++
				}
			case slices.Contains(env, entry):
				counts["procargs whole with the entry"]++
			default:
				counts["procargs whole WITHOUT the entry"]++
				if samples < 5 {
					samples++
					t.Logf("PROBE whole-without sample %d: %s", samples, hex.EncodeToString(raw[:min(len(raw), 160)]))
				}
			}
		default:
			p, found, ierr := inspect(pid)
			switch {
			case ierr != nil:
				counts["procargs failed ("+err.Error()+"), record error"]++
			case !found:
				counts["procargs failed ("+err.Error()+"), no record"]++
			case p.Zombie:
				counts["procargs failed ("+err.Error()+"), zombie"]++
			default:
				counts["procargs failed ("+err.Error()+"), record"]++
			}
		}
		if _, found, ierr := inspect(pid); ierr == nil && !found {
			start := time.Now()
			for {
				time.Sleep(100 * time.Microsecond)
				if _, back, _ := inspect(pid); back || time.Since(start) > time.Second {
					counts["record miss, back "+strconv.FormatBool(back)]++
					break
				}
			}
			gaps = append(gaps, time.Since(start))
		} else if ierr != nil {
			counts["record error "+ierr.Error()]++
		}
		if procs, err := readTable(); err == nil {
			if _, listed := procs[pid]; !listed {
				start := time.Now()
				for {
					time.Sleep(100 * time.Microsecond)
					procs, _ := readTable()
					if _, back := procs[pid]; back || time.Since(start) > time.Second {
						counts["table miss, back "+strconv.FormatBool(back)]++
						break
					}
				}
				tableGaps = append(tableGaps, time.Since(start))
			}
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("PROBE count %q = %d", k, counts[k])
	}
	zzQuantiles(t, "record-miss gap", gaps)
	zzQuantiles(t, "table-miss gap", tableGaps)
	t.Error("PROBE report: failed on purpose so its lines are printed, not a finding")
}

func zzOldWithEnv(entry string) []int {
	procs, err := zzOldSettle(readTable)
	if err != nil {
		return nil
	}
	var out []int
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if !p.Zombie && slices.Contains(zzOldEnvironment(pid, until), entry) {
			out = append(out, pid)
		}
	}
	return out
}

func zzOldSettle(read func() (scanned, error)) (scanned, error) {
	seen := map[int]bool{}
	var procs scanned
	for range scanTries {
		reading, err := read()
		if err != nil {
			return nil, err
		}
		fresh := false
		for pid := range reading {
			if !seen[pid] {
				seen[pid], fresh = true, true
			}
		}
		procs = reading
		if !fresh {
			break
		}
	}
	return procs, nil
}

func zzOldEnvironment(pid int, until time.Time) []string {
	for {
		raw, err := unix.SysctlRaw("kern.procargs2", pid)
		if err == nil {
			if env, whole := zzOldStartedWith(raw); whole {
				return env
			}
		}
		if p, found, err := Inspect(pid); err != nil || !found || p.Zombie || time.Now().After(until) {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

func TestZZProbeMacOSListingsMidExec(t *testing.T) {
	entry, pid := zzScript(t, "LISTED")
	head, old := 0, 0
	var took []time.Duration
	for range 20000 {
		start := time.Now()
		procs, err := WithEnv(entry)
		took = append(took, time.Since(start))
		if err != nil || !slices.ContainsFunc(procs, func(r Running) bool { return r.PID == pid }) {
			head++
		}
		if !slices.Contains(zzOldWithEnv(entry), pid) {
			old++
		}
	}
	t.Logf("PROBE listings missed: this head %d of 20000, main's %d of 20000", head, old)
	zzQuantiles(t, "head listing", took)
	t.Error("PROBE report: failed on purpose so its lines are printed, not a finding")
}
