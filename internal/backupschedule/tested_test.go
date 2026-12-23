package backupschedule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
)

// Test is a restore the node tries: it writes into the scratch it is given and
// answers as the case has it.
func (n *node) Test(_ context.Context, dir, scratch string) error {
	n.t.Helper()
	if _, err := os.Stat(scratch); err != nil {
		n.t.Errorf("a test restore was given no scratch: %v", err)
	}
	n.tried = append(n.tried, dir)
	n.write(filepath.Join(scratch, "store.db"), 10)
	if len(n.tests) == 0 {
		return nil
	}
	next := n.tests[0]
	n.tests = n.tests[1:]
	return next(dir)
}

func (n *node) Withdraw(_ context.Context, dir string) error {
	if n.deaf {
		return errors.New("the coordination store did not answer")
	}
	n.withdrawn = append(n.withdrawn, dir)
	return nil
}

func passes(string) error { return nil }

// fails is a test of a backup no restore would take.
func fails(dir string) error {
	return fmt.Errorf("%w: %s/store.db has SHA-256 aa and the backup recorded bb", backup.ErrUnverified, dir)
}

// until runs the schedule look by look until it comes to that.
func (n *node) until(what string, done func() bool) {
	n.t.Helper()
	for range 3 * 24 * 60 {
		if done() {
			return
		}
		n.past += n.s.Run(n.t.Context())
	}
	n.t.Fatalf("three days passed without %s:\n%s", what, n.logs.String())
}

// THE FIRST BACKUP IS TESTED AS SOON AS IT IS THERE, and the newest once a day from
// then on, however often the node restarts.
//
// Mutations: forget the last test at a start, and each start tests one; go by
// the backup's own time, and none is tested twice.
func TestTheNewestBackupIsTestedOnceADay(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	newest := func(dir string) error {
		if last := n.taken[len(n.taken)-1]; dir != last {
			t.Errorf("%s was tested beside %s, the newest", dir, last)
		}
		return nil
	}
	n.tests = slices.Repeat([]func(string) error{newest}, 9)
	n.passes(FirstAfter + Spread + 2*Every)
	if len(n.taken) != 1 || len(n.tried) != 1 {
		t.Fatalf("%d backups and %d test restores in the first half hour, want one of each", len(n.taken), len(n.tried))
	}
	for range 23 {
		n.start()
		n.passes(time.Hour)
	}
	if len(n.tried) != 1 {
		t.Errorf("%d test restores within a day, over 23 starts; want the first alone", len(n.tried))
	}
	n.passes(2 * time.Hour)
	if len(n.tried) != 2 {
		t.Errorf("%d test restores in the hour after the day, want the second", len(n.tried))
	}
	n.passes(3 * TestEvery)
	if len(n.tried) != 5 {
		t.Errorf("%d test restores three days later, want one a day more", len(n.tried))
	}
	if got := n.s.Status().Test; got.Passed.IsZero() || !got.Since.IsZero() || got.Owed != "" {
		t.Errorf("the schedule stands at %+v, want the last to have passed and none owed", got)
	}
	if len(n.tested) != 5 || slices.ContainsFunc(n.tested, func(t Test) bool { return t.Err != nil }) {
		t.Errorf("the history holds %+v, want five that passed", n.tested)
	}
}

