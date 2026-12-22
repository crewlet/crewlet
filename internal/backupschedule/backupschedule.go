// Package backupschedule backs a node up with nobody asking: another backup
// whenever the newest the node holds is older than the interval, a few recent
// ones kept beside some daily ones.
//
// # Every node its own
//
// One node copying for the fleet would do for the replicated estate, which is
// the same on all of them. It would not for a node's own file (its event log,
// its turns' detail), which no other holds, nor for a fleet whose one copier is
// the server that died. So each node that holds data takes its own, and each is
// a whole restore point.
//
// # The directory is the schedule's memory
//
// A backup is a directory named for its start ([Layout]) under one that is this
// node's alone, so nodes may share a parent. What is due is read from the names:
// a restart, a crash loop and an upgrade each find the newest finished one and
// wait out its interval, where a time kept in memory would start over.
//
// A clock that was wrong named some of them ahead of now. One dated past the
// interval is neither counted nor removed until the clock gets there: it says
// nothing about how recent this node's backup is, and deleting it on the word of
// a clock would delete every backup of a node whose clock went back.
//
// # What it removes
//
// Only directories it named. One without a manifest is what a stop or a crash
// left of a copy, since nothing else writes there. A finished one goes when
// [Keep] lets it go, or when the disk is short of what the node needs of it and
// removing the older ones is enough ([Schedule.makeRoom]): fewer points to go
// back to, rather than a node that stops. If it is not enough they stay, since
// whatever filled the disk may be gone in an hour, until the node is down to what
// it cannot go on writing without: then they go, enough or not.
//
// THE NEWEST FINISHED ONE STAYS until another is finished, whatever the disk or
// the rule says, so a node that has had a backup is never without one.
//
// # What the rest of the node makes of them
//
// A node sizes some things from its free space once, at its start: its broker's
// limit, its logs' ceilings, its git cache. Backups that give way are free space
// to those ([Holds]). Counted as used, they would leave each of them less at
// every restart, until the broker refused writes and the git cache the start.
// The newest counts with the others, though it stays: a restart then changes
// nothing, and a disk that is short with one copy on it is short without it too,
// which `volume_low` says.
package backupschedule

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/backup"
)

// Layout names a backup's directory: its start in UTC, which sorts as it reads
// and is unique while the node takes one at a time.
const Layout = "20060102T150405.000000000Z"

// FirstAfter is how long after the node starts its first backup may begin. TEN
// MINUTES: past a boot's catching up and claiming its seats, whose reads and
// writes a copy would compete with, and past most crash loops, which would
// otherwise copy at every turn.
const FirstAfter = 10 * time.Minute

// Spread is how much later still, by node id, so the nodes of a fleet started
// together do not all copy together. TWENTY MINUTES: several copies of a store
// of a few gigabytes long, and a new company still has a backup within the half
// hour.
const Spread = 20 * time.Minute

// Every is the longest the schedule goes without looking at its disk. A MINUTE:
// a look is one listing and a few statfs calls, and the gibibyte the disk has left
// when older backups give way ([backup.Room]) lasts a minute of sixteen megabytes
// a second, which an agent's build does not write for long.
const Every = time.Minute

// retryFirst and retryMost pace a backup that did not happen: the first is a
// passing cause's (another backup running, a node still catching up), and a
// failure doubles from it to the second, where a full disk waits from the start,
// since measuring one reads the name of every file the company keeps.
const (
	retryFirst = 5 * time.Minute
	retryMost  = time.Hour
)

// ErrOff is a backup asked of a node's schedule where the node runs none.
var ErrOff = errors.New("backupschedule: this node takes no backups on a schedule")

// Taker is the node's one backup service ([backup.Service]).
type Taker interface {
	Take(ctx context.Context, dir string) (backup.Manifest, error)
	TakeScheduled(ctx context.Context, dir string) (backup.Manifest, error)
	Room(dir string) (backup.Room, error)
}

