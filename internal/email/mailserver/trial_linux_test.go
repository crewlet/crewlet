package mailserver

import (
	"context"
	"errors"
	"io"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE TRIAL IS WHAT AN ENGINE GOES BY BEFORE IT TAKES ANYBODY'S EMAIL: each job does its work
// in a process of its own, and nobody outside is asked.
func TestATrialEmailPassesAllFourJobs(t *testing.T) {
	r, z := recorder(t), dns(nil)
	s := opened(t, Options{Names: z, Folder: t.TempDir(), Metrics: r})
	s.texts.free = 0
	for range 2 { // at every start, and before the port is opened
		if err := s.Try(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{"deliver done 2", "proof done 2", "reading done 2", "talk stopped 1"}) {
		t.Errorf("counted are %q", got)
	}
	if asked := z.questions(); len(asked) > 0 {
		t.Errorf("the DNS of this machine is asked %q", asked)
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := opened(t, Options{Folder: t.TempDir()})
			s.texts.free = 0
			is := builtIn()
			is.records = maps.Clone(is.records)
			c.change(&is)
			if err := s.try(t.Context(), is); err == nil || !strings.Contains(err.Error(), c.why) || strings.Contains(err.Error(), "hidden") {
				t.Errorf("it is %v, want one that %s", err, c.why)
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
