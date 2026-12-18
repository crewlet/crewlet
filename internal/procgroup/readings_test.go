//go:build linux || darwin

package procgroup

import (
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
// however many readings after miss it, each pid by its latest record: a
// reading that adds nobody settles the table, so answering the last alone
// dropped a process whose program was being replaced as it was read (#2800).
//
// Mutation: answer the last reading, and 10 is gone; keep the first record of
// each pid, and 12's start is the stranger's before it.
func TestAProcessAMacOSReadingMissesIsKeptFromTheOneBefore(t *testing.T) {
	t.Parallel()
	readings := []scanned{
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "old", Parent: 1}},
		{1: {Start: "1"}, 12: {Start: "12", Parent: 1}},
		{1: {Start: "1"}, 12: {Start: "12", Parent: 1}},
	}
	read := 0
	procs, err := settle(func() (scanned, error) {
		read++
		return readings[min(read, len(readings))-1], nil
	})
	if err != nil || procs[10].Start != "10" || procs[12].Start != "12" {
		t.Fatalf("after %d readings the table is %v (%v); want 10 from the first and 12 by the last", read, procs, err)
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
// even where its record, read beside it, has no process: the kernel answered
// the reading, so the process was there, and a lookup made while it replaces
// its program misses it (#2800). A reading that fails, of a process with no
// record, is one that ended.
//
// Mutation: take a torn reading whose record is missing for an ended process,
// and the process is missed; read a failed one again, and an ended process is
// waited on until the bound.
func TestATornMacOSReadingIsReadAgainUntilWhole(t *testing.T) {
	t.Parallel()
	entry := "CREWLET_PROCGROUP_TORN=1"
	whole := procArgs2("/bin/sh", []string{"again"}, []string{entry})
	gone := func() (Process, bool, error) { return Process{}, false, nil }
	cases := []struct {
		name     string
		readings [][]byte
		fail     bool
		found    bool
		reads    int
	}{
		{"torn twice, then whole", [][]byte{nil, {1, 0, 0, 0, 0}, whole}, false, true, 3},
		{"cut after the path", [][]byte{procArgs2("/bin/sh", []string{"again"}, []string{entry})[:12], whole}, false, true, 2},
		{"ended", nil, true, false, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func() ([]byte, error) {
				reads++
				if c.fail {
					return nil, errors.New("sysctl: invalid argument")
				}
				return c.readings[min(reads, len(c.readings))-1], nil
			}
			// A bound an hour out: what ends each read is a reading.
			got := readEnvironment(read, gone, time.Now().Add(time.Hour))
			if slices.Contains(got, entry) != c.found || reads != c.reads {
				t.Fatalf("after %d readings the environment is %q, want %s in it %v after %d", reads, got, entry, c.found, c.reads)
			}
		})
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
			reads++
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
