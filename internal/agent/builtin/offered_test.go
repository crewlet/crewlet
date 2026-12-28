package builtin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The offers the cases below read a text among: a run of a company running
// Worklet, one of a company on another tracker or none (its executor holds
// ask_and_wait), and a reader offered nothing beside the tool.
var offers = []struct {
	name     string
	offered  []string
	comments bool
}{
	{"a run on Worklet", []string{builtin.CommentOnWorkTool, builtin.AskAndWaitTool}, true},
	{"a run on another tracker", []string{builtin.AskAndWaitTool}, false},
	{"a reader offered nothing", nil, false},
}

// toolWords is text cut into the words a tool's name is made of.
func toolWords(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

// namesComment reports whether text names the comment tool.
func namesComment(text string) bool { return strings.Contains(text, builtin.CommentOnWorkTool) }

// A PAGE COMMENT NAMES THE COMMENT TOOL ONLY TO A READER OFFERED IT: its
// description sends a person's question to a work item where the reader holds
// the comment tool, and elsewhere to a message, or ask_and_wait where offered;
// its `body` names no tool; and an agent's comment asking a person is refused
// in words built from its caller's offer.
//
// Mutation: name the comment tool whatever the offer, in the description or
// the refusal, or keep it in `body`, and this goes red.
func TestAPageCommentNamesTheCommentToolOnlyToAReaderOfferedIt(t *testing.T) {
	t.Parallel()
	roster := func() []colleague.Seat { return []colleague.Seat{{Handle: "ana", Name: "Ana", Kind: "human"}} }
	kb := newFakeKB()
	reg := kbRegistry(t, builtin.PageDeps{Reader: kb, Writer: kb, Mentions: fakeMentions{"ana"}, Seats: roster})
	entry, ok := reg.Lookup(builtin.CommentOnPageTool)
	if !ok {
		t.Fatal("comment_on_page is not registered")
	}
	body := entry.Tool.Parameters()["properties"].(map[string]any)["body"].(map[string]any)["description"].(string)
	if namesComment(body) {
		t.Errorf("`body` says %q, want no tool named", body)
	}
	if got := entry.Tool.Description(); got != tools.DescriptionAmong(entry.Tool, nil) {
		t.Errorf("the plain description is not the one for a reader offered nothing:\n%s", got)
	}
	for _, o := range offers {
		described := tools.DescriptionAmong(entry.Tool, o.offered)
		want := "A person is not asked here: ask one in a message."
		switch {
		case o.comments:
			want = "A person is not asked here: put a question to a person on the work item it concerns with " +
				builtin.CommentOnWorkTool + ", `ask` set to their handle and a `decision`."
		case slices.Contains(o.offered, builtin.AskAndWaitTool):
			want = "A person is not asked here: ask one in a message, or with `" + builtin.AskAndWaitTool +
				"` for an answer your run cannot go on without."
		}
		if !strings.Contains(described, want) || namesComment(described) != o.comments {
			t.Errorf("%s reads %q, want %q", o.name, described, want)
		}
		got := callWorkAs(tools.WithOffered(everyGrant(), o.offered), t, reg, builtin.CommentOnPageTool,
			map[string]any{"page": "p1", "body": "Can you sign this off?", "asks": true})
		if !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid || len(kb.comments) != 0 {
			t.Fatalf("%s: an agent asking a person answered %+v and wrote %d comments", o.name, got, len(kb.comments))
		}
		if namesComment(got.Output) != o.comments ||
			!o.comments && !strings.Contains(got.Output, "A comment here asks agents only: ask a person in a message") {
			t.Errorf("%s is refused %q", o.name, got.Output)
		}
	}
}

// ASK_AND_WAIT NAMES THE COMMENT TOOL ONLY TO A RUN OFFERED IT: a question the
// run can go on without goes on the work item where it holds the comment tool
// and in a message where it does not, in the tool's description and in its
// refusal of a call no executor's job made, at no place a turn a schedule woke
// lacks.
//
// Mutation: name the comment tool whatever the offer, in either, or send the
// message to where the run was asked, and this goes red.
func TestAskAndWaitNamesTheCommentToolOnlyToARunOfferedIt(t *testing.T) {
	t.Parallel()
	tool := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: &askDesk{}})
	if tool.Description() != tool.DescriptionAmong(nil) {
		t.Errorf("the plain description is not the one for a run offered nothing:\n%s", tool.Description())
	}
	for _, o := range offers {
		described := tools.DescriptionAmong(tool, o.offered)
		if namesComment(described) != o.comments ||
			!o.comments && !strings.Contains(described, "goes in a message") {
			t.Errorf("%s reads %q", o.name, described)
		}
		got, err := tool.CallForTurn(tools.WithOffered(t.Context(), o.offered), &turnctx.Turn{RunID: "run-1"}, askArgs())
		if err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalUnavailable {
			t.Fatalf("%s: a call no job made answered %+v (%v), want it unavailable", o.name, got, err)
		}
		if namesComment(got.Output) != o.comments ||
			!o.comments && !strings.HasSuffix(got.Output, "was not made by one. Ask in a message instead.") {
			t.Errorf("%s is refused %q", o.name, got.Output)
		}
	}
}

