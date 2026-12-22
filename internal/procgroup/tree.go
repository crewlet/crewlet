//go:build linux || darwin

package procgroup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Running is one living process, named by its pid AND its start time, so a
// signal reaches that process and never a later one given its pid.
type Running struct {
	PID   int
	Start StartTime
}

// ErrEnded is a signal [Running.Signal] did not send: the process it names has
// ended.
var ErrEnded = errors.New("procgroup: the process has ended")

// Signal sends sig to the one process r names, held before it is checked as
// [Leader.SignalMember] holds its own. [ErrEnded] is definitive; any other
// error is a kernel that could not be asked or refused the signal.
func (r Running) Signal(sig os.Signal) error {
	if !addressable(r.PID) || !validStartTime(r.Start) {
		return fmt.Errorf("%w: pid %d names no process this package signals", ErrEnded, r.PID)
	}
	// os.FindProcess never fails on unix, and on Linux what it answers is a
	// pidfd: the very process, whatever its pid names next.
	held, err := os.FindProcess(r.PID)
	if err != nil {
		return fmt.Errorf("procgroup: holding pid %d: %w", r.PID, err)
	}
	defer func() { _ = held.Release() }()
	proc, found, err := inspect(r.PID)
	if err != nil {
		return fmt.Errorf("procgroup: reading the kernel's record of pid %d: %w", r.PID, err)
	}
	if !found || proc.Zombie || proc.Start != r.Start {
		return fmt.Errorf("%w: pid %d", ErrEnded, r.PID)
	}
	if err := held.Signal(sig); errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("%w: pid %d", ErrEnded, r.PID)
	} else if err != nil {
		return fmt.Errorf("procgroup: signalling pid %d: %w", r.PID, err)
	}
	return nil
}

// Alive reports whether the process r names is still running.
func (r Running) Alive() (bool, error) {
	proc, found, err := Inspect(r.PID)
	if err != nil {
		return false, fmt.Errorf("procgroup: reading the kernel's record of pid %d: %w", r.PID, err)
	}
	return found && !proc.Zombie && proc.Start == r.Start, nil
}

// endScan is how often [End] lists what is left. A scan reads every process's
// record, a few milliseconds on a busy host, so this keeps it to a small share
// of a core over the seconds a grace lasts.
const endScan = 50 * time.Millisecond

// End ends every process list names, and every one it names later, as the
// package doc says: SIGTERM to each of the first listing alone, then, grace
// later, SIGKILL to each, until two listings in a row are empty. Each is
// continued after its SIGTERM, since a stopped one never runs to act on it.
//
// A zero grace sends SIGKILL alone and continues nothing. ctx's end ends the
// grace, never the kill. An error is what the kernel had not taken wait after
// the first SIGKILL, with why where that is known.
func End(ctx context.Context, list func() ([]Running, error), grace, wait time.Duration) error {
	return EndUntil(ctx, list, Word{}, grace, wait)
}

// Word is what [EndUntil]'s caller knows of its processes beside the listings.
type Word struct {
	// Gone closes on the kernel's word that nothing is left: a child subreaper's
	// wait answers ECHILD once nothing descends from it, and any process's once
	// its own children are gone. Nil leaves it to the listings.
	Gone <-chan struct{}
	// Near, where it is not nil, lists some of what list does in far less time
	// ([Children]): asked before each listing of the kill, for a process that has
	// started the next and exited by the time the whole table is read.
	Near func() ([]Running, error)
	// Still, where it is not nil, is told once what is there wait after the
	// first SIGKILL, when EndUntil goes on.
	Still func(error)
}

// EndUntil is [End] for a caller with the kernel's [Word] that nothing is left.
// Until it comes, empty listings end nothing, since a process can fork and exit
// faster than a listing reads the table, and neither does wait: while a process
// is found that was sent no SIGKILL yet, EndUntil goes on killing.
//
// WAIT ENDS IT ONLY BESIDE WHAT NO KILL CAN END, and the error names it: every
// process left was sent SIGKILL and is still there, or refused it at each pass,
// and none was found for wait that was not there before. The first starts
// nothing more: a fork fails in a process with a SIGKILL pending, which is why
// it is safe to leave. The second is another user's, and staying would end it no
// sooner; it has a wait of its own first, since a child of sudo refuses until it
// has become the user its command runs as.
func EndUntil(ctx context.Context, list func() ([]Running, error), word Word, grace, wait time.Duration) error {
	return end(ctx, ending{list: list, send: Running.Signal, alive: Running.Alive, word: word}, grace, wait)
}

