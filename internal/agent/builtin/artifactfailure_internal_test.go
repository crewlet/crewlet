package builtin

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// THE ARTIFACTS' WRITE FAILURES FALL BACK TO THE DOMAINS' ONE TABLE: a
// refusal a domain decided that no arm of publishFailure or dataFailure names
// (a write refused because the purge had begun, an undo of a write that
// cannot be undone) is that domain's class, never the node's fault; the
// unmarked rest is still this node's.
//
// Mutation: drop the WriterClass arm from publishFailure or dataFailure and
// its domain rows go red, as internal_error.
func TestArtifactWriteFailuresFallBackToTheDomainsTable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want tools.Refusal
	}{
		{fmt.Errorf("%w: 0190a3c4", artifactsdomain.ErrPurging), tools.RefusalConflict},
		{fmt.Errorf("%w: write 4 is a schema change", artifactdata.ErrNotUndoable), tools.RefusalConflict},
		{&statelog.Unavailable{Reason: statelog.ReasonLogFull}, tools.RefusalUnavailable},
		{errors.New("artifactsdomain: read the head: disk I/O"), tools.RefusalInternalError},
	} {
		for name, got := range map[string]tools.Result{
			"publishFailure": publishFailure(t.Context(), "publish_artifact", artifactCaller{}, c.err),
			"dataFailure":    dataFailure(t.Context(), "write_artifact_data", c.err),
		} {
			if !got.Failed || tools.RefusalOf(got) != c.want {
				t.Errorf("%s(%v) = failed %v class %q, want %q", name, c.err, got.Failed,
					tools.RefusalOf(got), c.want)
			}
		}
	}
}

// A CALL AN EARLIER ATTEMPT OF IT IS STILL RUNNING IS NOT YET ANSWERED: that
// attempt may still publish, so the model is told whether it published is not
// known, to make the same call again shortly, and never that nothing was
// published, which sends it to publish under a new operation, a second version
// beside the first. It is classed unavailable, a wait, never a conflict.
//
// Mutation: drop publishFailure's ErrStillRunning case, and the answer falls
// to the internal fault's "could not be made".
func TestACallAnEarlierAttemptStillRunsIsToldToMakeItAgain(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("artifactupload: claim upload u-1 for this publish: %w",
		&artifactupload.StillRunning{Record: "u-1", RetryAfter: time.Second})
	got := publishFailure(t.Context(), PublishArtifactTool, artifactCaller{key: "a-key",
		turn: &turnctx.Turn{}}, err)
	if !got.Failed || tools.RefusalOf(got) != tools.RefusalUnavailable {
		t.Errorf("answered failed %v class %q, want an unavailable wait", got.Failed, tools.RefusalOf(got))
	}
	for _, says := range []string{"still running", "not known yet", "Make the same call again"} {
		if !strings.Contains(got.Output, says) {
			t.Errorf("told the model %q, want it to say %q", got.Output, says)
		}
	}
	if strings.Contains(strings.ToLower(got.Output), "nothing was published") {
		t.Errorf("told the model %q, which says nothing was published", got.Output)
	}
}
