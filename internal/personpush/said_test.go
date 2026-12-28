package personpush

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A QUESTION IS SAID AS ITS ASKER PUT IT: a structured one by its own question,
// one in prose by the line it opens with, and one whose words were left out of
// the read by the work it is on.
//
// Mutation: say the body of a structured ask, and its options are read out.
func TestHowAQuestionIsSaid(t *testing.T) {
	t.Parallel()
	row := worklet.TaskRow{ID: "t-1", Key: "ENG-42", Title: "Fix the login page"}
	for name, tc := range map[string]struct {
		ask         worklet.AskRow
		title, text string
	}{
		"structured": {worklet.AskRow{TaskRow: row, AskedBy: "dev", Body: "Which one? **A** or **B**.",
			Decision: &decision.Decision{Question: "Which page do we *keep*?"}},
			"Developer needs your answer on ENG-42", "Which page do we keep?"},
		"in prose": {worklet.AskRow{TaskRow: row, AskedBy: "dev", Body: "Which do we keep?\n\n- old\n- new"},
			"Developer needs your answer on ENG-42", "Which do we keep?"},
		"its words left out": {worklet.AskRow{TaskRow: row, AskedBy: "dev", BodyNotIncluded: "3 KB"},
			"Developer needs your answer on ENG-42", "Fix the login page"},
		"asker gone from the chart": {worklet.AskRow{TaskRow: row, AskedBy: "old-dev", Body: "Which?"},
			"old-dev needs your answer on ENG-42", "Which?"},
		"nobody named, on an item with no key": {worklet.AskRow{TaskRow: worklet.TaskRow{ID: "t-1"}, Body: "Which?"},
			"Your answer is needed on a work item", "Which?"},
	} {
		tc.ask.Comment, tc.ask.AskedAt = "c-7", noon
		want := Item{Source: SourceAsks, ID: "c-7", Group: GroupNeedsYou, At: noon, Title: tc.title, Text: tc.text,
			Open: "#/inbox/ask/c-7"}
		if got := Ask(company, tc.ask); got != want {
			t.Errorf("%s: said\n%+v, want\n%+v", name, got, want)
		}
	}
}

