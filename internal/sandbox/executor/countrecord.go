package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUNNER WHOSE STREAM SHOWS ITS REQUESTS ONLY ONCE ITS HARNESS EXITS is
// counted live off the harness's own record of the session, which shows each
// request as it is made (measured on each pinned release against a stand-in:
// Codex's rollout, Copilot's events.jsonl and Muse Code's session.jsonl, each
// within about a second of the request), and which its collection counts too,
// by the same rule ([recordCounted], [agentsRecorded]); Hermes's off its
// session store ([storeCounted]). Where the script finds the record as the run
// goes, it names it in [Paths.CountRecord], a pointer the count holds to the
// record's place before it reads a byte ([recordPlace]).

// CountRecord is where a run's script names its harness's own record of the
// session as it finds it ([recordCounted]): the record's path, then how many of
// its lines are earlier runs', each on a line of its own, written whole.
func (p Paths) CountRecord() string { return p.WorkDir() + "/count-record" }

// recordCounted is a harness whose run's stream shows its model requests only
// once the harness exits, while its own record of the session shows each one as
// it is made: its live count reads that record ([Runner.Count]).
type recordCounted interface {
	// liveRecord is the run's record as the box now names it, and how many of
	// its lines are earlier runs'; ok is false while it names none, or names
	// one its place refuses ([recordPlace.named]).
	liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (path string, skip int, ok bool, err error)

	// recordTally is a fresh count of the record's lines, the run's own, in its
	// collection's unit; ctx and box read what the count needs beside them.
	recordTally(ctx context.Context, box sandbox.Sandbox, paths Paths) (recordTally, error)
}

// threadsCounted is a [recordCounted] harness whose sub-agents' requests are in
// records of their own, none of them in the run's: its live count is the sum of
// them all, root the count of the run's own record.
type threadsCounted interface {
	recordCounted
	threadsCount(root *recordCount) boxCount
}

// agentsRecorded is a harness whose stream shows every step of its main agent
// and not every one of its sub-agents', and which records every request of the
// session in one file, its side calls among them. ITS STEPS are the stream's of
// the main agent and the record's of the sub-agents, or the stream's whole
// where that is larger, live ([agentsBeside]) and at its collection alike; ITS
// SPEND is the record's of every request ([recordSpender]).
type agentsRecorded interface {
	// agentRecord is the record: its tally's requests are the sub-agents' steps.
	agentRecord() recordCollected
}

// maxCount is one live count of a job off several counters ([countersKept]),
// its stream among them: the most requests any of them shows, and, where a
// counter holds what it cannot read, as many undecided as take the reading
// that may show the most to its most ([reachOf]). Each counter's part never
// goes down; the stream's is its reading's, which the watch holds from going
// down (internal/sandbox's capWatch).
type maxCount struct{ parts []boxCount }

// Sources implements [sandbox.Counter]: the stream, off the run's reading,
// and the counters, off the box.
func (*maxCount) Sources() (streamed, boxed bool) { return true, true }

// Read implements [sandbox.Counter]: every part is read beside the stream's
// count, and a part that failed fails the read, the others' count still
// standing.
func (m *maxCount) Read(ctx context.Context, box sandbox.Sandbox, stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	counts := make([]sandbox.RequestCount, 0, 1+len(m.parts))
	counts = append(counts, stream)
	var errs []error
	unarmed := false
	for _, p := range m.parts {
		c, err := p.Read(ctx, box)
		counts = append(counts, c)
		if err != nil {
			errs = append(errs, err)
		}
		// A FAILED READ does not say the counter never started.
		if a, ok := p.(armedCounter); ok && err == nil && !a.armed() {
			unarmed = true
		}
	}
	out := reachOf(counts...)
	// A COUNTER THAT NEVER STARTED while the stream shows a request may hide
	// every request it should have held: the run is not judged within its cap
	// ([armedCounter]).
	if unarmed && len(counts) > 0 && counts[0].Requests > 0 {
		out.Undecided = max(out.Undecided, 1)
	}
	return out, errors.Join(errs...)
}

