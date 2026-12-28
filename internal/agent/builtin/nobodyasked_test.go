package builtin_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/commentanchor"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// thread is an email's conversation, whoever wrote in it.
var thread = types.EmailConversation(uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"))

// turnsThatAskNobody is what makes a turn one that asks nobody: an email started it,
// whoever wrote that, or it works for an outsider, however far their work was handed on.
var turnsThatAskNobody = map[string]func(*turnctx.Turn){
	"an email of one of the company's people": func(turn *turnctx.Turn) {
		turn.ConversationKey, turn.Requester = thread, "founder"
	},
	"a system's email":    func(turn *turnctx.Turn) { turn.ConversationKey = thread },
	"an outsider's email": func(turn *turnctx.Turn) { turn.ConversationKey, turn.WorkingFor = thread, outsider },
	"an outsider's work, handed on": func(turn *turnctx.Turn) {
		turn.ConversationKey, turn.Requester, turn.WorkingFor = "worklet:ENG-1", "agent-ceo", outsider
	},
	"a follow-up of an outsider's work": func(turn *turnctx.Turn) {
		turn.ConversationKey, turn.WorkingFor = "followup:"+uuid.NewString(), outsider
	},
}

// atMentions names the seats of the Nimbus chart that a text @-mentions.
type atMentions struct{}

func (atMentions) Mentions(body string) []string {
	return slices.DeleteFunc([]string{"agent-ceo", "agent-cto", "founder"}, func(handle string) bool {
		return !strings.Contains(body, "@"+handle)
	})
}

// grantingChart is a chart whose every role carries every grant an agent's can.
type grantingChart struct{ projectChart }

func (grantingChart) SeatGranted(context.Context, string, authz.SeatGrant) (bool, error) {
	return true, nil
}

// saidMeets is a meet that keeps what is said in it.
type saidMeets struct {
	sweepMeets
	said []builtin.MeetSaid
}

func (d *saidMeets) Speak(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, said builtin.MeetSaid) (
	builtin.MeetSpoken, error) {

	d.said = append(d.said, said)
	return builtin.MeetSpoken{Seq: 1}, nil
}

// askRig is every builtin a seat's executor is offered, over what a question to the
// founder would be written to. Of what it holds, a comment on ENG-1 and one on the page are
// the founder's, and so are the question on ENG-1 that q-founder names, an artifact and a
// thread on agent-cto's own.
type askRig struct {
	tools   map[string]tools.Callable
	entries []tools.Entry
	trk     *fakeTracker
	kb      *fakeKB
	arts    *fakeArtifacts
	chat    *fakeChat
	code    *codeWrites
	meets   *saidMeets
	desk    *askDesk
	hold    *builtin.CallHold

	// artifact is agent-cto's, founders the founder's own and ceos agent-ceo's; thread is
	// the founder's on the first.
	artifact, founders, ceos, thread string
}

func newAskRig(t *testing.T) *askRig {
	t.Helper()
	r := &askRig{tools: map[string]tools.Callable{}, trk: newFakeTracker(), kb: newFakeKB(), arts: newFakeArtifacts(),
		chat: newFakeChat(), code: &codeWrites{}, meets: &saidMeets{}, desk: &askDesk{outcome: sandbox.AskRecorded}}
	r.hold = builtin.NewCallHold(r.desk, callSeal(t), nil, nil, sandboxtest.Fleet(nil))
	theirs := iam.Actor{Kind: iam.ActorHuman, Name: "founder"}
	own := r.arts.seed("agent-cto", iam.ActorAgent, cto, []artifacts.Share{shareWith("founder",
		artifacts.RoleEditor)}, [2]string{"index.html", "<p>x</p>"})
	r.artifact = own.ID.String()
	r.founders = r.arts.seed("founder", iam.ActorHuman, theirs, []artifacts.Share{shareWith("agent-cto",
		artifacts.RoleEditor)}, [2]string{"index.html", "<p>y</p>"}).ID.String()
	r.ceos = r.arts.seed("agent-ceo", iam.ActorAgent, cto, []artifacts.Share{shareWith("agent-cto",
		artifacts.RoleEditor)}, [2]string{"index.html", "<p>z</p>"}).ID.String()
	r.thread = r.arts.comment(own.ID, commentanchor.Whole(), "", artifactsdomain.Remark{Author: theirs,
		Body: "Is this final?"}).ID.String()
	r.trk.thread = worklet.ResolvedThread{RepliedAuthor: "founder",
		ThreadParties: worklet.ThreadParties{AnsweredAuthor: "founder"}}
	r.kb.page.Comments = []doclet.Comment{{ID: "c-founder", Author: "founder", AuthorKind: doclet.AuthorHuman},
		{ID: "c-ceo", Author: "agent-ceo", AuthorKind: doclet.AuthorAgent}}
	roster := func() []colleague.Seat {
		return []colleague.Seat{{Handle: "agent-ceo", Name: "Agent CEO", Kind: "agent"},
			{Handle: "agent-cto", Name: "Agent CTO", Kind: "agent"}, {Handle: "founder", Name: "Founder", Kind: "human"}}
	}
	who := requesters{"founder": founderPrincipal(iam.Apps...)}
	deps := fullDeps(t)
	deps.Requesters, deps.Authorize = who, builtin.Decide(grantingChart{chartLeads}, fleettime.New(nil, nil))
	deps.Work.Reader, deps.Work.Writer, deps.Work.Dependencies = r.trk, r.trk.as, r.trk.depends
	deps.Work.Seats, deps.Work.Mentions = roster, atMentions{}
	deps.Work.Grants = &fakeGrantDesk{company: hubCompany(t, "")}
	deps.Pages = builtin.PageDeps{Reader: r.kb, Writer: r.kb, Seats: roster, Mentions: atMentions{}}
	deps.Artifacts = artifactDeps(r.arts, artifactChart{}, who)
	deps.Artifacts.Routing.Mentions = atMentions{}
	deps.Chat = chatDeps(r.chat)
	deps.Chat.Mentions = atMentions{}
	deps.Code = writeDeps(reviewHost(), r.code)
	deps.Code.Mentions = atMentions{}
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, gated(deps)); err != nil {
		t.Fatalf("register: %v", err)
	}
	for _, e := range reg.Snapshot().Entries() {
		r.entries, r.tools[e.Tool.Name()] = append(r.entries, e), e.Tool
	}
	for _, tool := range append(runSurface(), builtin.NewAskAndWait(builtin.RunAskDeps{Desk: r.desk})) {
		r.tools[tool.Name()] = tool
	}
	r.tools[builtin.SpeakInMeetTool] = meetTool(t, r.meets, builtin.SpeakInMeetTool)
	return r
}

