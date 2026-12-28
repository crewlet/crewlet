package assistant_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/iam"
)

// seats is a company of two agents whose reads a pause previews.
type seats struct {
	mu   sync.Mutex
	seen []string
}

func (s *seats) handle(r exec.Request) exec.Response {
	s.mu.Lock()
	s.seen = append(s.seen, r.Method+" "+r.Path)
	s.mu.Unlock()
	switch r.Method + " " + r.Path {
	case "GET /org":
		return evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
			map[string]any{"handle": "qa", "name": "QA Engineer", "kind": "agent"},
			map[string]any{"handle": "sre", "name": "SRE", "kind": "agent"}}})
	case "GET /agents/qa", "GET /agents/sre":
		handle := strings.TrimPrefix(r.Path, "/agents/")
		return evals.JSON(map[string]any{"handle": handle, "role": handle, "live": map[string]any{"activity": "idle"}})
	}
	return assistanttest.Routes(nil)(r)
}

// A CHANGE STEP ACTS ONLY AS ITS APPROVED PROPOSAL: composing a plan sends
// nothing, preparing its next change is that change's own proposal (previewed
// and waiting on the person, nothing executed), the step reads the proposal's
// state, and a step that is not next is refused. Mutation: execute a change
// step, prepare one out of order, or lose the step's proposal, and this fails.
func TestAChangeStepActsOnlyAsItsApprovedProposal(t *testing.T) {
	t.Parallel()
	rig := &seats{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	steps := []any{
		map[string]any{"id": "pause-qa", "title": "Pause the QA Engineer", "kind": "change",
			"tool": "pause_agent", "args": map[string]any{"handle": "qa", "reason": "Its turns fail."}},
		map[string]any{"id": "pause-sre", "title": "Pause the SRE agent", "kind": "change",
			"tool": "pause_agent", "args": map[string]any{"handle": "sre", "reason": "Its turns fail."}},
	}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool), assistanttest.Tool(t, "pause_agent")},
		Acts: []string{"pause_seat"}, Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Pause the failing agents", "steps": steps}),
			evals.Call("c2", catalog.DoPlanStepTool, map[string]any{"step": "pause-sre"}),
			evals.Call("c3", catalog.DoPlanStepTool, map[string]any{"step": "pause-qa"}),
			evals.Say("The QA Engineer's pause waits for your approval.")}})
	accepted, err := f.Ask("plan", "Pause the QA Engineer and the SRE agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	var planCard, proposal uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind != wire.EventCard {
			continue
		}
		switch fr.Card.Card.Type {
		case wire.CardPlan:
			planCard = fr.Card.CardID
		case wire.CardProposal:
			proposal = fr.Card.Card.Proposal.ProposalID
		}
	}
	if planCard == uuid.Nil || proposal == uuid.Nil {
		t.Fatalf("plan card %s, proposal %s, want both drawn", planCard, proposal)
	}
	if answer, _ := lastToolAnswer(f, "c2"); !strings.Contains(answer.Content, "prepare only the plan's next change") {
		t.Errorf("preparing a step that is not next answered %q, want it refused", answer.Content)
	}
	rig.mu.Lock()
	for _, seen := range rig.seen {
		if !strings.HasPrefix(seen, "GET ") {
			t.Errorf("the plan sent %s before any approval", seen)
		}
	}
	rig.mu.Unlock()
	ctx := t.Context()
	card, err := f.Svc.PlanCardOf(ctx, admin, planCard)
	if err != nil {
		t.Fatal(err)
	}
	read, err := f.Svc.Plan(ctx, admin, card, f.Grant("plan"), assistant.PlanRead, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	step := stepOf(read, "pause-qa")
	if step.Change == nil || step.Change.ProposalID == nil || *step.Change.ProposalID != proposal ||
		step.Change.ProposalState != wire.ProposalProposed || step.State != wire.PlanNext ||
		stepOf(read, "pause-sre").State != wire.PlanWaiting {
		t.Errorf("the plan read = %+v, want the QA step's proposal waiting on the person and the SRE step behind it", read.Steps)
	}
}

