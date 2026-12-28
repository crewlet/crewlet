package builtin_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/decision"
	_ "github.com/crewlet/crewlet/internal/module/connection" // answers for a company's connections
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/tools"
)

// accessDeps is the tracker surface the comment tool, and so request_access,
// writes through.
func accessDeps(t *testing.T, trk *fakeTracker) builtin.WorkDeps {
	t.Helper()
	return builtin.WorkDeps{Reader: trk, Writer: trk.as, Dependencies: trk.depends,
		Grants: &fakeGrantDesk{company: hubCompany(t, "")}}
}

// hubCompany is the tests' company at a code hub whose module gives its agents
// permissions one by one; cto is what its CTO's role says beside its name.
func hubCompany(t *testing.T, cto string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Nimbus\n" + strings.ReplaceAll(moduletest.Installed, "desk", "hub") +
		"integrations: {hub: {}}\nroles:\n  - {name: Agent CEO, handle: agent-ceo}\n" +
		"  - {name: Agent CTO, handle: agent-cto" + cto + "}\n" +
		"  - {name: Founder, kind: human, contact: {atlassian_account_id: acc-founder}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Hub}); err != nil {
		t.Fatal(err)
	}
	return c
}

// AN ACCESS REQUEST IS A DECISION THE ENGINE WRITES: the grant option is the
// catalogue's key and the only other option declines, recommended and asked of
// the person named, the agent's reason its rationale. Posted through the
// comment tool, so nothing about the item's gates or the ask's routing differs.
func TestAnAccessRequestIsADecisionWhoseOptionIsTheGrant(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	got := callIn(t, workRegistry(t, accessDeps(t, trk)), turnFor(t, "agent-cto"),
		builtin.RequestAccessTool, map[string]any{
			"item": "ENG-1", "ask": "founder", "access": string(advisor.AccessHealth),
			"why": "The backup alarm fired and no agent is told when an alarm fires.",
		})
	if got.Failed {
		t.Fatalf("the request failed: %s", got.Output)
	}
	if len(trk.patched) != 1 || trk.patched[0].Comment == nil {
		t.Fatalf("patched = %+v, want one comment", trk.patched)
	}
	c := trk.patched[0].Comment
	d := c.Decision
	if d == nil || c.Ask != "founder" {
		t.Fatalf("comment = %+v, want a decision asked of founder", c)
	}
	if len(d.Options) != 2 || d.Options[0].ID != string(advisor.AccessHealth) ||
		d.Options[1].ID != "decline" || d.Recommended != string(advisor.AccessHealth) ||
		d.Role != decision.RoleApprover || !strings.Contains(d.Question, "watch the engine's health") {
		t.Errorf("decision = %+v, want the grant recommended over declining, approver's", d)
	}
	if err := d.ValidateRecommendedAt(""); err != nil {
		t.Errorf("the decision is not one an agent may ask: %v", err)
	}
}

// AN ACCESS REQUEST IS ASKED WHATEVER THE SEAT'S NAME, which no config caps: a
// question too long to name the seat names "this agent", and the option never
// repeats it. Mutation: name the seat in the option's detail and it is refused.
func TestAnAccessRequestIsAskedWhateverTheSeatsName(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	turn := turnFor(t, "agent-cto")
	seat := *turn.Seat
	seat.Name = strings.Repeat("Principal Site Reliability Engineer ", 16)
	turn.Seat = &seat
	got := callIn(t, workRegistry(t, accessDeps(t, trk)), turn, builtin.RequestAccessTool, map[string]any{
		"item": "ENG-1", "ask": "founder", "access": string(advisor.AccessHealth),
		"why": "The backup alarm fired and no agent is told when an alarm fires.",
	})
	if got.Failed || len(trk.patched) != 1 {
		t.Fatalf("the request was not asked: %s", got.Output)
	}
	if d := trk.patched[0].Comment.Decision; !strings.HasPrefix(d.Question, "Allow this agent to ") {
		t.Errorf("question %q, want the seat named as this agent", d.Question)
	}
}