// reachOf is counts read as one: the most requests any shows, undecided lines
// enough that requests and undecided together are the most any shows, and
// unread enough that the three together are ([sandbox.RequestCount.Unread]),
// unjudgeable where any is.
func reachOf(counts ...sandbox.RequestCount) sandbox.RequestCount {
	var out sandbox.RequestCount
	reach, unread := 0, 0
	for _, c := range counts {
		out.Requests = max(out.Requests, c.Requests)
		out.InFlight = max(out.InFlight, c.InFlight)
		out.Unjudgeable = out.Unjudgeable || c.Unjudgeable
		reach = max(reach, c.Requests+c.Undecided)
		unread = max(unread, c.Requests+c.Undecided+c.Unread)
	}
	out.Undecided, out.Unread = reach-out.Requests, unread-reach
	return out
}

// recordTally counts the requests the lines of a run's own record show, a line
// at a time, as [Decoder] counts its stream's.
type recordTally interface {
	Line(line []byte)
	Skipped(line LongLine)
	requests() int
	undecided() int
}

// recordSpender is a [recordTally] whose lines also state what each request
// spent, an agent's step or not, so the run is charged off the record
// ([chargedSpend]).
type recordSpender interface {
	recordSpend() recordSpend
}

// unmarkedTally is a [recordTally] that tells how many requests nothing in its
// record says are an agent's steps or are not: counted as none, since a run is
// never ended or failed on what its record leaves open, and logged.
type unmarkedTally interface{ unmarked() int }

// recordSpend is what a run's record says it spent: spend over requests, every
// one it holds, uncharged of them held with tokens it could not read, and unread
// lines that may each be a request it could not count at all. Neither is ever
// charged; together they are what the figure may leave out. failed is requests
// the record says were refused or lost, which requests leaves out and the
// harness's own total may not ([usageTotal.past]).
type recordSpend struct {
	spend                               runSpend
	requests, uncharged, unread, failed int
}

// recordPlace is where a harness keeps its record of a session: under root,
// depth directories down, in a file whose name matches name.
type recordPlace struct {
	root  string
	depth int
	name  *regexp.Regexp
}

// named reads the run's pointer ([Paths.CountRecord]) and holds it to the
// place: under the root at the depth, its parts clean, its name matching.
// ok is false for no pointer yet, and for one the place refuses: such a run is
// counted at its collection alone. A link in its place is read where it leads,
// as any home file is ([homeFiles]), which gives the run nothing: the record is
// its own to rewrite in place.
func (place recordPlace) named(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	raw, err := box.ReadFile(ctx, paths.CountRecord())
	if err != nil {
		return "", 0, false, fmt.Errorf("executor: reading the run's pointer to its record: %w", err)
	}
	fields := strings.SplitN(string(raw), "\n", 3)
	if len(fields) < 2 {
		return "", 0, false, nil
	}
	named, lines := fields[0], lineCount(fields[1])
	if lines < 0 || !place.holds(named) {
		return "", 0, false, nil
	}
	return named, lines, true, nil
}

// lineCount is s read as a count of lines, -1 for no count.
func lineCount(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// holds reports whether p is a file of the place: under the root at the
// place's depth, with no part that climbs, stays or names nothing (so a path
// that would clean to another), and named as the place's files are.
func (place recordPlace) holds(p string) bool {
	if !strings.HasPrefix(p, place.root+"/") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(p, place.root+"/"), "/")
	if len(parts) != place.depth+1 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return place.name.MatchString(parts[len(parts)-1])
}

