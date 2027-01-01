package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// asksOnce has the process of a proof ask the DNS, and hear what that says.
const asksOnce = `say {"ask":{"kind":"txt","name":"example.com."}}` + "\nhear\n"

// holding is a DNS that says when it is asked for a text, and answers when it is let.
type holding struct {
	mailproof.Resolver
	asked, answers chan struct{}
	// holdsOn has it hold an answer for longer than a question may take, and until it is let alone.
	holdsOn bool
}

func held() holding {
	return holding{Resolver: dns(nil), asked: make(chan struct{}), answers: make(chan struct{})}
}

func (h holding) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if h.holdsOn {
		ctx = context.WithoutCancel(ctx)
	}
	// WHETHER ANYBODY LISTENS IS NO MATTER: a test hears of the questions it counts, and there can be more.
	for asked := h.asked; ; asked = nil {
		select {
		case asked <- struct{}{}:
		case <-h.answers:
			return h.Resolver.LookupTXT(ctx, name)
		case <-ctx.Done():
			return nil, errSilent
		}
	}
}

// proves begins a proof by a script, which came has the end of.
func proves(ctx context.Context, t *testing.T, s *Server, script string) (came <-chan error) {
	t.Helper()
	email := fileOf(t, script)
	ended := make(chan error, 1)
	go func() {
		_, err := s.Prove(ctx, envelope(), email)
		ended <- err
	}()
	return ended
}

// TestAnEmailThatEndsItsProcessIsRefused is each way for an email to end the process that
// has it, through real ones.
func TestAnEmailThatEndsItsProcessIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		why    Why
		line   string
	}{
		"it falls over the email":     {"note " + theirs + "\npanic " + theirs, WhyCrashed, "level=ERROR msg=email_worker_lost"},
		"it goes":                     {"exit", WhyCrashed, "level=ERROR msg=email_worker_lost"},
		"it takes too much memory":    {"hold 300", WhyOutOfRoom, "level=WARN msg=email_worker_ended"},
		"it computes without an end":  {"compute", WhyOutOfTime, "level=WARN msg=email_worker_ended"},
		"it says what it could not":   {`say {"` + theirs + `":1}`, WhyLied, "level=ERROR msg=email_worker_lied"},
		"it leaves without an answer": {"leave", WhyLied, "level=ERROR msg=email_worker_lied"},
	} {
		for _, job := range []Job{JobProof, JobReading} {
			t.Run(string(job)+", "+name, func(t *testing.T) {
				said, r := logged(t), recorder(t)
				s := played(t, Options{Names: dns(nil), Metrics: r})
				s.limits = map[Job]limit{job: {memory: 256 << 20, cpu: time.Second}}
				_, err := opens(t, s, job, c.script)
				var bad *Broken
				if !errors.As(err, &bad) || *bad != (Broken{job, c.why}) {
					t.Errorf("it comes to %v, want %s", err, c.why)
				}
				if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{fmt.Sprintf("%s %s 1", job, c.why)}) {
					t.Errorf("counted are %q", got)
				}
				if line := said.String(); !strings.Contains(line, c.line) || !strings.Contains(line, "job="+string(job)) || strings.Contains(line, theirs) {
					t.Errorf("the log says %q", line)
				}
				if left := processes(); len(left) > 0 {
					t.Errorf("there still are the processes %v", left)
				}
			})
		}
	}
}

// THE LOG IS NOT FILLED BY WHO SENDS THE SAME AGAIN AND AGAIN, and what it left out it says once
// the server closes.
func TestManySuchEmailsAreALine(t *testing.T) {
	said := logged(t)
	s := played(t, Options{Names: dns(nil)})
	want := func(when string, lost, untold int) {
		t.Helper()
		lines := said.String()
		if n := strings.Count(lines, "msg=email_worker_lost "); n != lost || !strings.HasSuffix(lines, fmt.Sprintf(" untold=%d\n", untold)) {
			t.Errorf("%s the log has %d such lines, want %d and %d untold: %s", when, n, lost, untold, lines)
		}
	}
	for range 4 {
		if _, err := opens(t, s, JobReading, "exit"); err == nil {
			t.Error("it is read")
		}
	}
	want("after four emails", 1, 0)
	_ = s.Close()
	want("once it is closed", 2, 2)
	_ = s.Close()
	want("closed again", 2, 2)
}

