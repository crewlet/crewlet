package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/sourcetree"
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
		{"an email that can't be sent", t.Context(), fmt.Errorf("it: %w", errUnfit), outcomeUnfit, ""},
		{"a name that can't be said", t.Context(), errNoName, outcomeUnfit, ""},
		{"anything else", t.Context(), errors.New("no descriptor is left"), outcomeFailed, ""},
	} {
		how, why := judged(c.ctx, c.err)
		if how != c.want || why != c.why {
			t.Errorf("%s is %q (%q), want %q (%q)", c.name, how, why, c.want, c.why)
		}
	}
}

// A PROOF THAT WAITS HAS NO PLACE, and has one again before its process hears the answer and
// computes on. What waits so is held to its length: beyond that one waits in its place.
func TestAProofRestsWhileItWaits(t *testing.T) {
	within, end := context.WithTimeout(t.Context(), time.Minute) // else this would hang where a place is missing
	defer end()
	const longest = mailread.MaxMessage
	for _, c := range []struct {
		others, size int64
		rests        bool
	}{{0, longest, true}, {0, 0, true}, {mostResting - longest, longest, true}, {mostResting - longest + 1, longest, false}, {mostResting, 100, false}} {
		s := New(Options{})
		s.resting.Store(c.others)
		at := &place{s: s, size: c.size}
		if err := at.take(within); err != nil {
			t.Fatal(err)
		}
		err := at.rest(within, func() error {
			if rests := len(s.places) == 0; rests != c.rests {
				t.Errorf("one of %d bytes beside %d waits without a place: %t", c.size, c.others, rests)
			}
			return nil
		})
		if err != nil || len(s.places) != 1 || s.resting.Load() != c.others {
			t.Errorf("one of %d bytes comes back to %d places, %d bytes and %v", c.size, len(s.places), s.resting.Load(), err)
		}
		if at.give(); len(s.places) != 0 {
			t.Errorf("one of %d bytes leaves %d places taken", c.size, len(s.places))
		}
	}

	// Others have both by the time that it wants one again, for longer than its caller waits.
	s := New(Options{})
	ctx, leave := context.WithCancelCause(within)
	why := errors.New("its sender has gone")
	at := &place{s: s}
	if err := at.take(ctx); err != nil {
		t.Fatal(err)
	}
	err := at.rest(ctx, func() error {
		for range atOnce {
			if err := (&place{s: s}).take(ctx); err != nil {
				t.Error(err)
			}
		}
		leave(why)
		return nil
	})
	if at.give(); !errors.Is(err, why) || len(s.places) != atOnce {
		t.Errorf("without a place to come back to it is %v, with %d taken", err, len(s.places))
	}
}

// Only what is an email's own fault has the name of one.
func TestTheSetsAreClosed(t *testing.T) {
	for _, how := range []outcome{outcomeDone, outcomeStopped, outcomeKilled, outcomeNotStarted, outcomeNotHeld, outcomeFailed, outcomeUnfit, outcomeNoRoom, outcomeNotServed, ""} {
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

// THE PAGE SAYS WHAT THESE PROCESSES MAY TAKE OF A SERVER, and whoever plans one goes by it.
func TestThePageHasTheLimits(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "email.md"))
	if err != nil {
		t.Fatal(err)
	}
	open, deliver := limits[JobProof], limits[JobDeliver]
	for _, want := range []string{
		fmt.Sprintf("| Emails worked on at the same time | %d |\n| Memory to open an email | %d MiB |\n| Memory to deliver one | %d MiB |\n| Processor time for either | %d seconds |\n"+
			"| Memory to take emails in, for all at once | %d MiB |\n", atOnce, open.memory>>20, deliver.memory>>20, open.cpu/time.Second, limits[JobTalk].memory>>20),
		fmt.Sprintf("| One email | %d MiB |\n| Emails of one address | %d MiB, and %d MiB for one that [the server knows](#how-much-at-once) |\n"+
			"| Emails of one [network](#how-much-at-once) | %d MiB |\n| Emails of one /48 of IPv6, and of one /32 | %d MiB, and %d MiB |\n| All of them | %d MiB |\n\n"+
			"A server whose disk has less than %d GiB free takes no email",
			smtptalk.MaxMessage>>20, halves[email.Host]*textsOfNetwork/2>>20, halves[email.Near]*textsOfNetwork/2>>20, textsOfNetwork>>20,
			halves[email.Wide]*textsOfNetwork/2>>20, halves[email.Far]*textsOfNetwork/2>>20, mostTexts>>20, staysFree>>30),
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the page has another table than\n%s", want)
		}
	}
	if limits[JobReading] != open || deliver.cpu != open.cpu {
		t.Errorf("the page has one row for limits that differ: %+v", limits)
	}
}