// A BACKUP THAT FAILS ITS TEST IS NO BACKUP: the fleet is told so, another is taken
// at once and tested as soon as it is there. The failed one stays until then,
// though the rule keeps one, and goes whichever way that one's test went.
//
// Mutations: count it, and none is taken for six hours; remove it as it fails, and
// a wrong test takes the only backup there is.
func TestABackupThatFailsItsTestIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.opts.Keep = Keep{Last: 1}
	n.start()
	n.tests = []func(string) error{fails}
	n.until("a test restore", func() bool { return len(n.tried) == 1 })
	failed, since := n.taken[0], n.past
	if got := n.s.Status(); got.Kept != 0 || got.Test.Refused.Format(Layout) != filepath.Base(failed) {
		t.Errorf("the schedule stands at %+v, want none kept and %s refused", got, failed)
	}
	if !slices.Equal(n.withdrawn, []string{failed}) {
		t.Errorf("the fleet was told not to count %v, want %s", n.withdrawn, failed)
	}

	n.until("another backup", func() bool { return len(n.taken) == 2 })
	if n.past-since > 2*Every {
		t.Errorf("another was taken %s after the first failed its test, want it at once", n.past-since)
	}
	if got := n.held(); !slices.Contains(got, filepath.Base(failed)) {
		t.Errorf("the failed one is gone before another was tested: %v", got)
	}
	n.until("its test restore", func() bool { return len(n.tried) == 2 })
	if n.past-since > 4*Every {
		t.Errorf("it was tested %s after the first failed, want it as soon as it was there", n.past-since)
	}
	if got, want := n.held(), []string{filepath.Base(n.taken[1])}; !slices.Equal(got, want) {
		t.Errorf("once another passed the node holds %v, want %v", got, want)
	}
	if got := n.s.Status(); got.Kept != 1 || !got.Test.Refused.IsZero() || !got.Test.Since.IsZero() || got.Test.Passed.IsZero() {
		t.Errorf("the schedule stands at %+v, want one kept that passed", got)
	}
	if len(n.tested) != 2 || !n.tested[0].Refused() || n.tested[1].Err != nil || n.tested[1].Refused() {
		t.Errorf("the history holds %+v, want one that failed and one that passed", n.tested)
	}
}

// WHERE THE NEXT FAILS TOO THE INTERVAL GOES ON: what is wrong then is not one bad
// copy, and copying again and again would not mend it. The older ones stay as they
// are, none of them tested in its place, and of those that failed the last alone.
//
// Mutations: keep every one that failed, and they fill the disk; go back to an
// older one, and a test that is wrong itself takes them all.
func TestTestsThatGoOnFailingTouchNoOtherBackup(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	older := []string{n.hold(44 * time.Hour), n.hold(20 * time.Hour)}
	n.start()
	// The one after the first that fails is not there at the first try, nor the
	// second.
	broken := n.refuse(errors.New("the store will not be read"))
	n.takes = []func(string) error{nil, broken, broken}
	n.tests = []func(string) error{fails, fails, fails}
	var at []time.Duration
	for tested := range 4 {
		n.until("another test restore", func() bool { return len(n.tried) == tested+1 })
		at = append(at, n.past)
		if tested < 3 {
			if got, want := n.held(), append(slices.Clone(older), filepath.Base(n.tried[tested])); !slices.Equal(got, want) {
				t.Errorf("after %d that failed the node holds %v, want %v", tested+1, got, want)
			}
		}
	}
	taken := slices.Delete(slices.Clone(n.taken), 1, 3)
	if !slices.Equal(n.tried, taken) {
		t.Errorf("tested %v, want each new backup and nothing else: %v", n.tried, taken)
	}
	for i, least := range []time.Duration{0, n.opts.Interval, n.opts.Interval} {
		if gap := at[i+1] - at[i]; gap < least || gap > least+retryFirst*4 {
			t.Errorf("test %d came %s after the one before, want about %s", i+2, gap, least)
		}
	}
	if got := n.s.Status().Test; !got.Refused.IsZero() || !got.Since.IsZero() {
		t.Errorf("one passed and the schedule stands at %+v", got)
	}
}

// A SHORT DISK TAKES THE FAILED ONE FIRST, before a backup somebody could restore,
// but not where it is all there is: the test may be what was wrong.
//
// Mutations: weigh it with the newest, and it stays while a good one goes; take it
// where nothing else is left, and the node holds none.
func TestTheFailedOneIsTheFirstToGo(t *testing.T) {
	t.Parallel()
	for name, others := range map[string][]time.Duration{"beside others": {50 * time.Hour, 8 * time.Hour}, "alone": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			var want []string
			for _, ago := range others {
				want = append(want, n.hold(ago))
			}
			failed := n.hold(2 * time.Hour)
			if len(others) == 0 {
				want = []string{failed}
			}
			n.start()
			n.s.remember(t.Context(), memory{Refused: failed, InARow: 1})
			// Each is eleven bytes.
			n.room = backup.Room{Free: 100, Leaves: 111}
			n.s.Run(t.Context())
			if got := n.held(); !slices.Equal(got, want) {
				t.Errorf("the node holds %v, want %v", got, want)
			}
		})
	}
}

