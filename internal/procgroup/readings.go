//go:build linux || darwin

package procgroup

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// What the platforms' readings of their processes are decided by, kept apart
// from the sysctls and files that make them, so that what a torn or short macOS
// reading decides is tested on Linux too (tree_darwin.go reads them), and both
// match a variable alike ([envEntry]).

// settle reads the table again until a reading names no pid an earlier one did
// not, [scanTries] readings at most, and answers every pid any reading named,
// each by its latest record, as /proc's scan keeps what it read: a reading that
// lacks a pid says nothing of it, and one that ended meanwhile is told apart by
// whoever reads it ([Running.Signal], [readEnvironment]). A process born behind
// one reading is in the next. A parent reaped before its record was filled is
// in none, so its child is tied by its group or by who is responsible for it
// ([Under]), never by its parent.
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
// kern.procargs2, again until a reading is whole ([procargsEnvironment]), it
// has ended, or until. A torn reading is never the answer that it is not the
// caller's: the kernel answered it, so the process was there. A reading that
// fails is one that ended or forbids reading it, unless inspect, its record,
// says it lives: on macOS 26 about one reading in eighty of a process replacing
// its program fails while its record holds it, which never went missing in
// 20,000 lookups (#2800).
func readEnvironment(read func() ([]byte, error), inspect func() (Process, bool, error), until time.Time) []string {
	for {
		raw, err := read()
		if err == nil {
			if env, whole := procargsEnvironment(raw); whole {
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

// procargsEnvironment is the environment in a kern.procargs2 reading: the
// count of arguments, the executable's path, padding, then each argument and
// each variable, all NUL-terminated. The arguments are skipped by the count, so
// one spelled NAME=value is no variable. A reading is whole where it holds the
// path and every argument with its terminator, as a living program's always
// does: a word cut short has none, though splitting on NUL counts it.
// Two limits: an empty argument right after the padding is taken for padding,
// so the first variable is read as an argument, and a reading cut between two
// variables reads as whole without the rest.
func procargsEnvironment(raw []byte) ([]string, bool) {
	if len(raw) < 4 {
		return nil, false
	}
	argc := int(binary.NativeEndian.Uint32(raw))
	path, rest, terminated := bytes.Cut(raw[4:], []byte{0})
	if !terminated || len(path) == 0 || argc < 0 {
		return nil, false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for range argc {
		if _, rest, terminated = bytes.Cut(rest, []byte{0}); !terminated {
			return nil, false
		}
	}
	return strings.Split(string(rest), "\x00"), true
}

// ErrAmbiguousEntry is an entry [WithEnv] cannot find for certain: one that is
// not NAME=value with a name, or whose value is empty or holds '=' ([envEntry]).
var ErrAmbiguousEntry = errors.New("procgroup: WithEnv's entry must be NAME=value with a name and a non-empty value holding no '='")

// envEntry is a whole NAME=value as [WithEnv] finds it. bash writes a NUL over
// each variable's '=' while it imports it and then puts the '=' back
// (initialize_shell_variables), and the kernel reads that memory as it stands:
// one reading of a process starting bash in about 10,000 on macOS 26 and in
// 1,200 on Linux with bash 5.2 held NAME and value as two words (#2800), so
// those two in a row are the entry too. bash imports one variable at a time, so
// a non-empty value holding no '=' is never the next variable whole. One
// holding '=' is (Z=A then B=C, read while Z is imported, would be A=B=C), and
// an empty one is the "" that ends every environment split on NUL (Z=A last
// would be A=), so newEnvEntry refuses both. The zero envEntry names nothing.
type envEntry struct{ whole, name, value string }

// newEnvEntry is entry as an [envEntry], or [ErrAmbiguousEntry].
func newEnvEntry(entry string) (envEntry, error) {
	name, value, ok := strings.Cut(entry, "=")
	if !ok || name == "" || value == "" || strings.Contains(value, "=") {
		return envEntry{}, fmt.Errorf("%w: %q", ErrAmbiguousEntry, entry)
	}
	return envEntry{whole: entry, name: name, value: value}, nil
}

// in reports whether env, an environment as the process's memory holds it,
// names e, and false for the zero envEntry, whose "" every split holds.
func (e envEntry) in(env []string) bool {
	if e.name == "" {
		return false
	}
	for i, word := range env {
		if word == e.whole || word == e.name && i+1 < len(env) && env[i+1] == e.value {
			return true
		}
	}
	return false
}
