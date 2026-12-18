//go:build linux || darwin

package procgroup

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
)

// A PROCESS BORN BEHIND ONE READING OF THE TABLE IS IN THE NEXT: XNU fills each
// record after taking the pids, so one reading can miss a child forked while it
// ran. The table is read until a reading adds nobody, and never past the bound.
//
// Mutation: read once, and the child forked behind it is missed; read until
// nothing changes, unbounded, and a table that keeps growing never answers.
func TestAProcessBornBehindAMacOSReadingIsInTheNext(t *testing.T) {
	t.Parallel()
	readings := []scanned{
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}},
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "12", Parent: 10}},
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "12", Parent: 10}},
	}
	read := 0
	procs, err := settle(func() (scanned, error) {
		read++
		return readings[min(read, len(readings))-1], nil
	})
	if _, found := procs[12]; err != nil || !found || read != 3 {
		t.Fatalf("after %d readings the table is %v (%v); want 12, born behind the first, after 3", read, procs, err)
	}
	read = 0
	if _, err := settle(func() (scanned, error) {
		read++
		return scanned{read: {Start: StartTime(strconv.Itoa(read))}}, nil
	}); err != nil || read != scanTries {
		t.Fatalf("a table that keeps growing was read %d times (%v), want %d", read, err, scanTries)
	}
}

// A PROCESS ONE READING OF THE TABLE MISSES IS KEPT FROM THE READING BEFORE,
// each pid by its latest record: the reading that misses it adds nobody, so it
// settles the table, and answering it alone dropped what it missed.
//
// Mutation: answer the last reading, and 10 is gone; keep the first record of
// each pid, and 12's start is the stranger's before it.
func TestAProcessAMacOSReadingMissesIsKeptFromTheOneBefore(t *testing.T) {
	t.Parallel()
	readings := []scanned{
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "old", Parent: 1}},
		{1: {Start: "1"}, 12: {Start: "12", Parent: 1}},
	}
	read := 0
	procs, err := settle(func() (scanned, error) {
		read++
		return readings[min(read, len(readings))-1], nil
	})
	if err != nil || procs[10].Start != "10" || procs[12].Start != "12" || read != 2 {
		t.Fatalf("after %d readings the table is %v (%v); want 10 from the first and 12 by the last, after 2", read, procs, err)
	}
}

// procArgs2 is a kern.procargs2 reading of a process started as path with
// argv and env.
func procArgs2(path string, argv, env []string) []byte {
	raw := binary.NativeEndian.AppendUint32(nil, uint32(len(argv))) //nolint:gosec // a few
	raw = append(append(raw, path...), 0, 0, 0)
	for _, w := range slices.Concat(argv, env) {
		raw = append(append(raw, w...), 0)
	}
	return raw
}

// A TORN READING OF A PROCESS'S ENVIRONMENT IS READ AGAIN UNTIL ONE IS WHOLE,
// whatever its record, read beside it, says: the kernel answered the reading,
// so the process was there. A reading that fails is read again while the
// process's record says it lives, and ends at once on one that says it ended.
//
// Mutation: take a torn reading whose record is missing for an ended process,
// and the process is missed; end on any failed reading, and the living one is;
// read a failed one again whatever its record says, and an ended process is
// read past its one reading.
func TestATornMacOSReadingIsReadAgainUntilWhole(t *testing.T) {
	t.Parallel()
	entry := "CREWLET_PROCGROUP_TORN=1"
	whole := procArgs2("/bin/sh", []string{"/bin/sh", "again"}, []string{entry})
	failed := []byte("failed")
	gone := func() (Process, bool, error) { return Process{}, false, nil }
	living := func() (Process, bool, error) { return Process{Start: "1"}, true, nil }
	zombie := func() (Process, bool, error) { return Process{Start: "1", Zombie: true}, true, nil }
	cases := []struct {
		name     string
		readings [][]byte
		record   func() (Process, bool, error)
		found    bool
	}{
		{"torn twice, then whole", [][]byte{nil, {2, 0, 0, 0, 0}, whole}, gone, true},
		{"cut inside the last argument", [][]byte{whole[:len(whole)-len(entry)-3], whole}, gone, true},
		{"failed while it lives, then whole", [][]byte{failed, whole}, living, true},
		{"failed, its record gone", [][]byte{failed}, gone, false},
		{"failed, its record a zombie's", [][]byte{failed}, zombie, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func() ([]byte, error) {
				if reads++; reads > len(c.readings) {
					t.Fatalf("read %d times, want %d", reads, len(c.readings))
				}
				if raw := c.readings[reads-1]; !bytes.Equal(raw, failed) {
					return raw, nil
				}
				return nil, errors.New("sysctl: invalid argument")
			}
			// A bound an hour out: what ends each read is a reading.
			got := readEnvironment(read, c.record, time.Now().Add(time.Hour))
			if slices.Contains(got, entry) != c.found || reads != len(c.readings) {
				t.Fatalf("after %d readings the environment is %q, want %s in it %v after %d",
					reads, got, entry, c.found, len(c.readings))
			}
		})
	}
}