// A PROCESS IS HELD TO WHAT ITS JOB MAY TAKE, by the very table that the engine goes by.
func TestEachJobIsHeldToItsMemory(t *testing.T) {
	r := recorder(t)
	s := played(t, Options{Names: dns(nil), Metrics: r})
	for _, job := range []Job{JobProof, JobReading} {
		if _, err := opens(t, s, job, "hold 600\nsay {}"); err == nil {
			t.Errorf("a %s that takes 600 MiB is one", job)
		}
	}
	its, _ := connected(t)
	d := smtptalk.Delivery{Name: "hold 300\nsay " + `{"result":{"Outcome":"later","Step":"rcpt","Code":450}}`, To: address(t, "ann@example.org"), Message: strings.NewReader("")}
	if got, err := s.Deliver(t.Context(), its, d); err == nil {
		t.Errorf("a delivery that takes 300 MiB is %+v", got)
	}
	if _, over := speaks(t.Context(), t, s, "hold 300\n"+puts(aMail), &porter{}); <-over == nil {
		t.Error("a talk whose process takes 300 MiB is one")
	}
	s.talker.lives.Wait()
	if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{"deliver out_of_room 1", "proof out_of_room 1", "reading out_of_room 1", "talk out_of_room 1"}) {
		t.Errorf("counted are %q", got)
	}
}

// What an email may take it may have.
func TestAnEmailMayTakeItsRoom(t *testing.T) {
	s := played(t, Options{})
	s.limits = map[Job]limit{JobReading: {memory: 512 << 20, cpu: 10 * time.Second}}
	if _, err := opens(t, s, JobReading, "hold 100\nsay "+aReading); err != nil {
		t.Errorf("it is %v", err)
	}
}

// NOTHING ELSE IS A WORD ABOUT THE EMAIL: a machine that cannot start the process, or that
// kills it, has every email come again, and refuses none.
func TestWhatThisMachineDoesIsNoWordAboutTheEmail(t *testing.T) {
	later := func(t *testing.T, err error, r *metrics.Recorder, how outcome) {
		t.Helper()
		var bad *Broken
		if err == nil || errors.As(err, &bad) {
			t.Errorf("it comes to %v", err)
		}
		if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{fmt.Sprintf("proof %s 1", how)}) {
			t.Errorf("counted are %q", got)
		}
	}
	t.Run("it cannot start one", func(t *testing.T) {
		said, r := logged(t), recorder(t)
		s := opened(t, Options{Names: dns(nil), Metrics: r})
		s.command = stillbornCommand
		_, err := s.Prove(t.Context(), envelope(), fileOf(t, theirs))
		later(t, err, r, outcomeNotStarted)
		if line := said.String(); !strings.Contains(line, "level=ERROR msg=email_worker_not_started") || !strings.Contains(line, stillborn) {
			t.Errorf("the log says %q", line)
		}
	})
	t.Run("one falls before it has the email", func(t *testing.T) {
		said, r := logged(t), recorder(t)
		s := played(t, Options{Names: dns(nil), Metrics: r})
		e := envelope()
		e.Helo = early
		_, err := s.Prove(t.Context(), e, fileOf(t, long))
		later(t, err, r, outcomeNotStarted)
		if line := said.String(); !strings.Contains(line, "level=ERROR msg=email_worker_not_started") || !strings.Contains(line, "a Go panic") {
			t.Errorf("the log says %q", line)
		}
	})
	t.Run("it kills one", func(t *testing.T) {
		said, r, h := logged(t), recorder(t), held()
		s := played(t, Options{Names: h, Metrics: r})
		came := proves(t.Context(), t, s, asksOnce+"stay")
		<-h.asked
		for _, pid := range processes() {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Error(err)
			}
		}
		close(h.answers)
		later(t, <-came, r, outcomeKilled)
		if line := said.String(); !strings.Contains(line, "level=ERROR msg=email_worker_lost") {
			t.Errorf("the log says %q", line)
		}
	})
	t.Run("it cannot read the email", func(t *testing.T) {
		r := recorder(t)
		s := opened(t, Options{Names: dns(nil), Metrics: r})
		folder, err := os.Open(t.TempDir()) // which has a length, and nothing to read
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = folder.Close() }()
		_, err = s.Prove(t.Context(), envelope(), folder)
		later(t, err, r, outcomeFailed)
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("it does not say why: %v", err)
		}
		gone := fileOf(t, "")
		_ = gone.Close()
		if _, err = s.Read(t.Context(), gone); !errors.Is(err, fs.ErrClosed) {
			t.Errorf("without a file it is %v", err)
		}
	})
}