// call is name called with args in turn, by a run of agent-cto's that may take every verb.
func (r *askRig) call(t *testing.T, turn *turnctx.Turn, name string, args map[string]any) tools.Result {
	t.Helper()
	tool, ok := r.tools[name].(tools.SeatCallable)
	if !ok {
		t.Fatalf("%s is no tool of a seat", name)
	}
	ctx := iam.WithPrincipal(t.Context(), iam.Principal{Kind: iam.KindSeat, Seat: "agent-cto",
		Stage: iam.StageActive, Grants: iam.AllGrants})
	got, err := tool.CallForTurn(turnctx.WithJob(ctx, "launch-1"), turn, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return got
}

// wrote is how much reached anybody.
func (r *askRig) wrote() int {
	changes, converses := r.code.changesAsked()
	return len(r.trk.created) + len(r.trk.patched) + len(r.kb.comments) + len(r.arts.opened) + len(r.arts.replied) +
		len(r.chat.posts) + len(changes) + len(converses) + len(r.meets.said) + len(r.desk.recorded)
}

// question is a call that asks the founder something. Goes says that in any other turn it
// goes through; a comment on a page or an artifact never names a person it asks, no server
// is in the company's document for the command.
type question struct {
	tool string
	args map[string]any
	goes bool
}

// questions is a call of every tool by which a turn can ask a person, by the way it asks.
func (r *askRig) questions() map[string]question {
	const words, open = "@founder which vendor do we take?", "Which vendor do we take?"
	decision := map[string]any{"question": "Which vendor?", "role": "approver", "options": []any{
		map[string]any{"id": "acme", "label": "Acme"}, map[string]any{"id": "bolt", "label": "Bolt"},
	}, "recommended": "acme", "rationale": "Acme already holds our data."}
	return map[string]question{
		"a run that parks": {builtin.AskAndWaitTool, branchAsk(), true},
		"an ask on a work item": {builtin.CommentOnWorkTool, map[string]any{"item": "ENG-1", "asks": true,
			"body": "Which vendor?", "ask": "founder", "decision": decision}, true},
		"words on a work item": {builtin.CommentOnWorkTool, map[string]any{"item": "ENG-1", "asks": true,
			"body": words}, false},
		"a new item filed as an ask": {builtin.CreateWorkItemTool, map[string]any{"title": "Which vendor?",
			"project": "ENG", "ask": "founder", "decision": decision}, true},
		"a wait on a person": {builtin.UpdateWorkItemTool, map[string]any{"item": "ENG-1",
			"wait_until": "2031-04-20", "wait_reason": "Waiting for Founder to pick the vendor"}, false},
		"a request for access": {builtin.RequestAccessTool, map[string]any{"item": "ENG-1", "ask": "founder",
			"access": string(advisor.AccessHealth), "why": "The backup alarm fired."}, true},
		"a command to approve": {builtin.SSHAskOperateTool, map[string]any{"item": "ENG-1", "ask": "founder",
			"host": "web-1", "command": "systemctl restart web", "reason": "It hangs."}, false},
		"an answer to their comment on a work item": {builtin.CommentOnWorkTool, map[string]any{"item": "ENG-1",
			"asks": true, "body": open, "reply_to": "c-founder"}, true},
		"an answer to their question on a work item": {builtin.CommentOnWorkTool, map[string]any{"item": "ENG-1",
			"asks": true, "body": open, "answers": "q-founder"}, true},
		"words to whoever reads a work item": {builtin.CommentOnWorkTool, map[string]any{"item": "ENG-1",
			"asks": true, "body": open}, true},
		"words on a page": {builtin.CommentOnPageTool, map[string]any{"page": "p1", "body": words, "asks": true},
			false},
		"an answer to their comment on a page": {builtin.CommentOnPageTool, map[string]any{"page": "p1",
			"body": open, "asks": true, "reply_to": "c-founder"}, true},
		"words to whoever reads a page": {builtin.CommentOnPageTool, map[string]any{"page": "p1", "body": open,
			"asks": true}, true},
		"words on an artifact": {builtin.CommentOnArtifactTool, map[string]any{"artifact": r.artifact, "body": words,
			"asks": true}, false},
		"words on their own artifact": {builtin.CommentOnArtifactTool, map[string]any{"artifact": r.founders,
			"body": open, "asks": true}, true},
		"an answer in their thread on an artifact": {builtin.CommentOnArtifactTool, map[string]any{
			"artifact": r.artifact, "thread": r.thread, "body": open, "asks": true}, true},
		"words on a change": {builtin.CodeCommentOnChangeTool, map[string]any{"change": "site!7", "body": words},
			true},
		"words in a review": {builtin.CodeReviewChangeTool, map[string]any{"change": "site!7",
			"verdict": string(gitlet.VerdictComment), "summary": words}, true},
		"words in a change opened": {builtin.CodeOpenChangeTool, map[string]any{"repo": "site", "branch": "fix",
			"title": "Take a vendor", "body": words}, true},
		"words in a change edited": {builtin.CodeUpdateChangeTool, map[string]any{"change": "site!7",
			"expected_version": 1, "body": words}, true},
		"a question in a meet": {builtin.SpeakInMeetTool, map[string]any{"meet_id": sweepMeet, "text": open,
			"to": []any{"agent-ceo", "founder"}, "asks_answer": true}, true},
		"a message in a room": {builtin.PostMessageTool, map[string]any{"channel": chatRoomID, "body": words,
			"asks": true}, true},
		"a reply in a thread": {builtin.ReplyInThreadTool, map[string]any{"channel": chatRoomID, "reply_to": "m1",
			"body": words, "asks": true}, true},
		"a direct message": {builtin.SendDMTool, map[string]any{"to": []any{"founder"}, "body": "Which vendor?",
			"asks": true}, true},
	}
}

// asksByItsSchema reports whether a tool takes the words of a question to somebody who may
// be a person, by the arguments every tool that asks one has. withdraw_ask's `ask` names the
// one it takes back, and call_meet calls agents alone. A tool of Gitlet's has no such
// argument: whom its words name is asked, which one function reads for all of them.
func asksByItsSchema(name string, schema map[string]any) bool {
	args, _ := schema["properties"].(map[string]any)
	return name != builtin.WithdrawAskTool && name != builtin.CallMeetTool &&
		slices.ContainsFunc([]string{"ask", "asks", "asks_answer", "question", "decision"},
			func(arg string) bool { _, takes := args[arg]; return takes })
}

// NOBODY IS ASKED IN A TURN THAT AN EMAIL STARTED, WHOEVER WROTE IT, NOR IN ANY WORK FOR AN
// OUTSIDER. Every tool that can put a question to a person refuses it at once, saying why,
// and nothing is written; so does every call that waits for a person's approval, a vendor's
// tool at Needs approval among them. In any other turn the same call is put to them.
//
// THE GATE IS OVER THE REGISTRY: a tool that takes the words of a question and has no case
// here fails it, so a new one is held the day it is written.
//
// Mutations, each red: drop the check from any one tool or from the holder; read the
// conversation alone, or whom the turn works for alone.
func TestNobodyIsAskedInATurnAnEmailStarted(t *testing.T) {
	t.Parallel()
	rig := newAskRig(t)
	cases := rig.questions()
	named := map[string]bool{}
	for _, q := range cases {
		named[q.tool] = true
	}
	for _, name := range slices.Sorted(maps.Keys(rig.tools)) {
		if asksByItsSchema(name, rig.tools[name].Parameters()) && !named[name] {
			t.Errorf("%s takes the words of a question, and no case here says what becomes of one to a person", name)
		}
	}

	refused := func(t *testing.T, what, tool string, got tools.Result) {
		t.Helper()
		// BY ITS OWN NAME, and at once: one that posts through another is refused before it.
		if !got.Failed || tools.RefusalOf(got) != tools.RefusalForbidden || !strings.Contains(got.Output,
			turnctx.NobodyAsked) || !strings.HasPrefix(got.Output, tool+" did nothing") {
			t.Errorf("%s answers %+v, want %s refused, told that nobody is asked", what, got, tool)
		}
	}
	for name, theirs := range turnsThatAskNobody {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newAskRig(t)
			turn := turnFor(t, "agent-cto")
			theirs(turn)
			for what, q := range r.questions() {
				got := r.call(t, turn, q.tool, q.args)
				refused(t, what, q.tool, got)
				// AND HOW NEWS STILL GOES, of words that say whether they ask.
				for _, arg := range []string{"asks", "asks_answer"} {
					if q.args[arg] == true && q.args["ask"] == nil &&
						!strings.Contains(got.Output, "go with `"+arg+"` set to false") {
						t.Errorf("%s answers %q, want it told how news goes", what, got.Output)
					}
				}
			}
			held := 0
			for _, call := range r.callsThatWait() {
				got, waits := r.hold.Hold(turnctx.WithJob(t.Context(), "launch-1"), turn, call)
				refused(t, "a call that waits", call.Name, got)
				if held++; waits {
					t.Errorf("%s parks the run on a person's approval", call.Name)
				}
			}
			if n := r.wrote(); n != 0 || held < 2 {
				t.Errorf("%d questions reached somebody, of %d calls that wait among them, want none", n, held)
			}
		})
	}

	t.Run("any other turn", func(t *testing.T) {
		t.Parallel()
		for what := range cases {
			r := newAskRig(t)
			q := r.questions()[what]
			turn := turnFor(t, "agent-cto")
			turn.ConversationKey, turn.Requester = "chat:C1", "founder"
			got := r.call(t, turn, q.tool, q.args)
			if strings.Contains(got.Output, turnctx.NobodyAsked) || got.Failed == q.goes || (r.wrote() == 1) != q.goes {
				t.Errorf("%s answers %q and reached %d, want it put to the founder: %v", what, got.Output, r.wrote(),
					q.goes)
			}
		}
		r := newAskRig(t)
		turn := turnFor(t, "agent-cto")
		turn.ConversationKey, turn.Requester = "chat:C1", "founder"
		for _, call := range r.callsThatWait() {
			if got, _ := r.hold.Hold(turnctx.WithJob(t.Context(), "launch-1"), turn, call); strings.Contains(got.Output,
				turnctx.NobodyAsked) {
				t.Errorf("%s answers %q, want nothing of an email", call.Name, got.Output)
			}
		}
	})
}