// AND REFUSED BEFORE ANYTHING IS POSTED where it could never be granted: a key
// the catalogue does not name, a person who is not one, or no reason.
func TestAnAccessRequestNobodyCouldGrantIsRefused(t *testing.T) {
	t.Parallel()
	says := map[string]string{
		"an unknown access":     "Settings, Integrations, then the integration's Agents tab",
		"off there":             "Settings, Integrations, Acme Hub, Agents",
		"an unknown permission": "`contents` (Contents), `issues` (Issues) or `workflows` (Workflows)",
		"no level":              "`level` is `read` or `write`",
		"never at that level":   "gives Workflows as `write` or not at all",
		"for some hours":        "leave out `scope`, `hours` and `target`",
	}
	hub := func(more map[string]any) map[string]any {
		out := map[string]any{"item": "ENG-1", "ask": "founder", "integration": "hub", "permission": "issues",
			"level": "write", "why": "x"}
		maps.Copy(out, more)
		return out
	}
	for name, args := range map[string]map[string]any{
		"an unknown access": {"item": "ENG-1", "ask": "founder", "access": "grant-everything",
			"why": "x"},
		"off there":             hub(nil),
		"an unknown permission": hub(map[string]any{"permission": "secrets"}),
		"no level":              hub(map[string]any{"level": ""}),
		"never at that level":   hub(map[string]any{"permission": "Workflows", "level": "read"}),
		"for some hours":        hub(map[string]any{"hours": 4}),
		"asked of an agent": {"item": "ENG-1", "ask": "agent-ceo",
			"access": string(advisor.AccessHealth), "why": "x"},
		"no reason": {"item": "ENG-1", "ask": "founder",
			"access": string(advisor.AccessHealth), "why": " "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trk := newFakeTracker()
			reg := workRegistry(t, accessDeps(t, trk))
			entry, ok := reg.Lookup(builtin.RequestAccessTool)
			if !ok {
				t.Fatal("request_access is not registered")
			}
			got, err := entry.Tool.(tools.SeatCallable).CallForTurn(everyGrant(),
				turnFor(t, "agent-cto"), args)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Failed || len(trk.patched) != 0 {
				t.Errorf("result = %+v with %d writes, want a refusal and nothing posted",
					got, len(trk.patched))
			}
			if want := says[name]; !strings.Contains(got.Output, want) {
				t.Errorf("refusal %q does not say where an administrator grants it (%q)",
					got.Output, want)
			}
		})
	}
}

// A PERMISSION A MODULE GIVES ONE BY ONE IS ASKED FOR AS ONE GRANT, by the name the
// agent reads in Your access or by the vendor's own, and the option carries its key.
// Nothing is stored: the change is built from the key for whoever asked.
func TestAModulesPermissionIsAskedForAsOneGrant(t *testing.T) {
	t.Parallel()
	for _, named := range []string{"issues", "Issues"} {
		trk := newFakeTracker()
		desk := &fakeGrantDesk{company: hubCompany(t, ", integrations: {hub: {enabled: true, permissions: {issues: read}}}")}
		got := requestOf(t, trk, desk, map[string]any{"integration": "hub", "permission": named, "level": "write"})
		if got.Failed || len(trk.patched) != 1 || len(desk.filed) != 0 {
			t.Fatalf("%s: the request = %+v, with %d stored", named, got, len(desk.filed))
		}
		d := trk.patched[0].Comment.Decision
		key := string(advisor.PermissionKey("hub", "issues", config.PermissionWrite))
		if len(d.Options) != 2 || d.Options[0].ID != key || d.Options[1].ID != "decline" || d.Recommended != key {
			t.Errorf("%s: the decision offers %+v, want %s and declining", named, d.Options, key)
		}
		if want := "Allow Agent CTO to hold the Issues permission on Acme Hub at Read and write?"; d.Question != want {
			t.Errorf("%s: it asks %q, want %q", named, d.Question, want)
		}
		held := requestOf(t, trk, desk, map[string]any{"integration": "hub", "permission": named, "level": "read"})
		if !held.Failed || !strings.Contains(held.Output, "you can already hold the Issues permission") {
			t.Errorf("%s: asking for what it holds = %+v", named, held)
		}
	}
}

