package engine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// noAudience resolves every question to nobody: the coordinators built with
// it are about the answer route, not whom a question is put to.
type noAudience struct{}

func (noAudience) AudienceOf(sandbox.PendingRun) (sandbox.Audience, error) {
	return sandbox.Audience{}, nil
}

// Administers says nobody is one: nothing here is put to the administrators.
func (noAudience) Administers(context.Context, string) (bool, error) { return false, nil }

// MayAnswer lets every seat's holder answer: these coordinators are about the
// answer route, not whether its writer may act.
func (noAudience) MayAnswer(context.Context, sandbox.PendingRun, string) (bool, error) {
	return true, nil
}

// testAnswers is the seal a coordinator a case builds by hand seals and opens
// answers under ([sandbox.CoordinatorOptions.Answers]): one fleet keyring for
// every such coordinator, as a fleet shares one.
var testAnswers = sync.OnceValue(func() *sandbox.AnswerSeal {
	seal, err := sandbox.NewAnswerSeal(recordseal.OneKey("answers", "the engine cases' fleet key material"))
	if err != nil {
		panic(err)
	}
	return seal
})

// audienceChart is a founder over one unit: its lead, the seat whose runs ask
// the questions, a person beside it, and another agent.
func audienceChart(t *testing.T) *org.Organization {
	t.Helper()
	o := &org.Organization{
		Name: "Nimbus",
		Roles: []*org.Role{
			{Name: "Founder", DeclaredHandle: "founder", Kind: org.KindHuman, Manages: []string{"cto"}},
		},
		Units: []*org.Unit{{
			Name: "Platform", Lead: "cto",
			Roles: []*org.Role{
				{Name: "CTO", DeclaredHandle: "cto"},
				{Name: "SWE", DeclaredHandle: "swe"},
				{Name: "Ada Okonkwo", DeclaredHandle: "ada", Kind: org.KindHuman},
				{Name: "QA", DeclaredHandle: "qa"},
			},
		}},
	}
	o.Normalize()
	if manager := o.Manager(o.SeatByHandle("swe")); manager == nil || manager.Handle() != "cto" {
		t.Fatalf("the fixture's swe is managed by %v, want the unit lead cto", manager)
	}
	return o
}

// EVERY AUDIENCE `ask_and_wait` TAKES (`to`) RESOLVES TO THE SEATS IT MEANS, and one
// that names nobody the chart has falls back to the seat's lead chain — SAYING
// it fell back, because "put to me" and "reached me because nobody else could
// be named" are different things to the person reading it.
func TestAQuestionIsPutToTheSeatsItsLabelNames(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	run := sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Requester: "ada"}
	chain := []string{"cto", "founder"}
	for _, tc := range []struct {
		name, label string
		requester   string
		want        []string
		fallback    bool
	}{
		{"the requester is who woke the turn", "requester", "ada", []string{"ada"}, false},
		{"a requester nobody recorded falls back", "requester", "", chain, true},
		{"a requester who has left falls back", "requester", "gone", chain, true},
		{"the manager", "manager", "ada", []string{"cto"}, false},
		{"the labels are not case-sensitive", "Manager", "ada", []string{"cto"}, false},
		{"the team is its lead and its people, never its agents or the seat",
			"team", "ada", []string{"cto", "ada"}, false},
		{"a handle", "founder", "ada", []string{"founder"}, false},
		{"a mention", "@ada", "", []string{"ada"}, false},
		{"a role name", "Ada Okonkwo", "", []string{"ada"}, false},
		{"a partial name is not a person", "Okon", "", chain, true},
		{"a name nobody has", "the product owner", "", chain, true},
		{"no label at all", "", "", chain, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := run
			r.Requester, r.Audience = tc.requester, tc.label
			got := resolveAudience(o, nil, nil, r)
			if !slices.Equal(got.Handles, tc.want) || got.Fallback != tc.fallback {
				t.Errorf("%q resolved to %v (fallback %v), want %v (fallback %v)",
					tc.label, got.Handles, got.Fallback, tc.want, tc.fallback)
			}
		})
	}
}

