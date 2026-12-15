package sandbox

import "testing"

// THE COLLECTION'S READ NAMES ITS JOB, beside how many calls it had taken
// ([ResumeRequest.BridgedRead]): the opening of a send-back's new round carries
// only what the log took after that read, while the log is open to that job.
//
// Mutation: build the read with no job, and this goes red.
func TestTheCollectionsReadNamesItsJob(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	launched := rig.get("t1")
	for _, call := range []BridgeCall{
		{Name: "read_work_item", Seq: 1, StartedAt: rig.now},
		{Name: "post_message", Seq: 2, StartedAt: rig.now.Add(1)},
	} {
		if ok, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: launched.LaunchID,
			Round: launched.Round, Call: call}); err != nil || !ok {
			t.Fatalf("AppendBridgeCall(%s) = %v, %v", call.Name, ok, err)
		}
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	requests := rig.resumer.calls()
	if len(requests) != 1 {
		t.Fatalf("%d resumes reached the turn, want the collection's", len(requests))
	}
	read := requests[0].BridgedRead
	if read.Launch != launched.LaunchID || read.Took != 2 {
		t.Errorf("the collection's read is of job %q through %d calls, want job %q through the 2 its "+
			"log took", read.Launch, read.Took, launched.LaunchID)
	}
}
