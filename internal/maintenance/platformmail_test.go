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
// still runs an outbox: once per fleet, at the grace past the deadline, and
// never a mail still within it.
//
// Mutation: compare the deadline with the tick's instant rather than the
// cutoff, or register the job only where Tier A sets platform_mail, and this
// fails.
func TestPlatformMailPastItsDeadlineIsSweptWithoutAnOutbox(t *testing.T) {
	t.Parallel()
	if jobs := maintenance.PlatformMailJobs(nil); len(jobs) != 0 {
		t.Fatalf("a nil queue produced %d jobs", len(jobs))
	}
	fleet := coordmem.NewFleet()
	queuedAt := base.Add(-48 * time.Hour)
	for key, deadline := range map[string]time.Time{
		"inv-long-gone":  base.Add(-maintenance.PlatformMailExpiredGrace - time.Minute),
		"inv-just-gone":  base.Add(-time.Minute),
		"inv-still-good": base.Add(time.Hour),
	} {
		if _, _, err := fleet.QueuePlatformMail(context.Background(), coord.PlatformMail{Key: key,
			Template: "invitation", Sealed: "enc:v1:k:x", QueuedAt: queuedAt, Deadline: deadline,
			NextAt: queuedAt}); err != nil {
			t.Fatal(err)
		}
	}
	jobs := maintenance.PlatformMailJobs(fleet)
	if len(jobs) != 1 || jobs[0].Name != "platform_mail" || jobs[0].Scope != maintenance.Fleet {
		t.Fatalf("jobs = %+v, want platform_mail under the duty", jobs)
	}
	w := newWorker(t, maintenance.Options{Jobs: jobs, Now: func() time.Time { return base }})
	swept, err := w.Tick(context.Background())
	if err != nil || swept["platform_mail"] != 1 {
		t.Fatalf("a tick = (%v, %v), want the one mail past the grace", swept, err)
	}
	left, err := fleet.ListPlatformMail(context.Background())
	if err != nil || len(left) != 2 || left[0].Key != "inv-just-gone" || left[1].Key != "inv-still-good" {
		t.Errorf("queue after the sweep = %+v, %v; want the mail within its grace and the one still good", left, err)
	}
}