// THE TOOL SAYS THE ACCESS IS SET IN CREWLET, so an agent never improvises a path at the
// vendor; a call for one it doesn't offer is refused naming the screen an administrator
// sets it on.
//
// Mutation: drop the vendor sentence, or the health key from the enum, and this goes red.
func TestRequestAccessOffersWhatASeatCanHoldAndWhereItIsSet(t *testing.T) {
	t.Parallel()
	reg := workRegistry(t, accessDeps(t, newFakeTracker()))
	entry, ok := reg.Lookup(builtin.RequestAccessTool)
	if !ok {
		t.Fatal("request_access is not registered")
	}
	if desc := entry.Tool.Description(); !strings.Contains(desc, "Your access is set in Crewlet, so never ask "+
		"anyone to change your credential at the vendor") {
		t.Errorf("the description does not say where access is set:\n%s", desc)
	}
	access := entry.Tool.Parameters()["properties"].(map[string]any)["access"].(map[string]any)
	offered, _ := access["enum"].([]any)
	if !slices.Equal(offered, []any{string(advisor.AccessHealth)}) {
		t.Errorf("`access` offers %v, want the health grant alone", offered)
	}
	got := callWork(t, reg, builtin.RequestAccessTool, map[string]any{"item": "ENG-1", "ask": "ana",
		"access": "root", "why": "the deploy is refused"})
	if !got.Failed || !strings.Contains(got.Output, "Settings, Integrations, then the integration's Agents tab") {
		t.Errorf("an access no one can be asked for answered %q, want the screen it is set on", got.Output)
	}
}

// NO AUTHOR'S DECISION MAY OFFER A GRANT: a reader takes a `grant-` choice as
// that grant, so only the decision request_access builds may carry one. The
// refusal, of a work item's ask and of a run's, sends the author to
// request_access only where its call's offer holds the tool, as a seat's of a
// company running no Worklet does not, and to another id or a message
// otherwise.
//
// Mutation: name request_access whatever the offer, or hand either check no
// offer, and this goes red.
func TestNoAuthorsDecisionMayOfferAGrant(t *testing.T) {
	t.Parallel()
	options := []any{
		map[string]any{"id": string(advisor.AccessHealth), "label": "Approve", "detail": "Ship it"},
		map[string]any{"id": "hold", "label": "Hold"},
	}
	for _, offered := range [][]string{
		{builtin.CommentOnWorkTool, builtin.RequestAccessTool, builtin.AskAndWaitTool},
		{builtin.CommentOnWorkTool, builtin.AskAndWaitTool},
	} {
		named := slices.Contains(offered, builtin.RequestAccessTool)
		trk := newFakeTracker()
		reg := decisionRegistry(t, trk, newFakeKB())
		asked := decisionArg()
		asked["options"], asked["recommended"] = options, string(advisor.AccessHealth)
		posted := callWorkAs(tools.WithOffered(everyGrant(), offered), t, reg, builtin.CommentOnWorkTool,
			map[string]any{"asks": true, "item": "ENG-1", "body": "Approve the release?", "ask": "pm",
				"decision": asked})
		if len(trk.patched) != 0 {
			t.Errorf("offered %v: a decision offering a grant was posted", offered)
		}
		desk := &askDesk{}
		run := askArgs()
		run["options"], run["recommended"] = options, string(advisor.AccessHealth)
		parked, err := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: desk,
			Work: builtin.WorkDeps{Reader: newFakeTracker()}, Pages: newFakeKB()}).CallForTurn(
			tools.WithOffered(turnctx.WithJob(t.Context(), "launch-1"), offered),
			&turnctx.Turn{RunID: "run-1"}, run)
		if err != nil || len(desk.recorded) != 0 {
			t.Fatalf("offered %v: a run's ask offering a grant answered %v and was recorded %d times",
				offered, err, len(desk.recorded))
		}
		for name, got := range map[string]tools.Result{"a work item's ask": posted, "a run's ask": parked} {
			if !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid ||
				!strings.Contains(got.Output, "which only an access request the engine builds may use") {
				t.Fatalf("offered %v: %s offering %s gave %+v, want it refused", offered, name,
					advisor.AccessHealth, got)
			}
			if strings.Contains(got.Output, builtin.RequestAccessTool) != named ||
				!named && !strings.Contains(got.Output, "give the option another id, or ask an "+
					"administrator for access in a message") {
				t.Errorf("offered %v: %s is refused %q", offered, name, got.Output)
			}
		}
	}
}