// callsThatWait is a call of every engine tool that waits for a person's approval, and of a
// vendor's tool at Needs approval.
func (r *askRig) callsThatWait() []tools.HeldCall {
	out := []tools.HeldCall{{Name: "tr_close_issue", Entry: tools.Entry{Tool: trackerTool{},
		Origin: tools.Origin("tracker"), NeedsApproval: true}, Args: map[string]any{"id": "7"}}}
	for _, e := range r.entries {
		if e.ApprovalFixed || e.NeedsApproval {
			out = append(out, tools.HeldCall{Name: e.Tool.Name(), Entry: e, Args: map[string]any{}})
		}
	}
	return out
}

// WHAT ASKS NO PERSON GOES ON in a turn that asks nobody: news for a person, a question to an
// agent, and work handed to a person, who takes it up as any other.
//
// Mutation: refuse whatever names a person, or whatever asks.
func TestWhatAsksNoPersonGoesOnInATurnThatAsksNobody(t *testing.T) {
	t.Parallel()
	for what, q := range goesOn(newAskRig(t)) {
		r := newAskRig(t)
		turn := turnFor(t, "agent-cto")
		turn.ConversationKey, turn.WorkingFor = thread, outsider
		if got := r.call(t, turn, q.tool, q.args); got.Failed || r.wrote() != 1 {
			t.Errorf("%s answers %q and reached %d, want it to go through", what, got.Output, r.wrote())
		}
	}
}