// end is [EndUntil] with how a signal is sent handed in.
func end(ctx context.Context, e ending, grace, wait time.Duration) error {
	e.told, e.sent, e.killed = map[Running]bool{}, map[Running]bool{}, map[Running]error{}
	tick := time.NewTicker(endScan)
	defer tick.Stop()
	if grace > 0 {
		over := time.NewTimer(grace)
		defer over.Stop()
		for asked, waiting := false, true; waiting; {
			if !asked {
				asked = e.ask()
			}
			if e.pass() && e.over() {
				return nil
			}
			select {
			case <-ctx.Done():
				waiting = false
			case <-over.C:
				waiting = false
			case <-tick.C:
			}
		}
	}
	clear(e.told)
	began, said := time.Now(), false
	for !e.pass(syscall.SIGKILL) || !e.over() {
		if time.Since(began) >= wait {
			if e.word.Gone == nil || e.held(wait) {
				return e.still(wait)
			}
			if !said && e.word.Still != nil {
				e.word.Still(e.still(wait))
			}
			said = true
		}
		<-tick.C
		// Sent again: a process is listed until it has gone, and the kernel
		// takes a second SIGKILL as the first.
		clear(e.told)
	}
	return nil
}

// ending is one [End] under way.
type ending struct {
	list  func() ([]Running, error)
	send  func(Running, os.Signal) error
	alive func(Running) (bool, error)
	word  Word
	// told is who the signals of this pass have been sent to.
	told map[Running]bool
	// sent is who any signal has been sent to. One is left until it has exited,
	// listed or not: a process the kernel is taking down loses its environment
	// before it is gone, and its files after that.
	sent map[Running]bool
	// killed is who was sent SIGKILL, nil, or refused it, with the refusal.
	killed map[Running]error
	// newest is when a process was last found that no SIGKILL had been tried on,
	// one gone by the time it was sent included, or took one it had refused.
	newest time.Time
	// left is whom the last listing named, and err why the last pass could not
	// list or signal.
	left []Running
	err  error
}

// ask sends SIGTERM to every process listed, and reports whether there was one.
func (e *ending) ask() bool {
	procs, err := e.list()
	for _, p := range procs {
		e.told[p], e.sent[p] = true, true
		for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGCONT} {
			if e.send(p, sig) != nil {
				// Gone, or refused: the kill after the grace says which.
				break
			}
		}
	}
	return err == nil && len(procs) > 0
}

// pass signals every process listed and not yet told, and lists again at once
// while that finds one, for up to [endScan]: something is forking, and a pause
// is its next child. True once two listings in a row named nothing.
func (e *ending) pass(signals ...os.Signal) bool {
	until := time.Now().Add(endScan)
	for empty := 0; empty < 2; {
		fresh := false
		if e.word.Near != nil && len(signals) > 0 {
			// Its failure is no news: the whole listing says what is there.
			near, _ := e.word.Near()
			fresh = e.tell(near, signals)
		}
		procs, err := e.remaining()
		if e.err, e.left = err, procs; err != nil {
			return false
		}
		if len(procs) == 0 {
			empty++
			continue
		}
		empty = 0
		if !e.tell(procs, signals) && !fresh || time.Now().After(until) {
			return false
		}
	}
	return true
}

// tell sends signals to each of procs not yet told, and reports whether there
// was one.
func (e *ending) tell(procs []Running, signals []os.Signal) bool {
	fresh := false
	for _, p := range procs {
		if e.told[p] {
			continue
		}
		fresh, e.told[p] = true, true
		for _, sig := range signals {
			e.sent[p] = true
			err := e.send(p, sig)
			refused := errors.Is(err, fs.ErrPermission)
			if before, tried := e.killed[p]; !tried || before != nil && !refused {
				e.newest = time.Now()
			}
			switch {
			case err == nil || refused:
				e.killed[p] = err
			case !errors.Is(err, ErrEnded):
				e.err = errors.Join(e.err, err)
			}
		}
	}
	return fresh
}

