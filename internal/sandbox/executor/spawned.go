package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// spawnedRecords is the sub-agents' records one live count follows: every one
// the run names, read by what grew. Each read lists their sizes in one box
// command ([spawnedSizes]) and reads only the records whose size moved from what
// was read of them, so its cost is the agents at work, not every agent the run
// ever started: a finished agent's count stands in the sum unread, and is read
// on from where it stood once its record grows again (an agent resumed). A
// record the listing does not name is read all the same, within
// [spawnedWaitMost] reads, each read that leaves it counting it as one it may
// hide. The collection reads every one.
type spawnedRecords struct {
	records []*recordCount
	follows map[string]bool
	// readAt is the read each record was last read at, reads how many reads
	// there have been: of the due records of one rank ([spawnedRecords.rank]),
	// the longest unread are read first. dueSince is the read each record has
	// been due since without a read that did not fail and passed where a
	// re-read that failed left it ([recordCount.readPast]), 0 while it is not.
	readAt   []int
	dueSince []int
	reads    int
	// rootSince is dueSince of the main record, which every read is due to read.
	rootSince int
	// absent marks a record a whole listing did not name whose last read
	// found no bytes: it is read after every other due record.
	absent []bool
	// heldBytes is [spawnedHeldBytes], or a test's own.
	heldBytes int
	// left is how many due records the latest read left unread, past its
	// [spawnedReadsMost] or its [spawnedHeldBytes]: each may hide requests the
	// count does not show. unjudged is whether it judged nothing
	// ([sandbox.RequestCount.Unjudgeable]).
	left     int
	unjudged bool
	// past is how many records the run named, at its latest naming, beyond
	// the [spawnedRecordsMost] the count follows live.
	past int
}

// spawnedRecordsMost is how many sub-agents' records a live count follows over
// a run's life, each a line of its every listing ([spawnedSizes]) and a tally
// the node holds: a bound on what a run that writes the names itself can cost
// its node, 4,096 being past any cap but one larger still. Each record a run
// names past it is counted as a request it may hide
// ([sandbox.RequestCount.Undecided]), so a cap the count and they pass together
// fails the run as one it could not judge; the collection counts every one.
const spawnedRecordsMost = 4096

// spawnedReadsMost is how many records one live read reads of those that grew,
// each one open of the box: a read past it leaves the rest to the next read, 2
// seconds on ([sandbox.Counter]), and counts each as a request it may hide
// ([sandbox.RequestCount.Unread]), so a record that waits read after read
// (one the listing does not name, behind as many named ones that grow) is
// never judged as holding none.
const spawnedReadsMost = 256

// spawnedOverdueReads is how many reads a due record waits before it is
// overdue, and spawnedOverdueShare how many of a read's [spawnedReadsMost] go
// to the overdue, the longest waiting first, after the record keeping the
// most. 4 is the reads the groups' own rotation takes, a read's 256 at a
// time, to read 1,024 due records: while no more are due, only a record they
// starve (one the listing does not name, behind 256 named ones that grow at
// every read) is overdue, and past that the overdue share serves the longest
// waiting of every kind. 64, a quarter, leaves the groups three quarters of
// each read.
const (
	spawnedOverdueReads = 4
	spawnedOverdueShare = 64
)

// spawnedWaitMost is the reads within which every due record is read, room
// allowing: overdue after [spawnedOverdueReads], then behind at most
// [spawnedRecordsMost] others, [spawnedOverdueShare] a read, 68 reads (about
// two minutes) in all. A record due longer makes the read unjudged
// ([sandbox.RequestCount.Unjudgeable]).
const spawnedWaitMost = spawnedOverdueReads + spawnedRecordsMost/spawnedOverdueShare

// spawnedHeldBytes bounds what a live count the watch judges keeps between
// reads, the line bound ([maxLineBytes]) and one read past it: each record's
// count, its tally's ids ([recordCount.measured]), its reader's buffers
// ([streamLines.kept]) and the count's bookkeeping of it
// ([spawnedRecords.booked]), a record named in a read charged from that read.
// Within a read a line read whole again is held in what is left of it, and
// the count may pass it by one record's tally growth, what the records named
// add, and what the record being read reads in it, up to 8 MiB
// ([recordReadBytes]), until its line is dropped; still past it once its lines
// are dropped, it is unjudged ([sandbox.RequestCount.Unjudgeable]). A record
// that cannot keep its ends ([lineEndsBytes]) is left unread, and where what
// no read frees leaves no room for those ends, the read is unjudged.
const spawnedHeldBytes = maxLineBytes + recordReadBytes

