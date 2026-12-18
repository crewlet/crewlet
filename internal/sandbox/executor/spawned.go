package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
// record the listing does not name is read all the same, so nothing the
// listing misses goes uncounted. The collection reads every one.
type spawnedRecords struct {
	records []*recordCount
	follows map[string]bool
	// readAt is the read each record was last read at, reads how many reads
	// there have been: of the due records of one rank ([spawnedRecords.rank]),
	// the longest unread are read first.
	readAt []int
	reads  int
	// absent marks a record a whole listing did not name whose last read
	// found no bytes: it is read after every other due record.
	absent []bool
	// heldBytes is [spawnedHeldBytes], or a test's own.
	heldBytes int
	// left is how many due records the latest read left unread, past its
	// [spawnedReadsMost] or its [spawnedHeldBytes]: each may hide requests the
	// count does not show.
	left int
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

// spawnedHeldBytes bounds the memory a live count keeps between reads, every
// byte its records' readers keep ([streamLines.kept]) charged: the line bound
// one record's line may be held to ([maxLineBytes]) and one read past it
// ([recordReadBytes]), whatever the number of records. A record whose read
// leaves them past it drops its unfinished line ([streamLines.drop]), read on
// to its end and judged as a line past the bound is, by its ends; one whose
// read could not keep even those ([lineEndsBytes]) within it is left unread,
// counted as one the read left ([spawnedRecords.left]).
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
	s.records = append(s.records, r)
	s.readAt = append(s.readAt, 0)
	s.absent = append(s.absent, false)
	return true
}

// read reads the records whose size moved since they were read and those the
// listing did not name, or every one with end; a record that could not be read
// fails the read, the others' count still standing.
func (s *spawnedRecords) read(ctx context.Context, box sandbox.Sandbox, end bool) error {
	s.reads, s.left = s.reads+1, 0
	var due []int
	var errs []error
	held, top := 0, -1
	for i, r := range s.records {
		held += r.lines.kept()
		if top < 0 || r.lines.kept() > s.records[top].lines.kept() {
			top = i
		}
	}
	listed := map[int]bool{}
	if end {
		due = make([]int, len(s.records))
		for i := range due {
			due[i] = i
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
			if !named || size != r.lines.taken {
				due = append(due, i)
			}
			s.absent[i] = !named && whole && s.absent[i]
		}
		slices.SortStableFunc(due, func(a, b int) int {
			return cmp.Or(cmp.Compare(s.rank(a, top, listed), s.rank(b, top, listed)),
				cmp.Compare(s.readAt[a], s.readAt[b]))
		})
		s.left = max(len(due)-spawnedReadsMost, 0)
		due = due[:min(len(due), spawnedReadsMost)]
	}
	room := cmp.Or(s.heldBytes, spawnedHeldBytes)
	for _, i := range due {
		r := s.records[i]
		was := r.lines.kept()
		// NO ROOM FOR WHAT ITS READ MAY KEEP, its line's ends at most once
		// dropped: left unread, counted as such.
		if !end && held-was+lineEndsBytes > room {
			s.left++
			continue
		}
		_, err := r.read(ctx, box, end)
		s.readAt[i] = s.reads
		held += r.lines.kept() - was
		// NO ROOM FOR ITS LINE: dropped, its ends kept in its place.
		if !end && held > room {
			held -= r.lines.kept()
			r.lines.drop()
			held += r.lines.kept()
		}
		s.absent[i] = !end && !listed[i] && r.lines.taken == 0
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// unread is count with the records the latest read left unread as its unread
// ([sandbox.RequestCount.Unread]): a live count that could not read a record
// says so, so a cap the count and they pass together fails the run as one it
// could not judge. Kept out of the count held, as the next read may read them.
func (s *spawnedRecords) unread(count sandbox.RequestCount) sandbox.RequestCount {
	count.Unread = s.left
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