// over reports whether the caller's word, where it has one, has come.
func (e *ending) over() bool {
	if e.word.Gone == nil {
		return true
	}
	select {
	case <-e.word.Gone:
		return true
	default:
		return false
	}
}

// held reports whether everything left is past ending: each was sent SIGKILL or
// refused it, and nothing new to send it to was found for wait.
func (e *ending) held(wait time.Duration) bool {
	if e.err != nil || len(e.left) == 0 || time.Since(e.newest) < wait {
		return false
	}
	return !slices.ContainsFunc(e.left, func(p Running) bool {
		_, tried := e.killed[p]
		return !tried
	})
}

// still says what is there wait after the first SIGKILL, and why where that is
// known.
func (e *ending) still(wait time.Duration) error {
	switch {
	case len(e.left) == 0 && e.err != nil:
		return fmt.Errorf("procgroup: what is still there %v after SIGKILL could not be listed: %w", wait, e.err)
	case len(e.left) == 0:
		return fmt.Errorf("procgroup: a process is still there %v after SIGKILL, though no listing names it", wait)
	}
	unended := &LeftError{Wait: wait, Err: e.err}
	why := "each was gone by its signal: something goes on starting the next"
	for _, p := range e.left {
		refusal, tried := e.killed[p]
		left := Left{Running: p, Sent: tried && refusal == nil, Refused: refusal != nil}
		if proc, found, err := Inspect(p.PID); err == nil && found && proc.Start == p.Start {
			left.Program = proc.Program
		}
		if left.Sent {
			why = "the kernel has not taken them yet"
		}
		unended.Left = append(unended.Left, left)
		unended.Err = cmp.Or(unended.Err, refusal)
	}
	unended.Err = cmp.Or(unended.Err, errors.New(why))
	return unended
}

// LeftError is what was still running Wait after its first SIGKILL, and why.
type LeftError struct {
	Left []Left
	Wait time.Duration
	Err  error
}

func (e *LeftError) Error() string {
	return fmt.Sprintf("procgroup: %d processes are still there %v after SIGKILL (%s): %v",
		len(e.Left), e.Wait, NameLeft(e.Left), e.Err)
}

func (e *LeftError) Unwrap() error { return e.Err }

// Left is one process [End] or [EndUntil] left running.
type Left struct {
	Running
	// Program is [Process.Program], "" where it was gone by then.
	Program string
	// Sent is that it was sent SIGKILL, and Refused that it refused it. Neither
	// is one listed that was gone before its signal, or that could not be asked,
	// which [End] alone leaves.
	Sent, Refused bool
}

// namedLeft is how many processes [NameLeft] names: enough to look one up, in a
// line a person reads.
const namedLeft = 10

// NameLeft names the first of left, for a line a person reads. Every word is
// quoted and cut: a process names itself, and a list read back from a file a
// job can write is the job's.
func NameLeft(left []Left) string {
	named := make([]string, 0, namedLeft)
	for _, p := range left[:min(len(left), namedLeft)] {
		how := "sent no SIGKILL"
		switch {
		case p.Refused:
			how = "refused SIGKILL"
		case p.Sent:
			how = "was sent SIGKILL"
		}
		named = append(named, fmt.Sprintf("pid %d %.64q, started %.64q, %s", p.PID, p.Program, p.Start, how))
	}
	return strings.Join(named, "; ")
}

// remaining is who is listed, and who was signalled and has not exited.
func (e *ending) remaining() ([]Running, error) {
	procs, err := e.list()
	if err != nil {
		return nil, err
	}
	for p := range e.sent {
		if slices.Contains(procs, p) {
			continue
		}
		alive, err := e.alive(p)
		if err != nil {
			return nil, err
		}
		if !alive {
			delete(e.sent, p)
			delete(e.killed, p)
			continue
		}
		procs = append(procs, p)
	}
	return procs, nil
}

// scanned is one reading of the whole process table: every process by pid.
type scanned map[int]Process