// recordCount is one live count of a job off its harness's own record
// ([recordCounted]), read as [counter] reads a stream: only what grew, at most
// readBytes a read, never skipping, from the start again where the record
// shrank, the count never going down.
type recordCount struct {
	harness   recordCounted
	bound     int
	readBytes int64
	inFlight  int

	// path is the record once the run named one its place holds, and skip its
	// lines that are earlier runs'; the first named stands, so a pointer
	// written over later moves nothing.
	path  string
	skip  int
	lines streamLines
	seen  int
	rec   recordTally
	most  sandbox.RequestCount
	// mostSteps is the most steps the record's tally showed ([stepTally]),
	// held as most is: a tally started again where the record shrank shows
	// fewer until it has read them again, and the steps beside most are
	// those most counted, never the tally's of the moment.
	mostSteps int

	// earlier asks for the lines skipped to be tallied too, into before: what
	// the session's earlier runs recorded, which the collection alone reads.
	earlier bool
	before  recordTally
	// lost is the lines dropped for room ([streamLines.drop]) that there was
	// no room to read again whole and whose ends showed nothing: each undecided.
	lost int
	// rewoundFrom is where the record's place stood when a re-read that failed
	// rewound it ([streamLines.rewind]), 0 once a read that did not fail has
	// passed it ([recordCount.readPast]) or the record is read again from its
	// start ([recordCount.restart]); a read past it that failed leaves it.
	rewoundFrom int64
	// measured is what the count keeps besides its reader's buffers, as a
	// live count last measured it ([heldBytes]), and rereadRoom the bytes its
	// read may take to read a dropped line again ([spawnedHeldBytes]).
	measured, rereadRoom int
}

// Read implements [boxCount].
func (c *recordCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	return c.read(ctx, box, false)
}

// read is [recordCount.Read]; with end, the job is over, and a last line with
// no break is a line.
func (c *recordCount) read(ctx context.Context, box sandbox.Sandbox, end bool) (sandbox.RequestCount, error) {
	paths := PathsFor(box)
	if c.path == "" {
		named, skip, ok, err := c.harness.liveRecord(ctx, box, paths)
		if err != nil || !ok {
			return c.most, err
		}
		c.path, c.skip = named, skip
	}
	if c.rec == nil {
		if err := c.restart(ctx, box, paths); err != nil {
			return c.most, err
		}
	}
	body, size, err := box.OpenRange(ctx, c.path, c.lines.taken, c.readBytes)
	if err == nil && size < max(c.lines.taken, c.rewoundFrom) {
		// SHRUNK below what it held, a line read again included: the record was
		// written anew, and is read again from its start.
		_ = body.Close()
		if err = c.restart(ctx, box, paths); err == nil {
			body, size, err = box.OpenRange(ctx, c.path, 0, c.readBytes)
		}
	}
	if err != nil {
		return c.most, fmt.Errorf("executor: opening the run's record to count its requests: %w", err)
	}
	defer func() { _ = body.Close() }()
	err = c.lines.read(bufio.NewReaderSize(body, lineChunkBytes), end,
		func(line []byte) error {
			if t := c.next(); t != nil {
				t.Line(line)
			}
			return nil
		},
		func(n int64, head, tail []byte) error {
			t := c.next()
			if t == nil {
				return nil
			}
			// A LINE WITHIN THE BOUND reached here only dropped for room: read
			// again whole, it counts as every line does; with no room for
			// that, one its ends show nothing of may hide a request.
			dropped := n <= int64(c.bound)
			if dropped && n <= int64(c.rereadRoom-c.lines.kept()) {
				line, rerr := c.reread(ctx, box, c.lines.taken-n, n)
				if rerr != nil {
					// A RE-READ THAT FAILED leaves the line to the next read,
					// the record rewound to the line's start.
					c.seen--
					c.rewoundFrom = max(c.rewoundFrom, c.lines.taken)
					c.lines.rewind(n)
					return fmt.Errorf("executor: reading again a line of the run's record dropped for room: %w",
						rerr)
				}
				t.Line(bytes.TrimRight(line, "\r\n"))
				return nil
			}
			shown := t.requests() + t.undecided()
			t.Skipped(LongLine{Size: n, Bound: c.bound, Head: head, Tail: tail})
			if dropped && t.requests()+t.undecided() == shown {
				c.lost++
			}
			return nil
		})
	c.most = sandbox.RequestCount{
		Requests:  max(c.most.Requests, c.rec.requests()),
		InFlight:  c.inFlight,
		Undecided: max(c.most.Undecided, c.rec.undecided()+c.lost),
	}
	if t, ok := c.rec.(stepTally); ok {
		c.mostSteps = max(c.mostSteps, t.steps())
	}
	if err != nil {
		return c.most, fmt.Errorf("executor: reading the run's record to count its requests: %w", err)
	}
	if end {
		return c.most, c.oneVersion(body, size)
	}
	return c.most, nil
}