// A PARKED RUN IS SAID BY ITS AGENT'S NAME, what it asks only to a reader who
// may see it, and a second question of the same run is a second thing.
//
// Mutation: say the question whatever the reader may see, and "not theirs to
// read" says it.
func TestHowAParkedRunIsSaid(t *testing.T) {
	t.Parallel()
	run := func(edit func(*Run)) Run {
		r := Run{PendingRun: sandbox.PendingRun{TurnID: "turn-1", LaunchID: "l-1", AgentHandle: "dev", Role: "Dev role",
			WorkItem: &types.WorkItem{Key: "ENG-42"}, Question: "Which *region*?\n\nIt costs more."},
			Since: noon, Asks: true, Names: true}
		if edit != nil {
			edit(&r)
		}
		return r
	}
	held := func(id string) func(*Run) {
		return func(r *Run) {
			r.HeldCall = &sandbox.HeldCall{ID: id}
			r.Question = "May dev call deploy__run on the deploy MCP server?"
		}
	}
	for name, tc := range map[string]struct {
		run             Run
		id, title, text string
	}{
		"a question": {run(nil), "turn-1/l-1", "Developer needs your answer on ENG-42", "Which region?"},
		"a structured question": {run(func(r *Run) { r.Decision = &decision.Decision{Question: "Where?"} }),
			"turn-1/l-1", "Developer needs your answer on ENG-42", "Where?"},
		"asked again on another launch": {run(func(r *Run) { r.LaunchID = "l-2" }), "turn-1/l-2",
			"Developer needs your answer on ENG-42", "Which region?"},
		"a held call": {run(held("h-1")), "turn-1/l-1/h-1", "Developer asks for your approval on ENG-42",
			"May Developer call deploy__run on the deploy MCP server?"},
		"the next held call": {run(held("h-2")), "turn-1/l-1/h-2", "Developer asks for your approval on ENG-42",
			"May Developer call deploy__run on the deploy MCP server?"},
		"a step its harness asks about": {run(func(r *Run) {
			r.Question, r.HarnessPrompt = "May dev run `npm publish`?", &sandbox.HarnessPrompt{Kind: sandbox.PromptStep}
			r.Decision = sandbox.PromptDecision(sandbox.PromptStep, r.Question, nil)
		}), "turn-1/l-1", "Developer asks for your approval on ENG-42", "May Developer run npm publish?"},
		"what its agent asks with its harness's tool": {run(func(r *Run) {
			r.Question = "2 questions: Database, Checks"
			r.HarnessPrompt = &sandbox.HarnessPrompt{Kind: sandbox.PromptQuestions}
		}), "turn-1/l-1", "Developer needs your answer on ENG-42", "2 questions: Database, Checks"},
		"its question not theirs to read": {run(func(r *Run) { r.Asks = false }), "turn-1/l-1",
			"Developer needs your answer on ENG-42", ""},
		"its work not theirs to read": {run(func(r *Run) { r.Names = false }), "turn-1/l-1",
			"Developer needs your answer", "Which region?"},
		"on no work item": {run(func(r *Run) { r.WorkItem = nil }), "turn-1/l-1", "Developer needs your answer",
			"Which region?"},
		"a seat gone from the chart": {run(func(r *Run) { r.AgentHandle = "gone" }), "turn-1/l-1",
			"Dev role needs your answer on ENG-42", "Which region?"},
	} {
		want := Item{Source: SourceRuns, ID: tc.id, Group: GroupNeedsYou, At: noon, Title: tc.title, Text: tc.text,
			Open: "#/inbox/run/turn-1"}
		if got := Parked(company, tc.run); got != want {
			t.Errorf("%s: said\n%+v, want\n%+v", name, got, want)
		}
	}
}

