//go:build linux || darwin

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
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
			list: func() ([]Running, error) {
				if time.Since(began) >= time.Second && len(left) == 1 {
					left = append(left, Running{PID: 1002, Start: "boot:2"})
				}
				return slices.Clone(left), nil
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
			list: func() ([]Running, error) {
				if listings++; listings <= 3 || !alive {
					return nil, nil
				}
				return []Running{hidden}, nil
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
func (c *chain) listedLate() []Running {
	time.Sleep(time.Millisecond)
	if !c.running {
		return nil
	}
	named := c.link
	if time.Since(c.began) < c.held {
		c.link.PID++
	}
	return []Running{named}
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
			list:  func() ([]Running, error) { return c.listedLate(), nil },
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
			list:  func() ([]Running, error) { return c.listedLate(), nil },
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
				Near: func() ([]Running, error) {
					if time.Since(c.began) < grace {
						t.Error("the fast listing was asked inside the grace")
					}
					if !c.running {
						return nil, nil
					}
					return []Running{c.link}, nil
				},
				Still: func(left error) { t.Errorf("past the bound: %v", left) },
			},
		}, grace, wait)
		if err != nil || c.running {
			t.Fatalf("EndUntil = %v with the chain running %v, want it ended", err, c.running)
		}
	})
}

// WHAT NO KILL CAN END IS LEFT, AND NAMED, wait after the last process found
// that was not there before: one sent SIGKILL that the kernel does not take, and
// one that refuses it. A chain beside either is no such process, so it is not
// left with it, whether its links are gone before their signal or refuse it.
//
// Mutation: count one gone before its signal as nothing new, or one that
// refuses it, and that chain is left; hold a refusal for one still to be sent,
// and the second never ends.
func TestEndUntilLeavesOnlyWhatNoKillCanEnd(t *testing.T) {
	t.Parallel()
	const wait = 2 * time.Second
	stuck := Running{PID: 900, Start: "boot:9"}
	refusal := fmt.Errorf("signalling: %w", syscall.EPERM)
	for name, tc := range map[string]struct {
		// refuses is stuck, and every link of a chain beside it, refusing the
		// signal.
		refuses bool
		// chained is how long a chain runs beside stuck, a new link to every
		// listing.
		chained time.Duration
	}{
		"the kernel does not take it":            {},
		"it refuses the signal":                  {refuses: true},
		"a chain runs beside it for a while":     {chained: 5 * time.Second},
		"a chain that refuses it runs beside it": {refuses: true, chained: 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c, started := newChain(time.Hour), 2000
				err := end(t.Context(), ending{
					list: func() ([]Running, error) {
						listed := []Running{stuck}
						switch chained := time.Since(c.began) < tc.chained; {
						case chained && tc.refuses:
							started++
							listed = append(listed, Running{PID: started, Start: "boot:9"})
						case chained:
							return append(listed, c.listedLate()...), nil
						}
						time.Sleep(time.Millisecond)
						return listed, nil
					},
					alive: func(r Running) (bool, error) { return r == stuck, nil },
					send: func(r Running, _ os.Signal) error {
						switch {
						case tc.refuses:
							return refusal
						case r == stuck:
							return nil
						}
						return c.kill(r)
					},
					word: Word{Gone: make(chan struct{})},
				}, 0, wait)
				took, want := time.Since(c.began), tc.chained+wait
				unended, _ := errors.AsType[*LeftError](err)
				if unended == nil || !slices.Equal(unended.Left, []Left{{Running: stuck, Sent: !tc.refuses, Refused: tc.refuses}}) ||
					errors.Is(err, syscall.EPERM) != tc.refuses {
					t.Fatalf("EndUntil = %v, want pid %d alone named, and why", err, stuck.PID)
				}
				if took < want-endScan || took > want+2*endScan {
					t.Errorf("it was left after %v, want %v", took, want)
				}
			})
		})
	}
}

// NOTHING LISTED IS NOT NOTHING LEFT, however long: what the kernel says is
// there is said once, at the bound, and ended once a listing names it.
//
// Mutation: give up on what no listing names, and it is left running.
func TestEndUntilGoesOnForWhatNoListingNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = 3 * time.Second
		began, gone, running := time.Now(), make(chan struct{}), true
		var said []string
		err := end(t.Context(), ending{
			alive: func(Running) (bool, error) { return running, nil },
			list: func() ([]Running, error) {
				if !running || time.Since(began) < 2*wait {
					return nil, nil
				}
				return []Running{{PID: 1001, Start: "boot:1"}}, nil
			},
			send: func(Running, os.Signal) error {
				running = false
				close(gone)
				return nil
			},
			word: Word{Gone: gone, Still: func(left error) { said = append(said, left.Error()) }},
		}, 0, wait)
		if err != nil || running {
			t.Fatalf("EndUntil = %v with the process running %v, want it ended", err, running)
		}
		if len(said) != 1 || !strings.Contains(said[0], "no listing names it") {
			t.Errorf("it said %q, want once that no listing names what is there", said)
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
			list:  func() ([]Running, error) { return c.listedLate(), nil },
			send:  func(r Running, _ os.Signal) error { return c.kill(r) },
		}, 0, wait)
		if err == nil || !strings.Contains(err.Error(), "1 processes are still there 1s after SIGKILL") ||
			!strings.Contains(err.Error(), "sent no SIGKILL): each was gone by its signal") {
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
		began, listed := time.Now(), []Running{{PID: 1001, Start: "boot:1"}}
		err := end(t.Context(), ending{
			list:  func() ([]Running, error) { return listed, nil },
			send:  func(Running, os.Signal) error { listed = nil; return nil },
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
		list:  func() ([]Running, error) { return left, nil },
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