// A GRANT IS ANSWERED ONLY ONCE ITS ASKER HOLDS IT, whoever sends the answer:
// the agent is told yes only when the access is saved.
func TestAGrantIsAnsweredOnlyOnceItsAskerHoldsIt(t *testing.T) {
	t.Parallel()
	holding := string(advisor.PermissionKey("hub", "issues", config.PermissionWrite))
	at := func(level string) string {
		return ", integrations: {hub: {enabled: true, permissions: {issues: " + level + "}}}"
	}
	for name, tc := range map[string]struct {
		choice string
		desk   builtin.GrantDesk
		want   bool
	}{
		"not applied yet":     {string(advisor.AccessHealth), &fakeGrantDesk{company: hubCompany(t, "")}, false},
		"applied":             {string(advisor.AccessHealth), &fakeGrantDesk{company: hubCompany(t, ", health_tools: true")}, true},
		"a level below":       {holding, &fakeGrantDesk{company: hubCompany(t, at("read"))}, false},
		"at its level":        {holding, &fakeGrantDesk{company: hubCompany(t, at("write"))}, true},
		"cannot be confirmed": {string(advisor.AccessHealth), nil, false},
		"cannot be read": {string(advisor.AccessHealth), &fakeGrantDesk{company: hubCompany(t, ", health_tools: true"),
			fleetErr: errors.New("behind the fleet")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trk := newFakeTracker()
			trk.thread.AnswersDecision = &decision.Decision{Options: []decision.Option{
				{ID: tc.choice, Label: "Allow it"}, {ID: "decline", Label: "Not now"}}}
			trk.thread.AnsweredAuthor = "agent-cto"
			reg := tools.NewRegistry()
			if _, err := builtin.Register(reg, gated(builtin.Deps{Work: builtin.WorkDeps{
				Reader: trk, Writer: trk.as, Grants: tc.desk}})); err != nil {
				t.Fatal(err)
			}
			got := callWork(t, reg, builtin.CommentOnWorkTool, map[string]any{"asks": false,
				"item": "ENG-1", "answers": "c-ask", "choice": tc.choice})
			if posted := !got.Failed && len(trk.patched) == 1; posted != tc.want {
				t.Errorf("answer = %+v with %d writes, want posted %v", got, len(trk.patched), tc.want)
			}
		})
	}
}

// A GRANT THIS BUILD NO LONGER OFFERS IS NEVER ANSWERED AS A YES: a request
// asked before the catalogue changed still offers its old key, and choosing it
// would tell the agent yes with nothing granted. Every reserved choice is a
// grant, so one whose key is not valid is refused, whatever the seat holds.
//
// Mutation: admit a reserved choice by its key's validity alone and this posts.
func TestARetiredGrantIsNeverAnsweredAsAYes(t *testing.T) {
	t.Parallel()
	const retired = "grant-hub-contents"
	trk := newFakeTracker()
	trk.thread.AnswersDecision = &decision.Decision{Options: []decision.Option{
		{ID: retired, Label: "Allow it"}, {ID: "decline", Label: "Not now"}}}
	trk.thread.AnsweredAuthor = "agent-cto"
	reg := tools.NewRegistry()
	holdsEverything := &fakeGrantDesk{company: hubCompany(t, ", health_tools: true")}
	if _, err := builtin.Register(reg, gated(builtin.Deps{Work: builtin.WorkDeps{
		Reader: trk, Writer: trk.as, Grants: holdsEverything}})); err != nil {
		t.Fatal(err)
	}
	got := callWork(t, reg, builtin.CommentOnWorkTool, map[string]any{"asks": false,
		"item": "ENG-1", "answers": "c-ask", "choice": retired})
	if !got.Failed || len(trk.patched) != 0 || !strings.Contains(got.Output, "no longer offers") {
		t.Errorf("answer = %+v with %d writes, want it refused as a grant no longer offered",
			got, len(trk.patched))
	}
	declined := callWork(t, reg, builtin.CommentOnWorkTool, map[string]any{"asks": false,
		"item": "ENG-1", "answers": "c-ask", "choice": "decline"})
	if declined.Failed || len(trk.patched) != 1 {
		t.Errorf("declining = %+v with %d writes, want it posted", declined, len(trk.patched))
	}
}