// WITHDRAW_ASK DESCRIBES ONLY WHAT ITS SEAT HAS: each half it is wired with, a
// question on a work item where the company runs Worklet and what a run waits
// on where the node holds the desk, in its description, its arguments and its
// refusal of a call naming neither; and asking again with the comment tool
// only where the reader is offered it.
//
// Mutation: describe the work-item half where only the desk is wired, or
// name the comment tool whatever the offer, and this goes red.
func TestWithdrawAskDescribesOnlyWhatItsSeatHas(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	resolver := func(builtin.Actor) builtin.AskResolver { return &resolverFake{} }
	for name, c := range map[string]struct {
		deps      builtin.Deps
		item, run bool
		needs     string
	}{
		"Worklet and the desk": {builtin.Deps{Work: builtin.WorkDeps{Reader: trk, Writer: trk.as},
			Withdraw: builtin.WithdrawDeps{Clock: fleettime.New(nil, nil), Resolver: resolver,
				Desk: &deskFake{}}}, true, true, "`item` and `ask` (a question on a work item) or `run`"},
		"Worklet alone": {builtin.Deps{Work: builtin.WorkDeps{Reader: trk, Writer: trk.as},
			Withdraw: builtin.WithdrawDeps{Resolver: resolver}}, true, false,
			"needs `item` and `ask` (a question on a work item)."},
		"the desk alone": {builtin.Deps{Withdraw: builtin.WithdrawDeps{Clock: fleettime.New(nil, nil),
			Desk: &deskFake{}}}, false, true, "needs `run` (what your executor waits on)."},
	} {
		tool := registered(t, c.deps, builtin.WithdrawAskTool)
		schema, err := json.Marshal(tool.Parameters())
		if err != nil {
			t.Fatal(err)
		}
		properties := tool.Parameters()["properties"].(map[string]any)
		for arg, wired := range map[string]bool{"item": c.item, "ask": c.item, "replaced_by": c.item, "run": c.run} {
			if _, has := properties[arg]; has != wired {
				t.Errorf("%s: takes `%s`: %v, want %v: %s", name, arg, has, wired, schema)
			}
		}
		for _, o := range offers {
			described := tools.DescriptionAmong(tool, o.offered)
			if strings.Contains(described, "`item`") != c.item || strings.Contains(described, "`run`") != c.run ||
				namesComment(described) != o.comments {
				t.Errorf("%s, %s, reads %q", name, o.name, described)
			}
		}
		if !c.item && strings.Contains(string(schema), "work item") {
			t.Errorf("%s: the arguments speak of a work item: %s", name, schema)
		}
		got := callFor(t, tool, turnFor(t, "agent-cto"), map[string]any{"reason": "the work moved on"})
		if !got.Failed || !strings.Contains(got.Output, c.needs) {
			t.Errorf("%s: a call naming neither answered %q, want %q", name, got.Output, c.needs)
		}
	}
}

