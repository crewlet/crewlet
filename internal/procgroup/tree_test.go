//go:build linux || darwin

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// treeLine is a stat line for a process of parent, in state.
func treeLine(pid, parent int, state string) string {
	return fmt.Sprintf("%d (job) %s %d %d %d 0 -1 4194560 118 5 2 1 0 0 0 0 20 0 1 0 %d 4235264 164\n",
		pid, state, parent, pid, pid, 1000+pid)
}

// rootOf is pid's identity in a table [treeLine] wrote.
func rootOf(pid int) Running {
	return Running{PID: pid, Start: StartTime(fmt.Sprintf("boot:%d", 1000+pid))}
}

// pids is who a listing named.
func pids(running []Running) []int {
	out := []int{}
	for _, r := range running {
		out = append(out, r.PID)
	}
	return out
}

// EVERYTHING BELOW A PROCESS, AND NOTHING ELSE: its children and theirs at any
// depth, through a parent that has exited and is not yet reaped, with neither
// the process itself, an exited one, nor a sibling of it.
func TestUnderNamesEveryLivingDescendantAlone(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"1":    {line: treeLine(1, 0, "S")},
		"10":   {line: treeLine(10, 1, "S")},
		"11":   {line: treeLine(11, 10, "S")},
		"12":   {line: treeLine(12, 11, "Z")},
		"13":   {line: treeLine(13, 12, "T")},
		"20":   {line: treeLine(20, 1, "S")},
		"21":   {line: treeLine(21, 20, "S")},
		"self": {line: "not a process"},
	}, nil)
	got, err := table.under(rootOf(10))
	if err != nil || !slices.Equal(pids(got), []int{11, 13}) {
		t.Fatalf("under(10) = %v, %v; want 11 and 13", pids(got), err)
	}
	if got[0].Start != "boot:1011" {
		t.Errorf("pid 11 is named with start %q, want its own", got[0].Start)
	}
}

// NOTHING IS UNDER A ROOT THAT HAS ENDED. Its pid reissued to another process
// with children of its own, a listing by the pid alone would hand a stranger's
// children to whoever ends what the root left.
//
// Mutation: list by the pid alone, and 11 is named.
func TestNothingIsUnderARootWhosePidWasReissued(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"1":  {line: treeLine(1, 0, "S")},
		"10": {line: treeLine(10, 1, "S")},
		"11": {line: treeLine(11, 10, "S")},
	}, nil)
	ended := Running{PID: 10, Start: "boot:999"}
	if got, err := table.under(ended); err != nil || len(got) != 0 {
		t.Fatalf("under(%+v) = %v, %v; want nobody", ended, pids(got), err)
	}
}

// A CHILD WHOSE PARENT EXITED MID-SCAN IS STILL REACHED. Read before its parent
// went, it names one the table never got, so the table is read again, where the
// kernel has handed it to the process asked about.
//
// Mutation: read the table once, and the orphan is listed under nobody.
func TestAnOrphanMadeMidScanIsStillUnderItsSubreaper(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"1":  {line: treeLine(1, 0, "S")},
		"10": {line: treeLine(10, 1, "S")},
	}, nil)
	reads := 0
	names, stat := table.list, table.stat
	table.list = func() ([]string, error) {
		got, err := names()
		return append(got, "12"), err
	}
	table.stat = func(pid int) ([]byte, error) {
		if pid != 12 {
			return stat(pid)
		}
		reads++
		if reads == 1 {
			return []byte(treeLine(12, 11, "S")), nil
		}
		return []byte(treeLine(12, 10, "S")), nil
	}
	got, err := table.under(rootOf(10))
	if err != nil || !slices.Equal(pids(got), []int{12}) {
		t.Fatalf("under(10) = %v, %v; want the orphan 12", pids(got), err)
	}
}

// A PROCESS BORN WHILE THE TABLE IS READ IS LISTED. Pid 11 forks 12 and exits
// after /proc was listed and before 11's record is read, so the first listing
// holds nobody below 10 and never names 12; the next listing does, and 12,
// handed to 10, is read. A supervisor that took the first reading for nothing
// left would end its job while 12 forks on.
//
// Mutation: read the names of one listing alone, and 10 has nobody below it.
func TestAProcessBornWhileTheTableIsReadIsListed(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"1":  {line: treeLine(1, 0, "S")},
		"10": {line: treeLine(10, 1, "S")},
	}, nil)
	listings, stat := 0, table.stat
	table.list = func() ([]string, error) {
		listings++
		if listings == 1 {
			return []string{"1", "10", "11"}, nil
		}
		return []string{"1", "10", "12"}, nil
	}
	table.stat = func(pid int) ([]byte, error) {
		switch pid {
		case 11:
			return nil, fs.ErrNotExist
		case 12:
			return []byte(treeLine(12, 10, "S")), nil
		}
		return stat(pid)
	}
	got, err := table.under(rootOf(10))
	if err != nil || !slices.Equal(pids(got), []int{12}) {
		t.Fatalf("under(10) = %v, %v; want 12, born while the table was read", pids(got), err)
	}
}

// ownTable is a table read by its pid 10, whose children the kernel lists as
// named, one list a call, the last for good.
func ownTable(entries map[string]fakeProc, named ...[]int) procTable {
	table := fakeTable(entries, nil)
	table.self = 10
	table.children = func() ([]int, error) {
		now := named[0]
		if len(named) > 1 {
			named = named[1:]
		}
		return now, nil
	}
	return table
}

