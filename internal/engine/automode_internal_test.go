package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// ONLY A PERSON'S WORDS LET A RUN TAKE A STEP: whom the work is for, who asked for it, who leads
// the seat and the administrators, each by the seat they hold. Never an agent's, which asked or
// carried the work on, an outsider's, or a credential's that holds no seat; and never an
// administrator's who has none in the company either, whom no message names.
//
// Mutations, each red: count the agent that asked; leave out whom it asked for, the leads or the
// administrators; name one twice, or one nobody in the company is.
func TestOnlyAPersonsWordsLetARunTakeAStep(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	admins := func() []string { return []string{"founder", "root"} }
	for name, c := range map[string]struct {
		turn   turnctx.Turn
		admins func() []string
		want   []string
	}{
		"a person asked":            {turnctx.Turn{Requester: "ada"}, admins, []string{"ada", "founder"}},
		"a person who leads asked":  {turnctx.Turn{Requester: "founder"}, admins, []string{"founder"}},
		"an agent asked":            {turnctx.Turn{Requester: "qa"}, admins, []string{"founder"}},
		"nobody asked":              {turnctx.Turn{}, admins, []string{"founder"}},
		"a credential asked":        {turnctx.Turn{RequesterLogin: "ci-bot"}, admins, []string{"founder"}},
		"an administrator with one": {turnctx.Turn{}, func() []string { return []string{"ada"} }, []string{"founder", "ada"}},
		"an agent asked for a person": {turnctx.Turn{Requester: "qa",
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}}, admins, []string{"ada", "founder"}},
		"an outsider asked": {turnctx.Turn{WorkingFor: types.OutsiderOf(uuid.New())}, admins, []string{"founder"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := mayAllow(o, o.SeatByHandle("swe"), &c.turn, c.admins); !slices.Equal(got, c.want) {
				t.Errorf("the words of %q let the run take a step, want %q", got, c.want)
			}
		})
	}
	alone := &org.Organization{Name: "Nimbus", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}}}
	alone.Normalize()
	if got := mayAllow(alone, alone.SeatByHandle("swe"), &turnctx.Turn{}, func() []string { return nil }); len(got) != 0 {
		t.Errorf("in a company of no person, the words of %q let a run take a step", got)
	}
}

// A SEAT'S STANDING JOB IS WHAT THE COMPANY WROTE OF IT AND NOTHING ELSE, each item on its line's
// one place so that none reads as a line of the reviewer's own: its title, goal, responsibilities
// and rules, with the company's policies among the rules.
//
// Mutations, each red: leave the policies out; keep an item's line breaks; say a label for a seat
// that has nothing under it.
func TestASeatsStandingJobIsWhatTheCompanyWrote(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Policies: []string{"Never push to the main branch.", " "}}
	seat := &org.Role{Title: "Site Reliability Engineer", Goal: "Keep it\n\n**up**", Backstory: "Once a sysadmin.",
		Responsibilities: []string{"Roll back a bad release", "", "Answer\tpages"}, BehavioralGuidelines: []string{"Be brief"}}
	want := `Site Reliability Engineer. Goal: "Keep it **up**". Responsibilities: "Roll back a bad release"; "Answer pages". ` +
		`Rules: "Be brief"; "Never push to the main branch.".`
	if got := standingJob(o, seat); got != want {
		t.Errorf("the seat's job is\n%s\nwant\n%s", got, want)
	}
	if got := standingJob(&org.Organization{}, &org.Role{Name: "SWE"}); got != "" {
		t.Errorf("a seat the company wrote nothing of has the job %q", got)
	}
}

// A RUN WHOSE HARNESS REVIEWS ITS STEPS IS TOLD WHAT COUNTS THERE, which it cannot see and a refusal
// does not say: whose words, and that a person's yes to the very step lets it through. Every
// other run is told of no review.
//
// Mutations, each red: say it to every run; name nobody; send a run nobody may allow anything, or
// one whose turn asks nobody, to ask one of them.
func TestARunIsToldWhatItsReviewGoesBy(t *testing.T) {
	t.Parallel()
	o := audienceChart(t)
	seat := o.SeatByHandle("swe")
	if askBrief(o, seat, nil).Reviewed != nil {
		t.Error("a run nothing reviews is told of a review")
	}
	const theirs, asks = "what ada and founder wrote in this conversation", "ask one of them for that very step with `" +
		builtin.AskAndWaitTool + "`"
	for name, c := range map[string]struct {
		people       []string
		mayAsk       bool
		names, sends bool
	}{
		"people may allow a step":                {[]string{"ada", "founder"}, true, true, true},
		"people may, in a turn that asks nobody": {[]string{"ada", "founder"}, false, true, false},
		"nobody may":                             {nil, true, false, false},
	} {
		told := askBrief(o, seat, &sandbox.AutoMode{People: c.people}).Reviewed(c.mayAsk)
		if !strings.Contains(told, "your job and the company's rules") {
			t.Errorf("%s: the run is not told its job and the company's rules count:\n%s", name, told)
		}
		if got := strings.Contains(told, theirs); got != c.names {
			t.Errorf("%s: told whose words count: %v, want %v:\n%s", name, got, c.names, told)
		}
		if got := strings.Contains(told, asks); got != c.sends {
			t.Errorf("%s: sent to ask one of them: %v, want %v:\n%s", name, got, c.sends, told)
		}
	}
}