// Skip is why a backup that is due was not taken.
type Skip string

const (
	// SkipBusy is somebody's own backup running on this node.
	SkipBusy Skip = "busy"
	// SkipBehind is a node whose copy of the company is behind its logs.
	SkipBehind Skip = "behind"
	// SkipStopping is a node on its way down, whose stop a copy would hold up.
	SkipStopping Skip = "stopping"
	// SkipNoRoom is a disk without the room, older backups counted.
	SkipNoRoom Skip = "no_room"
	// SkipFailed is one that ended in an error.
	SkipFailed Skip = "failed"
)

// Skips is every reason.
var Skips = []Skip{SkipBusy, SkipBehind, SkipStopping, SkipNoRoom, SkipFailed}

// Valid reports whether s is one of them.
func (s Skip) Valid() bool { return slices.Contains(Skips, s) }

// Ran is a backup of the schedule's own that ended, for the node's history.
type Ran struct {
	// Dir is where it went, or was to go.
	Dir string

	// Manifest is what a finished one holds, and Err why one was not taken.
	Manifest backup.Manifest
	Err      error
}

// Status is where a node's schedule stands, as of its last look at the disk.
type Status struct {
	// Dir is where this node's backups go, and Interval how old the newest may be
	// before another is taken.
	Dir      string
	Interval time.Duration

	// Kept is how many finished ones there are, Bytes what all of them take up
	// ([Holds]), and Newest when the last of them began, zero where there is none.
	Kept   int
	Bytes  int64
	Newest time.Time

	// Next is when another may begin, and Taking when the one being written now
	// did, zero while none is.
	Next, Taking time.Time

	// Owed is why the one that is due was not taken, and empty where none is
	// owed; Since is when that was first so. Needs and Free are the bytes a disk
	// without the room wanted and had, Needs zero where nobody could say.
	Owed        Skip
	Since       time.Time
	Needs, Free int64
}

// Options configures a [Schedule]. Every field is required.
type Options struct {
	Taker Taker

	// Dir is where this node's backups go, a directory nothing else writes to.
	Dir string

	// NodeID places this node's first backup within [Spread].
	NodeID string

	// Interval is how old the newest backup may be before another is taken.
	Interval time.Duration

	Keep Keep

	// Ready says why no backup may begin now, and "" while one may.
	Ready func(ctx context.Context) (Skip, string)

	// Ended is told of each finished backup, and of the first of a row that
	// failed or had no room: every try's would push what else a history holds off
	// its page.
	Ended func(ctx context.Context, ran Ran)

	Now func() time.Time
	Log *slog.Logger
}

// Schedule is one node's. Its Run is called by one goroutine, and what else it
// answers by any.
type Schedule struct {
	opts Options

	// first is when this node's first backup may begin.
	first time.Time

	// mu guards the rest, and is held over no reading or writing of the disk: a
	// backup somebody asked for ([Schedule.TakeNow]) runs beside the schedule's
	// own looks.
	mu sync.Mutex

	// retry is when one that did not happen is tried again, and failures how many
	// in a row ended in an error.
	retry    time.Time
	failures int

	// unread is every directory of a backup said to be unreadable, and measured
	// the finished ones [Status.Bytes] was last read of.
	unread   map[string]bool
	measured []string

	// writing is every directory a backup is being written into, by when it
	// began: an unfinished one that is no crash's.
	writing map[string]time.Time

	status Status
}

