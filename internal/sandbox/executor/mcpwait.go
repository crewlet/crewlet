package executor

import (
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// jsTimerCeiling is the longest delay, in milliseconds, a JavaScript timer
// holds (a signed 32-bit count, almost 25 days). Both harnesses time an MCP call
// with one: Claude Code clamps its tool timeout to it, OpenCode hands
// `timeout.execution` to its timer as is (their bundles), so a
// longer wait is written as the ceiling, which still outlasts any run.
const jsTimerCeiling = 1<<31 - 1

// waitMillis is a server's call wait ([sandbox.MCPServer.CallTimeout]) as a
// harness's MCP settings take it, in milliseconds: zero where the engine set
// none, which renders nothing and leaves the harness its own.
func waitMillis(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return min(d.Milliseconds(), jsTimerCeiling)
}

// longestStart is the longest start limit ([sandbox.MCPServer.StartTimeout])
// of servers, zero where none has one.
func longestStart(servers map[string]sandbox.MCPServer) time.Duration {
	var most time.Duration
	for _, s := range servers {
		most = max(most, s.StartTimeout)
	}
	return most
}

// startsWait is how long a run's script waits, at the most, for its harness to
// have started or given up every one of servers that has a limit, zero where
// none has: twice the longest limit, one for the handshake and one for the
// tools, and the harness's own time around them ([startRoom]).
func startsWait(servers map[string]sandbox.MCPServer) time.Duration { return limitsWait(servers, 2) }

// limitsWait is as many of servers' longest limit, and [startRoom]. Never as
// long as crewlet_since reads ([sinceMostSeconds]).
func limitsWait(servers map[string]sandbox.MCPServer, limits time.Duration) time.Duration {
	limit := longestStart(servers)
	if limit <= 0 {
		return 0
	}
	most := sinceMostSeconds * time.Second / 2
	return min(limits*min(limit, most)+startRoom, most)
}

// startRoom is the time past its servers' limits a harness has to say that it
// gave one up.
const startRoom = 10 * time.Second
