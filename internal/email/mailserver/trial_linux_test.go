package mailserver

import (
	"context"
	"errors"
	"io"
	"maps"
	"math"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE TRIAL IS WHAT AN ENGINE GOES BY BEFORE IT TAKES ANYBODY'S EMAIL: each job does its work
// in a process of its own, and without that it fails. Nobody outside is asked, nothing is left of
// it, and nothing is counted: whoever looks at the numbers wants to know of real email.
func TestATrialEmailPassesAllFourJobs(t *testing.T) {
	r, z := recorder(t), dns(nil)
	s := opened(t, Options{Names: z, Folder: t.TempDir(), Metrics: r})
	s.texts.free = 0
	for range 2 { // at every start, and before the port is opened
		if err := s.Try(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if texts, left := textsOf(t, os.Getpid(), s.texts.folder), processes(); texts > 0 || len(left) > 0 {
		t.Errorf("behind it there are %d texts and the processes %v", texts, left)
	}
	if asked := z.questions(); len(asked) > 0 {
		t.Errorf("the DNS of this machine is asked %q", asked)
	}
	if got := slices.Concat(counted(r, metrics.EmailWorkerRuns), counted(r, metrics.EmailDNSQuestions)); len(got) > 0 {
		t.Errorf("counted are %q", got)
	}
	for _, job := range []Job{JobTalk, JobDeliver, JobProof, JobReading} {
		s.limits = maps.Clone(limits)
		delete(s.limits, job) // which no process can start with
		if err := s.Try(t.Context()); !errors.Is(err, errNotStarted) || !strings.Contains(err.Error(), "mailserver: "+string(job)) {
			t.Errorf("without a process for its %s it is %v", job, err)
		}
	}
}

// NO STRANGER CAN HAVE THE TRIAL FAIL, which would shut the port to everybody. Here they have
// taken all that they can of this server: its processes ended too often, the room for texts is
// full, and so is each place for an email that is worked on.
func TestStrangersCannotHaveTheTrialFail(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	s.texts.free, s.texts.most = 0, 0
	s.talker.pause.until = time.Now().Add(time.Hour)
	for range atOnce {
		s.places <- struct{}{}
	}
	if err := s.Try(t.Context()); err != nil {
		t.Error(err)
	}
}

// THE END OF A SERVER ENDS A TRIAL TOO, or [Server.Close] would leave its processes behind.
func TestATrialEndsWithItsServer(t *testing.T) {
	s := played(t, Options{Folder: t.TempDir()})
	s.texts.free = 0
	endless := builtIn()
	endless.name, endless.helo = "hear", "wait" // what two of its processes do: one until it is told to end
	over := make(chan error, 1)
	go func() { over <- s.try(t.Context(), endless) }()
	for len(processes()) < 2 {
		runtime.Gosched()
	}
	_ = s.Close()
	if left := processes(); len(left) > 0 {
		t.Errorf("there still are the processes %v", left)
	}
	if err := <-over; !errors.Is(err, ErrClosed) {
		t.Errorf("it is %v", err)
	}
}

// A TRIAL THAT COMES OUT IN ANOTHER WAY IS NO TRIAL PASSED, whichever job it is that does not do
// its work, and why is told without a word of what came out.
func TestATrialThatGoesWrong(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*trial)
		why    string
	}{
		"its signature is no good": {func(t *trial) {
			t.records["s._domainkey.trial.example.com."] = "v=DKIM1; k=ed25519; p=11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo="
		}, "is not proven"},
		"it has none":              {func(t *trial) { t.records["s._domainkey.trial.example.com."] = "v=DKIM1; k=ed25519; p=" }, "is not proven"},
		"it came from elsewhere":   {func(t *trial) { t.client = netip.MustParseAddr("93.184.215.15") }, "is not proven"},
		"it has another writer":    {func(t *trial) { t.from = "bob@trial.example.com" }, "is not proven"},
		"its hidden line is shown": {func(t *trial) { t.letter = strings.Replace(t.letter, "display:none", "color:black", 1) }, "says something else"},
		"a sign of it is lost":     {func(t *trial) { t.letter = strings.Replace(t.letter, "=E2=82=AC", "", 1) }, "says something else"},
		"nobody takes it":          {func(t *trial) { t.name = "no name" }, "carrying the trial"},
		"nobody can bring it":      {func(t *trial) { t.helo = "no name" }, "carrying the trial"},
		"it is to nobody":          {func(t *trial) { t.to = theirs }, "carrying the trial"},
		"it comes in the clear":    {nil, "encrypted (false)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := opened(t, Options{Folder: t.TempDir()})
			s.texts.free = 0
			is := builtIn()
			is.records = maps.Clone(is.records)
			if c.change == nil {
				s.command = plainCommand
			} else {
				c.change(&is)
			}
			if err := s.try(t.Context(), is); err == nil || !strings.Contains(err.Error(), c.why) || strings.Contains(err.Error(), "hidden") {
				t.Errorf("it is %v, want one that %s", err, c.why)
			}
			if texts := textsOf(t, os.Getpid(), s.texts.folder); texts > 0 {
				t.Errorf("it leaves %d texts", texts)
			}
		})
	}

	full, stillbornOne, closed := opened(t, Options{Folder: t.TempDir()}), opened(t, Options{Folder: t.TempDir()}), opened(t, Options{Folder: t.TempDir()})
	full.texts.free = math.MaxInt64 / 2
	stillbornOne.command = stillbornCommand
	_ = closed.Close()
	for name, c := range map[string]struct {
		s    *Server
		want error
	}{"a full disk": {full, ErrNoRoom}, "no process": {stillbornOne, errNotStarted}, "a closed server": {closed, ErrClosed}} {
		if err := c.s.Try(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("with %s it is %v", name, err)
		}
	}
	gone, leave := context.WithCancelCause(t.Context())
	leave(io.EOF)
	if err := opened(t, Options{Folder: t.TempDir()}).Try(gone); err == nil {
		t.Error("without any time it is passed")
	}
}
