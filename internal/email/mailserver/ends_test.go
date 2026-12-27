package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/walled"
)

// WHOSE FAULT AN END IS decides what a writer hears. What an email did to its process it
// would do the next time too, so that is a no. Everything else is this machine's, or
// nobody's, and the email comes again.
func TestWhatAnEndSaysOfTheEmail(t *testing.T) {
	ended := func(why walled.Reason) error {
		return fmt.Errorf("it: %w", &walled.EndError{Reason: why, Why: "its kind"})
	}
	late, leave := context.WithCancel(t.Context())
	leave()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want outcome
		why  string
	}{
		{"an answer", t.Context(), nil, outcomeDone, ""},
		{"an answer, and its caller has gone", late, nil, outcomeDone, ""},

		{"a crash", t.Context(), ended(walled.Crashed), "crashed", "its kind"},
		{"too much memory", t.Context(), ended(walled.OutOfRoom), "out_of_room", "the process took more memory than it may have"},
		{"too long", t.Context(), ended(walled.OutOfTime), "out_of_time", "the process computed for longer than it may"},
		{"what walled would not have", t.Context(), ended(walled.BrokeRules), "lied", "its kind"},
		{"what this package would not have", t.Context(), fmt.Errorf("it: %w", lie("the rule")), "lied", "the rule"},
		{"no answer", t.Context(), io.EOF, "lied", "it left without an answer"},
		{"no word at all", t.Context(), io.ErrUnexpectedEOF, "lied", "it left without an answer"},
		{"a crash while its caller goes", late, ended(walled.Crashed), "crashed", "its kind"},

		{"killed", t.Context(), ended(walled.Killed), outcomeKilled, (&walled.EndError{Reason: walled.Killed}).Error()},
		{"no thread for it", t.Context(), ended(walled.OutOfThreads), outcomeKilled, (&walled.EndError{Reason: walled.OutOfThreads}).Error()},
		{"its caller has gone", late, walled.ErrStopped, outcomeStopped, ""},
		{"its caller has gone, without a word", late, io.ErrUnexpectedEOF, outcomeStopped, ""},
		{"no process", t.Context(), fmt.Errorf("%w: no memory", errNotStarted), outcomeNotStarted, "there is no process for it: no memory"},
		{"no process, for a caller who has gone", late, fmt.Errorf("%w: %w", errNotStarted, context.Canceled), outcomeStopped, ""},
		// It crashed, but had not seen the email yet.
		{"a process that fell before it had the email", t.Context(), fmt.Errorf("%w: %w", errNotStarted, ended(walled.Crashed)),
			outcomeNotStarted, "there is no process for it: it: the process crashed: its kind"},
		{"a wall that does not hold", t.Context(), fmt.Errorf("%w: %w: it could read a file", errNotStarted, walled.ErrNotHeld),
			outcomeNotHeld, "there is no process for it: the lock on this process does not hold: it could read a file"},
		{"an email that cannot be read", t.Context(), &unread{fs.ErrClosed}, outcomeFailed, ""},
		{"anything else", t.Context(), errors.New("no descriptor is left"), outcomeFailed, ""},
	} {
		how, why := judged(c.ctx, c.err)
		if how != c.want || why != c.why {
			t.Errorf("%s is %q (%q), want %q (%q)", c.name, how, why, c.want, c.why)
		}
	}
}

// Only what is an email's own fault has the name of one.
func TestTheSetsAreClosed(t *testing.T) {
	for _, how := range []outcome{outcomeDone, outcomeStopped, outcomeKilled, outcomeNotStarted, outcomeNotHeld, outcomeFailed, ""} {
		if Why(how).Valid() {
			t.Errorf("%q is a fault of the email's", how)
		}
	}
	for _, why := range Whys {
		if !why.Valid() {
			t.Errorf("%q is no fault", why)
		}
	}
	for _, job := range Jobs {
		if !job.Valid() || limits[job] == (limit{}) {
			t.Errorf("%q has the limit %+v", job, limits[job])
		}
	}
	if Job("talking").Valid() || Job("").Valid() {
		t.Error("a word that is no job is one")
	}
}

// A stranger can bring a line about with each email he sends, so each stands for all that are
// like it for a minute, and says how many those were.
func TestALineStandsForAMinute(t *testing.T) {
	var l lines
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		about  string
		after  time.Duration
		say    bool
		untold int
	}{
		{"a", 0, true, 0},
		{"a", time.Second, false, 0},
		{"b", time.Second, true, 0},
		{"a", often - time.Nanosecond, false, 0},
		{"a", often, true, 2},
		{"a", often + time.Second, false, 0},
		{"b", often + time.Second, true, 0},
		{"a", 3 * often, true, 1},
		{"a", 5 * often, true, 0},
	} {
		if untold, say := l.now(c.about, at.Add(c.after)); untold != c.untold || say != c.say {
			t.Errorf("%s after %s: %t with %d untold, want %t with %d", c.about, c.after, say, untold, c.say, c.untold)
		}
	}
}