// reread is the n bytes of the record from off, read again.
func (c *recordCount) reread(ctx context.Context, box sandbox.Sandbox, off, n int64) ([]byte, error) {
	body, _, err := box.OpenRange(ctx, c.path, off, n)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	line := make([]byte, n)
	if _, err := io.ReadFull(body, line); err != nil {
		return nil, err
	}
	return line, nil
}

// readPast reports whether the record's place is past where a re-read that
// failed rewound it ([recordCount.rewoundFrom]), forgetting that place once it
// is: until then, the record's wait runs on ([spawnedWaitMost]).
func (c *recordCount) readPast() bool {
	if c.lines.taken < c.rewoundFrom {
		return false
	}
	c.rewoundFrom = 0
	return true
}

// steps is the most steps the record showed ([recordCount.mostSteps]), every
// request it counted for a tally that does not tell them apart.
func (c *recordCount) steps() int {
	if _, ok := c.rec.(stepTally); ok {
		return c.mostSteps
	}
	return c.most.Requests
}

// next is the tally the record's next line goes to: the run's own past the
// lines skipped, else the earlier runs', nil where nobody asked for theirs.
func (c *recordCount) next() recordTally {
	if c.seen++; c.seen > c.skip {
		return c.rec
	}
	return c.before
}

// oneVersion is nil where the collection's read of the record, from its start,
// stood for one version of it ([sandbox.ChangeOf]): read to the size its open
// found, and the file not cut or written over since. An append is no change,
// the record being one its harness only appends to. Otherwise
// [errRequestRecordChanged]: the count may join two versions of the record.
func (c *recordCount) oneVersion(body io.Reader, size int64) error {
	change, err := sandbox.ChangeOf(body)
	if err != nil {
		return fmt.Errorf("executor: telling whether the run's record (%s) changed while it was counted: %w",
			c.path, err)
	}
	if change == sandbox.FileChanged || c.lines.taken < size {
		return fmt.Errorf("executor: the run's record (%s) was %s while it was counted, %d of its %d byte(s) "+
			"read: %w", c.path, change, c.lines.taken, size, errRequestRecordChanged)
	}
	return nil
}

// errRequestRecordChanged is a run's record cut or written over while its
// collection counted it ([recordCount.oneVersion]).
var errRequestRecordChanged = errors.New("executor: a run's record changed while its requests were counted")

// recordCollected is a [recordCounted] harness whose collection counts its
// requests off the same record, read whole by the same rule, rather than off
// lines its script appends to its stream.
type recordCollected interface {
	recordCounted
	collectsFromRecord()
}

// collectedCount is what a harness counted off several records or counters
// shows once its job is over ([Runner.collectedRecords]).
type collectedCount struct {
	// count is the run's steps by the rule its live count reads them by.
	count sandbox.RequestCount
	// unmarked is the requests its record leaves open ([unmarkedTally]).
	unmarked int
	// unheld is why the run's cap was not held, "" where it was.
	unheld string
	// doubted is the most requests a counter knew of but could not count,
	// which the verdict names.
	doubted int
	// unread is why a record was not read whole, "" where each was: it changed
	// while it was read, or the box refused it ([refusedRecord]). Such a record
	// counts nothing and, under a cap, leaves the cap unheld.
	unread sandbox.WithheldReason
	// spent is what the record that states its requests' spend says, read
	// whole as one version ([recordSpender]): a figure of no requests where
	// it was not named or not read whole; nil for a harness with none.
	spent *recordSpend
	// before is what the same record says the session's earlier runs spent, its
	// lines from before the run began: nil where it was not named or not read
	// whole, which is no word that there were none.
	before *recordSpend
}