// A READING NAMES THE VARIABLES A PROCESS WAS STARTED WITH, not an argument
// spelled like one, and is whole only where it holds the executable's path and
// every argument, each with its terminator: an exec under way gives one that
// does not, whose process is read again.
//
// Mutation: search the whole reading, and the argument is taken for a variable;
// count a word cut short as an argument, and a torn reading is whole.
func TestAMacOSReadingNamesTheVariablesNotTheArguments(t *testing.T) {
	t.Parallel()
	raw := procArgs2("/bin/sleep", []string{"sleep", "A=argument"}, []string{"B=variable"})
	if got, whole := procargsEnvironment(raw); !whole || slices.Contains(got, "A=argument") ||
		!slices.Contains(got, "B=variable") {
		t.Fatalf("the environment reads %q (whole %v)", got, whole)
	}
	argc := func(n uint32, rest string) []byte { return append(binary.NativeEndian.AppendUint32(nil, n), rest...) }
	for _, torn := range [][]byte{nil, argc(2, ""), argc(2, "\x00\x00sleep\x00B=variable\x00"),
		argc(3, "/bin/sleep\x00\x00sleep\x00"), argc(1, "/bin/sleep\x00\x00\x00"), argc(2, "/bin/sleep\x00\x00sleep\x00A=arg"),
		argc(0, "/bin/sle")} {
		if got, whole := procargsEnvironment(torn); whole {
			t.Errorf("a reading %q of no program, or short of its arguments, is whole: %q", torn, got)
		}
	}
}

// A PROCESS WHOSE ENVIRONMENT NEVER READS WHOLE IS NOT WAITED ON PAST THE BOUND,
// nor one that fails to be read while its record says it lives.
//
// Mutation: drop the bound, and neither answers.
func TestAMacOSReadingThatNeverReadsWholeEndsAtTheBound(t *testing.T) {
	t.Parallel()
	living := func() (Process, bool, error) { return Process{Start: "1"}, true, nil }
	for _, fail := range []bool{false, true} {
		reads := 0
		got := readEnvironment(func() ([]byte, error) {
			if reads++; reads > 1 {
				t.Fatalf("failing %v: read %d times past the bound", fail, reads)
			}
			if fail {
				return nil, errors.New("sysctl: invalid argument")
			}
			return nil, nil
		}, living, time.Time{})
		if got != nil || reads != 1 {
			t.Fatalf("failing %v: after %d readings the environment is %q, want none after one, the bound passed", fail, reads, got)
		}
	}
}

// AN ENVIRONMENT BASH IS IMPORTING STILL NAMES THE VARIABLE: bash writes a NUL
// over each variable's '=' for a moment, so a reading holds its name and its
// value as two words in a row (#2800). Neither alone is the variable, nor the
// name before another value.
//
// Mutation: match whole words alone, and the split variable is missed; match
// the name alone, and another value is taken for it.
func TestAnEnvironmentBashIsImportingStillNamesTheVariable(t *testing.T) {
	t.Parallel()
	entry := "CREWLET_PROCGROUP_SPLIT=7046"
	cases := []struct {
		env  []string
		want bool
	}{
		{[]string{"PWD=/", entry, "SHLVL=0"}, true},
		{[]string{"PWD=/", "CREWLET_PROCGROUP_SPLIT", "7046", "SHLVL=0"}, true},
		{[]string{"PWD=/", "CREWLET_PROCGROUP_SPLIT"}, false},
		{[]string{"CREWLET_PROCGROUP_SPLIT", "7047"}, false},
		{[]string{"7046", "CREWLET_PROCGROUP_SPLIT"}, false},
		{[]string{"CREWLET_PROCGROUP_SPLIT=7047"}, false},
	}
	want, err := newEnvEntry(entry)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := want.in(c.env); got != c.want {
			t.Errorf("in(%q) = %v, want %v", c.env, got, c.want)
		}
	}
}

// AN ENTRY NO READING CAN TELL FROM TWO VARIABLES IS REFUSED: Z=A then B=C,
// read while bash imports Z, is A=B=C split at its '=', and Z=A last, split on
// NUL, ends in the "" an empty value would match, so either would be found
// where it is not. The zero entry, which every split's trailing "" would
// match, names nothing.
//
// Mutation: accept a value holding '=', an empty value or an entry with no
// name, or let the zero entry match.
func TestAnEntryWhoseValueHoldsAnEqualsSignIsRefused(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"A=B=C", "A=", "A", "=b", ""} {
		if _, err := newEnvEntry(entry); !errors.Is(err, ErrAmbiguousEntry) {
			t.Errorf("newEnvEntry(%q) = %v, want ErrAmbiguousEntry", entry, err)
		}
	}
	for _, entry := range []string{"A=b", "CREWLET_BOX=1f0e"} {
		if _, err := newEnvEntry(entry); err != nil {
			t.Errorf("newEnvEntry(%q) = %v, want it taken", entry, err)
		}
	}
	if (envEntry{}).in([]string{"Z", "A", ""}) {
		t.Error("the zero entry matched an environment")
	}
}