// A GROWTH REFUSAL NAMES A TOOL TO ASK WITH ONLY WHERE THE SEAT IS OFFERED IT:
// a seat whose level its tool's class is above, and a write that comes to a
// class above its tool's, are told the way up with the comment tool and
// request_access only where their call's offer holds them, and the product is
// handed that offer for its own refusals, on a call made at once, on one held
// for an administrator, and on one an administrator approved.
//
// Mutation: hand the catalog or the product no offer, or a fixed one, and this
// goes red.
func TestAGrowthRefusalNamesAToolToAskWithOnlyWhereTheSeatIsOfferedIt(t *testing.T) {
	t.Parallel()
	asking := []string{builtin.CommentOnWorkTool, builtin.RequestAccessTool}
	ads := &fakeAds{levels: map[string]growth.Level{"sre": growth.LevelOperate, "dev": growth.LevelRead},
		budget: "50"}
	byName, reg := growthTools(t, ads)
	hold := builtin.NewCallHold(&askDesk{outcome: sandbox.AskRecorded}, callSeal(t), nil, nil, sandboxtest.Fleet(nil))
	spend, _ := reg.Lookup(growthSpendTool)
	for _, offered := range [][]string{asking, nil} {
		ctx := tools.WithOffered(asSeat("dev"), offered)
		level, err := byName[growthOperateTool].CallForTurn(ctx, growthTurn(t, "dev"), map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		ctx = tools.WithOffered(asSeat("sre"), offered)
		class, err := byName[growthOperateTool].CallForTurn(ctx, growthTurn(t, "sre"),
			map[string]any{"owner": "someone"})
		if err != nil {
			t.Fatal(err)
		}
		for what, got := range map[string]tools.Result{"above the seat's level": level, "above the tool's class": class} {
			if !got.Failed || !strings.Contains(got.Output, ", in words") {
				t.Fatalf("a call %s answered %q, want the way up", what, got.Output)
			}
			for _, tool := range asking {
				if strings.Contains(got.Output, tool) != slices.Contains(offered, tool) {
					t.Errorf("a call %s, offered %v, answered %q", what, offered, got.Output)
				}
			}
		}
		if seen := ads.offeredLast(); !slices.Equal(seen, offered) {
			t.Errorf("the product was handed the offer %v, want %v", seen, offered)
		}
		ctx = tools.WithOffered(turnctx.WithJob(asSeat("sre"), "launch-1"), offered)
		hold.Hold(ctx, growthTurn(t, "sre"), tools.HeldCall{Name: growthSpendTool, Entry: spend,
			Args: map[string]any{"daily_budget": "60"}})
		if seen := ads.offeredLast(); !slices.Equal(seen, offered) {
			t.Errorf("the product was handed a held call's offer %v, want %v", seen, offered)
		}
		ctx = tools.WithOffered(tools.WithApproval(asSeat("sre"), tools.Approval{By: "founder", HeldID: "h1",
			Binding: ads.binding()}), offered)
		if got, _ := byName[growthSpendTool].CallForTurn(ctx, growthTurn(t, "sre"), nil); got.Failed {
			t.Fatalf("an approved call answered %q", got.Output)
		}
		if seen := ads.offeredLast(); !slices.Equal(seen, offered) {
			t.Errorf("the product was handed an approved call's offer %v, want %v", seen, offered)
		}
	}
}

// AN ARTIFACT COMMENT ASKING A PERSON IS REFUSED NAMING ONLY ITS CALLER'S
// TOOLS: the comment tool where the caller is offered it, and a message, or
// ask_and_wait where offered, where it is not; nothing is written either way.
//
// Mutation: name the comment tool whatever the offer, and this goes red.
func TestAnArtifactCommentAskingAPersonIsRefusedNamingOnlyItsCallersTools(t *testing.T) {
	t.Parallel()
	r := newArtifactRig(t, artifactChart{}, requesters{}, func(d *builtin.ArtifactDeps) {
		d.Routing.Mentions = mentionsOf{"founder"}
	})
	turn := turnFor(t, "agent-cto")
	h := r.f.seed("agent-cto", iam.ActorAgent, cto, nil, [2]string{"index.html", "<p>x</p>"})
	entry, ok := r.reg.Lookup(builtin.CommentOnArtifactTool)
	if !ok {
		t.Fatal("comment_on_artifact is not registered")
	}
	for _, o := range offers {
		got, err := entry.Tool.(tools.SeatCallable).CallForTurn(tools.WithOffered(context.Background(), o.offered),
			turn, map[string]any{"artifact": h.ID.String(), "body": "@founder which colour?", "asks": true})
		if err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid || len(r.f.opened) != 0 {
			t.Fatalf("%s: an agent asking a person answered %+v (%v) and opened %d threads", o.name, got, err,
				len(r.f.opened))
		}
		want := "A comment here asks agents only: ask a person in a message"
		if slices.Contains(o.offered, builtin.AskAndWaitTool) {
			want += ", or with `" + builtin.AskAndWaitTool + "`"
		}
		if namesComment(got.Output) != o.comments || !o.comments && !strings.Contains(got.Output, want) {
			t.Errorf("%s is refused %q", o.name, got.Output)
		}
	}
}

// ASK_AND_WAIT NAMES FINISH_RUN ONLY TO A RUN OFFERED IT: work still running
// holds a run open, its question put at once, by its agent's choice or by
// default, only where its box asks, which the run is offered finish_run for
// (ADR-0213). Its description says so there, naming the tool, never that
// whatever still runs is stopped, and its answer to a recorded question says
// the question is put at once while that work holds the run, naming no tool;
// any other run is told whatever still runs is stopped, and that the question
// is put once the run has ended.
//
// Mutation: write either text whatever the offer, or name finish_run in the
// answer, and this goes red.
func TestAskAndWaitNamesFinishRunOnlyToARunOfferedIt(t *testing.T) {
	t.Parallel()
	tool := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: &askDesk{outcome: sandbox.AskRecorded}})
	const stopped = "Any sub-agent or shell still running then is stopped."
	for _, offered := range [][]string{{builtin.AskAndWaitTool, builtin.FinishRunTool}, {builtin.AskAndWaitTool}, nil} {
		holds := slices.Contains(offered, builtin.FinishRunTool)
		ctx := tools.WithOffered(turnctx.WithJob(t.Context(), "launch-1"), offered)
		got, err := tool.CallForTurn(ctx, &turnctx.Turn{RunID: "run-1"}, branchAsk())
		if err != nil || got.Failed {
			t.Fatalf("offered %v, a question answered %+v (%v), want it recorded", offered, got, err)
		}
		described := tools.DescriptionAmong(tool, offered)
		if strings.Contains(described, builtin.FinishRunTool) != holds || strings.Contains(described, stopped) == holds {
			t.Errorf("a run offered %v reads %q", offered, described)
		}
		if strings.Contains(got.Output, builtin.FinishRunTool) || strings.HasPrefix(got.Output, "Your question is "+
			"recorded, and is put to a person once this run has ended, or at once while work still running "+
			"holds it open. END YOUR TURN NOW") != holds || !holds && !strings.HasPrefix(got.Output, "Your question "+
			"is recorded, and is put to a person once this run has ended. END YOUR TURN NOW") {
			t.Errorf("a run offered %v is answered %q", offered, got.Output)
		}
	}
}