// A TEST THAT COULD NOT BE RUN IS NO WORD AGAINST ITS BACKUP: it is tried again,
// soon for a cause that passes by itself, hourly for a disk with no room and
// further and further apart for a failure. What somebody has to end is told once,
// and one stays owed since the first was due, over a restart too.
//
// Mutations: take any error for the backup's, and a full disk replaces every
// backup; start Since over at each try, and a week without a test reads as an hour.
func TestATestThatCouldNotBeRunIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want TestStatus
		gaps []time.Duration
		told int
	}{
		"beside somebody's backup": {backup.ErrBackupRunning, TestStatus{Owed: SkipBusy},
			slices.Repeat([]time.Duration{5 * time.Minute}, 4), 0},
		"with no room": {&backup.NoRoomError{Testing: true, Needs: 200, Free: 100},
			TestStatus{Owed: SkipNoRoom, Needs: 200, Free: 100}, slices.Repeat([]time.Duration{time.Hour}, 4), 1},
		"failing": {errors.New("the scratch directory cannot be made"), TestStatus{Owed: SkipFailed},
			[]time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			n.tests = slices.Repeat([]func(string) error{func(string) error { return tc.err }}, 9)
			// When each of five tries was.
			var at []time.Duration
			for len(at) < 5 && n.past < n.opts.Interval {
				look := n.past
				if n.past += n.s.Run(t.Context()); len(n.tried) > len(at) {
					at = append(at, look)
				}
			}
			if len(at) < 5 {
				t.Fatalf("%d tries in %s, want five", len(at), n.opts.Interval)
			}
			var gaps []time.Duration
			for i := range tc.gaps {
				gaps = append(gaps, at[i+1]-at[i])
			}
			if !slices.Equal(gaps, tc.gaps) {
				t.Errorf("tried again after %v, want %v", gaps, tc.gaps)
			}
			want := tc.want
			want.Since = noon.Add(at[0])
			if got := n.s.Status().Test; got != want {
				t.Errorf("the schedule stands at\n%+v, want\n%+v", got, want)
			}
			if len(n.tested) != tc.told || len(n.withdrawn) != 0 || len(n.taken) != 1 {
				t.Errorf("told of %d, withdrew %v and took %d backups; want %d, none and the first alone",
					len(n.tested), n.withdrawn, len(n.taken), tc.told)
			}
			n.start()
			n.s.Run(t.Context())
			if got := n.s.Status().Test; !got.Since.Equal(want.Since) {
				t.Errorf("after a restart one is owed since %s, want %s", got.Since, want.Since)
			}
			if left := n.held(); len(left) != 1 {
				t.Errorf("beside its backup the node holds %v", left)
			}
		})
	}
}

// A NODE SAYS THAT NOTHING SHOWS ITS BACKUPS WOULD RESTORE once it is more than one
// bad copy, or one test held up: as the second in a row fails, or a day after one
// was due that has not passed, until one does. It says so on its own clock, between
// two looks and over a restart too.
//
// Mutations: say it of the first that fails, and every bad copy replaced within
// minutes is a finding; judge it as a look ends, and it comes a look late; read how
// many failed in a row from the last test alone, and a restart forgets them.
func TestANodeSaysWhenNothingShowsItsBackupsWouldRestore(t *testing.T) {
	t.Parallel()
	said := func(t *testing.T, n *node, when string, want bool, inARow int) {
		t.Helper()
		if got := n.s.Status().Test; got.Unproven != want || got.InARow != inARow {
			t.Errorf("%s the schedule stands at %+v, want unproven %t and %d in a row", when, got, want, inARow)
		}
	}
	t.Run("failing", func(t *testing.T) {
		t.Parallel()
		n := newNode(t)
		n.tests = []func(string) error{fails, fails}
		for i, when := range []string{"after one that failed", "after the next failed too", "once one passed"} {
			n.until("another test restore", func() bool { return len(n.tried) == i+1 })
			said(t, n, when, i == 1, []int{1, 2, 0}[i])
			n.start()
			n.s.Run(t.Context())
			said(t, n, when+", and the node started again", i == 1, []int{1, 2, 0}[i])
		}
	})
	t.Run("held up", func(t *testing.T) {
		t.Parallel()
		n := newNode(t)
		n.tests = slices.Repeat([]func(string) error{func(string) error { return errors.New("no scratch can be made") }}, 99)
		var due time.Duration
		for len(n.tried) == 0 {
			due = n.past
			n.past += n.s.Run(t.Context())
		}
		n.past = due + TestEvery - time.Second
		said(t, n, "a second short of the day", false, 0)
		n.past = due + TestEvery
		said(t, n, "a day after one was due", true, 0)
		n.start()
		n.s.Run(t.Context())
		said(t, n, "after a restart", true, 0)
		n.tests = nil
		n.until("one that passed", func() bool { return !n.s.Status().Test.Passed.IsZero() })
		said(t, n, "once one passed", false, 0)
	})
}

