package catalog

import (
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// screenOf is the screen that shows what one call of a write changes: the
// screen's link id and its parameters from the call's arguments. Every write
// tool names one (TestEveryWriteToolNamesItsScreen), so a plan's change step
// can take the person to where its change shows.
type screenOf func(args Args) (screen string, params map[string]string, fallback string)

// on is a screen that takes no parameter.
func on(screen string) screenOf {
	return func(Args) (string, map[string]string, string) { return screen, nil, screen }
}

// onArg is a screen whose one parameter is an argument of the call, or
// fallback where the call names none, or none a link can take.
func onArg(screen, param, arg, fallback string) screenOf {
	return func(a Args) (string, map[string]string, string) {
		return screen, map[string]string{param: a.String(arg)}, fallback
	}
}

// seatAccessScreen is the agent's row on the Agents tab of the integration
// whose lane a call of set_seat_access changes.
func seatAccessScreen(a Args) (string, map[string]string, string) {
	kind := string(seataccess.Lane(integrationKey(a.String("integration"))).Kind())
	return "integration-agent", map[string]string{"kind": kind, "handle": a.String("handle")},
		"integrations"
}

// setupStepScreen is the form of the integration whose setup a step is of.
func setupStepScreen(a Args) (string, map[string]string, string) {
	return "integration-setup", map[string]string{"kind": integrationKey(a.String("integration"))}, "integrations"
}

// writeScreens are each curated write tool's screen.
var writeScreens = sync.OnceValue(func() map[string]screenOf {
	return map[string]screenOf{
		CreateTaskTool:              onArg("project", "key", "project", "worklet-tasks"),
		"update_task":               onArg("item", "id", "item", "worklet-tasks"),
		"comment_on_task":           onArg("item", "id", "item", "worklet-tasks"),
		"answer_decision":           onArg("item", "id", "item", "inbox"),
		"set_my_priorities":         on("me"),
		markInboxTool:               on("inbox"),
		"pause_agent":               onArg("seat", "handle", "handle", "structure"),
		"resume_agent":              onArg("seat", "handle", "handle", "structure"),
		steerTurnTool:               onArg("turn", "id", "turn_id", "turns"),
		"reset_agent_plans":         onArg("turn", "id", "turn_id", "turns"),
		"delete_agent_memory":       onArg("seat", "handle", "handle", "structure"),
		AnswerExecutorTool:          onArg("executors", "turn_id", "turn_id", "turns"),
		"create_page":               onArg("container", "key", "container", "doclet"),
		"edit_page":                 onArg("page", "id", "page", "doclet"),
		shareArtifactTool:           onArg("artifact", "id", "artifact", "artifacts"),
		unshareArtifactTool:         onArg("artifact", "id", "artifact", "artifacts"),
		"set_token_budget":          on("budgets"),
		"update_company_principles": on("principles"),
		"set_seat_access":           seatAccessScreen,
		DoSetupStepTool:             setupStepScreen,
		"post_chat_message":         onArg("chatlet", "id", "channel", "chatlet-activity"),
		"reply_in_chat_thread":      onArg("chatlet", "id", "channel", "chatlet-activity"),
		"send_direct_message":       on("chatlet-activity"),
		HandOverTool:                on("chatlet-activity"),
		"edit_chat_message":         onArg("chatlet", "id", "channel", "chatlet-activity"),
		"delete_chat_message":       onArg("chatlet", "id", "channel", "chatlet-activity"),
		"update_chat_room":          onArg("chatlet", "id", "channel", "chatlet-activity"),
		"set_chat_room_members":     onArg("chatlet", "id", "channel", "chatlet-activity"),
		"leave_chat_room":           on("chatlet-activity"),
		"add_atlas_entry":           on("atlas"),
		"correct_atlas_fact":        onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"confirm_atlas_entry":       onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"relate_atlas_entries":      onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"unrelate_atlas_entries":    onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"set_atlas_owner":           onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"retire_atlas_entry":        onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"restore_atlas_entry":       onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"merge_atlas_entries":       onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"split_atlas_entries":       onArg("atlas-entry", "id", "atlas_entry", "atlas"),
		"purge_atlas_entry":         on("atlas"),
		ProposeAPIChangeTool:        routeScreen,
	}
})

// routeFamilies are the screen a generic change shows on, by its route
// pattern's prefix, the first that matches deciding; any other config write
// shows on the configuration's revisions.
var routeFamilies = sync.OnceValue(func() []struct {
	pattern *regexp.Regexp
	screen  string
	param   string
} {
	return []struct {
		pattern *regexp.Regexp
		screen  string
		param   string
	}{
		{regexp.MustCompile(`^/config/roles/([^/]+)`), "seat", "handle"},
		{regexp.MustCompile(`^/config/units`), "structure", ""},
		{regexp.MustCompile(`^/config/(budgets|ceilings)`), "budgets", ""},
		{regexp.MustCompile(`^/config/schedules`), "schedules", ""},
		{regexp.MustCompile(`^/config/llm-providers`), "models", ""},
		{regexp.MustCompile(`^/(config/)?mcp-servers`), "mcp-tools", ""},
		{regexp.MustCompile(`^/worklet/projects/([^/]+)`), "project", "key"},
		{regexp.MustCompile(`^/worklet/([^/]+)`), "item", "id"},
		{regexp.MustCompile(`^/doclet/pages/([^/]+)`), "page", "id"},
		{regexp.MustCompile(`^/setup/integrations/([^/]+)`), "integration-setup", "kind"},
		{regexp.MustCompile(`^/fleet/settings/([^/]+)`), "node-settings", "node"},
		{regexp.MustCompile(`^/fleet/(?:restart|drain|stop|start)/([^/]+)`), "node", "node"},
		{regexp.MustCompile(`^/(fleet|objects/give-up)`), "nodes", ""},
		{regexp.MustCompile(`^/secrets`), "secrets", ""},
	}
})

// routeScreen is a generic change's screen, by the route its call names.
func routeScreen(a Args) (string, map[string]string, string) {
	route := a.String("route")
	_, path, _ := strings.Cut(route, " ")
	filled := path
	values, _ := a["path"].(map[string]any)
	for name, v := range values {
		if s, ok := v.(string); ok {
			filled = strings.ReplaceAll(filled, "{"+name+"}", s)
		}
	}
	for _, f := range routeFamilies() {
		m := f.pattern.FindStringSubmatch(filled)
		if m == nil {
			continue
		}
		if f.param == "" {
			return f.screen, nil, "config"
		}
		if len(m) > 1 && !strings.ContainsAny(m[1], "{}") {
			return f.screen, map[string]string{f.param: m[1]}, "config"
		}
	}
	return "config", nil, "config"
}

// ScreenOf is the screen that shows what a call of the write tool changes,
// as a link the person may open; nil where the tool names none or the link
// cannot be built for the call's values.
func ScreenOf(tool Tool, args map[string]any) *wire.Link {
	of, ok := writeScreens()[tool.Name]
	if !ok {
		return nil
	}
	screen, params, fallback := of(Args(args))
	link, err := cards.Link(screen, params, "")
	if err != nil {
		if link, err = cards.Link(fallback, nil, ""); err != nil {
			return nil
		}
	}
	return &link
}