// CANCEL_FOLLOWUP NAMES THE OTHER FOLLOW-UP TOOLS ONLY TO A READER OFFERED
// THEM: a seat, which holds list_followups beside it, is told an id is read off
// that list; a person's assistant, whose catalogue holds cancel_followup alone
// of the three, is told on `followup_id` that the seat's follow-ups list it.
//
// Mutation: name either tool whatever the offer, and this goes red.
func TestCancelFollowUpNamesTheOtherFollowUpToolsOnlyToAReaderOfferedThem(t *testing.T) {
	t.Parallel()
	tool, _ := cancelTool(t, &canceller{}, boundTo("jane"))
	for _, offered := range [][]string{{builtin.CancelFollowUpTool, builtin.ListFollowUpsTool,
		builtin.ScheduleFollowUpTool}, {builtin.CancelFollowUpTool, builtin.ScheduleFollowUpTool},
		{builtin.CancelFollowUpTool}, nil} {
		described := tools.DescriptionAmong(tool, offered)
		if strings.Contains(described, builtin.ListFollowUpsTool) != slices.Contains(offered, builtin.ListFollowUpsTool) ||
			strings.Contains(described, builtin.ScheduleFollowUpTool) && !slices.Contains(offered, builtin.ScheduleFollowUpTool) {
			t.Errorf("a reader offered %v reads %q", offered, described)
		}
	}
	if tool.Description() != tools.DescriptionAmong(tool, nil) {
		t.Errorf("the plain description is not the one for a reader offered nothing:\n%s", tool.Description())
	}
}

// AN AGENT ASKED FOR A NEW PROJECT KNOWS WHO MAKES ONE: no tool of its own does,
// so its one project write says it is an administrator's change to the org
// chart, and that Ask Crewlet prepares it only while the company runs Ask
// Crewlet, asked again each time the tool is offered.
//
// Mutation: name Ask Crewlet whatever the company runs, or ask once and keep the
// answer, and this goes red.
func TestTheProjectToolSaysWhoMakesAProject(t *testing.T) {
	t.Parallel()
	const byAnAdministrator = "A new project, like a project's name, purpose and unit, is an " +
		"administrator's change to the org chart"
	runs, deps := false, fullDeps(t)
	deps.Work.AskCrewlet = func() bool { return runs }
	tool := registered(t, deps, worklet.WriteProjectTool)
	says := func(who string, tool tools.Callable, prepares bool) {
		t.Helper()
		described := tools.DescriptionAmong(tool, nil)
		if !strings.Contains(described, byAnAdministrator) || strings.Contains(described, "Ask Crewlet") != prepares {
			t.Errorf("%s reads %q, want an administrator's change, Ask Crewlet preparing it %t",
				who, described, prepares)
		}
	}
	for _, runs = range []bool{false, true, false} {
		says(fmt.Sprintf("a company running Ask Crewlet %t", runs), tool, runs)
	}
	deps.Work.AskCrewlet = nil
	says("a reader told nothing of Ask Crewlet", registered(t, deps, worklet.WriteProjectTool), false)
}

