package builtin_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/artifacts/commentanchor"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A CALL THAT POSTED SAYS WHERE AND WHAT, AND NO OTHER WRITE SAYS IT DID: a
// meet's page finds where its outcome was posted by it (internal/engine's
// outcomePosted), so a posting tool that says nothing leaves the page silent,
// and a write claiming a post it did not make sends its reader to a place that
// does not hold the outcome. A post nobody heard back from vouches for none.
//
// Mutation: answer one of these tools' receipts without [posting], or another
// write's through it.
func TestEveryPostSaysWhereItWentAndWhatItSaid(t *testing.T) {
	t.Parallel()
	room := named.RoomRef(chatRoomID, "#"+chatRoomName)
	posts := map[string]tools.Posted{
		worklet.CommentOnWorkTool: {On: named.Item("i1", "ENG-1"), Words: "on it"},
		builtin.CommentOnPageTool: {On: named.PageRef("p1", "Deploy Runbook"), Words: "is this current?"},
		builtin.PostMessageTool:   {On: room, Words: "standup moved"},
		builtin.ReplyInThreadTool: {On: room, Words: "ok"},
		builtin.SendDMTool:        {On: room, Words: "a word"},
	}
	for outcome, landed := range map[statelog.Outcome]bool{
		statelog.OutcomeApplied: true, statelog.OutcomePending: true, statelog.OutcomeUnknown: false,
	} {
		w := newLedgerFake(outcome)
		served := writeSurface(w)
		for name := range posts {
			if served[name] == nil {
				t.Fatalf("the operator surface serves no %s", name)
			}
		}
		for name, tool := range served {
			args := everyWriteCall[name]
			got, err := tool.Call(w.asked(t, tool, request(1), args), args)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want := posts[name]
			if !landed {
				want = tools.Posted{}
			}
			if got.Posted != want {
				t.Errorf("%s answered %s says it posted %+v, want %+v", name, outcome, got.Posted, want)
			}
		}
	}
}

// SO DO A CHANGE'S WORDS, on the change: a comment, a comment said anew and a
// review's summary; marking a thread, taking a comment back and asking for a
// review say nothing.
func TestAPostOnAChangeSaysWhereAndWhat(t *testing.T) {
	t.Parallel()
	const comment = "0192f6c1-6a7e-7c1b-9d4e-3f8a2b1c0d31"
	on := named.ChangeRef("site", 7)
	for name, tc := range map[string]struct {
		tool string
		args map[string]any
		want tools.Posted
	}{
		"a comment": {builtin.CodeCommentOnChangeTool, map[string]any{"change": "site!7", "body": "Settled."},
			tools.Posted{On: on, Words: "Settled."}},
		"a comment said anew": {builtin.CodeCommentOnChangeTool,
			map[string]any{"change": "site!7", "edit": comment, "body": "Settled, in two parts."},
			tools.Posted{On: on, Words: "Settled, in two parts."}},
		"a review": {builtin.CodeReviewChangeTool, reviewArgsOf(), tools.Posted{On: on, Words: "Two problems."}},
		"a thread's mark": {builtin.CodeCommentOnChangeTool,
			map[string]any{"change": "site!7", "thread": comment, "resolve": true}, tools.Posted{}},
		"a comment taken back": {builtin.CodeDeleteCommentTool,
			map[string]any{"change": "site!7", "comment": comment}, tools.Posted{}},
		"an ask for a review": {builtin.CodeRequestReviewTool,
			map[string]any{"change": "site!7", "reviewers": []any{"founder"}}, tools.Posted{}},
	} {
		got := callWrite(everyGrant(), t, codeRegistry(t, writeDeps(reviewHost(), &codeWrites{})), writerTurn(t),
			tc.tool, tc.args)
		if got.Failed || got.Posted != tc.want {
			t.Errorf("%s answered %q and says it posted %+v, want %+v", name, got.Output, got.Posted, tc.want)
		}
	}
}

// AND AN ARTIFACT'S: a thread opened, a reply and a remark said anew; resolving
// a thread and taking a remark back say nothing, nor does one that may not have
// landed.
//
// Mutation: read the answer's error alone in [posting], and the last goes red.
func TestAPostOnAnArtifactSaysWhereAndWhat(t *testing.T) {
	t.Parallel()
	r := newArtifactRig(t, artifactChart{}, requesters{}, nil)
	turn := turnFor(t, "agent-cto")
	h := r.f.seed("agent-cto", iam.ActorAgent, cto, nil, [2]string{"index.html", "<p>x</p>"})
	th := r.f.comment(h.ID, commentanchor.Whole(), "", remark("agent-cto", iam.ActorAgent, "Two parts?"))
	id, thread, said := h.ID.String(), th.ID.String(), th.Remarks[0].ID.String()
	on := named.ArtifactRef(id, h.Title)
	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		want       tools.Posted
	}{
		{"a thread", builtin.CommentOnArtifactTool, map[string]any{"artifact": id, "body": "Settled.", "asks": false},
			tools.Posted{On: on, Words: "Settled."}},
		{"a reply", builtin.CommentOnArtifactTool, map[string]any{"artifact": id, "thread": thread,
			"body": "Settled here.", "asks": false}, tools.Posted{On: on, Words: "Settled here."}},
		{"a remark said anew", builtin.EditArtifactCommentTool, map[string]any{"artifact": id, "thread": thread,
			"remark": said, "body": "In two parts."}, tools.Posted{On: on, Words: "In two parts."}},
		{"a thread resolved", builtin.ResolveArtifactCommentTool, map[string]any{"artifact": id, "thread": thread,
			"version": 1}, tools.Posted{}},
		{"a remark taken back", builtin.RemoveArtifactCommentTool, map[string]any{"artifact": id, "thread": thread,
			"remark": said}, tools.Posted{}},
	} {
		if got := r.call(t, turn, tc.tool, tc.args); got.Failed || got.Posted != tc.want {
			t.Errorf("%s answered %q and says it posted %+v, want %+v", tc.name, got.Output, got.Posted, tc.want)
		}
	}
	// NOBODY HEARD BACK, so the remark may not be there: the answer vouches for no place.
	r.f.unknown = true
	got := r.call(t, turn, builtin.CommentOnArtifactTool, map[string]any{"artifact": id, "body": "Settled.", "asks": false})
	if !got.Failed || got.Posted != (tools.Posted{}) {
		t.Errorf("a remark of unknown outcome answered %q and says it posted %+v, want no post", got.Output, got.Posted)
	}
}
