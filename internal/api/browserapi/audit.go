package browserapi

import (
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// watchRecord is what both of one watch's audit records say: who watched,
// through which credential, the session both name, and whose browser and
// which run's job.
type watchRecord struct {
	by      iam.Actor
	session uuid.UUID
	run     sandbox.PendingRun
	launch  uuid.UUID
}

// record is the watch's record of phase: its start, with no end and no
// duration, or its end, how it ended and how long it lasted.
func (w watchRecord) record(phase types.WatchPhase, ended types.WatchEnd,
	took time.Duration) types.ExecutorBrowserWatched {

	return types.ExecutorBrowserWatched{ActorName: w.by.Name, ActorKind: string(w.by.Kind),
		OperatorID: w.by.OperatorID, Phase: phase, Session: w.session.String(), Agent: w.run.AgentID,
		AgentHandle: w.run.AgentHandle, RunTurnID: w.run.TurnID, LaunchID: w.launch.String(), EndedBy: ended,
		DurationMS: took.Milliseconds()}
}