// A CHILD THE KERNEL LISTS IS NAMED, its record hidden or not: refused, as
// hidepid=1 does, or not there, as hidepid=2 does. What a hidden one started is
// below this process too. Not named: one that has exited, one that was waited on
// as the list was read, and whoever was given its pid since, a stranger that a
// signal would reach.
//
// Mutation: take a record that cannot be read for no process, or a missing one
// for a hidden child without asking the list again, or leave out the parent.
func TestAChildIsNamedThoughItsRecordIsHidden(t *testing.T) {
	t.Parallel()
	const refused, absent, seen, zombie, reissued, waited = 11, 12, 13, 14, 15, 16
	all := []int{refused, absent, seen, zombie, reissued}
	table := ownTable(map[string]fakeProc{
		"10": {line: treeLine(10, 1, "S")},
		"11": {err: fs.ErrPermission},
		"13": {line: treeLine(seen, 10, "S")},
		"14": {line: treeLine(zombie, 10, "Z")},
		"15": {line: treeLine(reissued, 1, "S")},
		"21": {line: treeLine(21, refused, "S")},
		"22": {line: treeLine(22, absent, "S")},
		"23": {line: treeLine(23, seen, "S")},
		"24": {line: treeLine(24, waited, "S")},
	}, append([]int{waited}, all...), all)
	hidden := func(pid int) Listed { return Listed{Running{PID: pid, Start: Hidden}, 10} }
	want := []Listed{hidden(refused), hidden(absent), {rootOf(seen), 10}}
	if got, err := table.own(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("own = %v, %v; want %v", got, err, want)
	}
	want = append(want, Listed{rootOf(21), refused}, Listed{rootOf(22), absent}, Listed{rootOf(23), seen})
	if got, err := table.descendants(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("descendants = %v, %v; want %v", got, err, want)
	}
	for pid, want := range map[int]bool{refused: true, absent: true, seen: false, reissued: false, waited: false} {
		if got, err := table.hides(pid); err != nil || got != want {
			t.Errorf("hides(%d) = %v, %v; want %v", pid, got, err, want)
		}
	}
}

// A CHILD WHOSE RECORD IS HIDDEN IS ENDED LIKE ANY OTHER, and left by its pid
// and its reason a wait after it first refused: no wait on it is without end.
//
// Mutation: leave a hidden child out of the listing, and it is left as one that
// nothing names, or never signalled.
func TestEndUntilEndsAChildWhoseRecordIsHidden(t *testing.T) {
	t.Parallel()
	const pid, wait = 11, 2 * time.Second
	for name, record := range map[string]map[string]fakeProc{
		"refused": {"10": {line: treeLine(10, 1, "S")}, "11": {err: fs.ErrPermission}},
		"absent":  {"10": {line: treeLine(10, 1, "S")}},
	} {
		for _, refuses := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, refuses %v", name, refuses), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					children, gone, began := []int{pid}, make(chan struct{}), time.Now()
					table := ownTable(record, nil)
					table.children = func() ([]int, error) { return children, nil }
					err := end(t.Context(), ending{
						list:  table.descendants,
						alive: func(r Running) (bool, error) { return table.hides(r.PID) },
						send: func(r Running, sig os.Signal) error {
							switch {
							case r != Running{PID: pid, Start: Hidden}:
								t.Errorf("%v was sent %v", r, sig)
							case refuses:
								return syscall.EPERM
							case sig == syscall.SIGKILL:
								children = nil
								close(gone)
							}
							return nil
						},
						word: Word{Gone: gone, Near: table.own},
					}, 0, wait)
					if !refuses {
						if err != nil {
							t.Fatalf("EndUntil = %v, want the hidden child ended", err)
						}
						return
					}
					if err == nil || !strings.Contains(err.Error(), "pid 11, whose record /proc hides, refused SIGKILL") {
						t.Fatalf("EndUntil = %v, want pid 11 named, and that it refused", err)
					}
					if took := time.Since(began); took < wait || took > wait+2*endScan {
						t.Errorf("it was left after %v, want %v", took, wait)
					}
				})
			})
		}
	}
}

// ONE THAT /proc BEGINS TO HIDE IS STILL THERE: it became another user's under
// hidepid=1, below a parent that still runs, so nothing lists it again and its
// record answers that it may not be read. That is no exit, and no reason to name
// nobody.
//
// Mutation: take the refusal for an exit, and the job is over beside it; for a
// listing that failed, and it is left unnamed.
func TestOneThatProcBeginsToHideIsLeftByName(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hidden, named := Running{PID: 1001, Start: "boot:1"}, false
		refusal := fmt.Errorf("reading the kernel's record: %w", fs.ErrPermission)
		err := end(t.Context(), ending{
			list: func() ([]Listed, error) {
				if named {
					return nil, nil
				}
				named = true
				return listed(hidden), nil
			},
			send:  func(Running, os.Signal) error { return refusal },
			alive: func(Running) (bool, error) { return false, refusal },
		}, 0, time.Second)
		unended, _ := errors.AsType[*LeftError](err)
		if unended == nil || !slices.Equal(unended.Left, []Left{{Running: hidden, Refused: true}}) {
			t.Fatalf("End = %v, want pid %d left as one that refused", err, hidden.PID)
		}
	})
}

