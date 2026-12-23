package backupschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/backup"
)

// TestEvery is how old the last test restore that passed may be before the newest
// backup is tested again. A DAY: a test reads what a backup writes, so one beside
// the default's four adds a quarter to them, and a disk that damages what it holds
// is found out with most of the week left in which a log still reaches back to an
// older backup (docs/guides/retention.md, "Proving a restore").
const TestEvery = 24 * time.Hour

// What a test keeps beside the backups, neither under a name [Layout] reads:
// memoryFile holds [memory], and scratchDir the copy being opened.
const (
	memoryFile = "tests.json"
	scratchDir = ".test-restore"
)

// Test is a test restore that ended, or could not be run.
type Test struct {
	// Dir is the backup it was of.
	Dir string

	// Err is nil for one that passed, and [backup.ErrUnverified] where no restore
	// would take the backup. Any other is why the test could not be run.
	Err error
}

// Refused reports a test that found no restore would take its backup.
func (t Test) Refused() bool { return errors.Is(t.Err, backup.ErrUnverified) }

// TestStatus is where a schedule's test restores stand.
type TestStatus struct {
	// Passed is when the last one that passed ended, zero where none has.
	Passed time.Time

	// Refused is when the backup began that the last one found no restore would
	// take, zero where it passed, and InARow how many in a row have come to that.
	Refused time.Time
	InARow  int

	// Since is when one was first due that has not passed, zero where none is.
	Since time.Time

	// Unproven reports a node whose backups nothing shows would restore, where one
	// that failed was not merely a bad copy, nor one that is due merely held up: two
	// in a row failed, or [TestEvery] has gone by since one was due.
	Unproven bool

	// Owed is why the one that is due could not be run, and empty where nothing
	// kept it. Needs and Free are the bytes a disk without the room wanted and had,
	// Needs zero where nobody could say.
	Owed        Skip
	Needs, Free int64
}

// memory is what the schedule keeps of its test restores from one look to the
// next, and over a restart.
type memory struct {
	// Passed and Since are [TestStatus]'s.
	Passed time.Time `json:"passed,omitzero"`
	Since  time.Time `json:"since,omitzero"`

	// Refused names the backup the last one found no restore would take, empty
	// where it passed, and InARow is how many in a row have come to that.
	Refused string `json:"refused,omitempty"`
	InARow  int    `json:"in_a_row"`
}

// refusedAt is when the refused backup began, zero where there is none.
func (m memory) refusedAt() time.Time {
	at, err := time.Parse(Layout, m.Refused)
	if err != nil {
		return time.Time{}
	}
	return at
}

// tester is what [Schedule.Run]'s goroutine alone keeps of its test restores.
type tester struct {
	// retry is when one that could not be run is tried again, and failures how many
	// in a row ended in an error.
	retry    time.Time
	failures int

	// foreign is the backup a newer build took, which this one cannot test, and
	// withdrawn the refused one the fleet no longer counts.
	foreign, withdrawn string
}

// recall reads [memory] back, empty where there is none to go by: the newest
// backup is then tested again, which says it afresh.
func (s *Schedule) recall(ctx context.Context) memory {
	path := filepath.Join(s.opts.Dir, memoryFile)
	body, err := os.ReadFile(path)
	var m memory
	if err == nil {
		err = json.Unmarshal(body, &m)
	}
	switch now := s.opts.Now(); {
	case errors.Is(err, fs.ErrNotExist):
		return memory{}
	case err != nil:
		if s.once(path) {
			s.opts.Log.WarnContext(ctx, "backup_tests_unread", "file", path, "error", err,
				"detail", "when a backup last passed a test restore is unknown, so the newest is tested again")
		}
		return memory{}
	case m.Passed.After(now), m.Since.After(now), m.refusedAt().After(now):
		// WRITTEN BY A CLOCK THAT WAS WRONG, which would put the next test off until
		// the time it says.
		return memory{}
	}
	return m
}