// New builds the schedule of a node starting now.
func New(opts Options) (*Schedule, error) {
	switch {
	case opts.Taker == nil, opts.Ready == nil, opts.Ended == nil, opts.Now == nil, opts.Log == nil:
		return nil, errors.New("backupschedule: Options.Taker, Ready, Ended, Now and Log are required")
	case !filepath.IsAbs(opts.Dir):
		return nil, fmt.Errorf("backupschedule: Options.Dir is %q, and must be absolute", opts.Dir)
	case opts.NodeID == "":
		return nil, errors.New("backupschedule: Options.NodeID is required")
	case opts.Interval <= 0:
		return nil, fmt.Errorf("backupschedule: Options.Interval is %s, and must be positive", opts.Interval)
	case opts.Keep.Last < 1 || opts.Keep.Daily < 0:
		return nil, fmt.Errorf("backupschedule: Options.Keep is %+v, and must keep the last one at least", opts.Keep)
	}
	s := &Schedule{
		opts:    opts,
		first:   opts.Now().Add(FirstAfter + spread(opts.NodeID)),
		unread:  map[string]bool{},
		writing: map[string]time.Time{},
	}
	s.status = Status{Dir: opts.Dir, Interval: opts.Interval, Next: s.first}
	return s, nil
}

// Status is where the schedule stands.
func (s *Schedule) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.status
	for _, at := range s.writing {
		if out.Taking.IsZero() || at.Before(out.Taking) {
			out.Taking = at
		}
	}
	return out
}

// spread is where in [Spread] a node's first backup falls: the same on every
// start of that node.
func spread(nodeID string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(nodeID))
	return Spread * time.Duration(h.Sum32()%1000) / 1000
}

// held is one finished backup.
type held struct {
	dir string
	at  time.Time
}

// Run does what is due and answers how long to wait before the next Run.
func (s *Schedule) Run(ctx context.Context) time.Duration {
	copies, err := s.finished(ctx)
	if err != nil {
		// THE WHOLE WAIT, past [Every]: there is nothing to look at until the
		// directory can be read, and each look would say so again.
		return s.failed(ctx, s.opts.Dir, err)
	}
	if wait := s.stand(ctx, copies).Sub(s.opts.Now()); wait > 0 {
		s.makeRoom(ctx, copies)
		return min(wait, Every)
	}
	return s.backUp(ctx, copies)
}

