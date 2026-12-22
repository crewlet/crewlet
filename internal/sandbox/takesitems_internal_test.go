package sandbox

import "testing"

// THE FILER AND THE BOX'S TAKES SHARE ONE PREDICATE. The store files an item for
// a job exactly where the box's own takes read one ([PendingRun.TakesItems],
// [PendingRun.takesIn] over [ItemStatuses]): an item filed where no take reads
// it waits on a job that never reads it, and one refused where a take reads is a
// call the job is never handed as it lands. The resumed turn's take reads on
// while the box runs its passes, or the turn loses its person's notes.
//
// Mutation: gate takes on the status alone (box-takes-in-passes), or the
// resumed turn's take on the passes (resume-loses-notes), and this goes red.
func TestTheFilerAndTheBoxsTakesShareOnePredicate(t *testing.T) {
	t.Parallel()
	const job = "job-1"
	for _, status := range append(Active, StatusLaunching) {
		for _, passes := range []*RunPasses{nil, {Launch: job}, {Launch: "job-0"}} {
			run := PendingRun{Status: status, LaunchID: job, Passes: passes}
			if files, takes := run.TakesItems(), run.takesIn(ItemStatuses); files != takes {
				t.Errorf("a %s run with passes %+v: the filer files %v and the box's take reads %v",
					status, passes, files, takes)
			}
		}
	}
	inPasses := PendingRun{Status: StatusRunning, LaunchID: job, Passes: &RunPasses{Launch: job}}
	if inPasses.TakesItems() {
		t.Error("a job in its passes is filed items its harness never reads")
	}
	resumed := PendingRun{Status: StatusResumed, LaunchID: job, Passes: &RunPasses{Launch: job}}
	if !resumed.takesIn([]string{StatusResumed}) {
		t.Error("the resumed turn's take is refused while its box runs its passes")
	}
}
