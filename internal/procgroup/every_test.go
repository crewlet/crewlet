//go:build linux || darwin

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// everyTable is a [procTable] of the files a case has under /proc, one refused where its text is "refused". It runs on
// a machine that has been up for an hour.
func everyTable(files map[string]string) procTable {
	read := func(name string) ([]byte, error) {
		text, there := files[name]
		switch {
		case !there:
			return nil, fs.ErrNotExist
		case text == "refused":
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return []byte(text), nil
	}
	under := func(dir string) []string {
		names := map[string]bool{}
		for name := range files {
			if rest, in := strings.CutPrefix(name, dir); in {
				first, _, _ := strings.Cut(rest, "/")
				names[first] = true
			}
		}
		return slices.Sorted(maps.Keys(names))
	}
	return procTable{
		list:      func() ([]string, error) { return append(under(""), "self", "meminfo"), nil },
		stat:      func(pid int) ([]byte, error) { return read(strconv.Itoa(pid) + "/stat") },
		environ:   func(pid int) ([]byte, error) { return read(strconv.Itoa(pid) + "/environ") },
		file:      func(pid int, name string) ([]byte, error) { return read(strconv.Itoa(pid) + "/" + name) },
		threadsOf: func(pid int) ([]string, error) { return under(strconv.Itoa(pid) + "/task/"), nil },
		boot:      func() (string, error) { return "boot", nil },
		hz:        func() (uint64, error) { return 100, nil },
		up:        func() (time.Duration, error) { return time.Hour, nil },
		space:     func() (string, error) { return firstPIDSpace, nil },
	}
}

// everyLine is a stat line of a process with its own flags, times, threads and start.
func everyLine(pid int, comm, state string, parent, flags, threads int, times [4]int, start int) string {
	return fmt.Sprintf("%d (%s) %s %d 1 1 0 -1 %d 0 0 0 0 %d %d %d %d 20 0 %d 0 %d 4096 1 1 1 1 1 0 0 0 0 0 0 0 0 17 "+
		"0 0 0 0 0 0 1 2 3 4 5 6 7 0\n", pid, comm, state, parent, flags, times[0], times[1], times[2], times[3], threads, start)
}

// EVERY PROCESS THAT /proc SHOWS IS READ, with what it has had apart from what its children had, whose it is, and what it
// holds. What it doesn't show of one is absent: another user's traffic and environment, and what a kernel's thread or one
// that has exited holds. One that is gone by its turn, or that is hidden, is no failure.
//
// Mutation: take the user that started a process for the one it runs as; or the state of its first thread for them all.
func TestEveryProcessIsReadWithWhatItHasHadAndHolds(t *testing.T) {
	t.Parallel()
	table := everyTable(map[string]string{
		"1/stat":   everyLine(1, "init", "S", 0, 0x100, 1, [4]int{100, 50, 3000, 1000}, 10),
		"1/status": "Name:\tinit\nUid:\t0\t0\t0\t0\nRssAnon:\t    2000 kB\nRssFile:\t    9000 kB\nRssShmem:\t       0 kB\nVmSwap:\t      10 kB\n",
		"1/io":     "refused", "1/environ": "refused", "1/cgroup": "0::/init.scope\n",

		"2/stat": everyLine(2, "kworker/0:1", "D", 0, pfKthread|0x40, 1, [4]int{0, 700, 0, 0}, 0),
		// Of a thread of the kernel's there is no line of memory.
		"2/status": "Name:\tkworker/0:1\nUid:\t0\t0\t0\t0\n", "2/cgroup": "0::/\n", "2/environ": "",

		"70/stat":   everyLine(70, "my prog) S 1", "S", 1, 0, 3, [4]int{200, 100, 40, 2}, 60_000),
		"70/status": "Name:\tmy prog) S 1\nUid:\t1000\t999\t999\t999\nRssAnon:\t     100 kB\nRssShmem:\t      30 kB\n",
		"70/io":     "rchar: 1\nwchar: 2\nsyscr: 3\nsyscw: 4\nread_bytes: 4096\nwrite_bytes: 8192\ncancelled_write_bytes: 5\n",
		"70/cgroup": "4:memory:/docker/abc\n2:cpu,cpuacct:/docker/abc\n1:name=systemd:/a:b\n0::/\n", "70/environ": "A=b\x00BOX=box-1\x00",
		"70/task/70/stat": everyLine(70, "x", "S", 1, 0, 3, [4]int{}, 1),
		"70/task/71/stat": everyLine(71, "x", "D", 1, 0, 3, [4]int{}, 1),
		"70/task/72/stat": everyLine(72, "x", "D", 1, 0, 3, [4]int{}, 1),

		"80/stat":   everyLine(80, "sh", "Z", 70, 0, 1, [4]int{5, 0, 0, 0}, 60_001),
		"80/status": "Name:\tsh\nUid:\t999\t999\t999\t999\n",

		"81/stat": "refused",
		"82/stat": everyLine(82, "gone", "S", 70, 0, 1, [4]int{}, 60_002), // Its other files are gone.
		"83/io":   "read_bytes: 1\nwrite_bytes: 1\n",                      // Its record is.
	})
	seen, err := table.all(t.Context(), "BOX")
	if err != nil {
		t.Fatal(err)
	}
	now, tick := time.Now(), 10*time.Millisecond
	running := func(pid, start int) Running { return Running{pid, StartTime("boot:" + strconv.Itoa(start))} }
	want := []Seen{
		{Spent: Spent{Running: running(1, 10), CPU: 150 * tick, Waited: 4000 * tick}, Program: "init", User: "0",
			Held: 2000 << 10, Swapped: new(int64(10 << 10)), Stuck: new(0), Groups: []string{"/init.scope"}},
		{Spent: Spent{Running: running(2, 0), CPU: 700 * tick}, Program: "kworker/0:1", User: "0", Kernel: true,
			Swapped: new(int64(0)), Stuck: new(1)},
		{Spent: Spent{Running: running(70, 60_000), Parent: 1, CPU: 300 * tick, Waited: 42 * tick, Moved: &Moved{4096, 8192}},
			Program: "my prog) S 1", User: "999", Held: 100 << 10, Shared: 30 << 10, Swapped: new(int64(0)), Stuck: new(2),
			Mark: "box-1", Groups: []string{"/docker/abc", "/a:b"}},
		{Spent: Spent{Running: running(80, 60_001), Parent: 70, CPU: 5 * tick}, Program: "sh", User: "999", Exited: true,
			Swapped: new(int64(0)), Stuck: new(0)},
	}
	starts := map[int]time.Duration{1: 10 * tick, 2: 0, 70: 60_000 * tick, 80: 60_001 * tick}
	for i, s := range seen {
		if up := s.Began.Add(time.Hour).Sub(now) - starts[s.PID]; up.Abs() > time.Minute { //fixedwait:stated the table's clock
			t.Errorf("process %d began at %v, %v after the machine did, want %v", s.PID, s.Began, up, starts[s.PID])
		}
		if s.At.IsZero() {
			t.Errorf("when process %d was read isn't said", s.PID)
		}
		seen[i].Began, seen[i].At = time.Time{}, time.Time{}
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("read\n%+v\nwant\n%+v", seen, want)
	}
	spent, err := table.allSpent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range spent {
		spent[i].At = time.Time{}
	}
	had := []Spent{want[0].Spent, want[1].Spent, want[2].Spent, want[3].Spent,
		{Running: running(82, 60_002), Parent: 70}}
	if !reflect.DeepEqual(spent, had) {
		t.Errorf("what they have had is read as\n%+v\nwant\n%+v", spent, had)
	}
}

// A READING THAT CAN'T BE MADE OUT FAILS, and names the file; and one ends with whoever asked for it.
//
// Mutation: pass over a line that isn't the kernel's, and a figure is wrong with nothing said.
func TestAProcessThatCantBeMadeOutIsNamed(t *testing.T) {
	t.Parallel()
	line := everyLine(7, "sh", "S", 1, 0, 1, [4]int{1, 1, 1, 1}, 5)
	for what, files := range map[string]map[string]string{
		"a cut record":       {"7/stat": "7 (sh) S 1 7"},
		"times of no number": {"7/stat": strings.Replace(line, " 1 1 1 1 20 ", " 1 x 1 1 20 ", 1)},
		"no user":            {"7/stat": line, "7/status": "Name:\tsh\n"},
		"memory of no size":  {"7/stat": line, "7/status": "Uid:\t1\t1\t1\t1\nRssAnon:\t many kB\n"},
	} {
		if seen, err := everyTable(files).all(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "/proc/7/stat") {
			t.Errorf("of %s are read %+v (%v), want an error that names the file", what, seen, err)
		}
	}
	over, end := context.WithCancel(t.Context())
	end()
	if _, err := everyTable(map[string]string{"7/stat": line}).allSpent(over); !errors.Is(err, context.Canceled) {
		t.Errorf("a reading that nobody waits for ended with %v", err)
	}
}

// WHAT ISN'T SHOWN IS SAID: other users' processes, where /proc has no process 1 for this one, and what runs outside its
// container, where that has pids of its own.
//
// Mutation: take a process 1 that may not be read for one that is shown.
func TestWhatIsNotShownIsSaid(t *testing.T) {
	t.Parallel()
	one := everyLine(1, "init", "S", 0, 0, 1, [4]int{}, 1)
	for what, tc := range map[string]struct {
		files map[string]string
		space string
		want  Unshown
	}{
		"all of it":                  {map[string]string{"1/stat": one}, firstPIDSpace, Unshown{}},
		"one that hides others'":     {map[string]string{"7/stat": one}, firstPIDSpace, Unshown{OtherUsers: true}},
		"one that refuses others'":   {map[string]string{"1/stat": "refused"}, firstPIDSpace, Unshown{OtherUsers: true}},
		"a container's":              {map[string]string{"1/stat": one}, "pid:[4026532281]", Unshown{Outside: true}},
		"a container's, which hides": {nil, "pid:[4026532281]", Unshown{OtherUsers: true, Outside: true}},
	} {
		table := everyTable(tc.files)
		table.space = func() (string, error) { return tc.space, nil }
		if got, err := table.unshown(); got != tc.want || err != nil {
			t.Errorf("of %s is said %+v (%v), want %+v", what, got, err, tc.want)
		}
	}
	table := everyTable(nil)
	table.space = func() (string, error) { return "", fs.ErrPermission }
	if got, err := table.unshown(); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("where that can't be told it is said to be %+v (%v)", got, err)
	}
}
