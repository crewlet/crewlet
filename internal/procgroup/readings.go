//go:build linux || darwin

package procgroup

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"
)

// What macOS's readings of its processes are decided by, kept apart from the
// sysctls that make them so that what a torn or short reading decides is
// tested on Linux too (tree_darwin.go reads them).

// settle reads the table again until a reading names no pid an earlier one did
// not, [scanTries] readings at most, and answers every pid any reading named,
// each by its latest record. A process born behind one reading is in the next,
// and one a reading misses while it replaces its program is kept from the one
// before (#2800); one that ended meanwhile is checked by whoever reads it
// ([Running.Signal], [readEnvironment]), as /proc's scan keeps what it read. A
// parent reaped before its record was filled is in none, so its child is tied
// by its group or by who is responsible for it ([Under]), never by its parent.
func settle(read func() (scanned, error)) (scanned, error) {
	procs := scanned{}
	for range scanTries {
		reading, err := read()
		if err != nil {
			return nil, err
		}
		fresh := false
		for pid, p := range reading {
			if _, seen := procs[pid]; !seen {
				fresh = true
			}
			procs[pid] = p
		}
		if !fresh {
			break
		}
	}
	return procs, nil
}

// readEnvironment is the environment a process was started with: read, its
// kern.procargs2, again until a reading is whole ([startedWith]), it has ended,
// or until. A torn reading is never the answer that it is not the caller's:
// the kernel answered it, so the process was there, whatever its record read
// beside it says, as a lookup made while it replaces its program misses it
// (#2800). A reading that fails is one that ended or forbids reading it,
// unless inspect, its record, says it lives.
func readEnvironment(read func() ([]byte, error), inspect func() (Process, bool, error), until time.Time) []string {
	for {
		raw, err := read()
		if err == nil {
			if env, whole := startedWith(raw); whole {
				return env
			}
		} else if p, found, err := inspect(); err != nil || !found || p.Zombie {
			return nil
		}
		if time.Now().After(until) {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

// startedWith is the environment in a kern.procargs2 reading: the count of
// arguments, the executable's path, padding, then each argument and each
// variable, all NUL-terminated. The arguments are skipped by the count, so one
// spelled NAME=value is no variable. A reading is whole where it names the
// executable and holds every argument with its terminator, as a living
// program's always does: one cut after the path holds none, though splitting
// its nothing gives one empty word, enough for a program run with one (#2800).
func startedWith(raw []byte) ([]string, bool) {
	if len(raw) < 4 {
		return nil, false
	}
	argc := int(binary.NativeEndian.Uint32(raw))
	path, rest, _ := bytes.Cut(raw[4:], []byte{0})
	if len(path) == 0 || argc < 0 {
		return nil, false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for range argc {
		_, after, terminated := bytes.Cut(rest, []byte{0})
		if !terminated {
			return nil, false
		}
		rest = after
	}
	return strings.Split(string(rest), "\x00"), true
}