// A PLAN'S CHECK READS AS THE PERSON AND DECIDES ITS STEP: a check step is
// bound to a route the API documents, run through the person's own read when
// they press Check, done when its condition holds and failed when it does
// not, and a vendor probe no credential holds is refused before any card.
// Mutation: run the check with any authority but the person's, or let a
// failed check pass, and this fails.
func TestAPlansCheckReadsAsThePersonAndDecidesItsStep(t *testing.T) {
	t.Parallel()
	rig := &seats{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: "GET /agents/{id}"}, {Pattern: "GET /org"}}); err != nil {
		t.Fatal(err)
	}
	read := func(value string) map[string]any {
		return map[string]any{"kind": "engine_read", "route": "GET /agents/{id}", "path": map[string]any{"id": "qa"},
			"field": "/live/activity", "cond": map[string]any{"op": "equals", "value": value}}
	}
	probe := map[string]any{"kind": "vendor_probe", "integration": "shop", "probe": "track",
		"target": map[string]any{"app": "com.acme.mobile", "track": "production"}}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: api, Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Check the QA Engineer", "steps": []any{
				map[string]any{"id": "release", "title": "The release is out", "kind": "check", "check": probe}}}),
			evals.Call("c2", catalog.StartPlanTool, map[string]any{"title": "Check the QA Engineer", "steps": []any{
				map[string]any{"id": "idle", "title": "It is idle", "kind": "check", "check": read("idle")},
				map[string]any{"id": "working", "title": "It is working", "kind": "check", "check": read("working")}}}),
			evals.Say("The plan checks the QA Engineer.")}})
	accepted, err := f.Ask("plan", "Check that the QA Engineer is idle", nil)
	if err != nil {
		t.Fatal(err)
	}
	var planCard uuid.UUID
	plans, refused := 0, 0
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			planCard, plans = fr.Card.CardID, plans+1
		}
		if fr.Step != nil && fr.Step.State == wire.StepRefused {
			refused++
		}
	}
	if plans != 1 || refused != 1 {
		t.Errorf("%d plans drawn and %d calls refused, want the probe no credential holds refused", plans, refused)
	}
	if planCard == uuid.Nil {
		answer, _ := lastToolAnswer(f, "c1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	ctx := t.Context()
	card, err := f.Svc.PlanCardOf(ctx, admin, planCard)
	if err != nil {
		t.Fatal(err)
	}
	check := func(step string) wire.PlanStep {
		t.Helper()
		got, err := f.Svc.Plan(ctx, admin, card, f.Grant("plan"), assistant.PlanCheckStep, step, "", "key-"+step)
		if err != nil {
			t.Fatalf("checking %s: %v", step, err)
		}
		return stepOf(got, step)
	}
	if s := check("idle"); s.State != wire.PlanDone || s.Check == nil || s.Check.Outcome != wire.PlanCheckDone {
		t.Errorf("a check whose condition holds = %+v, want done", s)
	}
	if s := check("working"); s.State != wire.PlanFailed || s.Check.Outcome != wire.PlanCheckMissing {
		t.Errorf("a check whose condition fails = %+v, want failed", s)
	}
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if !slices.Contains(rig.seen, "GET /agents/qa") {
		t.Errorf("the rig saw %v, want the agent read through the person's grant", rig.seen)
	}
}

// releaseProbes are a shop's reads: a track's newest release, and whether an
// app of the company's answers.
func releaseProbes() check.Probes {
	app := check.ProbeParam{Name: "app", Bound: true}
	return check.Probes{
		{Integration: "shop", Name: "track", Fields: []string{"status"}, Calls: 1, Said: "A track's newest release.",
			Params: []check.ProbeParam{app, {Name: "track", Pattern: regexp.MustCompile("^[a-z]+$")}}},
		{Integration: "shop", Name: "app_reachable", Fields: []string{"reachable"}, Calls: 1,
			Said: "Whether an app answers.", Params: []check.ProbeParam{app}},
	}
}

// runProber reads every track's newest release as completed, counting its runs.
type runProber struct {
	mu   sync.Mutex
	runs int
}

func (p *runProber) Holds(context.Context, string) (bool, error) { return true, nil }

func (p *runProber) Run(context.Context, string, map[string]string) (check.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs++
	return check.Observation{Values: map[string]string{"status": "completed"}}, nil
}

// runningProber reads every track's newest release as still in progress.
type runningProber struct{}

func (runningProber) Holds(context.Context, string) (bool, error) { return true, nil }

func (runningProber) Run(context.Context, string, map[string]string) (check.Observation, error) {
	return check.Observation{Values: map[string]string{"status": "inProgress"}, Pending: true,
		Said: "The newest release of com.acme.mobile on production is in progress."}, nil
}

// A PLAN'S CHECK STILL IN PROGRESS AT THE VENDOR IS NEITHER DONE NOR FAILED:
// the step reads checking with the probe's own sentence, and the step behind
// it waits. Mutation: map a pending reading to missing, or draw it next, and
// this fails.
func TestAPlansCheckStillInProgressIsNeitherDoneNorFailed(t *testing.T) {
	t.Parallel()
	reads := func(context.Context, bool) (check.Bounds, map[string]check.Prober, error) {
		return check.Bounds{Probes: releaseProbes(),
			Values: map[string]map[string][]string{"shop": {"app": {"com.acme.mobile"}}},
		}, map[string]check.Prober{"shop": runningProber{}}, nil
	}
	handler := func(r exec.Request) exec.Response {
		if r.Method+" "+r.Path == "GET /setup/integrations/shop" {
			return evals.JSON(map[string]any{"key": "shop", "requirements": []any{}})
		}
		return assistanttest.Routes(nil)(r)
	}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: &catalog.API{}, Handler: handler, Person: &admin, Checks: reads,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Ship the release", "steps": []any{
				map[string]any{"id": "release", "title": "The release is out", "kind": "check",
					"check": map[string]any{"kind": "vendor_probe", "integration": "shop", "probe": "track",
						"target": map[string]any{"app": "com.acme.mobile", "track": "production"},
						"cond":   map[string]any{"op": "equals", "value": "completed"}}},
				map[string]any{"id": "answers", "title": "The app answers there", "kind": "check",
					"check": map[string]any{"kind": "vendor_probe", "integration": "shop",
						"probe": "app_reachable", "target": map[string]any{"app": "com.acme.mobile"},
						"cond": map[string]any{"op": "equals", "value": "true"}}}}}),
			evals.Say("The plan checks the release.")}})
	accepted, err := f.Ask("plan", "Check the release", nil)
	if err != nil {
		t.Fatal(err)
	}
	var planCard uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			planCard = fr.Card.CardID
		}
	}
	if planCard == uuid.Nil {
		answer, _ := lastToolAnswer(f, "c1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	ctx := t.Context()
	card, err := f.Svc.PlanCardOf(ctx, admin, planCard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Svc.Plan(ctx, admin, card, f.Grant("plan"), assistant.PlanCheckStep, "release", "", "key-release")
	if err != nil {
		t.Fatal(err)
	}
	s := stepOf(got, "release")
	if s.State != wire.PlanChecking || s.Check == nil || s.Check.Outcome != wire.PlanCheckPending ||
		s.Check.Said != "The newest release of com.acme.mobile on production is in progress." {
		t.Errorf("a check still in progress = %+v (%+v), want checking with the probe's sentence", s, s.Check)
	}
	if next := stepOf(got, "answers"); next.State != wire.PlanWaiting {
		t.Errorf("the step behind a check in progress is %s, want waiting", next.State)
	}
}

// A PLAN'S CHECK IS BOUND BY THE ENGINE'S CHECK READS, gated by the person's
// setup read. Mutation: bind a plan's hosts or values from anything but those
// reads, or skip the person's setup read, and this fails.
func TestAPlansCheckIsBoundByTheEnginesCheckReadsAsThePerson(t *testing.T) {
	t.Parallel()
	prober := &runProber{}
	reads := func(context.Context, bool) (check.Bounds, map[string]check.Prober, error) {
		return check.Bounds{Probes: append(releaseProbes(), check.Probe{Integration: "acme_cloud", Name: "api_enabled",
			Fields: []string{"state"}, Calls: 1, Said: "Whether an API is on.", Params: []check.ProbeParam{
				{Name: "project", Bound: true}, {Name: "service", Pattern: regexp.MustCompile("^[a-z]+$")}}}),
			Values: map[string]map[string][]string{
				"acme_cloud": {"project": {"acme-prod"}}, "shop": {"app": {"com.acme.mobile"}}},
			Hosts: check.PublicHosts{Exact: []string{"status.acme-hosted.example"}},
		}, map[string]check.Prober{"shop": prober}, nil
	}
	handler := func(r exec.Request) exec.Response {
		switch r.Method + " " + r.Path {
		case "GET /setup/integrations/shop":
			return evals.JSON(map[string]any{"key": strings.TrimPrefix(r.Path, "/setup/integrations/"),
				"requirements": []any{}})
		case "GET /setup/integrations/acme_cloud":
			return exec.Response{Status: http.StatusForbidden, Header: http.Header{}, Body: []byte(`{}`)}
		}
		return assistanttest.Routes(nil)(r)
	}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: &catalog.API{}, Handler: handler, Person: &admin, Checks: reads,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Watch the project", "steps": []any{
				map[string]any{"id": "api", "title": "The API is on", "kind": "check",
					"check": map[string]any{"kind": "vendor_probe", "integration": "acme_cloud", "probe": "api_enabled",
						"target": map[string]any{"project": "acme-prod", "service": "run"},
						"cond":   map[string]any{"op": "equals", "value": "ENABLED"}}}}}),
			evals.Call("c2", catalog.StartPlanTool, map[string]any{"title": "Ship the release", "steps": []any{
				map[string]any{"id": "release", "title": "The release is out", "kind": "check",
					"check": map[string]any{"kind": "vendor_probe", "integration": "shop", "probe": "track",
						"target": map[string]any{"app": "com.acme.mobile", "track": "production"},
						"cond":   map[string]any{"op": "equals", "value": "completed"}}},
				map[string]any{"id": "status", "title": "The status page is up", "kind": "check",
					"check": map[string]any{"kind": "public_url", "url": map[string]any{
						"host": "status.acme-hosted.example"}, "cond": map[string]any{"op": "exists"}}}}}),
			evals.Say("The plan checks the release.")}})
	accepted, err := f.Ask("plan", "Check the release", nil)
	if err != nil {
		t.Fatal(err)
	}
	var planCard uuid.UUID
	plans, refused := 0, 0
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			planCard, plans = fr.Card.CardID, plans+1
		}
		if fr.Step != nil && fr.Step.State == wire.StepRefused {
			refused++
		}
	}
	if plans != 1 || refused != 1 {
		t.Errorf("%d plans drawn and %d refused, want the probe of a setup the person may not read "+
			"refused and the one of the probe and the atlas host the reads hold drawn", plans, refused)
	}
	if planCard == uuid.Nil {
		answer, _ := lastToolAnswer(f, "c1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	ctx := t.Context()
	card, err := f.Svc.PlanCardOf(ctx, admin, planCard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Svc.Plan(ctx, admin, card, f.Grant("plan"), assistant.PlanCheckStep, "release", "", "key-release")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(got, "release"); s.State != wire.PlanDone || prober.runs != 1 {
		t.Errorf("the release check = %+v after %d runs, want done through the reads' prober", s, prober.runs)
	}
}

// A CREWLET STEP ABOUT ONE AGENT OPENS THAT AGENT, named by its own read: the
// step's seat, given by its name, is resolved to its handle as open_in_app
// resolves it, the link lands on the agent's row with the action's sheet, and
// its text names the seat and the place once. A person who may not open the
// integration's page, and a seat the company does not have, get no plan.
// Mutation: skip the name resolution, the app check or the seat's read, or
// put a verb back on the label, and this fails.
func TestACrewletStepOpensTheAgentItNames(t *testing.T) {
	t.Parallel()
	handler := func(r exec.Request) exec.Response {
		switch r.Method + " " + r.Path {
		case "GET /org":
			return evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
				map[string]any{"handle": "sre", "name": "Site Reliability Engineer", "kind": "agent"}}})
		case "GET /agents/sre":
			return evals.JSON(map[string]any{"handle": "sre", "role": "Site Reliability Engineer"})
		}
		return assistanttest.Routes(nil)(r)
	}
	steps := func(handle string) []any {
		return []any{
			map[string]any{"id": "identity", "title": "Set up its Meta Ads Manager identity",
				"kind": "crewlet", "text": "Make its key at Meta and hand it in on its sheet.",
				"open": map[string]any{"screen": "integration-agent-action", "kind": "meta_ads",
					"handle": handle, "action": "identity"}},
			map[string]any{"id": "row", "title": "See it on the Agents tab", "kind": "crewlet",
				"open": map[string]any{"screen": "integration-agent", "kind": "meta_ads",
					"handle": handle}},
		}
	}
	compose := func(person iam.Principal, handle string) (*wire.PlanCard, string) {
		f := assistanttest.NewRig(t, evals.RigOptions{
			Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)}, Handler: handler,
			Person: &person,
			Rounds: []evals.Round{
				evals.Call("c1", catalog.StartPlanTool, map[string]any{
					"title": "Give Site Reliability Engineer its Meta Ads Manager key", "steps": steps(handle)}),
				evals.Say("Its identity is next.")}})
		accepted, err := f.Ask("plan", "Give Site Reliability Engineer its Meta Ads Manager key", nil)
		if err != nil {
			t.Fatal(err)
		}
		var card *wire.PlanCard
		for _, fr := range f.Follow(accepted.TurnID, 0) {
			if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
				card = fr.Card.Card.Plan
			}
		}
		answer, _ := f.Model.Answer("c1")
		return card, answer.Output
	}
	card, said := compose(evals.Person("ada", "ada", iam.GrantAdmin), "Site Reliability Engineer")
	if card == nil {
		t.Fatalf("no plan was drawn: %s", said)
	}
	for id, want := range map[string]wire.Link{
		"identity": {Label: "Site Reliability Engineer's Meta Ads Manager identity",
			Screen: "integration-agent-action",
			Href:   "#/company/integrations/meta_ads?do=identity&seat=sre&tab=agents"},
		"row": {Label: "Site Reliability Engineer on Meta Ads Manager", Screen: "integration-agent",
			Href: "#/company/integrations/meta_ads?seat=sre&tab=agents"},
	} {
		if got := stepOf(*card, id).Open; got == nil || *got != want {
			t.Errorf("step %s opens %+v, want %+v", id, got, want)
		}
	}
	for name, c := range map[string]struct {
		person iam.Principal
		handle string
	}{
		"a person without Admin":  {evals.Person("bo", "bo", iam.GrantWorklet), "sre"},
		"a seat nobody holds":     {evals.Person("ada", "ada", iam.GrantAdmin), "nobody"},
		"a handle out of grammar": {evals.Person("ada", "ada", iam.GrantAdmin), "SRE!"},
	} {
		if card, said := compose(c.person, c.handle); card != nil || !strings.Contains(said, "open:") {
			t.Errorf("%s: plan %v, answered %q, want it refused at the step's open", name, card != nil, said)
		}
	}
}