// ONE READING TELLS A MARKED PROCESS FROM WHAT RUNS BESIDE THE JOB, however many
// that is: a sweep has a second for all its listings. Whatever something beside
// it started is beside it from then on.
//
// Mutation: read the table again for each, and the readings grow with them; keep
// what one started out of beside, and once that is an orphan it is the job's.
func TestWhatIsBesideAJobCostsNoReadingOfItsOwn(t *testing.T) {
	t.Parallel()
	const besides = 20
	entries := map[string]fakeProc{"10": {line: treeLine(10, 1, "S")}, "11": {line: treeLine(11, 10, "S")}}
	all := map[Running]bool{}
	for pid := 100; pid < 100+besides; pid++ {
		entries[strconv.Itoa(pid)] = fakeProc{line: treeLine(pid, 1, "S")}
		all[rootOf(pid)] = true
	}
	entries["200"] = fakeProc{line: treeLine(200, 100, "S")}
	table := fakeTable(entries, nil)
	table.environ = func(int) ([]byte, error) { return []byte("MARK=b1\x00"), nil }
	readings, names := 0, table.list
	table.list = func() ([]string, error) { readings++; return names() }
	cost := func(beside map[Running]bool) int {
		readings = 0
		if _, err := table.withEnvBeside("MARK=b1", beside); err != nil {
			t.Fatal(err)
		}
		return readings
	}
	if none, many := cost(map[Running]bool{}), cost(maps.Clone(all)); many != none {
		t.Errorf("%d processes beside a job cost %d readings of the table, want the %d that none cost", besides, many, none)
	}
	got, err := table.withEnvBeside("MARK=b1", all)
	if err != nil || !slices.Equal(pids(got), []int{10, 11}) {
		t.Fatalf("withEnvBeside = %v, %v; want 10 and 11, the job's", pids(got), err)
	}
	entries["200"] = fakeProc{line: treeLine(200, 1, "S")}
	if got, err := table.withEnvBeside("MARK=b1", all); err != nil || !slices.Equal(pids(got), []int{10, 11}) {
		t.Errorf("withEnvBeside = %v, %v; want 200 still beside the job, its parent gone", pids(got), err)
	}
}

// A TABLE THAT HIDES OTHER USERS' ENTRIES still names this user's, after a
// bounded number of readings: some parent is missing from every one of them.
func TestAHiddenParentEndsTheReadingsAndHidesNobodyElse(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"9":  {err: fs.ErrPermission},
		"10": {line: treeLine(10, 9, "S")},
		"11": {line: treeLine(11, 10, "S")},
	}, nil)
	scans := 0
	names := table.list
	table.list = func() ([]string, error) { scans++; return names() }
	got, err := table.under(rootOf(10))
	if err != nil || !slices.Equal(pids(got), []int{11}) {
		t.Fatalf("under(10) = %v, %v; want 11", pids(got), err)
	}
	if scans != scanTries {
		t.Errorf("the table was read %d times, want %d", scans, scanTries)
	}
}

// A MARK IS A WHOLE ENTRY, never a part of one, and whoever descends from a
// marked process is the box's too, its own environment cleared or not. One
// whose environment cannot be read is nobody's. One read while bash imports it,
// its '=' a NUL, is the mark's; a value empty or holding '=' is refused.
//
// Mutation: match whole words alone, and 16 is missed.
func TestWithEnvMatchesWholeEntriesAndTakesWhatTheyStarted(t *testing.T) {
	t.Parallel()
	table := fakeTable(map[string]fakeProc{
		"1":  {line: treeLine(1, 0, "S")},
		"10": {line: treeLine(10, 1, "S")},
		"11": {line: treeLine(11, 10, "S")},
		"12": {line: treeLine(12, 1, "S")},
		"13": {line: treeLine(13, 1, "S")},
		"14": {line: treeLine(14, 1, "S")},
		"15": {line: treeLine(15, 1, "Z")},
		"16": {line: treeLine(16, 1, "S")},
		"17": {line: treeLine(17, 1, "S")},
	}, nil)
	environs := map[int]string{
		10: "HOME=/h\x00MARK=b1\x00", 11: "", 12: "MARK=b10\x00", 13: "XMARK=b1\x00", 15: "MARK=b1\x00",
		16: "HOME=/h\x00MARK\x00b1\x00", 17: "MARK\x00b10\x00"}
	table.environ = func(pid int) ([]byte, error) {
		env, ok := environs[pid]
		if !ok {
			return nil, fs.ErrPermission
		}
		return []byte(env), nil
	}
	got, err := table.withEnv("MARK=b1")
	if err != nil || !slices.Equal(pids(got), []int{10, 11, 16}) {
		t.Fatalf("withEnv = %v, %v; want 10 and its child 11, and 16, read while bash imports it", pids(got), err)
	}
	if got, err := table.withEnv("MARK=b1=c"); !errors.Is(err, ErrAmbiguousEntry) {
		t.Errorf("withEnv(MARK=b1=c) = %v, %v; want ErrAmbiguousEntry", pids(got), err)
	}
}

