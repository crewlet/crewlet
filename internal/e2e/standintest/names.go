package standintest

// The engine's names the stand-in spells, copied rather than imported: each
// owner's package reaches most of the engine, which would make the static
// build of ./standin compile it. names_test.go holds every copy to its owner.
const (
	// toolServerName is config.ToolServerName, the bridge's server.
	toolServerName = "crewlet"
	// listSessionsTool is builtin.ListSessionsTool.
	listSessionsTool = "list_sessions"
	// steerTool is mcpbridge.SteerTool, the tool a run's hooks call.
	steerTool = "steer_take"
	// gitAccessFileVar is sandbox.GitAccessFileVar, the variable naming the
	// file a run's git credential is in.
	gitAccessFileVar = "CREWLET_GIT_ACCESS_FILE"
	// askToManager is sandbox.AskToManager, a question's `to` for the
	// seat's manager.
	askToManager = "manager"
)
