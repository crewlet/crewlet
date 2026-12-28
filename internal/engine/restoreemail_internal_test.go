package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
)

// A RESTORED COMPANY SENDS NOTHING UNASKED. Its book is as old as the backup: an answer that
// arrived long ago is on its way again there, and an email that somebody had erased is back. So
// its email is stopped, whatever its settings say, until a person has looked, who is told why
// and what to do. That is so where the email stands on the log alone, which the node applies
// once it runs. A stop that was there before stays whose it was, and a company that never had
// an email is not told to lift anything.
//
// Mutation: leave out the stop, look into the rows alone, or stop every company.
func TestARestoredCompanySendsNothingUnasked(t *testing.T) {
	t.Parallel()
	ctx, e, company := t.Context(), mixedNode(t), directoryConfig(t)
	company.Email.Domain = "agents.example.com"
	if status, stages, err := e.Apply(ctx, company, time.Now()); err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, stages, err)
	}
	none, _ := backUp(t, e)
	in := emailToSWE(t, 1)
	in.To[0].Agent = "ceo"
	if s, err := emailBook(t, e).Take(ctx, in); err != nil || s.State != email.StateAccepted {
		t.Fatalf("the premise: an email stands %+v, %v", s, err)
	}
	some, m := backUp(t, e)
	onLog := copiedApart(t, none, some, func(stream string) bool { return stream == emaildomain.Domain{}.Stream().Name })
	theirs := coord.EmailStop{By: "omar.ali", ByKind: iam.ActorHuman, Reason: "a customer complained", At: time.Now().UTC()}
	if _, stopped, err := e.backends.Fleet.CreateEmailStop(ctx, theirs); err != nil || !stopped {
		t.Fatalf("stop email: %v, %v", stopped, err)
	}
	stopped, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	for name, c := range map[string]struct {
		from string
		by   string
	}{
		"a company with an email":        {some, restoreStopsAs},
		"one whose email is on the log":  {onLog, restoreStopsAs},
		"one whose email was stopped":    {stopped, theirs.By},
		"a company that never had email": {none, ""},
	} {
		t.Run(name, func(t *testing.T) {
			target := restoreTarget(t, boot)
			report, err := Restore(ctx, target, RestoreOptions{From: c.from})
			if err != nil {
				t.Fatalf("restore: %v", err)
			}
			restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
			if err != nil {
				t.Fatalf("boot the restored node: %v", err)
			}
			defer restored.Stop(context.Background())
			waitUntil(t, 10*time.Second, "the node to read whether email is stopped", func() bool {
				_, known := restored.emailStopped()
				return known
			})
			stop, _ := restored.emailStopped()
			if stop == nil {
				if c.by != "" || report.EmailStopped {
					t.Errorf("nobody stopped its email, and the restore says %v", report.EmailStopped)
				}
				return
			}
			if stop.By != c.by || !report.EmailStopped {
				t.Errorf("its email was stopped by %q, and the restore says %v; want by %q", stop.By, report.EmailStopped, c.by)
			}
			if c.by != restoreStopsAs {
				return
			}
			if stop.ByKind != iam.ActorSystem || !strings.Contains(stop.Reason, m.TakenAt.UTC().Format("2 January 2006")) ||
				!strings.Contains(stop.Reason, "told that there is none") || !strings.Contains(stop.Reason, "`crewlet email resume`") {
				t.Errorf("whoever asks is told: %+v", stop)
			}
		})
	}
}