// followed reports whether the count follows path.
func (s *spawnedRecords) followed(path string) bool { return s.follows[path] }

// follow adds r to the records followed, false where the count follows as many
// as it may live; with end, the job is over, and every one is followed.
func (s *spawnedRecords) follow(r *recordCount, end bool) bool {
	if !end && len(s.records) >= spawnedRecordsMost {
		return false
	}
	if s.follows == nil {
		s.follows = map[string]bool{}
	}
	s.follows[r.path] = true
	r.measured = int(heldBytes(r)) - r.lines.kept()
	s.records = append(s.records, r)
	s.readAt, s.dueSince = append(s.readAt, 0), append(s.dueSince, 0)
	s.absent = append(s.absent, false)
	return true
}

// read is one read of the count: its main record root first (nil where the
// stream counts the main agent), then, once name has followed the records the
// run newly named, the records whose size moved since they were read and those
// the listing did not name, or every one with end, all within the count's
// budget ([spawnedHeldBytes]). A record that could not be read fails the read,
// which is judged on what could be read; one the box refused for what stands
// at its path ([refusedRecord]), which no later read would read, leaves the
// read unjudged.
func (s *spawnedRecords) read(ctx context.Context, box sandbox.Sandbox, end bool, root *recordCount,
	name func() error) error {
	s.reads, s.left, s.unjudged = s.reads+1, 0, false
	room := cmp.Or(s.heldBytes, spawnedHeldBytes)
	all := s.records
	if root != nil {
		if root.measured == 0 {
			root.measured = int(heldBytes(root)) - root.lines.kept()
		}
		all = append([]*recordCount{root}, all...)
	}
	book := s.booked()
	held := book
	for _, r := range all {
		held += r.lines.kept() + r.measured
	}
	var errs []error
	refused := false
	// fits reports whether r's read keeps the count within its room, every
	// line dropped to its ends where that is needed; freed is whether every
	// line is, as no read since has held one.
	freed := false
	fits := func(r *recordCount) bool {
		if end || held-r.lines.kept()+lineEndsBytes <= room {
			return true
		}
		if !freed {
			held, freed = s.dropLines(root, held), true
		}
		return held-r.lines.kept()+lineEndsBytes <= room
	}
	leftForRoom := false
	if root != nil {
		s.rootSince = cmp.Or(s.rootSince, s.reads)
		if fits(root) {
			err := s.readOne(ctx, box, root, end, &held, room)
			errs, freed, refused = append(errs, err), false, refused || refusedRecord(err) != ""
			if err == nil && root.readPast() {
				s.rootSince = 0
			}
		} else {
			s.left++
			leftForRoom = true
		}
	}
	// A RECORD NAMED NOW is charged from this read, with what following it books.
	named := len(s.records)
	errs = append(errs, name())
	for _, r := range s.records[named:] {
		held += r.lines.kept() + r.measured
	}
	nowBooked := s.booked()
	held, book = held+nowBooked-book, nowBooked
	top := -1
	for i, r := range s.records {
		if top < 0 || r.lines.kept() > s.records[top].lines.kept() {
			top = i
		}
	}
	due, listed, isDue := []int{}, map[int]bool{}, make([]bool, len(s.records))
	if end {
		for i := range s.records {
			due, isDue[i] = append(due, i), true
		}
	} else {
		paths := make([]string, len(s.records))
		for i, r := range s.records {
			paths[i] = r.path
		}
		sizes, whole, err := spawnedSizes(ctx, box, paths)
		errs = append(errs, err)
		for i, r := range s.records {
			size, named := sizes[r.path]
			listed[i] = named
			if isDue[i] = !named || size != r.lines.taken; isDue[i] {
				due = append(due, i)
				s.dueSince[i] = cmp.Or(s.dueSince[i], s.reads)
			} else {
				s.dueSince[i] = 0
			}
			s.absent[i] = !named && whole && s.absent[i]
		}
		slices.SortStableFunc(due, func(a, b int) int {
			return cmp.Or(cmp.Compare(s.rank(a, top, listed), s.rank(b, top, listed)),
				cmp.Compare(s.readAt[a], s.readAt[b]))
		})
		due = s.overdueFirst(due, top)
		s.left += max(len(due)-spawnedReadsMost, 0)
		due = due[:min(len(due), spawnedReadsMost)]
	}
	for _, i := range due {
		r := s.records[i]
		if !fits(r) {
			s.left++
			leftForRoom = true
			continue
		}
		err := s.readOne(ctx, box, r, end, &held, room)
		errs, freed, refused = append(errs, err), false, refused || refusedRecord(err) != ""
		// A READ THAT FAILED keeps its record's wait running ([spawnedWaitMost]),
		// as does one short of where a re-read that failed left the record.
		if err == nil && r.readPast() {
			s.readAt[i], s.dueSince[i] = s.reads, 0
		}
		s.absent[i] = !end && !listed[i] && r.lines.taken == 0
	}
	if !end {
		// PAST THE ROOM AFTER ITS READS, by what a tally grew in them or the
		// records named add: dropped to the ends, and a count still past it
		// judges nothing.
		if held > room {
			held = s.dropLines(root, held)
		}
		s.unjudged = refused || held > room || s.waitedPast() ||
			leftForRoom && s.unfreed(root, isDue)+book > room-lineEndsBytes
	}
	return errors.Join(errs...)
}

