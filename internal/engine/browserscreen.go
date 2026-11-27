package engine

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// browserHub is the browser screen of job, which s is opened for: the hub its
// box's relay posts to (internal/browser/screen), on the node's one set of
// limits ([Engine.screenLimits]) and broadcasting through its one publisher
// ([Engine.screenPublisher]). Nil for a job with no browser. A launch's waits
// for its ensure ([sandbox.JobBrowserAsked]), told through the opening once
// ensure answered ready at or above the floor; a job opened again from a
// record whose browser relays its screen serves at once
// ([sandbox.JobBrowserReady]). The one place a job's hub is built.
func (e *Engine) browserHub(s *mcpbridge.Session, job sandbox.OpenedJob) (*screen.Hub, error) {
	if job.Browser == "" {
		return nil, nil
	}
	launch, err := uuid.Parse(job.LaunchID)
	if err != nil {
		return nil, fmt.Errorf("the job's launch id %q is no UUID, which its live subject is named by: %w",
			job.LaunchID, err)
	}
	return screen.NewHub(screen.HubOptions{Launch: launch, Turn: s.RunID, Seat: s.Handle,
		Serving: job.Browser == sandbox.JobBrowserReady, Limits: e.screenLimits, Publisher: e.screenPublisher})
}
