package builtin

import "time"

// waitCallBound is the longest one call of a builtin that waits holds its run's
// harness (`wait_for_browser`, `wait_in_meet`, `send_email`, `sign_up_email`): FOUR MINUTES, so
// the wait, an end's report past it (internal/browser/control's HoldReportWait,
// ten seconds) and the bridge's own waits around the call (internal/engine's
// beginBudget and appendRetryWaits, under seven seconds) end before the bridge
// answers a Kimi Code call still running at 270 seconds (toolloop.ParkBefore
// its 300), and inside every builtin's floor (internal/api/mcpbridge's
// callFloor, five minutes), the tool declaring no bound that would raise a
// seat's CallTimeout. Under five minutes, the default life of Anthropic's prompt
// cache, the step its answer starts still reads it. Longer is the model calling
// again, or parking where the tool offers it.
const waitCallBound = 4 * time.Minute