// TakeNow takes a backup somebody asked for beside the schedule's own, which
// [Keep] then lets go as it does those, and answers the directory it went to, or
// was to go. It leaves the node what one asked for does ([backup.Service.Take]),
// and [Options.Ended] is not told: whoever asked is, and records it.
func (s *Schedule) TakeNow(ctx context.Context) (string, backup.Manifest, error) {
	copies, err := s.finished(ctx)
	if err != nil {
		// NOTHING IS WRITTEN YET, which is what this error says beside its own.
		return s.opts.Dir, backup.Manifest{}, fmt.Errorf("%w: %w", backup.ErrBadDestination, err)
	}
	return s.backUpBeside(ctx, copies, s.opts.Taker.Take)
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// finished is every finished backup this node counts, oldest first, with what an
// unfinished one left removed.
func (s *Schedule) finished(ctx context.Context) ([]held, error) {
	if err := os.MkdirAll(s.opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("backupschedule: create %s: %w", s.opts.Dir, err)
	}
	entries, err := os.ReadDir(s.opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("backupschedule: read %s: %w", s.opts.Dir, err)
	}
	ahead := s.opts.Now().Add(s.opts.Interval)
	var out []held
	for _, entry := range entries {
		at, err := time.Parse(Layout, entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(s.opts.Dir, entry.Name())
		// ASKED BEFORE ITS MANIFEST IS LOOKED FOR: one that ends between the two
		// would read as unfinished and be removed.
		if s.isWriting(dir) {
			continue
		}
		switch _, err = os.Stat(filepath.Join(dir, backup.ManifestName)); {
		case errors.Is(err, fs.ErrNotExist):
			s.remove(ctx, dir, "unfinished")
		case err != nil:
			// NEITHER COUNTED NOR REMOVED: whether it is a backup is unknown,
			// and one bad directory is no reason to take no more of them.
			s.unreadable(ctx, dir, err)
		case !at.After(ahead):
			out = append(out, held{dir: dir, at: at})
		}
	}
	// ReadDir answers by name, and [Layout]'s names sort as their times do.
	return out, nil
}

// unreadable says, once, that nobody can tell whether dir holds a backup.
func (s *Schedule) unreadable(ctx context.Context, dir string, err error) {
	s.mu.Lock()
	said := s.unread[dir]
	s.unread[dir] = true
	s.mu.Unlock()
	if said {
		return
	}
	s.opts.Log.WarnContext(ctx, "backup_schedule_unreadable", "dir", dir, "error", err,
		"detail", "it is neither counted as a backup nor removed; the schedule goes on without it")
}

// stand notes what a look at the disk found, and answers when the next backup may
// begin.
func (s *Schedule) stand(ctx context.Context, copies []held) time.Time {
	dirs := make([]string, 0, len(copies))
	for _, c := range copies {
		dirs = append(dirs, c.dir)
	}
	// MEASURED WHEN THEY CHANGE, not at every look: they are files nothing writes
	// to again.
	s.mu.Lock()
	fresh := s.measured == nil || !slices.Equal(dirs, s.measured)
	s.mu.Unlock()
	bytes, err := int64(0), error(nil)
	if fresh {
		if bytes, err = takeUp(dirs); err != nil {
			// ONE REMOVED MEANWHILE, which the next look measures without.
			s.opts.Log.DebugContext(ctx, "backup_schedule_unsized", "dir", s.opts.Dir, "error", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh && err == nil {
		s.measured, s.status.Bytes = dirs, bytes
	}
	s.status.Kept, s.status.Newest = len(copies), time.Time{}
	due := s.first
	if len(copies) > 0 {
		s.status.Newest = copies[len(copies)-1].at
		due = later(due, s.status.Newest.Add(s.opts.Interval))
	}
	if due.After(s.opts.Now()) {
		// NONE IS OWED, whatever the last try came to: somebody's own has
		// finished since, or the directory can be read again.
		s.retry, s.failures = time.Time{}, 0
		s.status.Owed, s.status.Since, s.status.Needs, s.status.Free = "", time.Time{}, 0, 0
	}
	s.status.Next = later(due, s.retry)
	return s.status.Next
}

// owe notes why the backup that is due was not taken. It answers how long until
// it is tried again, how many in a row have failed, and whether the reason is
// news: the last one, if any, was not taken for another.
func (s *Schedule) owe(why Skip, needs, free int64) (retry time.Duration, failures int, news bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch why {
	case SkipFailed:
		s.failures++
		retry = backoff.Doubling(s.failures, retryFirst, retryMost)
	case SkipNoRoom:
		s.failures, retry = 0, retryMost
	default:
		s.failures, retry = 0, retryFirst
	}
	now := s.opts.Now()
	if news = s.status.Owed != why; news {
		s.status.Since = now
	}
	s.retry = now.Add(retry)
	s.status.Owed, s.status.Needs, s.status.Free, s.status.Next = why, needs, free, s.retry
	return retry, s.failures, news
}

// backUp takes the backup that is due, and answers how long to wait for the
// next.
func (s *Schedule) backUp(ctx context.Context, copies []held) time.Duration {
	if why, detail := s.opts.Ready(ctx); why != "" {
		return s.skipped(ctx, why, "detail", detail)
	}
	dir, manifest, err := s.backUpBeside(ctx, copies, s.opts.Taker.TakeScheduled)
	var short *backup.NoRoomError
	switch {
	case err == nil:
		s.opts.Ended(ctx, Ran{Dir: dir, Manifest: manifest})
		return min(s.opts.Interval, Every)
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, backup.ErrBackupRunning):
		return s.skipped(ctx, SkipBusy)
	case errors.As(err, &short):
		return s.noRoom(ctx, dir, short, err)
	}
	// A STOP THAT BEGAN MEANWHILE refuses the rest of a copy, which is no fault.
	if why, detail := s.opts.Ready(ctx); why == SkipStopping {
		return s.skipped(ctx, why, "detail", detail)
	}
	return min(s.failed(ctx, dir, err), Every)
}

// backUpBeside takes one more beside copies, letting older ones go for it as
// [Keep] and its disk ask, and answers the directory it went to, or was to go.
func (s *Schedule) backUpBeside(ctx context.Context, copies []held, take taking) (string, backup.Manifest, error) {
	// WHAT THE NEW ONE WOULD REPLACE GOES FIRST, so its room is there to use.
	copies = s.prune(ctx, copies, s.opts.Now())
	dir, manifest, err := s.take(ctx, take)
	var short *backup.NoRoomError
	if errors.As(err, &short) && s.giveWay(ctx, copies, short) {
		dir, manifest, err = s.take(ctx, take)
	}
	if err != nil {
		return dir, backup.Manifest{}, err
	}
	// AND THE NEWEST BEFORE IT, which stayed until this one was finished. A
	// directory that cannot be listed now is the next look's to say.
	if copies, err := s.finished(ctx); err == nil {
		s.stand(ctx, s.prune(ctx, copies, time.Time{}))
	}
	return dir, manifest, nil
}

// taking is one of a [Taker]'s two ways to take a backup.
type taking = func(ctx context.Context, dir string) (backup.Manifest, error)

// take writes one backup, and leaves nothing of one that failed.
func (s *Schedule) take(ctx context.Context, take taking) (string, backup.Manifest, error) {
	at := s.opts.Now().UTC()
	dir := filepath.Join(s.opts.Dir, at.Format(Layout))
	// THE NAME IS THE MOMENT'S, so one already being written here is another
	// goroutine's of the same one, whose files a refusal must not remove.
	if !s.begin(dir, at) {
		return dir, backup.Manifest{}, backup.ErrBackupRunning
	}
	defer s.end(dir)
	manifest, err := take(ctx, dir)
	if err == nil {
		return dir, manifest, nil
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		s.remove(context.WithoutCancel(ctx), dir, "unfinished")
	}
	return dir, backup.Manifest{}, err
}

// begin notes that a backup is being written into dir since at, and reports
// whether none was already.
func (s *Schedule) begin(dir string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.writing[dir]; taken {
		return false
	}
	s.writing[dir] = at
	return true
}

func (s *Schedule) end(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.writing, dir)
}

func (s *Schedule) isWriting(dir string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, taken := s.writing[dir]
	return taken
}

// prune removes what [Keep] lets go of copies, one more taken at next counted
// where next is set, and answers what is left. The newest stays either way.
func (s *Schedule) prune(ctx context.Context, copies []held, next time.Time) []held {
	if len(copies) == 0 {
		return copies
	}
	stamps := make([]time.Time, 0, len(copies)+1)
	for _, c := range copies {
		stamps = append(stamps, c.at)
	}
	if !next.IsZero() {
		stamps = append(stamps, next)
	}
	drops := s.opts.Keep.drops(stamps)
	newest := len(copies) - 1
	var left []held
	for i, c := range copies {
		if i != newest && slices.ContainsFunc(drops, c.at.Equal) {
			s.remove(ctx, c.dir, "kept long enough")
			continue
		}
		left = append(left, c)
	}
	return left
}

// makeRoom removes the oldest backups where the disk has less free than the
// node wants left on it, as the package doc's "What it removes" says.
func (s *Schedule) makeRoom(ctx context.Context, copies []held) {
	room, err := s.opts.Taker.Room(s.opts.Dir)
	if err != nil {
		s.opts.Log.DebugContext(ctx, "backup_schedule_room_unread", "dir", s.opts.Dir, "error", err)
		return
	}
	if room.Free < room.Leaves {
		s.free(ctx, copies, room.Leaves-room.Free, room.Reserve-room.Free)
	}
}

// giveWay removes the oldest backups for the one short has no room for, and
// reports whether it is worth another try. One stopped part-way does not say
// how much more it wanted, so the oldest alone goes for it.
func (s *Schedule) giveWay(ctx context.Context, copies []held, short *backup.NoRoomError) bool {
	switch {
	case short.Database != "":
		// A DATABASE'S OWN DISK, which holds none of these.
		return false
	case short.Needs == 0:
		return s.free(ctx, copies, 1, 0)
	}
	return s.free(ctx, copies, short.Needs-short.Free, 0)
}

// free removes the oldest of copies until wants bytes are given back, and none
// where all but the newest would not give that. Where the node needs some of it
// to go on writing, as many go as give that back, or all but the newest.
func (s *Schedule) free(ctx context.Context, copies []held, wants, needs int64) bool {
	if len(copies) < 2 {
		return false
	}
	older := copies[:len(copies)-1]
	dirs := make([]string, 0, len(older))
	for _, c := range older {
		dirs = append(dirs, c.dir)
	}
	given, err := givesBack(ctx, dirs)
	if err != nil {
		s.opts.Log.WarnContext(ctx, "backup_schedule_unmeasured", "dir", s.opts.Dir, "error", err,
			"detail", "how much removing older backups would give back is unknown, so none is removed")
		return false
	}
	enough := slices.IndexFunc(given, func(g int64) bool { return g >= wants })
	if enough < 0 && needs > 0 {
		if enough = slices.IndexFunc(given, func(g int64) bool { return g >= needs }); enough < 0 {
			enough = len(older) - 1
		}
	}
	if enough < 0 {
		return false
	}
	for _, c := range older[:enough+1] {
		s.remove(ctx, c.dir, "the disk is short")
	}
	return true
}

// remove deletes one of the schedule's directories, the manifest first: what a
// removal cut short leaves then reads as no backup, and the next Run ends it.
func (s *Schedule) remove(ctx context.Context, dir, why string) {
	err := os.Remove(filepath.Join(dir, backup.ManifestName))
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = os.RemoveAll(dir)
	}
	if err != nil {
		s.opts.Log.WarnContext(ctx, "backup_schedule_not_removed", "dir", dir, "why", why, "error", err)
		return
	}
	s.opts.Log.InfoContext(ctx, "backup_schedule_removed", "dir", dir, "why", why)
}

// skipped notes a backup not taken for a reason that passes by itself, logged
// when the reason changes, and answers how long to wait.
func (s *Schedule) skipped(ctx context.Context, why Skip, more ...any) time.Duration {
	if retry, _, news := s.owe(why, 0, 0); news {
		s.opts.Log.InfoContext(ctx, "backup_schedule_skipped",
			append([]any{"reason", string(why), "retry_in", retry.String()}, more...)...)
	}
	return Every
}

// noRoom notes a backup its disk had no room for, told when the reason changes:
// somebody has to act for it to end.
func (s *Schedule) noRoom(ctx context.Context, dir string, short *backup.NoRoomError, err error) time.Duration {
	if retry, _, news := s.owe(SkipNoRoom, short.Needs, short.Free); news {
		needs, free := short.Sizes()
		s.opts.Log.WarnContext(ctx, "backup_schedule_skipped", "reason", string(SkipNoRoom),
			"retry_in", retry.String(), "dir", short.Dir, "needs", needs, "free", free,
			"detail", err.Error())
		s.opts.Ended(ctx, Ran{Dir: dir, Err: err})
	}
	return Every
}

// failed notes a backup that ended in an error, logged each time and told the
// first, and answers how long until the next try.
func (s *Schedule) failed(ctx context.Context, dir string, err error) time.Duration {
	if ctx.Err() != nil {
		return 0
	}
	retry, failures, news := s.owe(SkipFailed, 0, 0)
	s.opts.Log.WarnContext(ctx, "backup_schedule_failed", "dir", dir, "error", err.Error(),
		"failures", failures, "retry_in", retry.String())
	if news {
		s.opts.Ended(ctx, Ran{Dir: dir, Err: err})
	}
	return retry
}
