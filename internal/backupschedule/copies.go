package backupschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/objstore"
)

// CopyWithin is how long a backup may be on its own node alone before the node says
// its copies are overdue. A DAY: four of the default's backups, so neither a slow link
// nor a bucket that was away for the night is told, and as long as a test restore that
// is due may be held up ([TestStatus.Unproven]).
const CopyWithin = 24 * time.Hour

// copiesFile holds [copyMemory] beside the backups, under a name [Layout] does not read.
const copiesFile = "copies.json"

// Offsite is the node's part of the bucket its backups are copied to
// ([backup.Offsite]).
type Offsite interface {
	Abandon(ctx context.Context) error
	Copies(ctx context.Context) ([]backup.Copy, error)
	Send(ctx context.Context, dir, name string) (backup.Sent, error)
	Finish(ctx context.Context, sent backup.Sent) error
	Remove(ctx context.Context, c backup.Copy) error
	RemoveFiles(ctx context.Context, keys []objstore.Key) error
}

// CopierOptions configures a [Copier]. Every field is required.
type CopierOptions struct {
	// Schedule is the node's, whose newest finished backup is copied.
	Schedule *Schedule

	// Where names the node's part of the bucket as the provider's own tools do, and
	// Open reaches it: asked when there is first something to copy, and at each try
	// until it answers.
	Where string
	Open  func(ctx context.Context) (Offsite, error)

	// Apart is asked before each copy, and before older ones go: an error is why the
	// company's own files could be among them, and nothing is copied or removed then.
	Apart func() error

	// Keep is which of the copies there stay.
	Keep Keep

	Now func() time.Time
	Log *slog.Logger
}

// CopyStatus is where a node's copies in its bucket stand.
type CopyStatus struct {
	// Where is [CopierOptions.Where].
	Where string

	// Kept is how many finished ones are there, and Newest when the backup began that
	// the newest is of, zero where there is none.
	Kept   int
	Newest time.Time

	// Copying is when the backup on its way there now began, zero while none is.
	Copying time.Time

	// Since is when this node first had a backup newer than any there, zero where it
	// has none, however many it has let go since, and Failure why the last try to copy
	// one did not, empty where none has failed.
	Since   time.Time
	Failure string

	// Overdue reports [CopyWithin] gone by since then: losing this node now would lose
	// more than a day of the company.
	Overdue bool
}

// Copier copies a node's backups to a bucket. Its Run is called by one goroutine, and
// Status by any.
type Copier struct {
	opts CopierOptions

	// area is the bucket once it has answered, and memory what is known of it, both
	// Run's goroutine's alone.
	area   Offsite
	memory copyMemory

	// retry is when a copy that failed is tried again, failures how many in a row did,
	// and foreign the backup a newer build took, which this one cannot copy.
	retry    time.Time
	failures int
	foreign  string

	mu     sync.Mutex
	status CopyStatus
}

// NewCopier builds the copier of a node starting now.
func NewCopier(opts CopierOptions) (*Copier, error) {
	switch {
	case opts.Schedule == nil, opts.Open == nil, opts.Apart == nil, opts.Now == nil, opts.Log == nil:
		return nil, errors.New("backupschedule: CopierOptions.Schedule, Open, Apart, Now and Log are required")
	case opts.Where == "":
		return nil, errors.New("backupschedule: CopierOptions.Where is required")
	case opts.Keep.Last < 1 || opts.Keep.Daily < 0:
		return nil, fmt.Errorf("backupschedule: CopierOptions.Keep is %+v, and must keep the last one at least", opts.Keep)
	}
	return &Copier{opts: opts, status: CopyStatus{Where: opts.Where}}, nil
}

// Status is where the copies stand.
func (c *Copier) Status() CopyStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.status
	// JUDGED HERE, as [Schedule.Status] judges a test.
	out.Overdue = !out.Since.IsZero() && !c.opts.Now().Before(out.Since.Add(CopyWithin))
	return out
}