// AN EMPTY ENVIRONMENT IS READ AGAIN WHILE ITS PROCESS STARTS A PROGRAM, and
// taken as it is once the execve is over (start_code set), or where the process
// is a kernel thread or exiting. Mid-execve env_start equals env_end while the
// kernel counts the strings out, and vsize can read zero: neither says it is
// over (both measured).
//
// Mutation: take the first reading; judge by env_start and env_end alone; or
// take a zero vsize as empty for good, and a marked process is nobody's.
func TestWithEnvReadsAgainWhileAProcessStartsAProgram(t *testing.T) {
	t.Parallel()
	const kthread, exiting, plain = "2097152", "4", "4194560"
	// Field 9, the flags, and 23, vsize, to 51, env_end, with 26, start_code.
	line := func(pid int, flags, size, code, start, end string) string {
		head := strings.Fields(treeLine(pid, 1, "R"))[:22]
		head[8] = flags
		rest := slices.Repeat([]string{"1"}, 29)
		rest[0], rest[3], rest[27], rest[28] = size, code, start, end
		return strings.Join(append(head, rest...), " ") + "\n"
	}
	table := fakeTable(map[string]fakeProc{
		"1":  {line: treeLine(1, 0, "S")},
		"10": {line: line(10, plain, "4096", "0", "0", "0")},
		"11": {line: line(11, plain, "4096", "4096", "700", "700")},
		"12": {line: line(12, kthread, "0", "0", "0", "0")},
		"13": {line: line(13, plain, "0", "0", "700", "700")},
		"14": {line: line(14, exiting, "4096", "0", "0", "0")},
	}, nil)
	reads := map[int]int{}
	table.environ = func(pid int) ([]byte, error) {
		reads[pid]++
		if pid == 10 && reads[pid] == 3 || pid == 13 && reads[pid] == 2 {
			return []byte("MARK=b1\x00"), nil
		}
		return nil, nil
	}
	got, err := table.withEnv("MARK=b1")
	if err != nil || !slices.Equal(pids(got), []int{10, 13}) {
		t.Fatalf("withEnv = %v, %v; want 10 and 13", pids(got), err)
	}
	for _, pid := range []int{11, 12, 14} {
		if reads[pid] != 1 {
			t.Errorf("settled %d was read %d times, want once", pid, reads[pid])
		}
	}
}

// listed is running as [ending] lists them, each this process's child.
func listed(running ...Running) []Listed {
	var out []Listed
	for _, r := range running {
		out = append(out, Listed{Running: r, Parent: selfPID})
	}
	return out
}

// sentAt is one signal [end] sent, and when, from the start of the bubble.
type sentAt struct {
	pid int
	sig os.Signal
	at  time.Duration
}

// EACH IS ASKED ONCE, AT ONCE, AND KILLED WHEN THE GRACE IS OVER: neither
// before it, nor never. One that appears inside the grace is the work of
// whoever was asked: it is never asked itself, and is killed with the rest.
//
// Mutation: start at SIGKILL, send SIGTERM on every listing or to whoever is new
// in one, or end the grace a listing early.
func TestEndAsksOnceAndKillsOnlyOnceTheGraceIsOver(t *testing.T) {
	t.Parallel()
	const grace = 5 * time.Second
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var sent []sentAt
		left := []Running{{PID: 1001, Start: "boot:1"}}
		err := end(t.Context(), ending{
			alive: func(r Running) (bool, error) { return slices.Contains(left, r), nil },
			list: func() ([]Listed, error) {
				if time.Since(began) >= time.Second && len(left) == 1 {
					left = append(left, Running{PID: 1002, Start: "boot:2"})
				}
				return listed(left...), nil
			},
			send: func(r Running, sig os.Signal) error {
				sent = append(sent, sentAt{r.PID, sig, time.Since(began)})
				if sig == syscall.SIGKILL && r.PID == 1002 {
					left = []Running{}
				}
				return nil
			},
		}, grace, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		want := []sentAt{
			{1001, syscall.SIGTERM, 0}, {1001, syscall.SIGCONT, 0},
			{1001, syscall.SIGKILL, grace}, {1002, syscall.SIGKILL, grace},
		}
		if !slices.Equal(sent, want) {
			t.Fatalf("signals sent:\n%v\nwant:\n%v", sent, want)
		}
	})
}

// WHAT NO LISTING SEES IS ENDED WHERE THE KERNEL SAYS IT IS THERE. The first
// three listings miss a process of the job, as a chain forking and exiting
// faster than /proc is read is missed: two of them in a row are empty, which
// [End] takes for nothing left. With gone open until the kernel says so, the
// listing goes on, finds it, asks it, and ends once gone closes.
//
// Mutation: take two empty listings as the end, and it is never signalled.
func TestEndUntilListsOnUntilTheKernelSaysNothingIsLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began, gone := time.Now(), make(chan struct{})
		hidden, alive, listings := Running{PID: 1001, Start: "boot:1"}, true, 0
		var sent []sentAt
		err := end(t.Context(), ending{
			word:  Word{Gone: gone},
			alive: func(Running) (bool, error) { return alive, nil },
			list: func() ([]Listed, error) {
				if listings++; listings <= 3 || !alive {
					return nil, nil
				}
				return listed(hidden), nil
			},
			send: func(r Running, sig os.Signal) error {
				sent = append(sent, sentAt{r.PID, sig, time.Since(began)})
				if sig == syscall.SIGTERM && alive {
					alive = false
					close(gone)
				}
				return nil
			},
		}, 5*time.Second, time.Second)
		want := []sentAt{{1001, syscall.SIGTERM, endScan}, {1001, syscall.SIGCONT, endScan}}
		if err != nil || !slices.Equal(sent, want) {
			t.Fatalf("signals sent %v (%v), want it asked once it was listed:\n%v", sent, err, want)
		}
	})
}

// chain is a job whose every process has started the next and exited by the
// time the listing that named it returns: what a loaded host makes by luck,
// made every time. held stops that, so that a listing holds the one running.
type chain struct {
	began   time.Time
	held    time.Duration
	link    Running
	running bool
}

func newChain(held time.Duration) *chain {
	return &chain{began: time.Now(), held: held, link: Running{PID: 1001, Start: "boot:1"}, running: true}
}

// listedLate names the process running, a millisecond of the bubble's clock later.
//
//fixedwait:bubble
func (c *chain) listedLate() []Listed {
	time.Sleep(time.Millisecond)
	if !c.running {
		return nil
	}
	named := c.link
	if time.Since(c.began) < c.held {
		c.link.PID++
	}
	return listed(named)
}