// A CHANGE'S NOTICE IS SAID OF THE CHANGE, since it names no author: what waits
// only while the change is live, and a thread only for a reply.
//
// Mutation: tell a review of a change that has merged, and the second half fails.
func TestHowACodeNoticeIsSaid(t *testing.T) {
	t.Parallel()
	const title = "Add the login page"
	notice := func(reason gitlet.Reason, state gitlet.ChangeState, said string) gitlet.InboxNotice {
		return gitlet.InboxNotice{RecordID: "op-1/ch-1", At: noon, Reason: reason, Repo: "web", ChangeID: "ch-1",
			ChangeRef: "web!42", Excerpt: said, Change: &gitlet.NoticeChange{Title: title, State: state}}
	}
	open, merged := gitlet.ChangeStateOpen, gitlet.ChangeStateMerged
	for name, tc := range map[string]struct {
		notice      gitlet.InboxNotice
		group       Group
		title, text string
	}{
		"a mention": {notice(gitlet.ReasonMention, merged, "@ana **see** this"), GroupMessages,
			"You're mentioned on web!42", "@ana see this"},
		"a finding answered": {notice(gitlet.ReasonFindingReplied, open, "Fixed"), GroupMessages,
			"Your finding on web!42 was answered", "Fixed"},
		"a review": {notice(gitlet.ReasonReviewSubmitted, open, ""), GroupMessages, "web!42 has a new review", title},
		"a reply":  {notice(gitlet.ReasonThread, open, "Done."), GroupMessages, "There is a reply on web!42", "Done."},

		"a review asked": {notice(gitlet.ReasonReviewRequested, open, "please"), GroupNeedsYou,
			"web!42 needs your review", title},
		"a review asked of a draft": {notice(gitlet.ReasonReviewRequested, gitlet.ChangeStateDraft, ""), GroupNeedsYou,
			"web!42 needs your review", title},
		"a review asked again": {notice(gitlet.ReasonReReview, open, ""), GroupNeedsYou,
			"web!42 is ready for you to review again", title},
		"changes asked": {notice(gitlet.ReasonChangesRequested, open, ""), GroupNeedsYou,
			"Changes are asked of web!42", title},
		"a check failed": {notice(gitlet.ReasonChecksFailed, open, ""), GroupNeedsYou,
			"A check failed on web!42", title},
		"a conflict": {notice(gitlet.ReasonConflicted, open, ""), GroupNeedsYou,
			"web!42 conflicts with its target", title},
		"out of the queue": {notice(gitlet.ReasonDequeued, open, ""), GroupNeedsYou,
			"web!42 left the merge queue unmerged", title},
		"ready": {notice(gitlet.ReasonReadyToMerge, open, ""), GroupNeedsYou, "web!42 is ready to merge", title},
		"its branch broken by it": {notice(gitlet.ReasonTargetBroken, merged, ""), GroupNeedsYou,
			"web!42 broke the branch it merged into", title},

		"merged": {notice(gitlet.ReasonMerged, merged, ""), GroupFinished, "web!42 has merged", title},
	} {
		want := Item{Source: SourceCode, ID: "op-1/ch-1", Group: tc.group, At: noon, Title: tc.title, Text: tc.text,
			Open: "#/inbox/change/op-1/ch-1"}
		if got, told := Code(tc.notice); !told || got != want {
			t.Errorf("%s: said (told: %v)\n%+v, want\n%+v", name, told, got, want)
		}
	}
	for name, n := range map[string]gitlet.InboxNotice{
		"a review asked, and merged since":     notice(gitlet.ReasonReviewRequested, merged, ""),
		"changes asked, and closed since":      notice(gitlet.ReasonChangesRequested, gitlet.ChangeStateClosed, ""),
		"ready, and merged since":              notice(gitlet.ReasonReadyToMerge, merged, ""),
		"their thread resolved":                notice(gitlet.ReasonThread, open, ""),
		"a change they follow":                 notice(gitlet.ReasonWatcher, open, ""),
		"a change no row holds":                {RecordID: "op-1/ch-1", Reason: gitlet.ReasonMention, Excerpt: "hi"},
		"a review of a draft closed unmerged":  notice(gitlet.ReasonReReview, gitlet.ChangeStateClosed, ""),
		"a copy for want of somebody nearer":   notice(gitlet.ReasonLeadFallback, open, "words"),
		"a check that failed before it merged": notice(gitlet.ReasonChecksFailed, merged, ""),
	} {
		if got, told := Code(n); told {
			t.Errorf("%s: told %q", name, got.Title)
		}
	}
}