// ONE WAITS FOR A NODE THAT IS CATCHING UP OR ON ITS WAY DOWN, as a backup does.
func TestATestWaitsForTheNodeToBeReady(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.until("a backup", func() bool { return len(n.taken) == 1 })
	n.skip = SkipBehind
	n.passes(time.Hour)
	if got := n.s.Status().Test; len(n.tried) != 0 || got.Owed != SkipBehind || got.Since.IsZero() {
		t.Errorf("%d test restores on a node behind its logs, which stands at %+v", len(n.tried), got)
	}
	n.skip = ""
	n.passes(retryFirst + Every)
	if len(n.tried) != 1 {
		t.Errorf("%d test restores once the node caught up, want one", len(n.tried))
	}
}

// A TEST WITH NO ROOM TAKES THE ROOM OF OLDER ONES, as a backup does, once: a
// newest that is known to restore is worth more than one more to go back to.
//
// Mutation: put it off at once, and a disk the backups fill never tests one.
func TestATestWithNoRoomTakesTheRoomOfAnOlderOne(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	older, newest := n.hold(26*time.Hour), n.hold(time.Hour)
	n.start()
	n.past += FirstAfter + Spread
	n.tests = []func(string) error{func(string) error { return &backup.NoRoomError{Testing: true, Needs: 111, Free: 100} }, passes}
	n.s.Run(t.Context())
	if got := n.held(); len(n.tried) != 2 || !slices.Equal(got, []string{newest}) {
		t.Errorf("%d tries, and the node holds %v; want the second beside %s alone, %s gone", len(n.tried), got, newest, older)
	}
	if got := n.s.Status().Test; got.Passed.IsZero() || got.Owed != "" {
		t.Errorf("the schedule stands at %+v, want it to have passed", got)
	}
}

// A NEWER BUILD'S BACKUP IS NOT A BAD ONE: a node put back to an older build says
// nothing of it, and tests the next of its own.
//
// Mutation: take it for refused, and a roll back loses the node its newest backup.
func TestANewerBuildsBackupIsNotTested(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.tests = []func(string) error{func(string) error { return backup.ErrIncompatible }}
	n.passes(5 * time.Hour)
	if got := n.s.Status().Test; len(n.tried) != 1 || !got.Refused.IsZero() || got.Owed != "" {
		t.Errorf("%d tries in five hours, and the schedule stands at %+v; want one, and nothing against it", len(n.tried), got)
	}
	if len(n.tested) != 0 || len(n.withdrawn) != 0 {
		t.Errorf("told of %+v and withdrew %v, want neither", n.tested, n.withdrawn)
	}
	n.passes(2 * time.Hour)
	if len(n.tried) != 2 || n.tried[1] != n.taken[1] {
		t.Errorf("tested %v, want this build's own next: %v", n.tried, n.taken)
	}
}