// WHAT A PERSON HAS TO ALLOW IS PUT TO PEOPLE ALONE, AND ALLOWED BY NO AGENT: the
// requester where a person asked for the work, else the people who lead the seat, else
// the administrators. No agent may let a run go on, so a step put to the agent that asked
// for the work reaches nobody who may. What the run's agent asks with its harness's own
// question tool is put to that agent, and answered by it, as any question.
//
// Mutations, each red: put an approval to whom its label names; hold every prompt to
// people; leave out the administrators; let the requester answer whatever is asked.
func TestWhatAPersonHasToAllowIsPutToPeopleAlone(t *testing.T) {
	t.Parallel()
	company := &Company{Org: audienceChart(t)}
	e := &Engine{}
	e.epoch.current.Store(company)
	resolver := audienceResolver{engine: e}
	prompted := func(kind sandbox.PromptKind, requester string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Requester: requester, Audience: sandbox.AskToRequester,
			HarnessPrompt: &sandbox.HarnessPrompt{Kind: kind}}
	}
	for _, c := range []struct {
		name     string
		run      sandbox.PendingRun
		want     []string
		fallback bool
	}{
		{"a step of a person's work", prompted(sandbox.PromptStep, "ada"), []string{"ada"}, false},
		{"a step of an agent's work", prompted(sandbox.PromptStep, "qa"), []string{"founder"}, true},
		{"a plan of an agent's work", prompted(sandbox.PromptPlan, "qa"), []string{"founder"}, true},
		{"a step of work nobody asked for", prompted(sandbox.PromptStep, ""), []string{"founder"}, true},
		{"a question of the run's agent", prompted(sandbox.PromptQuestions, "qa"), []string{"qa"}, false},
	} {
		got, err := resolver.AudienceOf(c.run)
		if err != nil || !slices.Equal(got.Handles, c.want) || got.Fallback != c.fallback || got.Administrators {
			t.Errorf("%s is put to %+v, %v, want %v (fallback %v)", c.name, got, err, c.want, c.fallback)
		}
	}
	alone := &org.Organization{Name: "Nimbus", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}}}
	alone.Normalize()
	step := prompted(sandbox.PromptStep, "")
	got := approvalAudience(alone, step, resolveAudience(alone, nil, nil, step))
	if len(got.Handles) != 0 || !got.Administrators || !got.Fallback {
		t.Errorf("a step of a seat no person leads is put to %+v, want the administrators", got)
	}
	for kind, want := range map[sandbox.PromptKind]bool{sandbox.PromptStep: false, sandbox.PromptPlan: false,
		sandbox.PromptQuestions: true} {
		if may, err := resolver.MayAnswer(t.Context(), prompted(kind, "qa"), "qa"); err != nil || may != want {
			t.Errorf("the agent qa may answer the %s its work's run asks = %v, %v, want %v", kind, may, err, want)
		}
	}
}

// A QUESTION FOLLOWS THE CHART. Whom it is for is worked out whenever somebody
// asks: once the chart names another lead, the question that waited for the one
// before waits for the new one, and no longer for them, with nothing written to
// the run. A reply in its conversation is matched the same way, and a node that
// holds no chart yet says that it can't tell, never that nobody is asked.
//
// Mutations, each red: keep the audience a first reading gave; answer a node
// without a chart with nobody.
func TestAQuestionFollowsTheChart(t *testing.T) {
	t.Parallel()
	led := func(by string) *Company {
		o := &org.Organization{Name: "Acme",
			Roles: []*org.Role{{Name: "Dana Reyes", DeclaredHandle: "dana", Kind: org.KindHuman},
				{Name: "Ana Lima", DeclaredHandle: "ana", Kind: org.KindHuman}},
			Units: []*org.Unit{{Name: "Compass", Lead: by, Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}}}}}
		o.Normalize()
		return &Company{Org: o}
	}
	e := &Engine{}
	asked := time.Unix(1_700_000_000, 0).UTC()
	run := sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", LaunchID: "l-1", Status: sandbox.StatusAwaiting,
		Question: "which branch?", Audience: sandbox.AskToManager, AskedAt: asked, ConversationKey: "chat:D1"}
	if got, err := e.Audience().AudienceOf(run); err == nil {
		t.Errorf("a node with no chart says the question is for %+v, want that it can't tell", got)
	}
	answers := func(writer string) bool {
		t.Helper()
		ev := events.New(types.ExternalNotification{Body: "use main"}, events.TraceContext{})
		ev.Timestamp = asked.Add(time.Second)
		_, found, err := sandbox.Reply{Conv: sandbox.ConversationRef{Identity: "chat:D1"}, Events: []*events.Event{ev},
			Writer: writer, Says: true}.Best(t.Context(), []sandbox.PendingRun{run}, e.Audience())
		if err != nil {
			t.Fatalf("whether %s's reply answers: %v", writer, err)
		}
		return found
	}
	for _, c := range []struct{ lead, former string }{{"dana", "ana"}, {"ana", "dana"}} {
		e.epoch.current.Store(led(c.lead))
		got, err := e.Audience().AudienceOf(run)
		if err != nil || !slices.Equal(got.Handles, []string{c.lead}) {
			t.Errorf("led by %s, the question is for %+v, %v, want %s alone", c.lead, got, err, c.lead)
		}
		if !answers(c.lead) || answers(c.former) {
			t.Errorf("led by %s, their reply answers %v and %s's %v, want the lead's alone", c.lead, answers(c.lead),
				c.former, answers(c.former))
		}
	}
}