// kill ends the chain where r is the process running.
func (c *chain) kill(r Running) error {
	if !c.running || r != c.link {
		return ErrEnded
	}
	c.running = false
	return nil
}

func (c *chain) alive(r Running) (bool, error) { return c.running && r == c.link, nil }

// A CHAIN IS ENDED HOWEVER LONG IT TAKES, never left running at the bound: for
// three waits every process a listing names is gone before its SIGKILL. What is
// still there after the first is said once.
//
// Mutation: answer at wait, as [End] does, and the chain is left running.
func TestEndUntilOutlastsAChainNoListingHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = time.Second
		c, gone := newChain(3*wait), make(chan struct{})
		var said []string
		err := end(t.Context(), ending{
			alive: c.alive,
			list:  func() ([]Listed, error) { return c.listedLate(), nil },
			send: func(r Running, _ os.Signal) error {
				err := c.kill(r)
				if err == nil {
					close(gone)
				}
				return err
			},
			word: Word{Gone: gone, Still: func(left error) { said = append(said, left.Error()) }},
		}, 0, wait)
		if err != nil || c.running {
			t.Fatalf("EndUntil = %v with the chain running %v, want it ended", err, c.running)
		}
		if len(said) != 1 || !strings.Contains(said[0], "still there 1s after SIGKILL") {
			t.Errorf("it said %q, want once what was there after %v", said, wait)
		}
	})
}

// WHAT IS SEEN SOONER IS KILLED SOONER: a chain the listings never hold ends on
// the first kill, by the fast listing asked before each. In the grace that one
// is not asked: SIGTERM goes to a whole listing.
//
// Mutation: leave the fast listing out, and the chain is there at the bound.
func TestAKillAsksTheFastListingFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const grace, wait = time.Second, time.Second
		c, gone := newChain(time.Hour), make(chan struct{})
		err := end(t.Context(), ending{
			alive: c.alive,
			list:  func() ([]Listed, error) { return c.listedLate(), nil },
			send: func(r Running, sig os.Signal) error {
				if sig != syscall.SIGKILL {
					return nil
				}
				err := c.kill(r)
				if err == nil {
					close(gone)
				}
				return err
			},
			word: Word{Gone: gone,
				Near: func() ([]Listed, error) {
					if time.Since(c.began) < grace {
						t.Error("the fast listing was asked inside the grace")
					}
					if !c.running {
						return nil, nil
					}
					return listed(c.link), nil
				},
				Still: func(left error) { t.Errorf("past the bound: %v", left) },
			},
		}, grace, wait)
		if err != nil || c.running {
			t.Fatalf("EndUntil = %v with the chain running %v, want it ended", err, c.running)
		}
	})
}

// selfPID is this process in a simulated job, an orphan's parent, and firstPID
// what the job started first.
const selfPID, firstPID = 1, 1000

// actor is one process of a simulated job.
type actor struct {
	Listed
	// refuses is that it refuses SIGKILL until then, stuck that it takes it and
	// stays, and brief that it has exited by the time its signal is sent.
	refuses time.Duration
	stuck   bool
	brief   bool
}

// job is a simulated job, at its last listing: act changes who runs, before each.
type job struct {
	began   time.Time
	at      time.Duration
	actors  []actor
	started int
	gone    chan struct{}
	act     func(j *job, at time.Duration)
	// takes is how long a listing does, 0 for a millisecond.
	takes time.Duration
	// goesOn is that another process starts as the last one exits.
	goesOn bool
}

// start adds a below parent, and answers its pid.
func (j *job) start(parent int, a actor) int {
	a.PID, a.Parent = firstPID+j.started, parent
	a.Start = StartTime(fmt.Sprintf("boot:%d", a.PID))
	j.started++
	j.actors = append(j.actors, a)
	return a.PID
}

func (j *job) find(r Running) int {
	return slices.IndexFunc(j.actors, func(a actor) bool { return a.Running == r })
}

func (j *job) end(at int) {
	pid := j.actors[at].PID
	j.actors = slices.Delete(j.actors, at, at+1)
	for i := range j.actors {
		if j.actors[i].Parent == pid {
			j.actors[i].Parent = selfPID
		}
	}
	if len(j.actors) == 0 && !j.goesOn {
		close(j.gone)
	}
}

// nextListing names who runs, once it has taken its time on the bubble's clock,
// and ends the brief.
//
//fixedwait:bubble
func (j *job) nextListing() ([]Listed, error) {
	time.Sleep(max(j.takes, time.Millisecond))
	if j.at = time.Since(j.began); j.at > time.Minute {
		panic("a minute on, it is still listed")
	}
	if j.act != nil {
		j.act(j, j.at)
	}
	var out []Listed
	for _, a := range j.actors {
		out = append(out, a.Listed)
	}
	for {
		at := slices.IndexFunc(j.actors, func(a actor) bool { return a.brief })
		if at < 0 {
			return out, nil
		}
		j.end(at)
	}
}

func (j *job) signal(r Running, _ os.Signal) error {
	at := j.find(r)
	switch {
	case at < 0:
		return ErrEnded
	case j.at < j.actors[at].refuses:
		return fmt.Errorf("signalling pid %d: %w", r.PID, syscall.EPERM)
	case !j.actors[at].stuck:
		j.end(at)
	}
	return nil
}

func (j *job) alive(r Running) (bool, error) { return j.find(r) >= 0, nil }