// scanTries bounds how often [procTable.scan] lists /proc, and how often macOS
// reads its table ([settle]). A listing after the first reads only what is new
// to it, about a readdir of /proc, so a tree forking every few milliseconds
// settles by the second or third; the bound is for a /proc that hides other
// users' entries, where a parent is never read.
const scanTries = 5

// scan reads every process's record, then lists /proc again and reads what
// that names for the first time, and each process whose parent the table
// lacks, until a listing adds nothing. A process born while the table is read
// (forked, its parent gone before its record was read) appears in the next
// listing, and a child read before its parent exited names a parent the table
// does not hold, until it is read again under its new one. An entry that
// cannot be read is left out: it is another user's.
func (t procTable) scan() (scanned, error) {
	procs, read := scanned{}, map[int]bool{}
	for range scanTries {
		names, err := t.list()
		if err != nil {
			return nil, fmt.Errorf("listing /proc: %w", err)
		}
		var todo []int
		for _, name := range names {
			if pid, err := strconv.Atoi(name); err == nil && pid > 0 && !read[pid] {
				todo = append(todo, pid)
			}
		}
		for pid, p := range procs {
			if _, held := procs[p.Parent]; !held && p.Parent > 0 {
				todo = append(todo, pid)
			}
		}
		if len(todo) == 0 {
			break
		}
		for _, pid := range todo {
			read[pid] = true
			proc, found, err := t.inspect(pid)
			if errors.Is(err, fs.ErrPermission) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if found {
				procs[pid] = proc
			} else {
				delete(procs, pid)
			}
		}
	}
	return procs, nil
}

// with is every pid of roots and all that descend from them.
func (s scanned) with(roots map[int]bool) map[int]bool {
	children := map[int][]int{}
	for pid, p := range s {
		children[p.Parent] = append(children[p.Parent], pid)
	}
	all := maps.Clone(roots)
	todo := slices.Collect(maps.Keys(roots))
	for len(todo) > 0 {
		pid := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, child := range children[pid] {
			if !all[child] {
				all[child] = true
				todo = append(todo, child)
			}
		}
	}
	return all
}

// living is the processes of pids that have not exited, by pid.
func (s scanned) living(pids map[int]bool) []Running {
	var out []Running
	for _, pid := range slices.Sorted(maps.Keys(pids)) {
		if p, found := s[pid]; found && !p.Zombie && addressable(pid) {
			out = append(out, Running{PID: pid, Start: p.Start})
		}
	}
	return out
}

// under is [Under] on this table.
func (t procTable) under(root Running) ([]Running, error) {
	procs, err := t.scan()
	if err != nil {
		return nil, err
	}
	if p, found := procs[root.PID]; !found || p.Start != root.Start {
		return nil, nil
	}
	all := procs.with(map[int]bool{root.PID: true})
	delete(all, root.PID)
	return procs.living(all), nil
}

// withEnv is [WithEnv] on this table.
func (t procTable) withEnv(entry string) ([]Running, error) {
	want, err := newEnvEntry(entry)
	if err != nil {
		return nil, err
	}
	procs, err := t.scan()
	if err != nil {
		return nil, err
	}
	roots := map[int]bool{}
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if p.Zombie {
			continue
		}
		raw, err := t.startedWith(pid, until)
		if err != nil {
			// Another user's, one that forbids reading it, or one that has
			// just ended: never one this caller can tell is its own.
			continue
		}
		if want.in(strings.Split(string(raw), "\x00")) {
			roots[pid] = true
		}
	}
	return procs.living(procs.with(roots)), nil
}

// execWait is how long one listing waits, in all, for processes the kernel is
// starting a program in. That takes it well under a millisecond, and the bound
// is for one held up reading the program from a disk that does not answer.
const execWait = time.Second

// startedWith is the environment pid was started with. Between an execve's
// taking the old program's memory and its setting out the new one's, /proc
// gives an empty one, so an empty one is read again until the process's own
// record says that it is, or until.
func (t procTable) startedWith(pid int, until time.Time) ([]byte, error) {
	for {
		raw, err := t.environ(pid)
		if err != nil || len(raw) > 0 {
			return raw, err
		}
		line, found, err := t.record(pid)
		if err != nil || !found || startedWithNothing(string(line)) || time.Now().After(until) {
			return nil, err
		}
		time.Sleep(time.Millisecond)
	}
}