// A PLAN'S CHECK IS DRAWN IN WORDS, NEVER BY ITS ROUTE'S PATH (ADR-0186): the
// Check press on a step reading an agent's row at an integration records the
// row by agent and vendor and its status by the Agents tab's word, so the card
// and the model read the same plain sentence. Mutation: run the plan's check
// with the engine's own reading names, and this fails.
func TestAPlansCheckIsRecordedInWordsNotItsPath(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: catalog.AccessSeatRoute}, {Pattern: "GET /org"}}); err != nil {
		t.Fatal(err)
	}
	handler := func(r exec.Request) exec.Response {
		if r.Method+" "+r.Path == "GET /setup/integrations/meta_ads/access/seats/ada/meta_ads" {
			return evals.JSON(map[string]any{"status": "refused"})
		}
		return assistanttest.Routes(nil)(r)
	}
	unrefused := map[string]any{"kind": "engine_read", "route": catalog.AccessSeatRoute,
		"path":  map[string]any{"kind": "meta_ads", "handle": "ada", "lane": "meta_ads"},
		"field": "/status", "cond": map[string]any{"op": "not_equals", "value": "refused"}}
	f := assistanttest.NewRig(t, evals.RigOptions{Catalogue: api, Handler: handler, Person: &admin,
		Rounds: []evals.Round{evals.Call("c1", catalog.StartPlanTool, map[string]any{
			"title": "Fix ada's Meta Ads Manager key", "steps": []any{
				map[string]any{"id": "row", "title": "The row is no longer refused", "kind": "check",
					"check": unrefused}}}), evals.Say("Planned.")}})
	accepted, err := f.Ask("plan", "Fix my Meta Ads Manager key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var planCard uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			planCard = fr.Card.CardID
		}
	}
	if planCard == uuid.Nil {
		answer, _ := lastToolAnswer(f, "c1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	card, err := f.Svc.PlanCardOf(t.Context(), admin, planCard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Svc.Plan(t.Context(), admin, card, f.Grant("plan"), assistant.PlanCheckStep, "row", "", "key-row")
	if err != nil {
		t.Fatal(err)
	}
	const want = "ada's Meta Ads Manager row is Refused."
	if s := stepOf(got, "row"); s.Check == nil || s.Check.Said != want {
		t.Errorf("the step's check reads %+v, want %q", s.Check, want)
	}
}