// copyMemory is what a copier keeps from one look to the next, and over a restart.
type copyMemory struct {
	// Where is the part of a bucket the rest is of. What is known of another is
	// forgotten.
	Where string `json:"where"`

	// Since is [CopyStatus.Since]. KEPT, not read off the backups there are: the node
	// lets its older ones go, and the one that has waited longest with them.
	Since time.Time `json:"since,omitzero"`

	// Copies names every finished one there, oldest first.
	Copies []string `json:"copies,omitempty"`

	// Spare is the company's files there that the newest copy does not hold.
	Spare []spare `json:"spare,omitempty"`
}

// spare is files the newest copy does not hold, and the older ones that may: every one
// there was when that was first so. Once those are gone no copy holds them.
type spare struct {
	Older []string       `json:"older"`
	Files []objstore.Key `json:"files"`
}

// with is the memory of a bucket holding there, finished ones all, once one more is
// among them that does not hold unheld.
//
// NO COPY IS READ to learn what it holds, a list of every file the company keeps. A copy
// this memory does not know, as after a disk was put back to an earlier day, may hold any
// file: it is an older one of every group.
func (m copyMemory) with(there []string, unheld []objstore.Key) copyMemory {
	var unknown []string
	for _, name := range there {
		if !slices.Contains(m.Copies, name) {
			unknown = append(unknown, name)
		}
	}
	free := make(map[objstore.Key]bool, len(unheld))
	for _, key := range unheld {
		free[key] = true
	}
	var groups []spare
	for _, g := range m.Spare {
		// WHAT THE NEW ONE HOLDS IS SPARE NO MORE.
		var files []objstore.Key
		for _, key := range g.Files {
			if free[key] {
				files = append(files, key)
				delete(free, key)
			}
		}
		if len(files) > 0 {
			groups = append(groups, spare{Older: slices.Concat(among(g.Older, there), unknown), Files: files})
		}
	}
	var files []objstore.Key
	for _, key := range unheld {
		if free[key] {
			files = append(files, key)
		}
	}
	if len(files) > 0 {
		groups = append(groups, spare{Older: there, Files: files})
	}
	m.Copies, m.Spare = there, groups
	return m
}

// among is those of names that are in there.
func among(names, there []string) []string {
	out := []string{}
	for _, name := range names {
		if slices.Contains(there, name) {
			out = append(out, name)
		}
	}
	return out
}

// Run copies the newest finished backup where the bucket has not got it, and answers how
// long to wait before the next Run.
func (c *Copier) Run(ctx context.Context) time.Duration {
	if c.memory.Where == "" {
		c.memory = c.recall(ctx)
	}
	newest := c.owed(ctx)
	if newest.dir == "" || newest.dir == c.foreign || c.opts.Now().Before(c.retry) {
		return Every
	}
	err := c.copy(ctx, newest)
	switch {
	case err == nil:
		c.retry, c.failures = time.Time{}, 0
		c.fail("")
		c.owed(ctx)
	case ctx.Err() != nil:
		return 0
	case !finishedIn(newest.dir):
		// IT GAVE WAY to a disk that was short: the next look copies what there is.
	case errors.Is(err, backup.ErrIncompatible):
		// A NEWER BUILD'S. This one's next is copied.
		c.foreign = newest.dir
	default:
		c.failures++
		retry := backoff.Doubling(c.failures, retryFirst, retryMost)
		c.retry = c.opts.Now().Add(retry)
		c.fail(err.Error())
		c.opts.Log.WarnContext(ctx, "backup_copy_failed", "dir", newest.dir, "to", c.opts.Where,
			"error", err.Error(), "failures", c.failures, "retry_in", retry.String())
	}
	return Every
}

