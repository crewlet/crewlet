package executor_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A READ OF A SESSION'S PLANS IS A TRANSCRIPT PAGE'S SIZE: the API node reads
// both out of one archive over one path (executorread), so the plans' bound is
// the transcript page's, which every transport the answer crosses holds.
//
// Mutation: set either bound to another size.
func TestAReadOfASessionsPlansIsATranscriptPagesSize(t *testing.T) {
	t.Parallel()
	if executorkeep.SessionPlansMaxBytes != executor.TranscriptMaxBytes {
		t.Errorf("a read of a session's plans holds %d bytes and a transcript page %d, want one bound",
			executorkeep.SessionPlansMaxBytes, executor.TranscriptMaxBytes)
	}
}
