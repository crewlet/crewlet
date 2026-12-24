package runner_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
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
	for _, name := range append([]string{toolname.CallMeet}, builtin.InMeetTools()...) {
		out = append(out, tools.Entry{Tool: stubTool{name: name}, Origin: tools.OriginBuiltin})
	}
	return out
}

func (d meetsDesk) MayCall(context.Context, *turnctx.Turn) bool { return d.may }

// A LAUNCH OFFERS THE MEET TOOLS, AND CALL_MEET ONLY WHERE ITS TURN MAY CALL.
// The tools used inside a meet are offered on every launch with a desk, since
// a colleague's call joins later and the offer cannot grow; `call_meet` only
// where the desk says the turn may call (its depth, the chart) or a run of its
// own seat is in flight, which a call meets in that run. The surface holds all
// seven either way, for a rebuild. The system prompt tells of calling only with
// the call offered, and the brief offers a meet with another seat's run only
// where the turn may call colleagues. A node with no desk offers none.
//
// Mutation: offer call_meet whatever MayCall says, offer the six only with it,
// offer it beside its own seat's run only where MayCall says, or offer a meet
// with another seat's run at the cap, and this goes red.
func TestALaunchOffersTheMeetToolsAndCallMeetOnlyWhereItsTurnMayCall(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	own := []prompts.RunAround{{Turn: "t-2", Seat: "cto", OwnSeat: true, Stage: "running", SameRequester: true}}
	other := []prompts.RunAround{{Turn: "t-3", Seat: "qa", Stage: "running", SameRequester: true}}
	both := slices.Concat(own, other)
	byHandle := "`" + toolname.CallMeet + "` with its seat's handle"
	for name, tc := range map[string]struct {
		desk       *meetsDesk
		around     []prompts.RunAround
		inside     bool
		call       bool
		callPrompt bool
		metOther   bool
	}{
		"no desk":          {},
		"at the depth cap": {desk: &meetsDesk{may: false}, inside: true},
		"free to call":     {desk: &meetsDesk{may: true}, inside: true, call: true, callPrompt: true},
		"at the cap beside its own seat's run": {desk: &meetsDesk{may: false}, around: own, inside: true,
			call: true, callPrompt: true},
		"at the cap beside another seat's run": {desk: &meetsDesk{may: false}, around: other, inside: true},
		"at the cap beside both seats' runs": {desk: &meetsDesk{may: false}, around: both, inside: true,
			call: true, callPrompt: true},
		"free to call beside another seat's run": {desk: &meetsDesk{may: true}, around: other, inside: true,
			call: true, callPrompt: true, metOther: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := buildOpts{}
			if tc.desk != nil {
				opts.meets = *tc.desk
			}
			if tc.around != nil {
				opts.runs = aroundRuns{around: tc.around}
			}
			_, req := launch(t, entries, opts, 1, "", nil)
			active := req.Surface.Active()
			for _, tool := range builtin.InMeetTools() {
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
			if told := strings.Contains(req.System, prompts.MeetWhen); told != tc.callPrompt {
				t.Errorf("the system prompt tells of calling a meet %v, want %v", told, tc.callPrompt)
			}
			if met := strings.Contains(req.Brief, byHandle); met != tc.metOther {
				t.Errorf("the brief offers a meet with another seat's run %v, want %v", met, tc.metOther)
			}
		})
	}
}