// owed is the backup to copy next, none where the bucket has the newest, with the time
// from which there has been one noted.
func (c *Copier) owed(ctx context.Context) held {
	var newest held
	if all := c.opts.Schedule.finishedOnes(); len(all) > 0 &&
		!slices.Contains(c.memory.Copies, filepath.Base(all[len(all)-1].dir)) {
		newest = all[len(all)-1]
	}
	if none := newest.dir == ""; none != c.memory.Since.IsZero() {
		// WRITTEN BEFORE THE FIRST TRY, so a bucket that never answers is overdue in a
		// day however often the node restarts.
		c.memory.Since = c.opts.Now()
		if none {
			c.memory.Since = time.Time{}
		}
		c.remember(ctx)
	}
	c.stand()
	return newest
}

// copy puts b in the bucket and lets go of the older ones there.
func (c *Copier) copy(ctx context.Context, b held) error {
	defer c.opts.Schedule.hold(b.dir)()
	if err := c.opts.Apart(); err != nil {
		return err
	}
	area, err := c.reach(ctx)
	if err != nil {
		return err
	}
	there, err := area.Copies(ctx)
	if err != nil {
		return err
	}
	// ONLY WHAT THIS PACKAGE NAMED, whatever else somebody put there.
	there = slices.DeleteFunc(there, func(x backup.Copy) bool {
		_, err := time.Parse(Layout, x.Name)
		return err != nil
	})
	name := filepath.Base(b.dir)
	if finished := finishedAmong(there); !slices.Contains(finished, name) {
		c.sending(b.at)
		defer c.sending(time.Time{})
		began := c.opts.Now()
		sent, err := area.Send(ctx, b.dir, name)
		if err != nil {
			return err
		}
		// BEFORE THE MANIFEST: a file this copy holds that was to go is not to go from
		// the moment it is a copy.
		c.memory = c.memory.with(finished, sent.Spare)
		if err = c.write(); err != nil {
			return err
		}
		if err = area.Finish(ctx, sent); err != nil {
			return err
		}
		there = append(slices.DeleteFunc(there, func(x backup.Copy) bool { return x.Name == name }),
			backup.Copy{Name: name, Finished: true})
		c.opts.Log.InfoContext(ctx, "backup_copied", "dir", b.dir, "to", c.opts.Where, "files", sent.Files,
			"bytes", sent.Bytes, "took", c.opts.Now().Sub(began).String())
	}
	// ONCE MORE, since one is on its way for as long as the link takes.
	if err := c.opts.Apart(); err != nil {
		return err
	}
	// FROM HERE FOR A NEWER ONE, where a slow link let some be taken meanwhile.
	c.memory.Since = time.Time{}
	c.tidy(ctx, area, there, name)
	c.remember(ctx)
	return nil
}

// finishedAmong names the finished ones of there, oldest first.
func finishedAmong(there []backup.Copy) []string {
	var out []string
	for _, x := range there {
		if x.Finished {
			out = append(out, x.Name)
		}
	}
	slices.Sort(out)
	return out
}

// reach is the bucket, opened where it has not answered yet.
func (c *Copier) reach(ctx context.Context) (Offsite, error) {
	if c.area != nil {
		return c.area, nil
	}
	area, err := c.opts.Open(ctx)
	if err != nil {
		return nil, err
	}
	// ONCE, BEFORE THE FIRST COPY: later on, one begun is this copier's own.
	if err := area.Abandon(ctx); err != nil && ctx.Err() == nil {
		c.opts.Log.WarnContext(ctx, "backup_uploads_not_ended", "to", c.opts.Where, "error", err,
			"detail", "what a stop cut short may stay in the bucket, and be billed: let the credential "+
				"list and abort uploads there, or give the bucket a rule that ends incomplete ones")
	}
	c.area = area
	return area, nil
}

