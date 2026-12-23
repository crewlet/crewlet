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
	"syscall"
	"time"
)

// Running is one living process, named by its pid AND its start time, so a
// signal reaches that process and never a later one given its pid.
type Running struct {
	PID   int
	Start StartTime
}

// Hidden is the start of a child of this process whose record /proc keeps from
// it: another user's, or one that forbids reading it, where /proc is mounted with
// hidepid (a systemd unit's ProtectProc). Its pid names it alone for as long as
// the kernel lists it as a child, since a pid is given out again only once its
// parent has waited on it. [Children] and [Descendants] alone name one so.
const Hidden StartTime = "hidden"

// Listed is one process below this one, and the pid of its parent as it was read.
type Listed struct {
	Running
	Parent int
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
	if running, err := r.Alive(); err != nil {
		return err
	} else if !running {
		return fmt.Errorf("%w: pid %d", ErrEnded, r.PID)
	}
	if err := held.Signal(sig); errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("%w: pid %d", ErrEnded, r.PID)
	} else if err != nil {
		return fmt.Errorf("procgroup: signalling pid %d: %w", r.PID, err)
	}
	return nil
}

// Alive reports whether the process r names is still running. One [Hidden] is
// while it is a child of this process that /proc hides.
func (r Running) Alive() (bool, error) {
	if r.Start == Hidden {
		hidden, err := hides(r.PID)
		if err != nil {
			return false, fmt.Errorf("procgroup: asking whether pid %d is this process's child: %w", r.PID, err)
		}
		return hidden, nil
	}
	proc, found, err := Inspect(r.PID)
	if err != nil {
		return false, fmt.Errorf("procgroup: reading the kernel's record of pid %d: %w", r.PID, err)
	}
	return found && !proc.Zombie && proc.Start == r.Start, nil
}

// endScan is how often [End] lists what is left. A listing reads every process's
// record, a few milliseconds on a busy host, so this keeps it to a small share
// of a core over the seconds a grace lasts; past those [ending.rest] does.
const endScan = 50 * time.Millisecond

// End ends every process list names, and every one it names later, as the
// package doc says: SIGTERM to each of the first listing alone, then, grace
// later, SIGKILL to each, until two listings in a row are empty. Each is
// continued after its SIGTERM, since a stopped one never runs to act on it.
//
// A zero grace sends SIGKILL alone and continues nothing. ctx's end ends the
// grace, never the kill. An error is what the kernel had not taken wait after
// the first SIGKILL, a [LeftError].
func End(ctx context.Context, list func() ([]Running, error), grace, wait time.Duration) error {
	return EndUntil(ctx, func() ([]Listed, error) {
		procs, err := list()
		listed := make([]Listed, len(procs))
		for i, p := range procs {
			listed[i].Running = p
		}
		return listed, err
	}, Word{}, grace, wait)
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
	Near func() ([]Listed, error)
	// Still, where it is not nil, is told once what is there wait after the
	// first SIGKILL, when EndUntil goes on.
	Still func(error)
	// Refused, where it is not nil, is told once who refused SIGKILL, at the
	// first pass where one did: a caller that is itself ended before EndUntil is
	// has no other word of them.
	Refused func([]Left)
}

// EndUntil is [End] for a caller with the kernel's [Word] that nothing is left.
// Until it comes, empty listings end nothing, since a process can fork and exit
// faster than a listing reads the table, and wait after the first SIGKILL is no
// end either. What does end it, with a [LeftError], is one of two:
//
//   - for wait nothing new was found: what is left was sent SIGKILL and can start
//     nothing more, refused it at every pass, or is named by no listing;
//   - one has refused it for wait, and will for good, so something is left
//     whatever else is ended. Then only what is not that one's, and can be
//     killed, still holds it ([ending.held]), for [refusedWaits] at most.
func EndUntil(ctx context.Context, list func() ([]Listed, error), word Word, grace, wait time.Duration) error {
	return end(ctx, ending{list: list, send: Running.Signal, alive: Running.Alive, word: word}, grace, wait)
}

// refusedWaits is for how many waits [EndUntil] goes on where some process
// refuses SIGKILL all the while: a minute at the engine's five seconds. What such
// a one starts through another that exits at once has no parent that says so, and
// looks like a chain of the caller's own. A real chain is caught far sooner:
// 1.7 s was the slowest median measured, by whole listings alone.
const refusedWaits = 12