// every calls start at each multiple of period up to until.
func every(period, until time.Duration, start func(j *job)) func(*job, time.Duration) {
	next := time.Duration(0)
	return func(j *job, at time.Duration) {
		if at >= next && at < until {
			next = at + period
			start(j)
		}
	}
}

// once calls start at the first listing past from.
func once(from time.Duration, start func(j *job)) func(*job, time.Duration) {
	started := false
	return func(j *job, at time.Duration) {
		if at >= from && !started {
			started = true
			start(j)
		}
	}
}

// WHAT NO KILL CAN END IS LEFT, AND NAMED, once staying ends nothing more: wait
// after the last process found that was not there before, or, once one has
// refused SIGKILL for wait, as soon as nothing is left that is not its own and
// can be killed. What it goes on starting holds nobody, whoever that runs as; a
// chain beside it does, for [refusedWaits], and a child of sudo in its first wait.
//
// Mutation: count one gone before its signal as nothing new, and the chain is
// left; hold a refusal for one still to be sent, let each new refuser have a wait
// of its own beside one given up on, or drop the claim of what descends from it,
// and it never ends; give up on a refusal at once, and sudo's child is left. Drop
// [refusedWaits], or count it from one long gone.
func TestEndUntilLeavesOnlyWhatNoKillCanEnd(t *testing.T) {
	t.Parallel()
	const wait, forever = 2 * time.Second, time.Hour
	chained := func(until time.Duration) func(*job, time.Duration) {
		last := false
		return func(j *job, at time.Duration) {
			if j.goesOn = at < until; j.goesOn {
				j.start(selfPID, actor{brief: true})
			} else if !last {
				last = true
				j.start(selfPID, actor{})
			}
		}
	}
	for name, tc := range map[string]struct {
		// first is there from the start.
		first actor
		act   func(*job, time.Duration)
		// after is when it is over, 0 for a job it ends whole; late is how much
		// longer than that it may take.
		after, late time.Duration
		// takes is how long each listing does.
		takes time.Duration
	}{
		"the kernel does not take it": {first: actor{stuck: true}, after: wait},
		"it refuses":                  {first: actor{refuses: forever}, after: wait},
		"it refuses at first":         {first: actor{refuses: wait / 2}},
		"one starts late and refuses at first": {
			first: actor{stuck: true}, after: wait*5/4 + wait,
			act: once(wait*3/4, func(j *job) { j.start(selfPID, actor{refuses: wait * 5 / 4}) })},
		"a chain runs beside one the kernel does not take": {
			first: actor{stuck: true}, act: chained(5 * time.Second), after: 5*time.Second + wait},
		"a chain runs beside one that refuses": {
			first: actor{refuses: forever}, act: chained(5 * time.Second), after: 5*time.Second + wait},
		"a chain goes on long after one refused": {
			first: actor{refuses: wait / 2}, act: chained((refusedWaits + 2) * wait)},
		"every listing finds one started through one that exits at once": {
			first: actor{refuses: forever}, after: refusedWaits * wait, late: wait / 2, takes: endScan * 6 / 5,
			act: every(0, forever, func(j *job) { j.start(selfPID, actor{}) })},
		"it starts processes that refuse too": {
			first: actor{refuses: forever}, after: wait,
			act: every(100*time.Millisecond, forever, func(j *job) { j.start(firstPID, actor{refuses: forever}) })},
		"it starts processes that can be killed": {
			first: actor{refuses: forever}, after: wait,
			act: every(0, forever, func(j *job) { j.start(firstPID, actor{}) })},
		// One found gone in its first wait may have been a chain's.
		"it starts processes gone by their signal": {
			first: actor{refuses: forever}, after: wait, late: wait,
			act: every(0, forever, func(j *job) { j.start(firstPID, actor{brief: true}) })},
		"it starts processes through one that exits at once": {
			first: actor{refuses: forever}, after: wait, late: wait,
			act: every(200*time.Millisecond, forever, func(j *job) {
				j.start(j.start(firstPID, actor{brief: true}), actor{})
				j.start(selfPID, actor{refuses: forever})
				j.start(selfPID, actor{})
			})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				j := &job{began: time.Now(), gone: make(chan struct{}), act: tc.act, takes: tc.takes}
				j.start(selfPID, tc.first)
				first := j.actors[0].Running
				err := end(t.Context(), ending{list: j.nextListing, send: j.signal, alive: j.alive, word: Word{Gone: j.gone}}, 0, wait)
				took := time.Since(j.began)
				if tc.after == 0 {
					if err != nil || len(j.actors) != 0 {
						t.Fatalf("EndUntil = %v with %d running, want the job ended", err, len(j.actors))
					}
					return
				}
				unended, _ := errors.AsType[*LeftError](err)
				if unended == nil || len(unended.Left) == 0 || unended.Left[0].Running != first {
					t.Fatalf("EndUntil = %v, want pid %d named", err, first.PID)
				}
				if got := unended.Left[0]; got.Sent != tc.first.stuck || got.Refused == tc.first.stuck {
					t.Errorf("it is left as %+v, want why", got)
				}
				if took < tc.after-endScan || took > tc.after+tc.late+3*endScan {
					t.Errorf("it was left after %v, want %v and at most %v more", took, tc.after, tc.late)
				}
			})
		})
	}
}