// EACH END THAT NOBODY WANTED HAS ITS LINE, by whose name an alarm knows it, and at the level
// that an admin hears of.
func TestWhatTheLogSaysOfAnEnd(t *testing.T) {
	for how, want := range map[outcome]string{
		outcome(WhyLied): "level=ERROR msg=email_worker_lied", outcome(WhyCrashed): "level=ERROR msg=email_worker_lost", outcomeKilled: "level=ERROR msg=email_worker_lost",
		outcome(WhyOutOfRoom): "level=WARN msg=email_worker_ended", outcome(WhyOutOfTime): "level=WARN msg=email_worker_ended",
		outcomeNotStarted: "level=ERROR msg=email_worker_not_started", outcomeNotHeld: "level=ERROR msg=email_lock_open",
		outcomeDone: "", outcomeStopped: "", outcomeFailed: "", outcomeUnfit: "", outcomeNoRoom: "level=WARN msg=email_no_room",
		outcomeNotServed: "level=ERROR msg=email_not_served",
	} {
		said := logged(t)
		New(Options{}).tell(event{JobReading, how}, "io_uring worked")
		got := said.String()
		if want == "" && got == "" {
			continue
		}
		whose := " job=reading"
		if how == outcomeNoRoom || how == outcomeNotServed { // which are no process's
			whose = ""
		}
		if !strings.Contains(got, want+" ") || !strings.HasSuffix(got, " component=email.mailserver"+whose+" why=\"io_uring worked\" untold=0\n") {
			t.Errorf("of %q the log says %q, want %s", how, got, want)
		}
	}
}

// A WALL THAT DOES NOT HOLD IS TOLD AT ONCE, whichever process it was found in, so that no email is
// opened on that machine any more. No other end is told: an email that breaks its process says
// nothing of the walls, and a stranger could else shut the server to everybody.
//
// Mutations, each red: tell nobody; tell of an end that an email can bring about.
func TestAWallThatDoesNotHoldIsToldAtOnce(t *testing.T) {
	var told []error
	s := opened(t, Options{NotHeld: func(err error) { told = append(told, err) }})
	open := fmt.Errorf("%w: %w: it could read a file", errNotStarted, walled.ErrNotHeld)
	for _, err := range []error{nil, lie("the rule"), errNotStarted, fmt.Errorf("it: %w", walled.ErrNoLock),
		&walled.EndError{Reason: walled.Crashed}, &walled.EndError{Reason: walled.OutOfRoom}, open} {
		if s.over(t.Context(), JobReading, err); errors.Is(err, walled.ErrNotHeld) != (len(told) > 0) {
			t.Errorf("%v: told of %v", err, told)
		}
	}
	if len(told) != 1 || !errors.Is(told[0], open) {
		t.Errorf("told of %v", told)
	}
	opened(t, Options{}).over(t.Context(), JobTalk, open) // nobody is there to be told
}

// A stranger can bring a line about with each email he sends, so each stands for all that are
// like it for a minute, and says how many those were.
func TestALineStandsForAMinute(t *testing.T) {
	var l lines
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	a, b := event{JobProof, outcomeKilled}, event{JobReading, outcomeKilled}
	for _, c := range []struct {
		about  event
		after  time.Duration
		say    bool
		untold int
	}{
		{a, 0, true, 0},
		{a, time.Second, false, 0},
		{b, time.Second, true, 0},
		{a, often - time.Nanosecond, false, 0},
		{a, often, true, 2},
		{a, often + time.Second, false, 0},
		{b, often + time.Second, true, 0},
		{a, 3 * often, true, 1},
		{a, 5 * often, true, 0},
	} {
		if untold, say := l.now(c.about, "", at.Add(c.after)); untold != c.untold || say != c.say {
			t.Errorf("%s after %s: %t with %d untold, want %t with %d", c.about, c.after, say, untold, c.say, c.untold)
		}
	}
}