// collectedRecords is the requests a harness counted off several records or
// counters shows once its job is over ([countedBeside]): streamed, its
// stream's count, its record read whole ([agentsRecorded]) and each counter it
// keeps ([countersKept]).
func (r *Runner) collectedRecords(ctx context.Context, box sandbox.Sandbox, streamed sandbox.RequestCount,
	turnCap int) (collectedCount, error) {

	counts := []sandbox.RequestCount{streamed}
	var out collectedCount
	if ck, ok := r.harness.(countersKept); ok {
		for _, k := range ck.keptCounters() {
			c := r.keptCount(k)
			count, err := c.Read(ctx, box)
			if err != nil {
				return collectedCount{}, err
			}
			counts, out.doubted = append(counts, count), max(out.doubted, count.Undecided)
			if turnCap > 0 && !c.armed() && out.unheld == "" {
				out.unheld = k.unarmed(turnCap)
			}
		}
	}
	if ar, ok := r.harness.(agentsRecorded); ok {
		count, err := r.collectedAgents(ctx, box, ar.agentRecord(), &out)
		if unread := uncollected(err); unread != "" {
			out.unread = unread
			if turnCap > 0 && out.unheld == "" {
				out.unheld = uncountedCap(turnCap, unread)
			}
		} else if err != nil {
			return collectedCount{}, err
		}
		counts = append(counts, agentsCount(streamed, count))
	}
	// EVERY SUB-AGENT'S RECORD ([childrenBesideStream]): one that was not read
	// whole leaves the others' count standing, a lower bound, and the cap unheld.
	if cb, ok := r.harness.(childrenBesideStream); ok {
		count, err := r.childCounter(cb, math.MaxInt64).read(ctx, box, streamed, true)
		if unread := uncollected(err); unread != "" {
			out.unread = unread
			if turnCap > 0 && out.unheld == "" {
				out.unheld = uncountedCap(turnCap, unread)
			}
		} else if err != nil {
			return collectedCount{}, err
		}
		counts = append(counts, count)
	}
	out.count = reachOf(counts...)
	return out, nil
}

// collectedAgents reads record whole into out, its spend and what it leaves
// open, and returns its count of the sub-agents' steps, none where the read
// failed.
func (r *Runner) collectedAgents(ctx context.Context, box sandbox.Sandbox, record recordCollected,
	out *collectedCount) (sandbox.RequestCount, error) {

	c := &recordCount{harness: record, bound: r.lineBound, readBytes: math.MaxInt64, earlier: true,
		inFlight: r.harness.Events().InFlight()}
	count, err := c.read(ctx, box, true)
	tally := c.rec
	if tally == nil {
		// UNNAMED, the tally never started: whether it states spend is asked of a
		// fresh one, so a record that would is a figure of none.
		fresh, terr := record.recordTally(ctx, box, PathsFor(box))
		if terr != nil {
			return sandbox.RequestCount{}, terr
		}
		tally = fresh
	}
	spender, spends := tally.(recordSpender)
	if spends {
		out.spent = &recordSpend{}
	}
	if err != nil {
		return sandbox.RequestCount{}, err
	}
	if c.path == "" {
		return count, nil
	}
	if spends {
		spent := spender.recordSpend()
		out.spent = &spent
		if earlier, ok := c.before.(recordSpender); ok {
			before := earlier.recordSpend()
			out.before = &before
		}
	}
	if u, ok := tally.(unmarkedTally); ok {
		out.unmarked = u.unmarked()
	}
	return count, nil
}

// uncollected is why a record its collection read is not counted off, "" where
// err is nil or the box's own failure, which the collection asks again for.
func uncollected(err error) sandbox.WithheldReason {
	if errors.Is(err, errRequestRecordChanged) {
		return sandbox.WithheldChanged
	}
	return refusedRecord(err)
}

// uncountedCap is why a run's cap of turnCap was not held: the record its
// requests are counted off was not read whole, for reason.
func uncountedCap(turnCap int, reason sandbox.WithheldReason) string {
	what := "could not be read where the run left it"
	switch reason {
	case sandbox.WithheldChanged:
		what = "changed while it was counted"
	case sandbox.WithheldUnreached:
		what = "was not read before its script ended"
	}
	return uncountedCapWhat(turnCap, what)
}

// uncountedCapWhat is [uncountedCap]'s sentence for a record that said what
// it did: read whole, it cannot tell the steps ([grokUnmarkedWhat]).
func uncountedCapWhat(turnCap int, what string) string {
	return fmt.Sprintf("this run had a turn cap of %d agent steps, and its record of them %s, so its "+
		"steps were not counted", turnCap, what)
}