// SCHEDULE_FOLLOWUP SAYS WHAT A HARNESS'S OWN SCHEDULING IS: on in some
// harnesses' runs, as Kimi Code's cron tools are, and no way to come back,
// since only the engine starts a turn; so never that those tools are off, or
// that a run ends with its turn, which a run held open outlives (ADR-0213).
//
// Mutation: say the harness's tools are off, or nothing of them, and this goes
// red.
func TestScheduleFollowUpSaysAHarnesssOwnSchedulingStartsNoTurn(t *testing.T) {
	t.Parallel()
	described := registered(t, builtin.Deps{FollowUps: (&followUpLedger{}).deps()},
		builtin.ScheduleFollowUpTool).Description()
	if !strings.Contains(described, "scheduling, cron and loop tools start no turn of yours") ||
		strings.Contains(described, " are off") || strings.Contains(described, "ends with its turn") {
		t.Errorf("schedule_followup reads %q", described)
	}
}

// callUnread calls a tool of email in a turn that goes on with work for whoever wrote one, and has
// not read it.
func callUnread(t *testing.T, ctx context.Context, name string, args map[string]any) tools.Result {
	t.Helper()
	m := newMails(t)
	turn := m.turnOf(m.comes(email.WhoOutsider, "Where is my order?"))
	turn.ConversationKey, turn.WakeIDs = "worklet:ENG-1", nil
	res, err := m.tools[name].(tools.SeatCallable).CallForTurn(ctx, turn, args)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// AN ANSWER NAMES ANOTHER TOOL ONLY TO A CALLER OFFERED IT (ADR-0214): a
// stopped move's restore, a missing page's search, my_work's call that answers
// a question and its pointer to the inbox, the lookup a refusal of an unknown
// handle, a message to nobody and a share with no seat point to, the email to
// read before it is answered or closed, and the
// warning that call_meet reaches no person each answer a caller offered the tool
// with it and any other with none, as an operator's assistant holds
// restore_work_item and work_inbox and never lookup_colleague, and a seat the
// reverse.
//
// Mutation: name any of them whatever the offer, and this goes red.
func TestAnAnswerNamesAnotherToolOnlyToACallerOfferedIt(t *testing.T) {
	t.Parallel()
	refused := &statelog.Unavailable{Reason: statelog.ReasonLogFull, Detail: "the broker refused to store the record"}
	asked := worklet.MyWork{AskedOfMe: []worklet.AskRow{{TaskRow: worklet.TaskRow{ID: "t1", Key: "ENG-7",
		Title: "Ship it?"}, Comment: "c1", AskedBy: "ana", Body: "Ship it now?", Open: true,
		Answer: `comment_on_work_item(item: "ENG-7", body: "…", answers: "c1")`}}}
	oversized := worklet.MyWork{}
	for i := range builtin.ToolAnswerBytes / 256 {
		oversized.Assigned = append(oversized.Assigned, worklet.TaskRow{ID: fmt.Sprintf("t%d", i),
			Key: fmt.Sprintf("ENG-%d", i), Title: strings.Repeat("a long title ", 24)})
	}
	for name, tc := range map[string]struct {
		named string
		call  func(t *testing.T, ctx context.Context) tools.Result
	}{
		"a move whose walk waits on the trash": {worklet.RestoreWorkItemTool,
			func(t *testing.T, ctx context.Context) tools.Result {
				stop := worklet.MoveStopped{Root: "i1", Key: "OPS-3", Target: "OPS", Followed: 4, Of: 5,
					Waiting: "ENG-9", Err: refused}
				reg := moverRegistry(t, newFakeTracker(), func(builtin.Actor) builtin.WorkMover {
					return stoppedMover{stop: &stop}
				}, chartLeads)
				return callWorkAs(ctx, t, reg, worklet.MoveWorkItemTool, map[string]any{"item": "ENG-1",
					"project": "OPS"})
			}},
		"a page nobody wrote": {builtin.SearchKnowledgeTool, func(t *testing.T, ctx context.Context) tools.Result {
			kb := newFakeKB()
			return callWorkAs(ctx, t, kbRegistry(t, builtin.PageDeps{Reader: kb}), builtin.GetPageTool,
				map[string]any{"page": "ENG/Nobody Wrote This"})
		}},
		"a question asked of the caller": {worklet.CommentOnWorkTool,
			func(t *testing.T, ctx context.Context) tools.Result {
				trk := newFakeTracker()
				trk.myWork = asked
				return callWorkAs(ctx, t, workRegistry(t, builtin.WorkDeps{Reader: trk}), worklet.MyWorkTool, nil)
			}},
		"a day too long for one answer": {worklet.WorkInboxTool, func(t *testing.T, ctx context.Context) tools.Result {
			trk := newFakeTracker()
			trk.myWork = oversized
			return callWorkAs(ctx, t, workRegistry(t, builtin.WorkDeps{Reader: trk}), worklet.MyWorkTool, nil)
		}},
		"an assignee nobody has": {builtin.LookupColleagueTool, func(t *testing.T, ctx context.Context) tools.Result {
			return callWorkAs(ctx, t, rosterRegistry(t, newFakeTracker()), worklet.CreateWorkItemTool,
				map[string]any{"title": "A task", "assignee": "nobody-here"})
		}},
		"a message to nobody": {builtin.LookupColleagueTool, func(t *testing.T, ctx context.Context) tools.Result {
			reg := tools.NewRegistry()
			if _, err := builtin.Register(reg, gated(builtin.Deps{Chat: chatDeps(newFakeChat())})); err != nil {
				t.Fatalf("Register: %v", err)
			}
			return callWorkAs(ctx, t, reg, builtin.SendDMTool, map[string]any{"body": "Can you look?"})
		}},
		"a share with no seat": {builtin.LookupColleagueTool, func(t *testing.T, ctx context.Context) tools.Result {
			r := newArtifactRig(t, artifactChart{}, requesters{}, nil)
			h := r.f.seed("agent-cto", iam.ActorAgent, cto, nil, [2]string{"index.html", "x"})
			entry, _ := r.reg.Lookup(builtin.ShareArtifactTool)
			got, err := entry.Tool.(tools.SeatCallable).CallForTurn(ctx, turnFor(t, "agent-cto"),
				map[string]any{"artifact": h.ID.String(), "to": "nobody-here", "role": "viewer"})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}},
		"an email to answer that nobody read": {builtin.ReadEmailTool, func(t *testing.T, ctx context.Context) tools.Result {
			return callUnread(t, ctx, builtin.SendEmailTool, map[string]any{"text": "It is on its way."})
		}},
		"an email to close that nobody read": {builtin.ReadEmailTool, func(t *testing.T, ctx context.Context) tools.Result {
			return callUnread(t, ctx, builtin.CloseEmailTool, map[string]any{"reason": "needs_no_answer"})
		}},
		"a person looked up": {builtin.CallMeetTool, func(t *testing.T, ctx context.Context) tools.Result {
			tool := registered(t, builtin.Deps{}, builtin.LookupColleagueTool)
			got, err := tool.(tools.SeatCallable).CallForTurn(ctx, turnFor(t, "agent-ceo"),
				map[string]any{"query": "U0FOUNDER"})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, offered := range [][]string{{tc.named}, nil} {
				ctx := everyGrant()
				if offered != nil {
					ctx = tools.WithOffered(ctx, offered)
				}
				got := tc.call(t, ctx)
				if got.Output == "" {
					t.Fatalf("the premise: a caller offered %v was answered nothing", offered)
				}
				if strings.Contains(got.Output, tc.named) != (offered != nil) {
					t.Errorf("a caller offered %v is told of %s: %v, want %v:\n%s", offered, tc.named,
						offered == nil, offered != nil, got.Output)
				}
			}
		})
	}
}

// MY_WORK PROMISES THE CALL THAT ANSWERS A QUESTION EXACTLY WHERE ITS ANSWER
// HANDS IT: both go by the comment tool, which a reader offered it holds and a
// surface serving the reads alone does not (ADR-0214).
//
// Mutation: promise the call whatever the offer, or hand it whatever the
// offer, and the description and the answer disagree.
func TestMyWorkPromisesTheCallThatAnswersAQuestionExactlyWhereItsAnswerHandsIt(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	trk.myWork = worklet.MyWork{AskedOfMe: []worklet.AskRow{{TaskRow: worklet.TaskRow{ID: "t1", Key: "ENG-7",
		Title: "Ship it?"}, Comment: "c1", AskedBy: "ana", Body: "Ship it now?", Open: true,
		Answer: `comment_on_work_item(item: "ENG-7", body: "…", answers: "c1")`}}}
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk})
	entry, ok := reg.Lookup(worklet.MyWorkTool)
	if !ok {
		t.Fatal("my_work is not registered")
	}
	for _, offered := range [][]string{{worklet.MyWorkTool, worklet.CommentOnWorkTool}, {worklet.MyWorkTool}} {
		promised := strings.Contains(tools.DescriptionAmong(entry.Tool, offered), "with the call that answers each")
		got := callWorkAs(tools.WithOffered(everyGrant(), offered), t, reg, worklet.MyWorkTool, nil)
		handed := strings.Contains(got.Output, `"answer_with"`)
		if promised != handed || handed != slices.Contains(offered, worklet.CommentOnWorkTool) {
			t.Errorf("a reader offered %v is promised the call: %v, and handed it: %v:\n%s", offered, promised,
				handed, got.Output)
		}
	}
}