// readOne reads r, held the bytes the count keeps: past room, r's line is
// dropped to its ends.
func (s *spawnedRecords) readOne(ctx context.Context, box sandbox.Sandbox, r *recordCount, end bool, held *int,
	room int) error {
	was := r.lines.kept() + r.measured
	r.rereadRoom = math.MaxInt
	if !end {
		r.rereadRoom = room - (*held - was) - r.measured
	}
	_, err := r.read(ctx, box, end)
	r.measured = int(heldBytes(r)) - r.lines.kept()
	*held += r.lines.kept() + r.measured - was
	if !end && *held > room {
		*held -= r.lines.kept()
		r.lines.drop()
		*held += r.lines.kept()
	}
	return err
}

// booked is what the count keeps of its own to follow its records, measured
// as [heldBytes] measures: itself, their order, waits and places, and the
// index of their paths.
func (s *spawnedRecords) booked() int {
	own := *s
	own.records = nil
	return int(heldBytes(&own) + allocBytes(uintptr(cap(s.records))*reflect.TypeFor[*recordCount]().Size(), true))
}

// dropLines drops the line of every record, root's among them, that keeps
// more than its ends would, and is held less by as much.
func (s *spawnedRecords) dropLines(root *recordCount, held int) int {
	drop := func(r *recordCount) {
		if r != nil && r.lines.kept() > lineEndsBytes {
			held -= r.lines.kept()
			r.lines.drop()
			held += r.lines.kept()
		}
	}
	drop(root)
	for _, r := range s.records {
		drop(r)
	}
	return held
}

// unfreed is the bytes the count keeps of its records that no later read
// frees unless another record grows: every record's tally
// ([recordCount.measured]) and the lines of the records not due.
func (s *spawnedRecords) unfreed(root *recordCount, due []bool) int {
	n := 0
	if root != nil {
		n = root.measured
	}
	for i, r := range s.records {
		n += r.measured
		if !due[i] {
			n += r.lines.kept()
		}
	}
	return n
}

// waitedPast reports whether a due record, the main one among them, has
// waited [spawnedWaitMost] reads unread: what it grew by is past what any read
// of the count judged.
func (s *spawnedRecords) waitedPast() bool {
	past := func(since int) bool { return since != 0 && s.reads-since >= spawnedWaitMost }
	return past(s.rootSince) || slices.ContainsFunc(s.dueSince, past)
}

// overdueFirst is due with the overdue among it (due for [spawnedOverdueReads]
// reads or more) moved ahead, the longest waiting first, up to
// [spawnedOverdueShare] of them, after top, the record keeping the most.
func (s *spawnedRecords) overdueFirst(due []int, top int) []int {
	var over []int
	for _, i := range due {
		if i != top && s.reads-s.dueSince[i] >= spawnedOverdueReads {
			over = append(over, i)
		}
	}
	slices.SortStableFunc(over, func(a, b int) int { return cmp.Compare(s.dueSince[a], s.dueSince[b]) })
	over = over[:min(len(over), spawnedOverdueShare)]
	out := make([]int, 0, len(due))
	if slices.Contains(due, top) {
		out = append(out, top)
	}
	out = append(out, over...)
	for _, i := range due {
		if i != top && !slices.Contains(over, i) {
			out = append(out, i)
		}
	}
	return out
}

// unread is count with the records the latest read left unread as its unread
// ([sandbox.RequestCount.Unread]): a live count that could not read a record
// says so, so a cap the count and they pass together fails the run as one it
// could not judge. Kept out of the count held, as the next read may read them.
func (s *spawnedRecords) unread(count sandbox.RequestCount) sandbox.RequestCount {
	count.Unread, count.Unjudgeable = s.left, s.unjudged
	return count
}

