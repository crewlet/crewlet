//go:build linux || darwin

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What [AllSpent] and [All] read of Linux's /proc, through the same [procTable] as the rest.

// allSpent is [AllSpent].
func (t procTable) allSpent(ctx context.Context) ([]Spent, error) {
	var out []Spent
	err := t.each(ctx, func(r reading) error {
		out = append(out, r.Spent)
		return nil
	})
	return out, err
}

// all is [All].
func (t procTable) all(ctx context.Context, mark string) ([]Seen, error) {
	up, err := t.up()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	booted, until := now.Add(-up), now.Add(execWait)
	var out []Seen
	err = t.each(ctx, func(r reading) (err error) {
		s := Seen{Spent: r.Spent, Program: r.process.Program, Exited: r.process.Zombie, Began: booted.Add(r.start),
			Kernel: r.flags&pfKthread != 0}
		status, err := t.file(r.PID, "status")
		if err != nil {
			return nil //nolint:nilerr // It ended meanwhile.
		}
		if err = s.holds(string(status)); err != nil {
			return fmt.Errorf("/proc/%d/status: %w", r.PID, err)
		}
		s.Stuck = new(0)
		if !s.Exited {
			*s.Stuck, s.Groups = t.stuck(r), t.groups(r.PID)
		}
		if !s.Exited && !s.Kernel {
			// Another user's environment is not told, and one read for no variable says nothing.
			if given, untold := t.startedWith(r.PID, until); untold == nil {
				s.Mark = valueIn(strings.Split(string(given), "\x00"), mark)
			}
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

// reading is one process as its stat record has it.
type reading struct {
	Spent
	process Process
	// start is when it began, since the machine did, and flags the kernel's word on what it is. state is its first
	// thread's, and threads how many it has.
	start   time.Duration
	flags   uint64
	state   string
	threads string
}

// each has tell every process that /proc lists, one that ended meanwhile and one that this process may not read left
// out.
func (t procTable) each(ctx context.Context, tell func(reading) error) error {
	names, err := t.list()
	if err != nil {
		return fmt.Errorf("listing /proc: %w", err)
	}
	for _, name := range names {
		pid, notOne := strconv.Atoi(name)
		if notOne != nil || pid <= 0 {
			continue
		}
		if err = ctx.Err(); err != nil {
			return fmt.Errorf("procgroup: reading the machine's processes: %w", err)
		}
		r, found, unread := t.reading(pid)
		if unread == nil && found {
			unread = tell(r)
		}
		if unread != nil {
			return unread
		}
	}
	return nil
}

// reading is pid's record, false where there is none to read.
func (t procTable) reading(pid int) (reading, bool, error) {
	const flagsField, utime, stime, cutime, cstime, threadsField, startField = 9, 14, 15, 16, 17, 20, 22
	raw, found, err := t.record(pid)
	if errors.Is(err, fs.ErrPermission) || err == nil && !found {
		return reading{}, false, nil
	}
	if err != nil {
		return reading{}, false, err
	}
	r := reading{Spent: Spent{At: time.Now(), Moved: t.moved(pid)}}
	hz, err := t.tickRate()
	if err != nil {
		return reading{}, false, err
	}
	boot, err := t.boot()
	if err != nil {
		return reading{}, false, err
	}
	if r.process, err = parseProcStat(string(raw), boot); err != nil {
		return reading{}, false, fmt.Errorf("/proc/%d/stat: %w", pid, err)
	}
	fields, err := statFields(string(raw), startField)
	if err != nil {
		return reading{}, false, fmt.Errorf("/proc/%d/stat: %w", pid, err)
	}
	r.Running, r.Parent = Running{PID: pid, Start: r.process.Start}, r.process.Parent
	r.state, r.threads = fields[0], fields[threadsField-stateField]
	var failed error
	count := func(first, last int) uint64 {
		n, err := addUp(fields, first, last)
		failed = errors.Join(failed, err)
		return n
	}
	took := func(first, last int) time.Duration { return counted(count(first, last), uint64(time.Second), hz) }
	r.CPU, r.Waited = took(utime, stime), took(cutime, cstime)
	r.start, r.flags = took(startField, startField), count(flagsField, flagsField)
	if failed != nil {
		return reading{}, false, fmt.Errorf("/proc/%d/stat: %w", pid, failed)
	}
	return r, true, nil
}

// moved is what pid has read and written on disks, nil where /proc doesn't tell this process.
func (t procTable) moved(pid int) *Moved {
	raw, err := t.file(pid, "io")
	if err != nil {
		return nil
	}
	var m Moved
	for name, to := range map[string]*uint64{"read_bytes": &m.Read, "write_bytes": &m.Written} {
		n, told := lineOf(string(raw), name)
		if *to, err = strconv.ParseUint(n, 10, 64); !told || err != nil {
			return nil
		}
	}
	return &m
}

// lineOf is what a file of a name and a value a line says of name, false where it doesn't.
func lineOf(file, name string) (string, bool) {
	for line := range strings.Lines(file) {
		if value, is := strings.CutPrefix(line, name+":"); is {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

// holds sets whose s is and what it holds, by its /proc/<pid>/status. One that has exited holds nothing, and neither
// does a thread of the kernel's: the file then has no such line.
func (s *Seen) holds(status string) error {
	uids, _ := lineOf(status, "Uid")
	ids := strings.Fields(uids)
	if len(ids) < 2 {
		return fmt.Errorf("its user is %q", uids)
	}
	s.User, s.Swapped = ids[1], new(int64) // What it runs as, where the first is who started it.
	for name, to := range map[string]*int64{"RssAnon": &s.Held, "RssShmem": &s.Shared, "VmSwap": s.Swapped} {
		value, told := lineOf(status, name)
		if !told {
			continue
		}
		number, unit, _ := strings.Cut(value, " ")
		kb, err := strconv.ParseInt(number, 10, 64)
		if err != nil || unit != "kB" || kb < 0 {
			return fmt.Errorf("its %s is %q", name, value)
		}
		*to = kb << 10
	}
	return nil
}

// stuck is how many of a process's threads wait for a disk, which the kernel calls D. The process's own record has the
// state of its first thread alone.
func (t procTable) stuck(r reading) int {
	const waits = "D"
	n := 0
	if r.threads == "1" {
		if r.state == waits {
			n++
		}
		return n
	}
	names, err := t.threadsOf(r.PID)
	if err != nil {
		return 0 // It ended meanwhile.
	}
	for _, name := range names {
		raw, err := t.file(r.PID, "task/"+name+"/stat")
		if err != nil {
			continue // As it did.
		}
		if fields, err := statFields(string(raw), stateField); err == nil && fields[0] == waits {
			n++
		}
	}
	return n
}

// groups are the names of the control groups that pid is in, but for the root's.
func (t procTable) groups(pid int) []string {
	raw, err := t.file(pid, "cgroup")
	if err != nil {
		return nil
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		// The hierarchy, its controllers and the group in it, whose name may hold a colon.
		if of := strings.SplitN(strings.TrimSpace(line), ":", 3); len(of) == 3 && of[2] != "/" && !slices.Contains(out, of[2]) {
			out = append(out, of[2])
		}
	}
	return out
}

// firstPIDSpace is the pid namespace that a machine starts with, by the number that every kernel gives it
// (PROC_PID_INIT_INO).
const firstPIDSpace = "pid:[4026531836]"

// unshown is [Hides]: every namespace has a process 1, so where that isn't there its /proc hides other users' (hidepid).
func (t procTable) unshown() (Unshown, error) {
	space, err := t.space()
	if err != nil {
		return Unshown{}, fmt.Errorf("procgroup: whether this process sees the whole machine's: %w", err)
	}
	_, found, err := t.record(1)
	hidden := errors.Is(err, fs.ErrPermission) || err == nil && !found
	if err != nil && !hidden {
		return Unshown{}, fmt.Errorf("procgroup: whether /proc shows other users' processes: %w", err)
	}
	return Unshown{OtherUsers: hidden, Outside: space != firstPIDSpace}, nil
}