// A COMMENT ON AN ARTIFACT IS SAID AS SOMEBODY SPEAKING: to somebody it names or
// answers from anybody, to its owner from a person, and never one taken back or
// a thread resolved.
//
// Mutation: tell an owner of every comment, and an agent's note rings them.
func TestHowAnArtifactsCommentIsSaid(t *testing.T) {
	t.Parallel()
	comment := func(reason artifactsdomain.NotifyReason, actor string, kind iam.ActorKind,
		said string) artifactsdomain.InboxNotice {

		return artifactsdomain.InboxNotice{RecordID: "op-1", At: noon, Reason: reason, Artifact: "a-1", Thread: "th-1",
			Remark: "m-1", Excerpt: said, Actor: actor, ActorKind: kind, Title: "Launch plan"}
	}
	untitled := comment(artifactsdomain.NotifyMention, "eve", iam.ActorAgent, "look")
	untitled.Title = ""
	for name, tc := range map[string]struct {
		notice      artifactsdomain.InboxNotice
		title, text string
	}{
		"a mention": {comment(artifactsdomain.NotifyMention, "eve", iam.ActorAgent, "@ana _look_"),
			"Eve mentioned you on Launch plan", "@ana look"},
		"a reply": {comment(artifactsdomain.NotifyParticipant, "eve", iam.ActorAgent, "Changed."),
			"Eve replied on Launch plan", "Changed."},
		"a person's comment on theirs": {comment(artifactsdomain.NotifyOwner, "cy", iam.ActorHuman, "Why June?"),
			"Cy commented on Launch plan", "Why June?"},
		"an artifact with no title": {untitled, "Eve mentioned you on an artifact", "look"},
	} {
		want := Item{Source: SourceArtifacts, ID: "op-1", Group: GroupMessages, At: noon, Title: tc.title, Text: tc.text,
			Open: "#/inbox/artifact/op-1"}
		if got, told := Artifact(company, tc.notice); !told || got != want {
			t.Errorf("%s: said (told: %v)\n%+v, want\n%+v", name, told, got, want)
		}
	}
	resolved := comment(artifactsdomain.NotifyParticipant, "cy", iam.ActorHuman, "")
	resolved.Remark = ""
	for name, n := range map[string]artifactsdomain.InboxNotice{
		"an agent's note on theirs": comment(artifactsdomain.NotifyOwner, "eve", iam.ActorAgent, "Drafted."),
		"for its owner to answer":   comment(artifactsdomain.NotifyAssignee, "cy", iam.ActorHuman, "Why June?"),
		"their thread resolved":     resolved,
		"a remark removed since":    comment(artifactsdomain.NotifyMention, "eve", iam.ActorAgent, ""),
	} {
		if got, told := Artifact(company, n); told {
			t.Errorf("%s: told %q", name, got.Title)
		}
	}
}

// A PLACE IN CHAT IS SAID AS ITS NEWEST MESSAGE: who spoke, where, and how many
// wait once it is more than the one. A message later than the last is news of
// the same place, and a thread is a place of its own.
//
// Mutation: date a place by its oldest message, and a later one says nothing new.
func TestHowAPlaceInChatIsSaid(t *testing.T) {
	t.Parallel()
	place := func(edit func(*chatlet.WaitingMessage)) chatlet.WaitingMessage {
		w := chatlet.WaitingMessage{Waiting: chatlet.Waiting{ChannelID: "ch-1", Count: 1}, ChannelName: "deploys",
			ChannelKind: chatlet.KindPublic, MessageID: "m-9", Author: "eve", AuthorKind: chatlet.AuthorAgent,
			Excerpt: "It is **live**.", At: noon}
		edit(&w)
		return w
	}
	direct := func(kind chatlet.Kind, people ...string) func(*chatlet.WaitingMessage) {
		return func(w *chatlet.WaitingMessage) { w.ChannelName, w.ChannelKind, w.Participants = "", kind, people }
	}
	both := func(edits ...func(*chatlet.WaitingMessage)) func(*chatlet.WaitingMessage) {
		return func(w *chatlet.WaitingMessage) {
			for _, edit := range edits {
				edit(w)
			}
		}
	}
	thread := func(w *chatlet.WaitingMessage) { w.RootID = "m-1" }
	for name, tc := range map[string]struct {
		edit  func(*chatlet.WaitingMessage)
		title string
	}{
		"a room":         {func(*chatlet.WaitingMessage) {}, "Eve in #deploys"},
		"a private room": {func(w *chatlet.WaitingMessage) { w.ChannelKind = chatlet.KindPrivate }, "Eve in #deploys"},
		"a team's room": {func(w *chatlet.WaitingMessage) {
			w.ChannelKind, w.ChannelName = chatlet.KindUnit, "Engineering"
		}, "Eve in Engineering"},
		"several in a room": {func(w *chatlet.WaitingMessage) { w.Count = 4 }, "Eve in #deploys (4 new)"},
		"more than are counted": {func(w *chatlet.WaitingMessage) { w.Count, w.Capped = 100, true },
			"Eve in #deploys (100+ new)"},
		"a thread":         {thread, "Eve replied in #deploys"},
		"a direct message": {direct(chatlet.KindDM, "ana", "eve"), "Eve"},
		"several direct": {both(direct(chatlet.KindDM, "ana", "eve"), func(w *chatlet.WaitingMessage) { w.Count = 2 }),
			"Eve (2 new)"},
		"a thread between two": {both(direct(chatlet.KindDM, "ana", "eve"), thread), "Eve replied in a thread"},
		"a group":              {direct(chatlet.KindGroup, "ana", "bo", "cy", "eve"), "Eve to you, Bo and Cy"},
		"a large group": {direct(chatlet.KindGroup, "ana", "bo", "cy", "dev", "dev-2", "eve"),
			"Eve to you, Bo, Cy and 2 more"},
		"a thread in a group": {both(direct(chatlet.KindGroup, "ana", "bo", "eve"), thread), "Eve replied to you and Bo"},
		"the engine's own line": {both(direct(chatlet.KindDM, "ana", "dev"), func(w *chatlet.WaitingMessage) {
			w.Author, w.AuthorKind = "engine", chatlet.AuthorSystem
		}), "Crewlet to you and Developer"},
	} {
		w := place(tc.edit)
		want := Item{Source: SourceChat, ID: "ch-1", Group: GroupMessages, At: noon,
			Title: tc.title, Text: "It is live.", Open: "#/chatlet/ch-1?message=m-9"}
		if w.RootID != "" {
			want.ID, want.Open = "ch-1/m-1", "#/chatlet/ch-1?message=m-1&pane=thread:ch-1:m-1"
		}
		if got := Chat(company, "ana", w); got != want {
			t.Errorf("%s: said\n%+v, want\n%+v", name, got, want)
		}
	}
	next := place(func(w *chatlet.WaitingMessage) { w.MessageID, w.At = "m-10", noon.Add(time.Second) })
	first := Chat(company, "ana", place(func(*chatlet.WaitingMessage) {}))
	if got := Chat(company, "ana", next); got.Key() != first.Key() || !got.At.Equal(next.At) {
		t.Errorf("a later message in the room is %s at %s, want news of %s", got.Key(), got.At, first.Key())
	}
}