// A RUN OF A SEAT THE CHART NO LONGER HAS is put to nobody, as a fallback,
// never to a guess.
func TestAQuestionFromASeatTheChartLostIsPutToNobody(t *testing.T) {
	t.Parallel()
	got := resolveAudience(audienceChart(t), nil, nil,
		sandbox.PendingRun{TurnID: "t1", AgentHandle: "left-the-company", Audience: sandbox.AskToManager})
	if len(got.Handles) != 0 || !got.Fallback {
		t.Fatalf("resolved to %v (fallback %v), want nobody as a fallback", got.Handles, got.Fallback)
	}
}

// EVERY RUN IS TOLD WHEN TO ASK BEFORE IT IS TOLD HOW: before a change its work doesn't
// ask for, which its harness, holding no permission back, never stops it at. And when
// not to, or it asks about every step: one the work itself takes, or one it was told it
// may.
//
// Mutations, each red: drop when to ask, or when not to; say either after how.
func TestARunIsToldWhenToAskBeforeHow(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	told := askBrief(o, o.SeatByHandle("swe"), nil)
	for _, tools := range [][]string{
		{builtin.AskAndWaitTool, runner.SubmitWorkTool},
		{builtin.AskAndWaitTool, runner.SubmitWorkTool, builtin.CommentOnWorkTool},
	} {
		text := told.Text(tools)
		when, how := strings.Index(text, "Ask before you change something this work doesn't ask for."),
			strings.Index(text, "Nobody is at the terminal")
		if when < 0 || how < when || !strings.Contains(text[when:how], "need no question") {
			t.Errorf("a run listed %s is not told when to ask, and when not to, before how:\n%s", words.And(tools), text)
		}
	}
}

// THE HARNESS IS TOLD HOW TO ASK, WITH NAMES THE CHART RESOLVES: the roster, the
// manager and the people who lead the seat, whom a browser seat's run is told
// of, are handles, so a `to` copied from any resolves to that seat. A question
// it can go on without goes on the work item where the run is listed the
// comment tool, and in a message where it is not, which never reads of it;
// neither names a place to send one, which a turn a schedule woke lacks.
//
// Mutations, each red: name the comment tool to a run listed none; drop the
// park, or the way that doesn't wait; send either to where it was asked.
func TestTheAskBriefNamesWhomTheParkCanResolve(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	seat := o.SeatByHandle("swe")
	told := askBrief(o, seat, nil)
	listed := []string{builtin.AskAndWaitTool, runner.SubmitWorkTool}
	brief := told.Text(append(slices.Clone(listed), builtin.CommentOnWorkTool))
	if !strings.Contains(brief, "`"+builtin.AskAndWaitTool+"`") {
		t.Fatalf("the brief does not tell the harness how to ask:\n%s", brief)
	}
	// AND THE WAY THAT DOES NOT WAIT, without which a run parks, holding its
	// box, on every question.
	const finish = ", and finish as usual, saying in `" + runner.SubmitWorkTool + "` what waits on whom"
	if want := "with `" + builtin.CommentOnWorkTool + "`'s `ask` or a message" + finish; !strings.Contains(brief, want) {
		t.Fatalf("a run listed the comment tool is not told %q:\n%s", want, brief)
	}
	without := told.Text(listed)
	if want := "with a message" + finish; !strings.Contains(without, want) ||
		strings.Contains(without, builtin.CommentOnWorkTool) {
		t.Fatalf("a run listed no comment tool is not told %q, or is told of the tool:\n%s", want, without)
	}
	for _, text := range []string{brief, without} {
		if strings.Contains(text, "where you were asked") {
			t.Errorf("the brief sends a message to where the run was asked, which a turn a schedule "+
				"woke never was:\n%s", text)
		}
	}
	if !strings.Contains(brief, "Teammates you can name: cto, ada, qa.") ||
		!strings.Contains(brief, "Your manager: cto.") {
		t.Fatalf("the brief does not name the seat's teammates and manager by handle:\n%s", brief)
	}
	if want := []string{"founder"}; !slices.Equal(told.Leads, want) {
		t.Fatalf("the people who lead the seat are %v, want %v: the manager between them is an agent", told.Leads, want)
	}
	for _, name := range append([]string{"cto", "ada", "qa"}, told.Leads...) {
		got := resolveAudience(o, nil, nil, sandbox.PendingRun{AgentHandle: "swe", Audience: name})
		if got.Fallback || !slices.Equal(got.Handles, []string{name}) {
			t.Errorf("a `to` %q copied from the brief resolved to %v (fallback %v)", name, got.Handles, got.Fallback)
		}
	}
}