// long is an email that cannot all wait to be taken, so it is not handed over before it is.
var long = strings.Repeat("Hello\r\n", 600_000)

// A CALL CLOSES WHAT IT OPENED. What only the garbage collector closes is there for minutes in
// an engine that has little to do, and a stranger brings about two such with each email.
func TestACallLeavesNothingOpen(t *testing.T) {
	s := opened(t, Options{Names: dns(nil), Folder: t.TempDir()})
	s.texts.free = 0
	letter := fileOf(t, aLetter)
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	talks := func() {
		door := &porter{reads: func(ctx context.Context, e smtptalk.Envelope, message io.Reader) error {
			f, err := s.Keep(ctx, email.NetworkOf(e.Client), message)
			if err != nil {
				return err
			}
			return f.Close()
		}}
		d, over := speaks(t.Context(), t, s, here, door)
		d.script(t, "EHLO out.example.com", "STARTTLS", "(encrypt)", "EHLO out.example.com", "MAIL FROM:<>", "RCPT TO:<ann@example.org>", "DATA", aLetter+".")
		if err := <-over; err != nil || len(door.emails) != 1 || !door.emails[0].Whole {
			t.Errorf("a talk is %v, with %+v", err, door.emails)
		}
	}
	talks() // whose process stays
	before := descriptors(t)
	for range 4 {
		if _, err := s.Prove(t.Context(), envelope(), letter); err != nil {
			t.Error(err)
		}
		if _, err := s.Read(t.Context(), letter); err != nil {
			t.Error(err)
		}
		its, mine := connected(t)
		there := serves(mine, nil, nil)
		if _, err := s.Greet(t.Context(), its, "out.example.com"); err != nil {
			t.Error(err)
		}
		there.hears()
		talks()
	}
	var left map[string]string
	for range 1000 { // the last is closed a moment after its process is told to have ended
		left = descriptors(t)
		if maps.DeleteFunc(left, func(fd, what string) bool { return before[fd] == what }); len(left) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	t.Errorf("sixteen calls leave open: %v", left)
}

// descriptors is what this process has open, by the number of each.
func descriptors(t *testing.T) map[string]string {
	t.Helper()
	const all = "/proc/self/fd/"
	fds, err := os.ReadDir(all)
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]string{}
	for _, fd := range fds {
		if what, err := os.Readlink(all + fd.Name()); err == nil { // the one that read the folder is closed
			open[fd.Name()] = what
		}
	}
	return open
}

// A process has nothing more to do for somebody who has gone, and goes with him.
func TestACallThatIsOverTakesItsProcessWithIt(t *testing.T) {
	r, h := recorder(t), held()
	s := played(t, Options{Names: h, Metrics: r})
	ctx, leave := context.WithCancelCause(t.Context())
	came := proves(ctx, t, s, asksOnce+"stay")
	<-h.asked
	leave(errHasGone)
	if err := <-came; !errors.Is(err, errHasGone) {
		t.Errorf("it comes to %v", err)
	}
	if left := processes(); len(left) > 0 || !slices.Equal(counted(r, metrics.EmailWorkerRuns), []string{"proof stopped 1"}) {
		t.Errorf("there still are the processes %v, and counted are %q", left, counted(r, metrics.EmailWorkerRuns))
	}
}