// A CHAIN THAT REFUSES IS LEFT TOO: each of its processes is another user's, and
// starts the next before it has refused for wait, so none is ever given up on.
//
// Mutation: count [refusedWaits] from one given up on, and it never ends.
func TestEndUntilLeavesAChainThatRefuses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait, forever = 2 * time.Second, time.Hour
		j := &job{began: time.Now(), gone: make(chan struct{})}
		j.act = every(wait/2, forever, func(j *job) {
			j.start(selfPID, actor{refuses: forever})
			if len(j.actors) > 1 {
				j.end(0)
			}
		})
		err := end(t.Context(), ending{list: j.nextListing, send: j.signal, alive: j.alive, word: Word{Gone: j.gone}}, 0, wait)
		unended, _ := errors.AsType[*LeftError](err)
		if unended == nil || len(unended.Left) != 1 || !unended.Left[0].Refused {
			t.Fatalf("EndUntil = %v, want the last of the chain left as one that refused", err)
		}
		if took := time.Since(j.began); took < refusedWaits*wait || took > refusedWaits*wait+3*endScan {
			t.Errorf("it was left after %v, want %v", took, refusedWaits*wait)
		}
	})
}

// WHO REFUSES IS TOLD AT ONCE, not a wait later: a caller that is ended before
// then has said it. Once, whatever else refuses after.
//
// Mutation: tell it only as it leaves, or at every pass.
func TestWhoRefusesIsToldAtItsFirstRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = 2 * time.Second
		j := &job{began: time.Now(), gone: make(chan struct{})}
		j.start(selfPID, actor{stuck: true})
		j.start(selfPID, actor{refuses: time.Hour})
		refuser := j.actors[1].Running
		var told [][]Left
		var at time.Duration
		_ = end(t.Context(), ending{list: j.nextListing, send: j.signal, alive: j.alive, word: Word{
			Gone:    j.gone,
			Refused: func(left []Left) { told, at = append(told, left), time.Since(j.began) },
		}}, 0, wait)
		if len(told) != 1 || !slices.Equal(told[0], []Left{{Running: refuser, Refused: true}}) {
			t.Fatalf("it told %+v, want pid %d once, as one that refused", told, refuser.PID)
		}
		if at > 2*endScan {
			t.Errorf("it told it after %v, want it told by the first pass", at)
		}
	})
}

// WHY ONE COULD NOT BE SIGNALLED IS SAID, though the fast listing had asked
// first: the whole one that follows it does not ask again.
//
// Mutation: go by the whole listing's failures alone.
func TestWhyAChildCouldNotBeSignalledIsSaid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		child := func() ([]Listed, error) { return listed(Running{PID: firstPID, Start: "boot:1"}), nil }
		failed := errors.New("no descriptor is left")
		err := end(t.Context(), ending{
			list:  child,
			send:  func(Running, os.Signal) error { return failed },
			alive: func(Running) (bool, error) { return true, nil },
			word:  Word{Near: child},
		}, 0, time.Second)
		if !errors.Is(err, failed) || !strings.Contains(err.Error(), "was sent no SIGKILL") {
			t.Fatalf("EndUntil = %v, want it to say why no signal was sent", err)
		}
	})
}

// WHAT NOTHING NAMES HOLDS NOBODY FOR EVER: the kernel says a process is there,
// and no listing has named one for wait, or none could be read. The error says
// which.
//
// Mutation: wait for a process to be named, or for a listing, and it never ends.
func TestEndUntilLeavesWhatNothingNames(t *testing.T) {
	t.Parallel()
	const wait = 3 * time.Second
	unread := errors.New("no table")
	for name, tc := range map[string]struct {
		err  error
		says string
	}{
		"no listing names it":     {says: "no listing names it"},
		"no listing can be taken": {err: unread, says: unread.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, listings := time.Now(), 0
				err := end(t.Context(), ending{
					list: func() ([]Listed, error) {
						if listings++; listings > 1000 {
							panic("it goes on listing")
						}
						return nil, tc.err
					},
					word: Word{Gone: make(chan struct{})},
				}, 0, wait)
				unended, _ := errors.AsType[*LeftError](err)
				if unended == nil || len(unended.Left) != 0 || tc.err != nil && !errors.Is(err, tc.err) ||
					!strings.Contains(err.Error(), tc.says) {
					t.Fatalf("EndUntil = %v, want one that nothing names left, and %q", err, tc.says)
				}
				if took := time.Since(began); took < wait || took > wait+2*endScan {
					t.Errorf("it was left after %v, want %v", took, wait)
				}
			})
		})
	}
}

// PAST ITS BOUND A LISTING IS RESTED FROM as long as it took, however long a job
// goes on, and the fast one is asked at every tick meanwhile.
//
// Mutation: list again at the next tick, and the table is read without a pause;
// rest without the fast listing, and it is asked once a listing.
func TestALongKillListsHalfTheTimeAtMost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait, takes, goesOn = time.Second, 10 * endScan, 30 * time.Second
		began, gone := time.Now(), make(chan struct{})
		listings, near, over := 0, 0, sync.OnceFunc(func() { close(gone) })
		err := end(t.Context(), ending{
			list: func() ([]Listed, error) {
				time.Sleep(takes)
				if time.Since(began) > goesOn {
					over()
					return nil, nil
				}
				listings++
				return listed(Running{PID: firstPID + listings, Start: "boot:1"}), nil
			},
			send:  func(Running, os.Signal) error { return ErrEnded },
			alive: func(Running) (bool, error) { return false, nil },
			word:  Word{Gone: gone, Near: func() ([]Listed, error) { near++; return nil, nil }},
		}, 0, wait)
		if err != nil {
			t.Fatal(err)
		}
		if most := int((goesOn+wait)/(2*takes)) + 1; listings > most {
			t.Errorf("a listing that takes %v was taken %d times in %v, want %d at most", takes, listings, goesOn, most)
		}
		if near < 5*listings {
			t.Errorf("the fast listing was asked %d times beside %d of the other, want it asked at each tick", near, listings)
		}
	})
}