// AN ARGUMENT'S SOURCE IS SAID BESIDE ITS SCHEMA (ADR-0214): a schema is not
// rendered among its reader's tools, so an argument read off another tool (a
// message's id, a repository's name, a page's id) leaves that tool to the
// description, which names it where the reader holds it and not where it does
// not, beyond what the tool says to every reader (save_page's `base_version`
// names get_page, which every catalogue holding it holds).
//
// Mutation: drop a description's pointer, or keep it whatever the offer, and
// this goes red.
func TestAnArgumentsSourceIsSaidBesideItsSchema(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, gated(fullDeps(t))); err != nil {
		t.Fatal(err)
	}
	all := reg.Names()
	for tool, sources := range map[string][]string{
		builtin.ReplyInThreadTool: {builtin.ReadChannelTool},
		builtin.CodeStatusTool:    {builtin.CodeListReposTool},
		builtin.WritePageTool:     {builtin.GetPageTool, builtin.ListPagesTool},
		builtin.SavePageTool:      {builtin.GetPageTool, builtin.ListPagesTool},
	} {
		entry, ok := reg.Lookup(tool)
		if !ok {
			t.Fatalf("the premise: a fully equipped seat holds no %s", tool)
		}
		without := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return slices.Contains(sources, name) })
		for _, source := range sources {
			if !slices.Contains(all, source) {
				t.Fatalf("the premise: a fully equipped seat holds no %s", source)
			}
			if named := tools.DescriptionAmong(entry.Tool, all); !slices.Contains(toolWords(named), source) {
				t.Errorf("%s, to a reader holding %s, does not say where its argument comes from: %q", tool, source,
					named)
			}
			if unnamed := tools.DescriptionAmong(entry.Tool, without); slices.Contains(toolWords(unnamed), source) &&
				!slices.Contains(toolWords(entry.Tool.Description()), source) {
				t.Errorf("%s names %s to a reader without it: %q", tool, source, unnamed)
			}
		}
	}
}