// WHO WOKE THE TURN is the first event's asker or first speaker — never a later
// voice, never the seat itself, and nobody for a wake no seat made.
func TestTheRequesterIsWhoseWakeStartedTheTurn(t *testing.T) {
	t.Parallel()
	call := events.New(types.MeetStart{Seat: "swe", Caller: "cto",
		Message: types.MeetMessage{Seq: 1, From: "cto", Text: "why?"}}, events.TraceContext{})
	if got := requesterOf([]*events.Event{call}, nil, "swe"); got != "cto" {
		t.Errorf("a meet's call's requester = %q, want the calling seat", got)
	}
	spoke := []types.InboundInteraction{
		{Sender: types.CanonicalIdentity{Handle: ""}},
		{Sender: types.CanonicalIdentity{Handle: "ada"}},
	}
	chat := events.New(types.ExternalNotification{NotificationSource: "slack"}, events.TraceContext{})
	if got := requesterOf([]*events.Event{chat}, spoke, "swe"); got != "" {
		t.Errorf("a thread started by a stranger names %q, want nobody — a later voice "+
			"in it is not who asked", got)
	}
	if got := requesterOf([]*events.Event{chat}, spoke[1:], "swe"); got != "ada" {
		t.Errorf("a colleague's message names %q, want ada", got)
	}
	tick := events.New(types.TaskAssigned{}, events.TraceContext{})
	if got := requesterOf([]*events.Event{tick}, nil, "swe"); got != "" {
		t.Errorf("a schedule's wake names %q, want nobody", got)
	}
	// THE OUTCOME OF THE SEAT'S OWN ACT asks it nothing: whoever spoke first
	// besides it is the requester, and nobody is when nobody did.
	itself := types.InboundInteraction{Sender: types.CanonicalIdentity{Handle: "swe"}}
	if got := requesterOf([]*events.Event{chat}, []types.InboundInteraction{itself}, "swe"); got != "" {
		t.Errorf("the outcome of the seat's own act names %q, want nobody", got)
	}
	if got := requesterOf([]*events.Event{chat}, append([]types.InboundInteraction{itself}, spoke[1:]...),
		"swe"); got != "ada" {
		t.Errorf("a colleague who spoke after the seat's own act names %q, want ada", got)
	}
	if got := requesterOf([]*events.Event{chat}, append([]types.InboundInteraction{itself}, spoke...),
		"swe"); got != "" {
		t.Errorf("a stranger who spoke after the seat's own act names %q, want nobody — "+
			"the first voice besides the seat's is who asked", got)
	}
}

// WHO WOKE THE TURN REACHES THE RUN'S ROW, through the one builder both launch
// paths share — the park that resolves "requester" reads nothing else.
func TestALaunchedRunRecordsWhoWokeItsTurn(t *testing.T) {
	t.Parallel()
	ref := sandboxTurnRef(t.Context(), &turnctx.Turn{RunID: "run-1", Requester: "ada"}, "SWE")
	if ref.Requester != "ada" {
		t.Fatalf("the run's turn reference names requester %q, want ada", ref.Requester)
	}
}

// THE REQUESTER IS KEPT BY ITS SEAT'S HANDLE, and a sender the org does not
// hold is nobody, so the run's "requester" resolves to nobody, not a name.
func TestTheRequesterIsKeptByItsSeatsHandle(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	company := &Company{Org: o}

	if got := requesterIdentity(company, "ada"); got != "ada" {
		t.Fatalf("the requester was recorded as %q, want ada", got)
	}
	if got := requesterIdentity(company, "nobody-we-know"); got != "" {
		t.Errorf("a sender the org does not hold was recorded as %q, want nobody", got)
	}
	got := resolveAudience(o, nil, nil, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		Requester: "ada", Audience: sandbox.AskToRequester})
	if !slices.Equal(got.Handles, []string{"ada"}) || got.Fallback {
		t.Errorf("the requester resolved to %v (fallback %v), want ada",
			got.Handles, got.Fallback)
	}
}