// A SPENT LIMIT IS SAID ONCE IT STOPPED SOMEBODY, by the window that holds them
// longest, and raising it and spending it again is news of the same stop.
//
// Mutation: say the first window that refuses, and work spent for the month too
// is said to start again tomorrow.
func TestHowASpentLimitIsSaid(t *testing.T) {
	t.Parallel()
	limit := func(n int) *int { return &n }
	window := func(period, name, resets string) types.BudgetWindow {
		return types.BudgetWindow{Period: period, Window: name, ResetsAt: resets, Used: 120, Limit: limit(100),
			RefusedAt: "2026-12-23T11:00:00Z", State: types.BudgetRefusing}
	}
	day := window("day", "2026-12-23", "2026-12-24T00:00:00Z")
	week := window("week", "2026-W52", "2026-12-28T00:00:00Z")
	month := window("month", "2026-12", "2027-01-01T00:00:00Z")
	lastDay := window("day", "2026-12-31", "2027-01-01T00:00:00Z")
	raised := day
	raised.Limit = limit(200)
	seat := func(windows ...types.BudgetWindow) Stopped {
		return Stopped{Handle: "dev", Name: "Developer", Windows: windows}
	}
	const its = " is spent. It starts again when the "
	for name, tc := range map[string]struct {
		stopped               Stopped
		id, title, text, open string
		mark                  int64
	}{
		"a seat's day": {seat(day), "seat/dev/2026-12-23", "Developer has stopped",
			"Its token limit for today" + its + "day ends, or when you raise the limit.", "#/inbox/seat/dev", 100},
		"raised and spent again": {seat(raised), "seat/dev/2026-12-23", "Developer has stopped",
			"Its token limit for today" + its + "day ends, or when you raise the limit.", "#/inbox/seat/dev", 200},
		"a seat's day and month": {seat(day, week, month), "seat/dev/2026-12", "Developer has stopped",
			"Its token limit for this month" + its + "month ends, or when you raise the limit.", "#/inbox/seat/dev", 100},
		"two that end together": {seat(lastDay, month), "seat/dev/2026-12", "Developer has stopped",
			"Its token limit for this month" + its + "month ends, or when you raise the limit.", "#/inbox/seat/dev", 100},
		"a seat with no name": {Stopped{Handle: "dev", Windows: []types.BudgetWindow{day}}, "seat/dev/2026-12-23",
			"dev has stopped", "Its token limit for today" + its + "day ends, or when you raise the limit.",
			"#/inbox/seat/dev", 100},
		"the company's": {Stopped{Windows: []types.BudgetWindow{week}}, "company/2026-W52", "Every agent has stopped",
			"The company's token limit for this week is spent. Work starts again when the week ends, or when you " +
				"raise the limit.", "#/inbox/condition/org-budget", 100},
	} {
		want := Item{Source: SourceBudgets, ID: tc.id, Mark: tc.mark, Group: GroupNeedsYou, Title: tc.title,
			Text: tc.text, Open: tc.open}
		if got, told := Budget(tc.stopped); !told || got != want {
			t.Errorf("%s: said (told: %v)\n%+v, want\n%+v", name, told, got, want)
		}
	}
	idle, near, unlimited := day, day, day
	idle.RefusedAt, near.State, unlimited.Limit = "", types.BudgetNear, nil
	for name, w := range map[string]types.BudgetWindow{
		"full, and has turned nothing away": idle,
		"near its limit":                    near,
		"no longer limited":                 unlimited,
	} {
		if got, told := Budget(Stopped{Handle: "dev", Windows: []types.BudgetWindow{w}}); told {
			t.Errorf("%s: told %q", name, got.Title)
		}
	}
}