// AN ENTRY THAT SAYS NOTHING HAS ITS RUNS' STEPS REVIEWED, as the provider the engine builds of the
// company's document has it, and one that says `auto_mode: false` has none. A harness this build
// holds no auto mode of runs without.
//
// Mutation: hand the provider the field as written, or on whatever it says, and this is red.
func TestAnEntryThatSaysNothingHasItsStepsReviewed(t *testing.T) {
	t.Setenv(config.HarnessHomeEnv, t.TempDir())
	company, err := config.ParseCompany([]byte(`
name: Acme
providers:
  llm:
    says-nothing: {model: opus}
    turns-it-off: {model: opus, auto_mode: false}
    has-none: {harness: codex, model: gpt-5}
`))
	if err != nil {
		t.Fatal(err)
	}
	for key, on := range map[string]bool{"says-nothing": true, "turns-it-off": false, "has-none": false} {
		built, err := BuildHarness(key, company.Providers.LLM[key], config.NewResolver(config.MapSource{}), nil)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if built.AutoMode() != on {
			t.Errorf("the entry %s runs in auto mode: %v, want %v", key, built.AutoMode(), on)
		}
	}
}

// AN ENTRY'S AUTO MODE REACHES ITS EXECUTOR, with whose words count and the seat's job, and a run on
// an entry without it is started as one that takes every step unasked.
//
// Mutation: leave the setting unset in newExecutorRun, or off the launch request, and the entry's
// run goes out unreviewed.
func TestAnEntrysAutoModeReachesItsExecutor(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("auto_mode %v", on), func(t *testing.T) {
			t.Parallel()
			c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code", model: "opus", autoMode: on})
			seat.Goal = "Ship it"
			c.Org.Roles = append(c.Org.Roles, &org.Role{Name: "Ada", DeclaredHandle: "ada", Kind: org.KindHuman})
			c.Org.Normalize()
			e, runners := launchRigRunners(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
			}))
			l := launcherOn(e, c, seat, "t1")
			l.turn.Requester = "ada"
			if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil)); err != nil {
				t.Fatalf("LaunchExecutor: %v", err)
			}
			started := runners["claude-code"].Started()
			if len(started) != 1 {
				t.Fatalf("started %d runs, want one", len(started))
			}
			got := started[0].AutoMode
			if (got != nil) != on {
				t.Fatalf("the run is started in auto mode: %v, want %v", got != nil, on)
			}
			if on && (!slices.Equal(got.People, []string{"ada"}) || got.Job != `Goal: "Ship it".`) {
				t.Errorf("its reviewer is told of %+v", got)
			}
			if told := strings.Contains(started[0].System, "What counts there is what ada wrote in this conversation"); told != on {
				t.Errorf("the run is told what its review goes by: %v, want %v:\n%s", told, on, started[0].System)
			}
		})
	}
}

// THE REVIEWER IS TOLD THE SHAPES THE ENGINE WRITES. It knows a person's words in a run's messages by
// what stands around them, so what it is told of a fence, an answer, a note carried on and a
// schedule's task is held here to what each renders as: one reworded alone would have every yes
// read as nobody's. And a seat's own follow-up never reads as a schedule's task, which counts.
//
// Mutation: reword any of the renderers, or the text, and this is red.
func TestTheReviewerIsToldTheShapesTheEngineWrites(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	if _, err := executor.NewClaudeCode().Start(t.Context(), box, sandbox.RunRequest{Brief: "x",
		AutoMode: &sandbox.AutoMode{People: []string{"ana"}}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw, err := box.ReadFile(t.Context(), executor.PathsFor(box).ClaudeAutoSettings())
	if err != nil || len(raw) == 0 {
		t.Fatalf("the run's settings: %d bytes, %v", len(raw), err)
	}
	b := provenance.NewBoundary()
	fence := func(kind iam.ActorKind) []string {
		text := provenance.Fence(b, provenance.SourceChatThread, provenance.TrustColleague,
			[]provenance.Author{{Kind: kind, Seat: "NAME"}}, "do it")
		return strings.Split(strings.ReplaceAll(text, string(b), "TOKEN"), "\n")
	}
	first := func(text string) string { return strings.SplitN(text, "\n", 2)[0] }
	person, agent := fence(iam.ActorHuman), fence(iam.ActorAgent)
	values := regexp.MustCompile(`=[^ \]]+`)
	label := regexp.MustCompile(`authors=[^\]]+`)
	schedule := types.TaskAssigned{Schedule: "NAME", Description: "do it"}
	told := string(raw)
	for what, shape := range map[string]string{
		"a fence's first line":           values.ReplaceAllString(person[0], "=..."),
		"its last":                       person[len(person)-1],
		"a person's words in one":        label.FindString(person[0]),
		"an agent's":                     label.FindString(agent[0]),
		"a note a later message carries": first(prompts.SteerMessage("NAME", "do it")),
		"a schedule's task":              first(schedule.FencedBrief(b)),
	} {
		if !strings.Contains(told, "`"+shape+"`") {
			t.Errorf("%s reads %s, and the reviewer is told of none", what, shape)
		}
	}
	const answered = "NAME answered:"
	if said := (runner.Asked{By: "NAME", Answer: "Yes"}).Continuation(b); !strings.Contains(said, "\n"+answered) ||
		!strings.Contains(told, "`"+answered+"`") {
		t.Errorf("the reviewer is not told how an answer opens, or it opens otherwise:\n%s", said)
	}
	own := schedule
	own.FollowUp = &types.FollowUpFire{Seat: "swe", Task: "do it"}
	if text := own.FencedBrief(b); strings.Contains(text, first(schedule.FencedBrief(b))) {
		t.Errorf("a seat's own follow-up reads as a schedule's task:\n%s", text)
	}
}