// tidy removes the copies [Keep] lets go and what a stop left of any but newest, then
// the company's files that no copy holds. What cannot be removed now stays until the
// next copy.
func (c *Copier) tidy(ctx context.Context, area Offsite, there []backup.Copy, newest string) {
	// AS A NODE'S OWN ARE: one dated further ahead than the next backup says nothing
	// until the clock gets there.
	ahead := c.opts.Now().Add(c.opts.Schedule.opts.Interval)
	var stamps []time.Time
	for _, x := range there {
		if at, err := time.Parse(Layout, x.Name); x.Finished && err == nil && !at.After(ahead) {
			stamps = append(stamps, at)
		}
	}
	drops := c.opts.Keep.drops(stamps)
	var left []string
	var failed error
	for _, x := range there {
		why := ""
		if at, err := time.Parse(Layout, x.Name); !x.Finished {
			why = "unfinished"
		} else if err == nil && slices.ContainsFunc(drops, at.Equal) {
			why = "kept long enough"
		}
		if why == "" || x.Name == newest {
			left = append(left, x.Name)
			continue
		}
		if err := area.Remove(ctx, x); err != nil {
			failed = errors.Join(failed, err)
			if x.Finished {
				// STILL ONE, for all anybody knows.
				left = append(left, x.Name)
			}
			continue
		}
		c.opts.Log.InfoContext(ctx, "backup_copy_removed", "to", c.opts.Where, "copy", x.Name, "why", why)
	}
	slices.Sort(left)
	c.memory.Copies = left
	var groups []spare
	for _, g := range c.memory.Spare {
		if g.Older = among(g.Older, left); len(g.Older) == 0 {
			err := area.RemoveFiles(ctx, g.Files)
			if err == nil {
				continue
			}
			failed = errors.Join(failed, err)
		}
		groups = append(groups, g)
	}
	c.memory.Spare = groups
	if failed != nil && ctx.Err() == nil {
		c.opts.Log.WarnContext(ctx, "backup_copies_not_removed", "to", c.opts.Where, "error", failed.Error(),
			"detail", "tried again once the next backup is copied; until then the bucket keeps more than it was asked to")
	}
}

// recall reads [copyMemory] back, empty where there is none to go by: the bucket is then
// asked, and what it holds beside the newest copy stays until those copies are gone.
func (c *Copier) recall(ctx context.Context) copyMemory {
	at := c.memoryAt()
	fresh := copyMemory{Where: c.opts.Where}
	body, err := os.ReadFile(at)
	var m copyMemory
	if err == nil {
		err = json.Unmarshal(body, &m)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fresh
	case err != nil:
		c.opts.Log.WarnContext(ctx, "backup_copies_unread", "file", at, "error", err,
			"detail", "what the bucket holds is asked of it at the next copy")
		return fresh
	case m.Where != c.opts.Where:
		return fresh
	}
	// WRITTEN BY A CLOCK THAT WAS WRONG, which would put the word that copies are
	// overdue off until the time it says.
	if now := c.opts.Now(); m.Since.After(now) {
		m.Since = now
	}
	return m
}

func (c *Copier) memoryAt() string { return filepath.Join(c.opts.Schedule.opts.Dir, copiesFile) }

// write keeps the memory for the next look, and over a restart.
func (c *Copier) write() error {
	if err := writeWhole(c.memoryAt(), c.memory); err != nil {
		return fmt.Errorf("backupschedule: note what the bucket holds: %w", err)
	}
	return nil
}

// remember is [Copier.write] where nothing waits for it: a later one says the same.
func (c *Copier) remember(ctx context.Context) {
	if err := c.write(); err != nil {
		c.opts.Log.WarnContext(ctx, "backup_copies_unrecorded", "error", err)
	}
}

// stand notes what the memory says.
func (c *Copier) stand() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Kept, c.status.Newest, c.status.Since = len(c.memory.Copies), time.Time{}, c.memory.Since
	if n := len(c.memory.Copies); n > 0 {
		c.status.Newest, _ = time.Parse(Layout, c.memory.Copies[n-1])
	}
}

// fail notes why a try did not copy, empty once one has.
func (c *Copier) fail(why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Failure = why
}

// sending notes the backup on its way, by when it began, zero once none is.
func (c *Copier) sending(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Copying = at
}