// A DESCRIPTION SAYS A TOOL'S NAME AS IT IS, never quoted as a value somebody
// typed: the tools a sentence names, or the phrases naming them, are said
// through words.Said, which words.Or and words.And write unquoted, so a mark
// tool ends "Mark your code notices with code_mark_inbox: ...", not with a
// quotation.
//
// Mutation: join the tools a sentence names as plain strings, and a quoted
// name is found.
func TestADescriptionSaysAToolsNameAsItIs(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, gated(fullDeps(t))); err != nil {
		t.Fatal(err)
	}
	var seat []tools.Callable
	for _, name := range reg.Names() {
		entry, _ := reg.Lookup(name)
		seat = append(seat, entry.Tool)
	}
	universe := toolnametest.Names(t)
	quoted := regexp.MustCompile(`"[^"]*"`)
	described := map[string]string{}
	for build, catalogue := range map[string][]tools.Callable{"a seat": seat,
		"an operator": builtin.OperatorTools(operatorDeps(t))} {
		names := make([]string, len(catalogue))
		for i, tool := range catalogue {
			names[i] = tool.Name()
		}
		for _, tool := range catalogue {
			text := tools.DescriptionAmong(tool, names)
			described[build+" "+tool.Name()] = text
			for _, span := range quoted.FindAllString(text, -1) {
				for _, word := range toolWords(span) {
					if slices.Contains(names, word) || slices.Contains(universe, word) {
						t.Errorf("%s: %s quotes %s: %s", build, tool.Name(), word, span)
					}
				}
			}
		}
	}
	for tool, want := range map[string]string{
		"an operator " + worklet.MarkInboxTool: " Mark your code notices with code_mark_inbox: each domain",
		"an operator " + builtin.ArtifactMarkInboxTool: " Mark your work notices with mark_inbox and your code " +
			"notices with code_mark_inbox: each domain",
	} {
		if !strings.Contains(described[tool], want) {
			t.Errorf("%s reads %q, want %q", tool, described[tool], want)
		}
	}
}