// remember writes m for the next look.
func (s *Schedule) remember(ctx context.Context, m memory) {
	path := filepath.Join(s.opts.Dir, memoryFile)
	if err := writeWhole(path, m); err != nil {
		// IN AN HOUR, not at the next look, which would read what the last one left
		// and test the same backup again.
		s.tests.retry = s.opts.Now().Add(retryMost)
		s.opts.Log.WarnContext(ctx, "backup_test_unrecorded", "file", path, "error", err,
			"retry_in", retryMost.String())
	}
}

// writeWhole writes v at path as JSON, whole or not at all.
func writeWhole(path string, v any) error {
	part := path + ".part"
	body, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(part, body, 0o600)
	}
	if err == nil {
		err = os.Rename(part, path)
	}
	if err != nil {
		_ = os.Remove(part)
	}
	return err
}

// show is where the tests stand from now on.
func (s *Schedule) show(m memory, owed Skip, needs, free int64) (news bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	news = s.status.Test.Owed != owed
	s.status.Test = TestStatus{Passed: m.Passed, Refused: m.refusedAt(), InARow: m.InARow, Since: m.Since,
		Owed: owed, Needs: needs, Free: free}
	return news
}

// testable is the newest backup, and whether a test restore of it is due.
func (s *Schedule) testable(on shelf) (held, bool) {
	if len(on.copies) == 0 {
		return held{}, false
	}
	newest, now := on.copies[len(on.copies)-1], s.opts.Now()
	switch {
	case now.Before(s.first), now.Before(s.tests.retry), newest.dir == s.tests.foreign:
		return held{}, false
	case on.tests.Refused != "":
		// ONE TAKEN SINCE, never an older one in its place: a test that is wrong
		// itself would go back through every backup there is.
		return newest, newest.at.After(on.tests.refusedAt())
	}
	return newest, !now.Before(on.tests.Passed.Add(TestEvery))
}

// test runs the test restore that is due, where one is and may be.
func (s *Schedule) test(ctx context.Context, on shelf) {
	s.withdraw(ctx, on.tests)
	newest, due := s.testable(on)
	if !due {
		return
	}
	m := on.tests
	if m.Since.IsZero() {
		// WRITTEN BEFORE IT BEGINS, so one a crash ends each time is still seen to
		// have been due since the first.
		m.Since = s.opts.Now()
		s.remember(ctx, m)
	}
	if why, detail := s.opts.Ready(ctx); why != "" {
		s.postpone(ctx, m, newest, why, errors.New(detail))
		return
	}
	err := s.restore(ctx, newest)
	var short *backup.NoRoomError
	if errors.As(err, &short) && s.giveWay(ctx, on, short) {
		err = s.restore(ctx, newest)
	}
	switch {
	case err == nil:
		s.tested(ctx, on, newest, memory{Passed: s.opts.Now()}, nil)
	case ctx.Err() != nil, !finishedIn(newest.dir):
		// A STOP, or a backup somebody's own took the place of meanwhile: the next
		// look tests what is there then.
	case errors.Is(err, backup.ErrIncompatible):
		// A NEWER BUILD'S, which that build can restore. This one's next is tested.
		s.tests.foreign = newest.dir
	case errors.Is(err, backup.ErrBackupRunning):
		s.postpone(ctx, m, newest, SkipBusy, err)
	case errors.As(err, new(*backup.NoRoomError)):
		s.postpone(ctx, m, newest, SkipNoRoom, err)
	case errors.Is(err, backup.ErrUnverified):
		m.Refused, m.InARow = filepath.Base(newest.dir), m.InARow+1
		s.tested(ctx, on, newest, m, err)
	default:
		s.postpone(ctx, m, newest, SkipFailed, err)
	}
}