// rank orders a due record in a live read: the record keeping the most
// ([streamLines.kept]) first, as its read is what frees it; then those the
// listing named grown; then those it did not name; then those it did not name
// whose last read found no bytes.
func (s *spawnedRecords) rank(i, top int, listed map[int]bool) int {
	switch {
	case i == top:
		return 0
	case listed[i]:
		return 1
	case !s.absent[i]:
		return 2
	}
	return 3
}

// spawnedListBytes is how much one listing command of [spawnedSizes] may cost:
// each record its path's bytes below the records' common directory and
// [spawnedListLine]. It keeps the command, one word to `sh -c`, well inside
// Linux's 128 KiB a word, and its answer inside a box command's 256 KiB of
// output ([sandbox] captureLimit): about 600 of Claude Code's workflow agents a
// command.
const spawnedListBytes = 96 << 10

// spawnedListLine is the most an `ls -lnd` line holds besides its name: mode,
// links, owner, group, size and time.
const spawnedListLine = 96

// spawnedSizes is the size of each of paths the box holds as a regular file, off
// `ls -lnd` in their common directory, one command for every [spawnedListBytes]:
// ls reads no file's bytes, so a pipe in a record's place holds up nothing. The
// box's own settings of how ls quotes a name and sizes a file are unset. Whole
// where every command's ls ran ([spawnedListed]); a path it does not name is
// read all the same ([spawnedRecords.read]).
func spawnedSizes(ctx context.Context, box sandbox.Sandbox, paths []string) (sizes map[string]int64, whole bool,
	err error) {
	sizes, whole = map[string]int64{}, true
	if len(paths) == 0 {
		return sizes, whole, nil
	}
	dir := paths[0][:strings.LastIndex(paths[0], "/")+1]
	for _, p := range paths[1:] {
		for !strings.HasPrefix(p, dir) {
			dir = dir[:strings.LastIndex(dir[:len(dir)-1], "/")+1]
		}
	}
	for len(paths) > 0 {
		n, cost := 0, 0
		for n < len(paths) && (n == 0 || cost+len(paths[n])-len(dir)+spawnedListLine <= spawnedListBytes) {
			cost += len(paths[n]) - len(dir) + spawnedListLine
			n++
		}
		words := make([]string, n)
		for i, p := range paths[:n] {
			words[i] = shellword.Quote(strings.TrimPrefix(p, dir))
		}
		paths = paths[n:]
		res, err := box.Exec(ctx, spawnedListCommand(dir, words), sandbox.ExecOptions{})
		if err != nil {
			return sizes, false, fmt.Errorf("executor: listing the sizes of the run's sub-agents' records: %w", err)
		}
		whole = whole && strings.HasSuffix("\n"+res.Stdout, "\n"+spawnedListed+"\n")
		for line := range strings.SplitSeq(res.Stdout, "\n") {
			// A REGULAR FILE'S LINE: its mode first, its size fifth, its name
			// last, as no name below dir that the count follows holds a space.
			fields := strings.Fields(line)
			if len(fields) < 7 || !strings.HasPrefix(fields[0], "-") {
				continue
			}
			if size, err := strconv.ParseInt(fields[4], 10, 64); err == nil && size >= 0 {
				sizes[dir+fields[len(fields)-1]] = size
			}
		}
	}
	return sizes, whole, nil
}

// spawnedListCommand lists the files words name, quoted, in dir: ls's own
// settings of the box unset, and [spawnedListed] after it where it ran. Its
// status is matched as a word against those that say it ran, 0 to 125, not
// compared as a number, so no status a shell gives otherwise (126 and above,
// or past 255 for a signal) marks it; and no size is computed in the shell:
// [spawnedSizes] parses them.
func spawnedListCommand(dir string, words []string) string {
	return "unset QUOTING_STYLE BLOCK_SIZE LS_BLOCK_SIZE TIME_STYLE; cd " + shellword.Quote(dir) +
		" && { LC_ALL=C ls -lnd -- " + strings.Join(words, " ") + " 2> /dev/null; case $? in " +
		"[0-9]|[0-9][0-9]|1[01][0-9]|12[0-5]) echo " + spawnedListed + " ;; esac; }"
}

// spawnedListed ends a listing's answer where ls ran (its status under 126): one
// without it was cut (a box command keeps its output's head), or its ls was
// missing or killed.
const spawnedListed = "crewlet-listed"