// EVERY DESCRIPTION NAMES ONLY TOOLS ITS CATALOGUE OFFERS, WHATEVER HALF IS
// MISSING (ADR-0214): a seat's registry and an operator's catalogue take
// halves any of which may be absent, its zero value omitting its tools, as a
// company on Jira has no Worklet, one without a knowledge search no
// search_knowledge, and a node in maintenance no writer. Built with every
// half, then without each in turn, every tool's description, rendered among
// what that build offers, and its arguments' schema name no tool it does not:
// the universe is every tool either catalogue holds, and every name the
// engine declares a tool by (toolnametest.Names).
//
// Mutation: name a tool of another half in any description or schema whatever
// the offer, and this goes red.
func TestEveryDescriptionNamesOnlyToolsItsCatalogueOffers(t *testing.T) {
	t.Parallel()
	seat := func(deps builtin.Deps) ([]tools.Callable, bool) {
		reg := tools.NewRegistry()
		if _, err := builtin.Register(reg, gated(deps)); err != nil {
			return nil, false
		}
		var out []tools.Callable
		for _, name := range reg.Names() {
			entry, _ := reg.Lookup(name)
			out = append(out, entry.Tool)
		}
		return out, true
	}
	operator := func(deps builtin.OperatorDeps) ([]tools.Callable, bool) { return builtin.OperatorTools(deps), true }
	universe := toolnametest.Names(t)
	full, _ := seat(fullDeps(t))
	for _, tool := range slices.Concat(full, builtin.OperatorTools(operatorDeps(t))) {
		universe = append(universe, tool.Name())
	}
	builds := 0
	check := func(build string, offered []tools.Callable) {
		builds++
		names := make([]string, len(offered))
		for i, tool := range offered {
			names[i] = tool.Name()
		}
		for _, tool := range offered {
			schema, err := json.Marshal(tool.Parameters())
			if err != nil {
				t.Fatal(err)
			}
			text := tools.DescriptionAmong(tool, names) + "\n" + string(schema)
			for _, word := range strings.FieldsFunc(text, func(r rune) bool {
				return r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
			}) {
				if word != tool.Name() && slices.Contains(universe, word) && !slices.Contains(names, word) {
					t.Errorf("%s: %s names %s, which it does not offer", build, tool.Name(), word)
				}
			}
		}
	}
	eachBuild(t, "a seat", fullDeps(t), seat, check)
	eachBuild(t, "an operator", operatorDeps(t), operator, check)
	if builds < 100 {
		t.Fatalf("the premise: %d builds swept, want one for every half of both catalogues", builds)
	}
}

// eachBuild hands check the catalogue build makes of deps whole, and of deps
// with each of its fields, and each field of a field that is a struct, zeroed
// in turn: every half and every part of one a catalogue may be built without.
// A build the catalogue refuses offers nothing to sweep.
func eachBuild[D any](t *testing.T, of string, deps D, build func(D) ([]tools.Callable, bool),
	check func(string, []tools.Callable)) {

	t.Helper()
	whole := reflect.ValueOf(deps)
	sweep := func(name string, v reflect.Value) {
		if offered, ok := build(v.Interface().(D)); ok {
			check(of+name, offered)
		}
	}
	sweep(" with every half", whole)
	for i := range whole.NumField() {
		field := whole.Type().Field(i)
		if !field.IsExported() || whole.Field(i).IsZero() {
			continue
		}
		without := reflect.New(whole.Type()).Elem()
		without.Set(whole)
		without.Field(i).SetZero()
		sweep(" without "+field.Name, without)
		if field.Type.Kind() != reflect.Struct {
			continue
		}
		inner := whole.Field(i)
		for j := range inner.NumField() {
			part := inner.Type().Field(j)
			if !part.IsExported() || inner.Field(j).IsZero() {
				continue
			}
			without := reflect.New(whole.Type()).Elem()
			without.Set(whole)
			without.Field(i).Field(j).SetZero()
			sweep(" without "+field.Name+"."+part.Name, without)
		}
	}
}
