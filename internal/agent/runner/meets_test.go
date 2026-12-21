package runner_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// meetsDesk is a meet desk whose turn may call a meet as may says.
type meetsDesk struct{ may bool }

func (meetsDesk) Entries() []tools.Entry {
	var out []tools.Entry
	for _, name := range append([]string{toolname.CallMeet}, prompts.MeetTools()...) {
		out = append(out, tools.Entry{Tool: stubTool{name: name}, Origin: tools.OriginBuiltin})
	}
	return out
}

func (d meetsDesk) MayCall(context.Context, *turnctx.Turn) bool { return d.may }

// A LAUNCH OFFERS THE MEET TOOLS, AND CALL_MEET ONLY WHERE ITS TURN MAY CALL.
// A run is offered the tools used inside a meet on every launch with a desk,
// since a colleague's call joins it later and its offer cannot grow, and
// `call_meet` beside them only where the desk says its turn may call one (its
// depth, the chart); its surface holds all seven either way, for a rebuild,
// and its system prompt tells it of calling only where it is offered the call.
// A node with no desk offers none.
//
// Mutation: offer call_meet whatever MayCall says (always-call), or offer the
// six only with call_meet, and this goes red.
func TestALaunchOffersTheMeetToolsAndCallMeetOnlyWhereItsTurnMayCall(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	for name, tc := range map[string]struct {
		desk       *meetsDesk
		inside     bool
		call       bool
		callPrompt bool
	}{
		"no desk":          {},
		"at the depth cap": {desk: &meetsDesk{may: false}, inside: true},
		"free to call":     {desk: &meetsDesk{may: true}, inside: true, call: true, callPrompt: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := buildOpts{}
			if tc.desk != nil {
				opts.meets = *tc.desk
			}
			_, req := launch(t, entries, opts, 1, "", nil)
			active := req.Surface.Active()
			for _, tool := range prompts.MeetTools() {
				if slices.Contains(active, tool) != tc.inside {
					t.Errorf("%s is offered %v, want %v: %v", tool, !tc.inside, tc.inside, active)
				}
			}
			if slices.Contains(active, toolname.CallMeet) != tc.call {
				t.Errorf("%s is offered %v, want %v: %v", toolname.CallMeet, !tc.call, tc.call, active)
			}
			if _, held := req.Surface.Universe().Lookup(toolname.CallMeet); held != (tc.desk != nil) {
				t.Errorf("the surface holds %s %v, want %v", toolname.CallMeet, held, tc.desk != nil)
			}
			if told := strings.Contains(req.System, "`"+toolname.CallMeet+"` meets"); told != tc.callPrompt {
				t.Errorf("the system prompt tells of calling a meet %v, want %v", told, tc.callPrompt)
			}
		})
	}
}