// END IS OVER AT ITS BOUND whatever is still starting: its caller waits on it,
// and a chain that is new to every listing is no reason to list for ever. It
// says that no process it names was sent SIGKILL, each gone by then.
//
// Mutation: list again at once for as long as a listing finds somebody new, and
// it never answers; take one that did not refuse SIGKILL for one sent it.
func TestEndIsOverAtItsBoundBesideAChain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = time.Second
		c := newChain(time.Hour)
		err := end(t.Context(), ending{
			alive: c.alive,
			list:  func() ([]Listed, error) { return c.listedLate(), nil },
			send:  func(r Running, _ os.Signal) error { return c.kill(r) },
		}, 0, wait)
		if err == nil || !strings.Contains(err.Error(), "1 processes are still there 1s after SIGKILL") ||
			!strings.Contains(err.Error(), "was sent no SIGKILL") {
			t.Fatalf("End = %v, want the chain said to be there, and that no signal reached it", err)
		}
		if took := time.Since(c.began); took > wait+2*endScan {
			t.Errorf("it gave up after %v, want %v", took, wait)
		}
	})
}

// ONE SIGNALLED IS LEFT UNTIL IT HAS EXITED, whatever the listing says: its
// caller deletes the files under it.
//
// Mutation: go by the listing alone.
func TestEndWaitsForWhatItSignalledPastTheListing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const dying = time.Second
		began, named := time.Now(), listed(Running{PID: 1001, Start: "boot:1"})
		err := end(t.Context(), ending{
			list:  func() ([]Listed, error) { return named, nil },
			send:  func(Running, os.Signal) error { named = nil; return nil },
			alive: func(Running) (bool, error) { return time.Since(began) < dying, nil },
		}, 0, time.Minute)
		if took := time.Since(began); err != nil || took < dying {
			t.Fatalf("End answered %v after %v, want it to wait the %v the process took to exit", err, took, dying)
		}
	})
}

// A ZERO GRACE SENDS SIGKILL ALONE: a paused box's reclaim must not let the run
// execute again on its way out.
//
// Mutation: continue before the kill.
func TestEndWithNoGraceOnlyKills(t *testing.T) {
	t.Parallel()
	var sent []os.Signal
	left := []Running{{PID: 1001, Start: "boot:1"}}
	err := end(t.Context(), ending{
		alive: func(r Running) (bool, error) { return slices.Contains(left, r), nil },
		list:  func() ([]Listed, error) { return listed(left...), nil },
		send: func(_ Running, sig os.Signal) error {
			sent, left = append(sent, sig), nil
			return nil
		},
	}, 0, time.Second)
	if err != nil || !slices.Equal(sent, []os.Signal{syscall.SIGKILL}) {
		t.Fatalf("sent %v (%v), want SIGKILL alone", sent, err)
	}
}

// A CALLER THAT GIVES UP ENDS THE GRACE, NEVER THE KILL: the processes are
// still ended, at once.
func TestEndGoesOnToTheKillWhenItsCallerGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		began, listings := time.Now(), 0
		err := End(ctx, func() ([]Running, error) {
			if listings++; listings > 3 {
				return nil, nil
			}
			return []Running{{PID: 1 << 30, Start: "boot:1"}}, nil
		}, time.Hour, time.Second)
		if err != nil || time.Since(began) >= time.Second {
			t.Fatalf("End answered %v after %v, want nothing left and no grace waited for", err, time.Since(began))
		}
	})
}

// WHAT WILL NOT GO IS SAID, after a bound: a caller deletes the files under it
// and has to know, and one unkillable process must not hold it for ever.
func TestEndSaysWhatItCouldNotEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = 3 * time.Second
		began := time.Now()
		err := End(t.Context(), func() ([]Running, error) {
			return []Running{{PID: 1 << 30, Start: "boot:1"}}, nil
		}, 0, wait)
		if err == nil || !strings.Contains(err.Error(), "1 processes are still there") {
			t.Fatalf("End = %v, want the process it could not end counted", err)
		}
		if took := time.Since(began); took != wait {
			t.Errorf("it gave up after %v, want %v", took, wait)
		}
		unread := errors.New("no table")
		if err := End(t.Context(), func() ([]Running, error) { return nil, unread }, 0, wait); !errors.Is(err, unread) {
			t.Errorf("a list that could not be read ends as %v, want why", err)
		}
	})
}

// A SIGNAL REACHES THE PROCESS NAMED, never a later one given its pid.
//
// Mutation: drop the start time's comparison, and this process is signalled.
func TestASignalToAnEarlierHolderOfAPidIsNotSent(t *testing.T) {
	t.Parallel()
	self, found, err := Inspect(syscall.Getpid())
	if err != nil || !found {
		t.Fatalf("Inspect(self) = %v, %v", found, err)
	}
	now := Running{PID: syscall.Getpid(), Start: self.Start}
	if alive, err := now.Alive(); err != nil || !alive {
		t.Fatalf("this process reads as alive %v, %v", alive, err)
	}
	if err := now.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("signalling this process: %v", err)
	}
	earlier := Running{PID: now.PID, Start: "boot:1"}
	if alive, err := earlier.Alive(); err != nil || alive {
		t.Errorf("an earlier holder of this pid reads as alive %v, %v", alive, err)
	}
	if err := earlier.Signal(syscall.Signal(0)); !errors.Is(err, ErrEnded) {
		t.Errorf("signalling an earlier holder of this pid = %v, want ErrEnded", err)
	}
}