// NEITHER A STOP NOR A BACKUP THAT WENT MEANWHILE IS A FAILED TEST, though each
// ends one in the words of a bad file, and nothing it wrote is left, by a crash
// either.
//
// Mutations: read the error alone, and each of them replaces a good backup.
func TestATestCutShortSaysNothingOfItsBackup(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]func(n *node, stop func()) error{
		"a stop": func(_ *node, stop func()) error { stop(); return context.Canceled },
		"one taken in its place": func(n *node, _ func()) error {
			if _, _, err := n.s.TakeNow(n.t.Context()); err != nil {
				n.t.Errorf("TakeNow: %v", err)
			}
			return errors.New("it is gone")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			n.opts.Keep = Keep{Last: 1}
			crashed := filepath.Join(n.opts.Dir, scratchDir)
			n.write(filepath.Join(crashed, "store.db"), 10)
			n.start()
			n.until("a backup", func() bool { return len(n.taken) == 1 })
			if _, err := os.Stat(crashed); err == nil {
				t.Error("what a crash left of a test restore is still there")
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			n.tests = []func(string) error{func(string) error {
				return fmt.Errorf("%w: %w", backup.ErrUnverified, cut(n, stop))
			}}
			n.s.Run(ctx)
			if got := n.s.Status().Test; len(n.tried) != 1 || !got.Refused.IsZero() || len(n.tested) != 0 || len(n.withdrawn) != 0 {
				t.Errorf("%d tries, the schedule at %+v, told of %+v and withdrew %v; want one and nothing said of it",
					len(n.tried), got, n.tested, n.withdrawn)
			}
			if got := n.held(); len(got) != 1 {
				t.Errorf("the node holds %v, want its backup alone", got)
			}
			n.past += Every
			n.s.Run(t.Context())
			if last := n.taken[len(n.taken)-1]; len(n.tried) != 2 || n.tried[1] != last {
				t.Errorf("tested %v, want %s at the next look", n.tried, last)
			}
		})
	}
}

// THE FLEET IS ASKED UNTIL IT NO LONGER COUNTS A BACKUP THAT FAILED, said once and
// then no more: a log is trimmed on that backup's word until then.
//
// Mutation: ask once, and a coordination store that did not answer leaves it
// counted.
func TestAFailedBackupIsWithdrawnUntilTheFleetHasIt(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.deaf = true
	n.takes = append([]func(string) error{nil}, slices.Repeat([]func(string) error{
		func(string) error { return &backup.NoRoomError{Needs: 200, Free: 100} }}, 9)...)
	n.tests = []func(string) error{fails}
	n.until("a test restore", func() bool { return len(n.tried) == 1 })
	n.passes(10 * time.Minute)
	if said := strings.Count(n.logs.String(), "backup_test_not_withdrawn"); said != 1 {
		t.Errorf("said %d times that the fleet still counts it, want once", said)
	}
	n.deaf = false
	n.passes(10 * time.Minute)
	if !slices.Equal(n.withdrawn, n.taken[:1]) {
		t.Errorf("the fleet was told not to count %v, want %v once", n.withdrawn, n.taken[:1])
	}
}

// WHAT THE SCHEDULE REMEMBERS OF ITS TESTS IS GONE BY ONLY WHERE IT CAN BE: one it
// cannot read, or that a wrong clock wrote, is no reason to put a test off, and one
// it cannot write is none to test at every look.
//
// Mutations: believe a time ahead of now, and none is tested until then; forget
// that a write failed, and four hours test 240 times.
func TestAMemoryThatCannotBeGoneByTestsAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spoil func(n *node)
		tried int
	}{
		"it passed an hour ago": {func(n *node) { n.s.remember(n.t.Context(), memory{Passed: n.now().Add(-time.Hour)}) }, 0},
		"ahead of now":          {func(n *node) { n.s.remember(n.t.Context(), memory{Passed: n.now().Add(40 * time.Hour)}) }, 1},
		"not its own words":     {func(n *node) { n.write(filepath.Join(n.opts.Dir, memoryFile), 3) }, 1},
		"never written":         {func(n *node) { n.write(filepath.Join(n.opts.Dir, memoryFile, "in-its-place"), 1) }, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			n.hold(time.Hour)
			n.start()
			tc.spoil(n)
			n.passes(FirstAfter + Spread + 3*time.Hour)
			if len(n.tried) != tc.tried {
				t.Errorf("%d test restores in three hours, want %d:\n%s", len(n.tried), tc.tried, n.logs.String())
			}
			if said := strings.Count(n.logs.String(), "backup_tests_unread"); said > 1 {
				t.Errorf("it was said %d times that it cannot be read, want once", said)
			}
		})
	}
}