// end is [EndUntil] with how a signal is sent handed in.
func end(ctx context.Context, e ending, grace, wait time.Duration) error {
	e.wait, e.told, e.sent, e.theirs = wait, map[Running]bool{}, map[Running]bool{}, map[Running]bool{}
	e.killed, e.since = map[Running]error{}, map[Running]time.Time{}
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
	e.newest = began
	for !e.pass(syscall.SIGKILL) || !e.over() {
		if e.word.Refused != nil {
			if refused := e.refusers(); len(refused) > 0 {
				e.word.Refused(refused)
				e.word.Refused = nil
			}
		}
		past := time.Since(began) >= wait
		if past && (e.word.Gone == nil || e.held()) {
			return e.still()
		}
		if past && !said && e.word.Still != nil {
			e.word.Still(e.still())
		}
		said = past
		e.rest(tick.C, past)
		// Sent again: a process is listed until it has gone, and the kernel
		// takes a second SIGKILL as the first.
		clear(e.told)
	}
	return nil
}

// ending is one [End] under way.
type ending struct {
	list  func() ([]Listed, error)
	send  func(Running, os.Signal) error
	alive func(Running) (bool, error)
	word  Word
	wait  time.Duration
	// told is who the signals of this pass have been sent to.
	told map[Running]bool
	// sent is who any signal has been sent to. One is left until it has exited,
	// listed or not: a process the kernel is taking down loses its environment
	// before it is gone, and its files after that.
	sent map[Running]bool
	// killed is who was sent SIGKILL, nil, or refused it, with the refusal, and
	// since when it was first tried, or first taken by one that had refused it.
	killed map[Running]error
	since  map[Running]time.Time
	// newest is the latest of since, one gone since then included.
	newest time.Time
	// theirs is who was seen below one given up on ([ending.givenUp]), and
	// evaded when one that was not was last found and gone by its SIGKILL.
	theirs map[Running]bool
	evaded time.Time
	// refused is when a SIGKILL was last refused, and refusing since when that
	// has been so, with no wait between that no pass found one in.
	refused, refusing time.Time
	// left is whom the last listing named, and err why the last pass could not
	// list or signal.
	left []Listed
	err  error
	// began is when the last pass did, and took how long it lasted.
	began time.Time
	took  time.Duration
}