// A SERVER THAT CLOSES LEAVES NOTHING BEHIND, and takes nothing any more. What it was given is over all
// the same, as a login at the company's relay, which lets in only so many at once.
//
// Mutation: leave a relay's connection open where no process had anything of it.
func TestAClosedServerIsOver(t *testing.T) {
	h := held()
	s := played(t, Options{Names: h})
	came := proves(t.Context(), t, s, asksOnce+"stay")
	<-h.asked
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	s.mu.Lock()
	under := len(s.calls)
	s.mu.Unlock()
	if left := processes(); len(left) > 0 || under > 0 {
		t.Errorf("there still are the processes %v, and %d calls under way", left, under)
	}
	if err := <-came; !errors.Is(err, ErrClosed) {
		t.Errorf("what went on comes to %v", err)
	}
	if err := <-proves(t.Context(), t, s, asksOnce); !errors.Is(err, ErrClosed) {
		t.Errorf("a proof comes to %v", err)
	}
	if _, err := s.Read(t.Context(), fileOf(t, "")); !errors.Is(err, ErrClosed) {
		t.Errorf("a reading comes to %v", err)
	}
	its, mine := connected(t)
	if _, err := s.Greet(t.Context(), its, "mail.example.com"); !errors.Is(err, ErrClosed) {
		t.Errorf("a hello comes to %v", err)
	}
	if n, err := mine.Read(make([]byte, 1)); n > 0 || err == nil {
		t.Errorf("its connection is still open (%d bytes, %v)", n, err)
	}
	near, relay := net.Pipe()
	if _, err := s.Carry(t.Context(), near, smtptalk.Delivery{}); !errors.Is(err, ErrClosed) {
		t.Errorf("an email for the relay comes to %v", err)
	}
	_ = relay.SetReadDeadline(time.Now()) // An end is there by now, or there is none.
	if _, err := relay.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the relay's connection is still open (%v)", err)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
}

// A SMALL SERVER HAS THE MEMORY TO WORK ON TWO EMAILS. A third waits as long as its caller does,
// and a delivery, which opens no email, waits for none.
func TestTwoEmailsAreWorkedOnAtOnce(t *testing.T) {
	s := played(t, Options{Names: dns(nil)})
	first, over := context.WithCancelCause(t.Context())
	second, end := context.WithCancelCause(t.Context())
	defer end(nil)
	one, two := proves(first, t, s, "stay"), proves(second, t, s, "stay")
	for len(s.places) < atOnce {
		runtime.Gosched()
	}
	gone, leave := context.WithCancelCause(t.Context())
	leave(errHasGone)
	for range 20 { // since one that found a place might still see first that its caller has gone
		if _, err := s.Read(gone, fileOf(t, "say "+aReading)); !errors.Is(err, errHasGone) {
			t.Fatalf("a third email is worked on: %v", err)
		}
	}
	its, _ := connected(t)
	d := smtptalk.Delivery{Name: `say {"result":{"Outcome":"later","Step":"rcpt","Code":450}}`, To: address(t, "ann@example.org"), Message: strings.NewReader("")}
	if got, err := s.Deliver(t.Context(), its, d); err != nil || got.Outcome != smtptalk.Later {
		t.Errorf("a delivery beside them is %+v, %v", got, err)
	}

	third := make(chan error, 1)
	email := fileOf(t, "say "+aReading)
	go func() { _, err := s.Read(t.Context(), email); third <- err }()
	over(errHasGone)
	if err := <-one; !errors.Is(err, errHasGone) {
		t.Errorf("the first comes to %v", err)
	}
	if err := <-third; err != nil {
		t.Errorf("the third, once there was a place, is %v", err)
	}
	end(errHasGone)
	if err := <-two; !errors.Is(err, errHasGone) {
		t.Errorf("the second comes to %v", err)
	}
}

// A STRANGER'S SILENT DNS SERVERS HOLD UP NOBODY ELSE'S EMAIL. He writes whose servers a proof
// asks, so one that waits for them is worked on no more, and has no place.
func TestAProofThatWaitsForTheDNSHoldsUpNobody(t *testing.T) {
	h := held()
	h.holdsOn = true // on a busy machine the first one's time is over before the fifth has begun
	answer := sync.OnceFunc(func() { close(h.answers) })
	defer answer()
	s := played(t, Options{Names: h})
	ctx, end := context.WithTimeout(t.Context(), time.Minute) // else this would hang where they do hold one
	defer end()
	came := make(chan error, 5)
	for range 5 {
		email := fileOf(t, asksOnce+"say "+aProof)
		go func() { _, err := s.Prove(ctx, envelope(), email); came <- err }()
	}
	for n := range 5 {
		select {
		case <-h.asked:
		case err := <-came:
			t.Fatalf("while %d proofs wait for the DNS, another comes to %v", n, err)
		}
	}
	for job, script := range map[Job]string{JobProof: "say " + aProof, JobReading: "say " + aReading} {
		if _, err := opens(t, s, job, script); err != nil {
			t.Errorf("while five proofs wait for the DNS, a %s is %v", job, err)
		}
	}
	answer()
	for range 5 {
		if err := <-came; err != nil {
			t.Errorf("one that waited is %v", err)
		}
	}
}
