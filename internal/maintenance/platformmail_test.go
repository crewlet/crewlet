package maintenance_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/maintenance"
)

// PLATFORM MAIL PAST ITS DEADLINE LEAVES THE QUEUE whether or not any node
// still runs an outbox: once per fleet, at the grace past the deadline on the
// register's clock, and never a mail still within it, however far this node's
// own clock runs ahead.
//
// Mutation: judge the deadline against the tick's instant or cutoff rather
// than the register's clock, leave out the grace, or register the job only
// where Tier A sets platform_mail, and this fails.
func TestPlatformMailPastItsDeadlineIsSweptWithoutAnOutbox(t *testing.T) {
	t.Parallel()
	if jobs := maintenance.PlatformMailJobs(nil); len(jobs) != 0 {
		t.Fatalf("a nil queue produced %d jobs", len(jobs))
	}
	register := base.Add(-48 * time.Hour)
	fleet := coordmem.NewFleet()
	fleet.Clock = func() time.Time { return register }
	for key, after := range map[string]time.Duration{
		"inv-long-gone":  48*time.Hour - maintenance.PlatformMailExpiredGrace - time.Minute,
		"inv-just-gone":  48*time.Hour - time.Minute,
		"inv-still-good": 49 * time.Hour,
	} {
		if _, _, err := fleet.QueuePlatformMail(context.Background(), coord.PlatformMail{Key: key,
			Template: "invitation", Sealed: "enc:v1:k:x", DeadlineAfter: after}); err != nil {
			t.Fatal(err)
		}
	}
	jobs := maintenance.PlatformMailJobs(fleet)
	if len(jobs) != 1 || jobs[0].Name != "platform_mail" || jobs[0].Scope != maintenance.Fleet {
		t.Fatalf("jobs = %+v, want platform_mail under the duty", jobs)
	}
	// THIS NODE RUNS A DAY AHEAD of the register: its tick's instant judges
	// nothing.
	w := newWorker(t, maintenance.Options{Jobs: jobs, Now: func() time.Time { return base.Add(24 * time.Hour) }})
	fleet.JumpStoreClock(48 * time.Hour)
	swept, err := w.Tick(context.Background())
	if err != nil || swept["platform_mail"] != 1 {
		t.Fatalf("a tick = (%v, %v), want the one mail past the grace", swept, err)
	}
	left, err := fleet.ListPlatformMail(context.Background())
	if err != nil || len(left) != 2 || left[0].Key != "inv-just-gone" || left[1].Key != "inv-still-good" {
		t.Errorf("queue after the sweep = %+v, %v; want the mail within its grace and the one still good", left, err)
	}
}