// restore runs one test restore, and leaves nothing of what it wrote.
func (s *Schedule) restore(ctx context.Context, c held) error {
	scratch := filepath.Join(s.opts.Dir, scratchDir)
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return fmt.Errorf("backupschedule: create %s: %w", scratch, err)
	}
	defer s.clearScratch(ctx)
	return s.opts.Taker.Test(ctx, c.dir, scratch)
}

// clearScratch removes what a test wrote, and what a stop left of one.
func (s *Schedule) clearScratch(ctx context.Context) {
	scratch := filepath.Join(s.opts.Dir, scratchDir)
	if err := os.RemoveAll(scratch); err != nil && s.once(scratch) {
		s.opts.Log.WarnContext(ctx, "backup_schedule_not_removed", "dir", scratch, "why", "a test restore's",
			"error", err)
	}
}

// finishedIn reports whether dir holds a finished backup.
func finishedIn(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, backup.ManifestName))
	return !errors.Is(err, fs.ErrNotExist)
}

// tested notes how a test restore of c ended, err nil where it passed. The one
// refused before it is no longer kept: there is a newer one, whichever way that
// one's test went.
func (s *Schedule) tested(ctx context.Context, on shelf, c held, m memory, err error) {
	if on.refused.dir != "" {
		s.remove(ctx, on.refused.dir, "it failed its test restore, and a later one has been tested")
	}
	s.tests.retry, s.tests.failures = time.Time{}, 0
	s.remember(ctx, m)
	// A FAILED ONE CHANGES WHAT IS KEPT, and when the next is due.
	if now, unread := s.finished(ctx); unread == nil {
		s.stand(ctx, now)
	}
	s.show(m, "", 0, 0)
	if err == nil {
		s.opts.Log.InfoContext(ctx, "backup_test_passed", "dir", c.dir)
	} else {
		s.opts.Log.WarnContext(ctx, "backup_test_refused", "dir", c.dir, "in_a_row", m.InARow, "error", err.Error(),
			"detail", "no restore would take this backup: the fleet no longer counts it, another is taken, "+
				"and it is kept until that one has been tested")
	}
	s.withdraw(ctx, m)
	s.opts.Tested(ctx, Test{Dir: c.dir, Err: err})
}

// postpone notes a test restore that is due and was not run, told when the reason
// is news and does not pass by itself.
func (s *Schedule) postpone(ctx context.Context, m memory, c held, why Skip, err error) {
	retry, failures := retryFirst, 0
	var needs, free int64
	var short *backup.NoRoomError
	switch {
	case errors.As(err, &short):
		retry, needs, free = retryMost, short.Needs, short.Free
	case why == SkipFailed:
		failures = s.tests.failures + 1
		retry = backoff.Doubling(failures, retryFirst, retryMost)
	}
	s.tests.retry, s.tests.failures = s.opts.Now().Add(retry), failures
	if !s.show(m, why, needs, free) {
		return
	}
	told := []any{"dir", c.dir, "reason", string(why), "retry_in", retry.String(), "detail", err.Error()}
	if why.passes() {
		s.opts.Log.InfoContext(ctx, "backup_test_skipped", told...)
		return
	}
	s.opts.Log.WarnContext(ctx, "backup_test_skipped", told...)
	s.opts.Tested(ctx, Test{Dir: c.dir, Err: err})
}

// withdraw has the fleet no longer count the backup a test refused, asked again
// at each look until it does: a log is trimmed on that backup's word until then.
func (s *Schedule) withdraw(ctx context.Context, m memory) {
	if m.Refused == "" || m.Refused == s.tests.withdrawn {
		return
	}
	dir := filepath.Join(s.opts.Dir, m.Refused)
	if err := s.opts.Taker.Withdraw(ctx, dir); err != nil {
		if ctx.Err() == nil && s.once(dir) {
			s.opts.Log.WarnContext(ctx, "backup_test_not_withdrawn", "dir", dir, "error", err,
				"detail", "the fleet still counts a backup that failed its test restore; asked again every minute")
		}
		return
	}
	s.tests.withdrawn = m.Refused
}