// goesOn is a call of each kind that asks no person, over what r holds.
func goesOn(r *askRig) map[string]question {
	return map[string]question{
		"a question to an agent on a work item": {tool: builtin.CommentOnWorkTool, args: map[string]any{
			"item": "ENG-1", "asks": true, "body": "Is it live?", "ask": "agent-ceo"}},
		"news for a person on a work item": {tool: builtin.CommentOnWorkTool, args: map[string]any{"item": "ENG-1",
			"asks": false, "body": "@founder the bill is filed"}},
		"an item for a person": {tool: builtin.CreateWorkItemTool, args: map[string]any{"title": "Pay the bill",
			"project": "ENG", "assignee": "founder"}},
		"a question to an agent on a page": {tool: builtin.CommentOnPageTool, args: map[string]any{"page": "p1",
			"asks": true, "body": "@agent-ceo is this current?"}},
		"a question to an agent in a room": {tool: builtin.PostMessageTool, args: map[string]any{
			"channel": chatRoomID, "asks": true, "body": "@agent-ceo is it live?"}},
		"news for a person in a room": {tool: builtin.PostMessageTool, args: map[string]any{"channel": chatRoomID,
			"asks": false, "body": "@founder the bill is filed"}},
		"a question to an agent alone": {tool: builtin.SendDMTool, args: map[string]any{"to": []any{"agent-ceo"},
			"asks": true, "body": "Is it live?"}},
		"news for a person alone": {tool: builtin.SendDMTool, args: map[string]any{"to": []any{"founder"},
			"asks": false, "body": "The bill is filed."}},
		"news in answer to a person's comment on a page": {tool: builtin.CommentOnPageTool, args: map[string]any{
			"page": "p1", "asks": false, "body": "It is done.", "reply_to": "c-founder"}},
		"a question to an agent in answer to its comment": {tool: builtin.CommentOnPageTool, args: map[string]any{
			"page": "p1", "asks": true, "body": "Is it?", "reply_to": "c-ceo"}},
		"words on a change that name an agent": {tool: builtin.CodeCommentOnChangeTool, args: map[string]any{
			"change": "site!7", "body": "@agent-ceo is this current?"}},
		"words on a change that name nobody": {tool: builtin.CodeCommentOnChangeTool, args: map[string]any{
			"change": "site!7", "body": "The founder's vendor is in the second file."}},
		"a question to everyone in a meet": {tool: builtin.SpeakInMeetTool, args: map[string]any{
			"meet_id": sweepMeet, "text": "Is it live?", "asks_answer": true}},
		"a question to a run in a meet": {tool: builtin.SpeakInMeetTool, args: map[string]any{
			"meet_id": sweepMeet, "text": "Is it live?", "to": []any{"agent-cto/" + sweepMeetRun, "agent-ceo"},
			"asks_answer": true}},
		"news for a person in a meet": {tool: builtin.SpeakInMeetTool, args: map[string]any{
			"meet_id": sweepMeet, "text": "The bill is filed.", "to": []any{"founder"}, "asks_answer": false}},
		"a question on an artifact of an agent's": {tool: builtin.CommentOnArtifactTool, args: map[string]any{
			"artifact": r.ceos, "asks": true, "body": "Is this final?"}},
		"news on a person's artifact": {tool: builtin.CommentOnArtifactTool, args: map[string]any{
			"artifact": r.founders, "asks": false, "body": "The numbers are in."}},
	}
}