// WHAT A NEWER REPORT CONTRADICTS IS SAID WITH BOTH VALUES, the person's own
// first, and never a value a source only denies. It carries no date: the review's
// is its newest claim's, which every repeat of one report moves.
//
// Mutation: quote the first other claim whatever it says, and the denied value
// is said to be what the newer report says; date it by the review and each
// repeat of the report rings as a new one.
func TestHowAContradictedFactIsSaid(t *testing.T) {
	t.Parallel()
	value := func(text string) atlas.Value { return atlas.Value{Type: atlas.TypeLabel, Text: text} }
	item := func(edit func(*atlas.ReviewItem)) atlas.ReviewItem {
		r := atlas.ReviewItem{ID: "0f0e", Kind: atlas.ReviewDisagreement, Entry: atlas.Summary{Name: "checkout-api"},
			Since: noon}
		edit(&r)
		return r
	}
	for name, tc := range map[string]struct {
		waits atlas.ReviewItem
		text  string
	}{
		"another value": {item(func(r *atlas.ReviewItem) {
			r.Fact = &atlas.FactView{Value: value("22"), Others: []atlas.Claimed{
				{Value: value("22"), Denied: true}, {Value: value("2222")}}}
		}), `You set "22". A newer report says "2222".`},
		"only denied": {item(func(r *atlas.ReviewItem) {
			r.Fact = &atlas.FactView{Value: value("22"), Others: []atlas.Claimed{{Value: value("22"), Denied: true}}}
		}), `You set "22", and a newer report says otherwise.`},
		"a relation": {item(func(r *atlas.ReviewItem) { r.Relation = &atlas.Edge{} }),
			"A newer report says otherwise about a relation you set."},
	} {
		want := Item{Source: SourceAtlas, ID: "0f0e", Group: GroupNeedsYou,
			Title: "checkout-api: a newer report differs from what you set", Text: tc.text,
			Open: "#/inbox/condition/atlas-drift-0f0e"}
		if got := Drift(tc.waits); got != want {
			t.Errorf("%s: said\n%+v, want\n%+v", name, got, want)
		}
	}
}
