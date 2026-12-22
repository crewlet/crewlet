package builtin_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// handBackDesk records each hand-back and answers err.
type handBackDesk struct {
	err    error
	called [][]string
	runs   []string
}

func (d *handBackDesk) HandBack(_ context.Context, turnID, launch string, ids []string) error {
	d.called = append(d.called, slices.Clone(ids))
	d.runs = append(d.runs, turnID+"/"+launch)
	return d.err
}

// handBackAs calls hand_back_message over desk as run-1's job job-1.
func handBackAs(t *testing.T, desk *handBackDesk, args map[string]any) tools.Result {
	t.Helper()
	got, err := builtin.NewHandBack(desk).CallForTurn(turnctx.WithJob(t.Context(), "job-1"),
		&turnctx.Turn{RunID: "run-1"}, args)
	if err != nil {
		t.Fatalf("hand_back_message: %v", err)
	}
	return got
}

// A HAND-BACK NAMES ITS MESSAGES BY ID, AS THE JOB THAT CALLED IT: each id
// once, the call's own run and job, and no other argument.
//
// Mutation: hand the desk the ids as given, or take a call with an unknown
// key, and this goes red.
func TestAHandBackNamesItsMessagesOnceAsItsJob(t *testing.T) {
	t.Parallel()
	desk := &handBackDesk{}
	got := handBackAs(t, desk, map[string]any{"messages": []any{"w-2", "w-1", "w-2"}})
	if got.Failed || len(desk.called) != 1 || !slices.Equal(desk.called[0], []string{"w-1", "w-2"}) ||
		desk.runs[0] != "run-1/job-1" {
		t.Fatalf("answered %q and handed the desk %v as %v, want w-1 and w-2 once, as run-1/job-1",
			got.Output, desk.called, desk.runs)
	}
	for name, args := range map[string]map[string]any{
		"no message":   {"messages": []any{}},
		"an empty id":  {"messages": []any{""}},
		"a reason":     {"messages": []any{"w-1"}, "reason": "not mine"},
		"no messages":  {},
		"one too many": {"messages": manyIDs(builtin.MaxHandBack + 1)},
	} {
		desk := &handBackDesk{}
		if got := handBackAs(t, desk, args); !got.Failed || len(desk.called) != 0 {
			t.Errorf("%s: answered %q (failed %v) and reached the desk %d times, want refused before it",
				name, got.Output, got.Failed, len(desk.called))
		}
	}
	if got, err := builtin.NewHandBack(desk).CallForTurn(t.Context(), &turnctx.Turn{RunID: "run-1"},
		map[string]any{"messages": []any{"w-1"}}); err != nil || tools.RefusalOf(got) != tools.RefusalUnavailable {
		t.Errorf("a call made by no job answered %v %q, want it unavailable", tools.RefusalOf(got), got.Output)
	}
}

// A REFUSED HAND-BACK SAYS WHICH MESSAGES AND WHY, and that nothing was handed
// back; one by a run no longer running says so.
//
// Mutation: drop the ids or the reason from handBackRefusal, word a meet's
// message or one whose delivery is gone as one not filed, or map ErrWakeClosed as a node failure, and this
// goes red.
func TestARefusedHandBackNamesEachMessageAndWhy(t *testing.T) {
	t.Parallel()
	desk := &handBackDesk{err: &sandbox.WakeRefused{Wakes: map[string]sandbox.HandBackWhy{
		"w-old": sandbox.HandBackNotHanded, "w-new": sandbox.HandBackNotHanded,
		"w-meet": sandbox.HandBackInAMeet, "w-gone": sandbox.HandBackDeliveryGone}}}
	got := handBackAs(t, desk, map[string]any{"messages": []any{"w-old", "w-new", "w-meet", "w-gone", "w-ok"}})
	if tools.RefusalOf(got) != tools.RefusalNotFound {
		t.Fatalf("answered %v %q, want a not-found refusal", tools.RefusalOf(got), got.Output)
	}
	for _, want := range []string{"not filed for the job running now, the only job that hands back a message",
		"stopped for an answer is not): \"w-new\" and \"w-old\";",
		"said in a meet, which is answered in the meet, or left with leave_meet: \"w-meet\";",
		"no longer waiting on your inbox, so this hand-back would start no turn for it: \"w-gone\".",
		"None was taken off this run: answer those yourself, and hand back the rest without them."} {
		if !strings.Contains(got.Output, want) {
			t.Errorf("the refusal %q does not say %q", got.Output, want)
		}
	}
	closed := handBackAs(t, &handBackDesk{err: sandbox.ErrWakeClosed}, map[string]any{"messages": []any{"w-1"}})
	if tools.RefusalOf(closed) != tools.RefusalNotRunning {
		t.Errorf("a hand-back by a run no longer running answered %v %q", tools.RefusalOf(closed), closed.Output)
	}
	failing := handBackAs(t, &handBackDesk{err: errors.New("store unreachable")},
		map[string]any{"messages": []any{"w-1"}})
	if !failing.Failed || !strings.Contains(failing.Output, "Call it again") {
		t.Errorf("a hand-back the store could not record answered %q, want it said to call again", failing.Output)
	}
}

// manyIDs is n distinct ids.
func manyIDs(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = "w-" + strconv.Itoa(i)
	}
	return out
}