// ask sends SIGTERM to every process listed, and reports whether there was one.
func (e *ending) ask() bool {
	procs, err := e.list()
	for _, p := range procs {
		e.told[p.Running], e.sent[p.Running] = true, true
		for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGCONT} {
			if e.send(p.Running, sig) != nil {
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
	e.began, e.err = time.Now(), nil
	defer func() { e.took = time.Since(e.began) }()
	for empty := 0; empty < 2; {
		fresh := e.near(signals)
		procs, err := e.remaining()
		if e.left = procs; err != nil {
			e.err = errors.Join(e.err, err)
			return false
		}
		if len(procs) == 0 {
			empty++
			continue
		}
		empty = 0
		e.claim(procs)
		if !e.tell(procs, signals) && !fresh || time.Since(e.began) > endScan {
			return false
		}
	}
	return true
}

// near is [ending.tell] for what the fast listing names, where there is one and
// this is the kill.
func (e *ending) near(signals []os.Signal) bool {
	if e.word.Near == nil || len(signals) == 0 {
		return false
	}
	// Its failure is no news: the whole listing says what is there.
	procs, _ := e.word.Near()
	return e.tell(procs, signals)
}

// rest waits for the next pass: a tick, and past the bound for as long as the
// last pass took, since a job may go on forking for good, and on a host where
// the table takes longer to read than a tick that would hold a core for as long.
// The fast listing is asked at each tick all the same: it is cheap, and it is
// what catches a chain.
func (e *ending) rest(tick <-chan time.Time, past bool) {
	for until := time.Now().Add(e.took); ; e.near([]os.Signal{syscall.SIGKILL}) {
		<-tick
		if !past || !time.Now().Before(until) || e.over() {
			return
		}
	}
}

// tell sends signals to each of procs not yet told, and reports whether there
// was one.
func (e *ending) tell(procs []Listed, signals []os.Signal) bool {
	fresh := false
	for _, listed := range procs {
		p := listed.Running
		if e.told[p] {
			continue
		}
		fresh, e.told[p] = true, true
		for _, sig := range signals {
			e.sent[p] = true
			err := e.send(p, sig)
			if _, tried := e.since[p]; !tried || e.killed[p] != nil && err == nil {
				e.newest = time.Now()
				e.since[p] = e.newest
				if errors.Is(err, ErrEnded) && !e.theirs[p] {
					e.evaded = e.newest
				}
			}
			switch {
			case err == nil:
				e.killed[p] = nil
			case errors.Is(err, fs.ErrPermission):
				e.killed[p], e.refused = err, time.Now()
				if e.refusing.IsZero() {
					e.refusing = e.refused
				}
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

// past reports whether at is wait ago or more.
func (e *ending) past(at time.Time) bool { return time.Since(at) >= e.wait }

// givenUp reports whether p has refused SIGKILL for wait. Not before: a child of
// sudo refuses until it has become the user its command runs as.
func (e *ending) givenUp(p Running) bool { return e.killed[p] != nil && e.past(e.since[p]) }

// claim adds to theirs whatever of procs is below one given up on. An orphan
// names this process as its parent, so what was started through one that exited
// between two listings is not known by it.
func (e *ending) claim(procs []Listed) {
	below := map[int]bool{}
	for _, p := range procs {
		if e.theirs[p.Running] || e.givenUp(p.Running) {
			below[p.PID] = true
		}
	}
	for grew := len(below) > 0; grew; {
		grew = false
		for _, p := range procs {
			if below[p.Parent] && !below[p.PID] {
				grew, below[p.PID], e.theirs[p.Running] = true, true, true
			}
		}
	}
}

// held reports whether staying would end nothing more: for wait nothing new was
// found, or one is given up on and all that is left beside it is its own,
// refuses too, or was sent SIGKILL wait ago. A chain is none of these: each of
// its processes is new and gone by its signal, until one takes it and ends it.
// Where some process has refused for [refusedWaits] nothing holds it.
func (e *ending) held() bool {
	if e.refused.Before(e.began) && e.past(e.refused) {
		e.refusing = time.Time{}
	}
	if e.past(e.newest) || !e.refusing.IsZero() && time.Since(e.refusing) >= refusedWaits*e.wait {
		return true
	}
	givenUp := func(p Listed) bool { return e.givenUp(p.Running) }
	holds := func(p Listed) bool {
		return e.killed[p.Running] == nil && !e.theirs[p.Running] && !e.past(e.since[p.Running])
	}
	return e.past(e.evaded) && slices.ContainsFunc(e.left, givenUp) && !slices.ContainsFunc(e.left, holds)
}

// still is what is there wait after the first SIGKILL.
func (e *ending) still() error { return &LeftError{Left: e.named(), Wait: e.wait, Err: e.err} }

// refusers is who of what is left refused SIGKILL.
func (e *ending) refusers() []Left {
	return slices.DeleteFunc(e.named(), func(p Left) bool { return !p.Refused })
}

// named is what is left, for a person.
func (e *ending) named() []Left {
	named := make([]Left, 0, len(e.left))
	for _, p := range e.left {
		refusal, tried := e.killed[p.Running]
		left := Left{Running: p.Running, Sent: tried && refusal == nil, Refused: refusal != nil}
		if proc, found, err := Inspect(p.PID); err == nil && found && proc.Start == p.Start {
			left.Program = proc.Program
		}
		named = append(named, left)
	}
	return named
}

// LeftError is what was still running Wait after its first SIGKILL. No Left is
// something the kernel says is there and no listing named; Err, where it is not
// nil, is why one could not be read or a signal not be sent.
type LeftError struct {
	Left []Left
	Wait time.Duration
	Err  error
}

func (e *LeftError) Error() string {
	said := fmt.Sprintf("procgroup: %d processes are still there %v after SIGKILL: %s", len(e.Left), e.Wait, NameLeft(e.Left))
	if len(e.Left) == 0 {
		said = fmt.Sprintf("procgroup: a process is still there %v after SIGKILL, though no listing names it", e.Wait)
	}
	if e.Err != nil {
		said += ": " + e.Err.Error()
	}
	return said
}

func (e *LeftError) Unwrap() error { return e.Err }

// Left is one process [End] or [EndUntil] left running.
type Left struct {
	Running
	// Program is [Process.Program], "" where it was gone by then or is [Hidden].
	Program string
	// Sent is that it was sent SIGKILL, and Refused that it refused it. Neither
	// is one listed that was gone before its signal, or that could not be asked.
	Sent, Refused bool
}

// namedLeft is how many processes [NameLeft] names: enough to look one up, in a
// line a person reads.
const namedLeft = 10

// NameLeft names the first of left, each with its own reason, for a line a
// person reads. Every word is quoted and cut: a process names itself, and a list
// read back from a file a job can write is the job's.
func NameLeft(left []Left) string {
	named := make([]string, 0, namedLeft)
	for _, p := range left[:min(len(left), namedLeft)] {
		who := fmt.Sprintf("pid %d %.64q, started %.64q", p.PID, p.Program, p.Start)
		if p.Start == Hidden {
			who = fmt.Sprintf("pid %d, whose record /proc hides", p.PID)
		}
		how := "was sent no SIGKILL"
		switch {
		case p.Refused:
			how = "refused SIGKILL"
		case p.Sent:
			how = "was sent SIGKILL"
		}
		named = append(named, who+", "+how)
	}
	return strings.Join(named, "; ")
}

// remaining is who is listed, and who was signalled and has not exited.
func (e *ending) remaining() ([]Listed, error) {
	procs, err := e.list()
	if err != nil {
		return nil, err
	}
	named := make(map[int]Running, len(procs))
	for _, p := range procs {
		named[p.PID] = p.Running
	}
	for p := range e.sent {
		now, reused := named[p.PID]
		if now == p {
			continue
		}
		alive, err := e.alive(p)
		// Hidden by now (hidepid=1), it is another user's: named as such where it
		// is listed so, and else still there, refusing whatever it is sent.
		hidden := errors.Is(err, fs.ErrPermission)
		if err != nil && !hidden {
			return nil, err
		}
		if !alive && !hidden || reused {
			delete(e.sent, p)
			delete(e.killed, p)
			delete(e.since, p)
			delete(e.theirs, p)
			continue
		}
		procs = append(procs, Listed{Running: p})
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

// held is the pids of procs that the table holds, each the process named.
func (s scanned) held(procs map[Running]bool) map[int]bool {
	pids := map[int]bool{}
	for p := range procs {
		if s[p.PID].Start == p.Start {
			pids[p.PID] = true
		}
	}
	return pids
}

// without is the living of pids but beside's, once it has added those of spared
// to beside.
func (s scanned) without(pids, spared map[int]bool, beside map[Running]bool) []Running {
	for _, p := range s.living(spared) {
		beside[p] = true
	}
	return slices.DeleteFunc(s.living(pids), func(p Running) bool { return beside[p] })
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

// hides reports whether pid is a child of this process whose record the table
// does not give. THE RECORD FIRST, then the list: a child that ended is off the
// list once it is waited on, so one named after its record was missing is there.
func (t procTable) hides(pid int) (bool, error) {
	if _, found, err := t.inspect(pid); found || err != nil && !errors.Is(err, fs.ErrPermission) {
		return false, err
	}
	children, err := t.children()
	return slices.Contains(children, pid), err
}

// own is [Children] on this table.
func (t procTable) own() ([]Listed, error) {
	pids, err := t.children()
	if err != nil {
		return nil, fmt.Errorf("listing this process's children: %w", err)
	}
	var out []Listed
	for _, pid := range pids {
		if !addressable(pid) {
			continue
		}
		p, found, err := t.inspect(pid)
		switch {
		case err != nil && !errors.Is(err, fs.ErrPermission):
			return nil, fmt.Errorf("reading the kernel's record of pid %d: %w", pid, err)
		case err != nil || !found:
			hidden, err := t.hides(pid)
			if err != nil {
				return nil, fmt.Errorf("asking whether pid %d is this process's child: %w", pid, err)
			}
			if !hidden {
				continue
			}
			p.Start = Hidden
		case p.Zombie || p.Parent != t.self:
			// Exited, or waited on since the list was read, and its pid given to a
			// process that is none of this one's.
			continue
		}
		out = append(out, Listed{Running: Running{PID: pid, Start: p.Start}, Parent: t.self})
	}
	return out, nil
}

// descendants is [Descendants] on this table.
func (t procTable) descendants() ([]Listed, error) {
	before, err := t.own()
	if err != nil {
		return nil, err
	}
	procs, err := t.scan()
	if err != nil {
		return nil, err
	}
	out, err := t.own()
	if err != nil {
		return nil, err
	}
	roots := map[int]bool{t.self: true}
	for _, p := range out {
		// What a hidden child started names it. HIDDEN ON BOTH SIDES of the
		// table's reading: in between, its pid was no stranger's.
		if p.Start == Hidden && slices.Contains(before, p) {
			roots[p.PID] = true
		}
	}
	below := procs.with(roots)
	delete(below, t.self)
	for _, p := range out {
		delete(below, p.PID)
	}
	for _, p := range procs.living(below) {
		out = append(out, Listed{Running: p, Parent: procs[p.PID].Parent})
	}
	return out, nil
}

// withEnv is [WithEnv] on this table.
func (t procTable) withEnv(entry string) ([]Running, error) {
	procs, roots, err := t.startedIn(entry)
	return procs.living(procs.with(roots)), err
}

// withEnvBeside is [WithEnvBeside] on this table.
func (t procTable) withEnvBeside(entry string, beside map[Running]bool) ([]Running, error) {
	procs, roots, err := t.startedIn(entry)
	return procs.without(procs.with(roots), procs.with(procs.held(beside)), beside), err
}

// startedIn is the table, and the pids of what was started with entry.
func (t procTable) startedIn(entry string) (procs scanned, roots map[int]bool, err error) {
	want, err := newEnvEntry(entry)
	if err != nil {
		return nil, nil, err
	}
	procs, err = t.scan()
	if err != nil {
		return nil, nil, err
	}
	roots = map[int]bool{}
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
	return procs, roots, nil
}

// marked is [processes.marked] on this table.
func (t procTable) marked(name string, values map[string]bool) (scanned, map[int]string, error) {
	procs, err := t.scan()
	if err != nil {
		return nil, nil, err
	}
	marked := map[int]string{}
	until := time.Now().Add(execWait)
	for pid, p := range procs {
		if p.Zombie {
			continue // Its environment went first: its parent's it is.
		}
		raw, err := t.startedWith(pid, until)
		if err != nil {
			continue // As in startedIn: never one this caller can tell is its own.
		}
		if value := valueIn(strings.Split(string(raw), "\x00"), name); values[value] {
			marked[pid] = value
		}
	}
	return procs, marked, nil
}

// cpu is the CPU time pid has had with what it has waited for, none of another
// user's, and false once it is gone.
func (t procTable) cpu(pid int) (time.Duration, bool, error) {
	hz, err := t.tickRate()
	if err != nil {
		return 0, false, err
	}
	raw, found, err := t.record(pid)
	if errors.Is(err, fs.ErrPermission) {
		return 0, true, nil
	}
	if err != nil || !found {
		return 0, false, err
	}
	_, ticks, err := parseProcCPU(string(raw))
	if err != nil {
		return 0, false, fmt.Errorf("/proc/%d/stat: %w", pid, err)
	}
	return counted(ticks, uint64(time.Second), hz), true, nil
}

// memory is the bytes pid holds but for copies of files: its own, and its share of
// what it holds with others (a file on a tmpfs among it), as the kernel adds them
// up over its pages. Where that sum is not to be had (a kernel before 5.4, or a
// process that forbids it), its own alone. One that has ended holds nothing.
func (t procTable) memory(pid int) (int64, error) {
	if raw, err := t.rollup(pid); err == nil {
		if n, told := rollupMemory(string(raw)); told {
			return n, nil
		}
	}
	raw, err := t.statm(pid)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoProcess) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pages, err := parseStatm(string(raw))
	if err != nil {
		return 0, fmt.Errorf("/proc/%d/statm: %w", pid, err)
	}
	return pages * t.page, nil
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
