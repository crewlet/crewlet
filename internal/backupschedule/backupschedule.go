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

// Taker is the node's one backup service ([backup.Service]).
type Taker interface {
	TakeScheduled(ctx context.Context, dir string) (backup.Manifest, error)
	Room(dir string) (backup.Room, error)
}

// Skip is why a backup that is due was not taken, for a reason that is no
// failure.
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
)

// Skips is every reason.
var Skips = []Skip{SkipBusy, SkipBehind, SkipStopping, SkipNoRoom}

// Valid reports whether s is one of them.
func (s Skip) Valid() bool { return slices.Contains(Skips, s) }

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

	Now func() time.Time
	Log *slog.Logger
}

// Schedule is one node's. Its Run is called by one goroutine.
type Schedule struct {
	opts Options

	// first is when this node's first backup may begin.
	first time.Time

	// retry is when one that did not happen is tried again, failures how many
	// in a row ended in an error, and said the skip last logged: an unchanged
	// one is not news.
	retry    time.Time
	failures int
	said     Skip

	// unread is every directory of a backup said to be unreadable.
	unread map[string]bool
}

// New builds the schedule of a node starting now.
func New(opts Options) (*Schedule, error) {
	switch {
	case opts.Taker == nil, opts.Ready == nil, opts.Now == nil, opts.Log == nil:
		return nil, errors.New("backupschedule: Options.Taker, Ready, Now and Log are required")
	case !filepath.IsAbs(opts.Dir):
		return nil, fmt.Errorf("backupschedule: Options.Dir is %q, and must be absolute", opts.Dir)
	case opts.NodeID == "":
		return nil, errors.New("backupschedule: Options.NodeID is required")
	case opts.Interval <= 0:
		return nil, fmt.Errorf("backupschedule: Options.Interval is %s, and must be positive", opts.Interval)
	case opts.Keep.Last < 1 || opts.Keep.Daily < 0:
		return nil, fmt.Errorf("backupschedule: Options.Keep is %+v, and must keep the last one at least", opts.Keep)
	}
	return &Schedule{
		opts:   opts,
		first:  opts.Now().Add(FirstAfter + spread(opts.NodeID)),
		unread: map[string]bool{},
	}, nil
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
		return s.failed(ctx, err)
	}
	now := s.opts.Now()
	due := s.first
	if len(copies) > 0 {
		due = later(due, copies[len(copies)-1].at.Add(s.opts.Interval))
	}
	due = later(due, s.retry)
	if wait := due.Sub(now); wait > 0 {
		s.makeRoom(ctx, copies)
		return min(wait, Every)
	}
	return s.backUp(ctx, copies)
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
	if s.unread[dir] {
		return
	}
	s.unread[dir] = true
	s.opts.Log.WarnContext(ctx, "backup_schedule_unreadable", "dir", dir, "error", err,
		"detail", "it is neither counted as a backup nor removed; the schedule goes on without it")
}

// backUp takes the backup that is due, and answers how long to wait for the
// next.
func (s *Schedule) backUp(ctx context.Context, copies []held) time.Duration {
	if why, detail := s.opts.Ready(ctx); why != "" {
		return s.skipped(ctx, why, retryFirst, "detail", detail)
	}
	// WHAT THE NEW ONE WOULD REPLACE GOES FIRST, so its room is there to use.
	copies = s.prune(ctx, copies, s.opts.Now())
	err := s.take(ctx)
	var short *backup.NoRoomError
	if errors.As(err, &short) && s.giveWay(ctx, copies, short) {
		err = s.take(ctx)
	}
	switch {
	case err == nil:
		s.retry, s.failures, s.said = time.Time{}, 0, ""
		if copies, err = s.finished(ctx); err != nil {
			return s.failed(ctx, err)
		}
		s.prune(ctx, copies, time.Time{})
		return min(s.opts.Interval, Every)
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, backup.ErrBackupRunning):
		return s.skipped(ctx, SkipBusy, retryFirst)
	case errors.As(err, &short):
		needs, free := short.Sizes()
		return s.skipped(ctx, SkipNoRoom, retryMost, "dir", short.Dir, "needs", needs, "free", free,
			"detail", err.Error())
	}
	// A STOP THAT BEGAN MEANWHILE refuses the rest of a copy, which is no fault.
	if why, detail := s.opts.Ready(ctx); why == SkipStopping {
		return s.skipped(ctx, why, retryFirst, "detail", detail)
	}
	return min(s.failed(ctx, err), Every)
}

// take writes one backup, and leaves nothing of one that failed.
func (s *Schedule) take(ctx context.Context) error {
	dir := filepath.Join(s.opts.Dir, s.opts.Now().UTC().Format(Layout))
	_, err := s.opts.Taker.TakeScheduled(ctx, dir)
	if err == nil {
		return nil
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		s.remove(context.WithoutCancel(ctx), dir, "unfinished")
	}
	return err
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

// skipped notes a backup not taken for a reason that is no failure, and answers
// how long to wait. Logged when the reason changes: at a warning where somebody
// has to act for it to end.
func (s *Schedule) skipped(ctx context.Context, why Skip, retry time.Duration, more ...any) time.Duration {
	s.retry, s.failures = s.opts.Now().Add(retry), 0
	if s.said != why {
		s.said = why
		level := slog.LevelInfo
		if why == SkipNoRoom {
			level = slog.LevelWarn
		}
		s.opts.Log.Log(ctx, level, "backup_schedule_skipped",
			append([]any{"reason", string(why), "retry_in", retry.String()}, more...)...)
	}
	return min(retry, Every)
}

// failed notes a backup that ended in an error, every time since it is owed,
// and answers how long until the next try.
func (s *Schedule) failed(ctx context.Context, err error) time.Duration {
	if ctx.Err() != nil {
		return 0
	}
	s.failures++
	retry := backoff.Doubling(s.failures, retryFirst, retryMost)
	s.retry, s.said = s.opts.Now().Add(retry), ""
	s.opts.Log.WarnContext(ctx, "backup_schedule_failed", "dir", s.opts.Dir, "error", err.Error(),
		"failures", s.failures, "retry_in", retry.String())
	return retry
}
