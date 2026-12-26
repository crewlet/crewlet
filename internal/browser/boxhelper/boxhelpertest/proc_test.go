package boxhelpertest

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// procReadings is a stand-in for /proc: what each file answers, a reading at a
// time, its last answer kept, and how often each was read. A file of no
// readings is gone.
type procReadings struct {
	files map[string][]string
	reads map[string]int
}

// Open implements fs.FS, for the listings.
func (p *procReadings) Open(name string) (fs.File, error) {
	listed := fstest.MapFS{}
	for file := range p.files {
		listed[file] = &fstest.MapFile{}
	}
	return listed.Open(name)
}

// ReadFile implements fs.ReadFileFS.
func (p *procReadings) ReadFile(name string) ([]byte, error) {
	answers := p.files[name]
	at := min(p.reads[name], len(answers)-1)
	p.reads[name]++
	if at < 0 || answers[at] == gonesReading {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return []byte(answers[at]), nil
}

// gonesReading is a reading of a process that is gone by then.
const gonesReading = "gone"

// statLine is a stat line of a process named to mislead a reading that counts
// from its first parenthesis, holding fields by proc(5)'s numbers and 1
// elsewhere.
func statLine(state string, fields map[int]string) string {
	line := []string{"7", "(sh) Z 1)", state}
	for n := 4; n <= 52; n++ {
		value, ok := fields[n]
		if !ok {
			value = "1"
		}
		line = append(line, value)
	}
	return strings.Join(line, " ") + "\n"
}

// The stat lines a process whose command line reads empty can have: starting
// its program, with what the kernel sets out last not there; its program
// started; and started with no arguments.
var (
	starting = statLine("R", map[int]string{26: "0", 48: "0", 49: "0"})
	started  = statLine("S", map[int]string{26: "4096", 48: "700", 49: "740"})
	argless  = statLine("S", map[int]string{26: "4096", 48: "700", 49: "700"})
)

const wanted = "sh\x00-c\x00read\x00--launch\x00"

// A PROCESS THAT IS STILL STARTING ITS PROGRAM IS FOUND BY ITS ARGUMENTS: its
// command line reads empty meanwhile, and is read again until the process shows
// it or its record says that none will come. Each process here is laid out
// alone, so what a listing answers, and how often it read, is that process's.
//
// Mutations, each red: pass over the first empty reading (the starting ones are
// missed); judge by the state alone (a kernel thread is read until the bound);
// take an execve over since the reading for one that set out nothing; take a
// main thread's exit for the process's.
func TestAStartingProcessIsFoundByItsArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string][]string
		found bool
		reads int // of its own command line
	}{
		{"named", map[string][]string{"cmdline": {wanted}}, true, 1},
		{"another's arguments", map[string][]string{"cmdline": {"sh\x00-c\x00read\x00"}}, false, 1},
		{"starting", map[string][]string{"cmdline": {"", "", wanted}, "stat": {starting}}, true, 3},
		{"started since the reading", map[string][]string{"cmdline": {"", wanted}, "stat": {started}}, true, 2},
		{"gone while it started", map[string][]string{"cmdline": {"", gonesReading}, "stat": {starting}}, false, 2},
		{"gone since the reading", map[string][]string{"cmdline": {""}, "stat": {gonesReading}}, false, 1},
		{"a zombie", map[string][]string{"cmdline": {""}, "stat": {statLine("Z", map[int]string{26: "0"})}}, false, 1},
		{"a kernel thread", map[string][]string{"cmdline": {""},
			"stat": {statLine("I", map[int]string{9: "69238880", 26: "0", 48: "0", 49: "0"})}}, false, 1},
		{"started with no arguments", map[string][]string{"cmdline": {""}, "stat": {argless}}, false, 1},
		{"its main thread exited", map[string][]string{"cmdline": {""},
			"stat":           {statLine("Z", map[int]string{20: "3", 26: "0"})},
			"task/7/cmdline": {""}, "task/8/cmdline": {gonesReading}, "task/9/cmdline": {wanted}}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proc := &procReadings{files: map[string][]string{"uptime": {"1 1"}}, reads: map[string]int{}}
			for file, answers := range tc.files {
				proc.files["7/"+file] = answers
			}
			pids, err := linuxProcs{proc: proc, within: time.Minute}.carrying("--launch")
			if err != nil {
				t.Fatal(err)
			}
			if found := slices.Contains(pids, 7); found != tc.found {
				t.Errorf("the process was found by its argument: %t, want %t", found, tc.found)
			}
			if got := proc.reads["7/cmdline"]; got != tc.reads {
				t.Errorf("its command line was read %d times, want %d", got, tc.reads)
			}
		})
	}
}

// A PROCESS THAT COULD NOT BE TOLD IS AN ERROR NAMING IT, beside every process
// that was: one that starts its program past the reading's bound, and one whose
// record cannot be read, are never a silent no, and stopWhatRuns kills what was
// found all the same.
//
// Mutation: pass over a process once the bound has run out.
func TestAProcessThatCouldNotBeToldIsAnErrorNamingIt(t *testing.T) {
	t.Parallel()
	proc := &procReadings{reads: map[string]int{}, files: map[string][]string{
		"7/cmdline": {""}, "7/stat": {starting},
		"8/cmdline": {""}, "8/stat": {"8 (sh) S 1"},
		"9/cmdline": {wanted},
	}}
	pids, err := linuxProcs{proc: proc, within: 0}.carrying("--launch")
	if !slices.Equal(pids, []int{9}) {
		t.Errorf("the processes carrying the argument are %v, want 9 beside the error", pids)
	}
	for _, named := range []string{"pid 7 has not exited", "pid 8: its stat line"} {
		if err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("the error is %v, want it to say %q", err, named)
		}
	}
}