// chargedSpend is the run's spend: its record's where the record states one
// ([recordSpender]) showing at least the requests the stream does, which
// counts every request once, a compression's included; else the stream's,
// a lower bound, which is the whole of it for a harness with no such record.
// The record's figure REPLACES the stream's, never adds to it, the stream's
// requests being among the record's. gap is what the charge may leave out,
// for [spendGap.mark] to name.
func chargedSpend(streamed *runSpend, streamRequests int, record *recordSpend) (*runSpend, spendGap) {
	switch {
	case record == nil, record.requests == 0 && streamRequests == 0:
		return streamed, spendGap{}
	case record.requests < streamRequests:
		return streamed, spendGap{recordBehind: true, recorded: record.requests}
	}
	spent := record.spend
	return &spent, spendGap{uncharged: record.uncharged, unread: record.unread, charged: true}
}

// spendGap is what a run's charged spend may leave out: requests its record
// counted with tokens it could not read, lines that may be requests it could
// not read at all, or a record behind its stream, whose lower bound is charged
// instead. charged says the record's figure replaced the stream's.
type spendGap struct {
	uncharged, unread int
	recordBehind      bool
	recorded          int
	charged           bool
}

// mark is the run's [types.SpendGap] once the charge was made, of spent, and
// unread (why the record was not read whole), gap and why the stream's
// own. A record unread, missing or behind its stream leaves the stream's
// figure, a lower bound; one with lines or tokens it could not read is short
// too: each cut, or unknown where the charge is nothing. A record charged
// whole clears the stream's gap, its figure replacing the stream's; a stream
// whose own gap is unknown keeps it. Each case names its own reason, so the
// record, the alarm and the gap metric say it.
func (g spendGap) mark(spent *runSpend, unread sandbox.WithheldReason, gap types.SpendGap, why types.SpendGapWhy) (
	types.SpendGap, types.SpendGapWhy) {
	short := func(w types.SpendGapWhy) (types.SpendGap, types.SpendGapWhy) {
		if spent == nil {
			return types.SpendUnknown, w
		}
		return shortBy(*spent, w)
	}
	switch {
	case (unread != "" || g.recordBehind) && gap == types.SpendUnknown:
		return gap, why
	case unread == sandbox.WithheldChanged:
		return short(types.SpendWhyRecordChanged)
	case unread != "":
		return short(types.SpendWhyRecordRefused)
	case g.recordBehind && g.recorded == 0:
		return short(types.SpendWhyRecordMissing)
	case g.recordBehind:
		return short(types.SpendWhyRecordBehind)
	case g.charged && g.unread > 0:
		return short(types.SpendWhyRecordLineUnread)
	case g.charged && g.uncharged > 0:
		return short(types.SpendWhyRecordTokensUnread)
	case g.charged:
		return "", ""
	}
	return gap, why
}

// restart begins the reading at the record's first byte, with a fresh count.
func (c *recordCount) restart(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	rec, err := c.harness.recordTally(ctx, box, paths)
	if err != nil {
		return err
	}
	if c.earlier {
		if c.before, err = c.harness.recordTally(ctx, box, paths); err != nil {
			return err
		}
	}
	c.rec, c.seen, c.lost, c.rewoundFrom = rec, 0, 0, 0
	c.lines = streamLines{bound: c.bound, ends: true}
	return nil
}

// wrapped is a record line's ends as the line stands once a script wraps it
// into its stream, prefix before and suffix after it, held
// to the windows a stream line past its bound keeps ([skipHeadBytes],
// [skipTailBytes]): so a line the count skipped is judged on what the
// collection's decoder would see of the same line.
func wrapped(line LongLine, prefix, suffix string) LongLine {
	head := append([]byte(prefix), line.Head...)
	head = head[:min(len(head), skipHeadBytes)]
	tail := append(append([]byte{}, line.Tail...), suffix...)
	tail = tail[max(len(tail)-skipTailBytes, 0):]
	return LongLine{Size: line.Size + int64(len(prefix)+len(suffix)), Bound: line.Bound, Head: head, Tail: tail}
}