// A MESSAGE ASKS WHOEVER IS TO ANSWER IT: whom it names, everybody beside its writer in a
// direct conversation, whoever wrote the message it answers but the engine, and everybody
// in a room it addresses whole or puts to nobody else. A room this node cannot read is no
// reason to ask: the message is not posted.
//
// Mutations, each red: read the names alone; leave out the direct conversation, the whole
// room or the message it answers; count the engine's own line, or the writer's own message,
// as somebody's to answer; post where the room could not be read.
func TestAMessageAsksWhoeverIsToAnswerIt(t *testing.T) {
	t.Parallel()
	const asks = "is it live?"
	for what, tc := range map[string]struct {
		tool, body string
		tune       func(*fakeChat)
		goes       bool
	}{
		"a room of people, asking an agent": {builtin.PostMessageTool, "@agent-ceo " + asks, nil, true},
		"a room of people, asked whole":     {builtin.PostMessageTool, "@channel " + asks, nil, false},
		"a room of agents, asked whole": {builtin.PostMessageTool, "@channel " + asks, func(f *fakeChat) {
			f.members = []chatlet.ChannelMember{{Handle: "agent-ceo"}, {Handle: "agent-cto"}}
		}, true},
		"a direct conversation with a person": {builtin.PostMessageTool, asks, func(f *fakeChat) {
			f.room.Kind = chatlet.KindGroup
		}, false},
		"a direct conversation of agents": {builtin.PostMessageTool, asks, func(f *fakeChat) {
			f.room.Kind = chatlet.KindDM
			f.members = []chatlet.ChannelMember{{Handle: "agent-ceo"}, {Handle: "agent-cto"}}
		}, true},
		"an answer to a person": {builtin.ReplyInThreadTool, asks, func(f *fakeChat) {
			f.author, f.rootKind = "founder", chatlet.AuthorHuman
		}, false},
		"an answer to an agent": {builtin.ReplyInThreadTool, asks, func(f *fakeChat) {
			f.author, f.rootKind = "agent-ceo", chatlet.AuthorAgent
		}, true},
		// THE ENGINE'S LINE IS NOBODY'S, so whom the words name is all they ask.
		"an answer to the engine's own line, asking an agent": {builtin.ReplyInThreadTool, "@agent-ceo " + asks,
			func(f *fakeChat) { f.author, f.rootKind = "crewlet", chatlet.AuthorSystem }, true},
		"an answer to the engine's own line, asking nobody": {builtin.ReplyInThreadTool, asks,
			func(f *fakeChat) { f.author, f.rootKind = "crewlet", chatlet.AuthorSystem }, false},
		"an answer in a thread of its own": {builtin.ReplyInThreadTool, asks, func(f *fakeChat) {
			f.author, f.rootKind = "agent-cto", chatlet.AuthorAgent
		}, false},
		"a room of people, asking nobody": {builtin.PostMessageTool, asks, nil, false},
		"a room of agents, asking nobody": {builtin.PostMessageTool, asks, func(f *fakeChat) {
			f.members = []chatlet.ChannelMember{{Handle: "agent-ceo"}, {Handle: "agent-cto"}}
		}, true},
		"a room that cannot be read": {builtin.PostMessageTool, "@agent-ceo " + asks, func(f *fakeChat) {
			f.readErr = statelog.ErrUnavailable
		}, false},
	} {
		r := newAskRig(t)
		r.chat.members = []chatlet.ChannelMember{{Handle: "agent-ceo"}, {Handle: "agent-cto"}, {Handle: "founder"}}
		if tc.tune != nil {
			tc.tune(r.chat)
		}
		turn := turnFor(t, "agent-cto")
		turn.ConversationKey, turn.WorkingFor = thread, outsider
		args := map[string]any{"channel": chatRoomID, "body": tc.body, "asks": true}
		if tc.tool == builtin.ReplyInThreadTool {
			args["reply_to"] = "m1"
		}
		got := r.call(t, turn, tc.tool, args)
		if got.Failed == tc.goes || (len(r.chat.posts) == 1) != tc.goes {
			t.Errorf("%s: answers %q and %d were posted, want it to go through: %v", what, got.Output,
				len(r.chat.posts), tc.goes)
		}
	}
}
