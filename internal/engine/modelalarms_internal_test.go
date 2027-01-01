package engine

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// conditionOf is key's condition in conditions.
func conditionOf(t *testing.T, conditions []statelog.ModelCondition, key string) statelog.ModelCondition {
	t.Helper()
	for _, m := range conditions {
		if m.Key == key {
			return m
		}
	}
	t.Fatalf("no condition for %q in %+v", key, conditions)
	return statelog.ModelCondition{}
}

// A MODEL'S CONDITION IS THE FLEET'S, JOINED FROM EVERY NODE'S STATUS RECORD: a
// refusal on one node stands until an answer on ANY node is newer; the window
// with the most left and the longest wait across nodes are the entry's; a
// token's expiry is computed from when the store wrote it; and "nothing signs
// it in" is every node's own word, for the entries something would run there.
//
// Mutation: read the refusal off one node, take any node's window rather than
// the latest, or raise "no sign-in" for a node nothing runs the entry on, and
// this fails.
func TestAModelsConditionIsTheFleetsStatusRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	c := &Company{Config: &config.Company{Providers: config.Providers{LLM: map[string]config.LLMProvider{
		"default":      {Harness: "claude-code", Model: "opus", Auth: config.HarnessAuth{Token: "${CLAUDE_CODE_OAUTH_TOKEN}"}},
		"recovered":    {Harness: "claude-code", Model: "opus", Auth: config.HarnessAuth{Token: "${RECOVERED_TOKEN}"}},
		"idle":         {Harness: "codex", Model: "gpt-6.1-sol"},
		"unsigned-run": {Harness: "codex", Model: "gpt-6.1-sol"},
	}}}}
	seat := uuid.MustParse("6f1c2a3b-4d5e-5f60-8172-839405a6b7c8")
	early, late := now.Add(-time.Hour), now.Add(-time.Minute)
	named := map[string]bool{"default": true, "recovered": true, "unsigned-run": true}
	nodes := map[string]nodeModels{
		"node-1": {runs: named, rows: []coord.ModelStatus{
			{Key: "default", Resolves: true, LastAnswer: early, AnsweredAgo: time.Hour,
				SittingOut: &coord.ModelSitOut{Until: now.Add(time.Hour), Left: time.Hour, Window: "session"},
				Parked:     []coord.ParkedSeat{{Seat: seat, Since: late}}, ParkedFor: time.Minute},
			{Key: "recovered", Resolves: true,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: early, Ago: time.Hour, Said: "401"}},
			{Key: "idle"}, {Key: "unsigned-run"},
		}},
		"node-2": {runs: named, rows: []coord.ModelStatus{
			{Key: "default", Resolves: true,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: late, Ago: time.Minute, Said: "Failed to authenticate"},
				SittingOut:  &coord.ModelSitOut{Until: now.Add(3 * time.Hour), Left: 3 * time.Hour, Window: "weekly"},
				Parked:      []coord.ParkedSeat{{Seat: seat, Since: early}}, ParkedFor: time.Hour},
			{Key: "recovered", Resolves: true, LastAnswer: late, AnsweredAgo: time.Minute},
			{Key: "idle"}, {Key: "unsigned-run", Resolves: true},
		}},
		"node-3": {runs: named, rows: []coord.ModelStatus{{Key: "idle"}, {Key: "unsigned-run"}}},
		"node-4": {rows: []coord.ModelStatus{{Key: "idle"}, {Key: "unsigned-run"}}},
	}
	stored := map[string]time.Time{"CLAUDE_CODE_OAUTH_TOKEN": now.Add(-360 * 24 * time.Hour)}
	lifetimes := map[string]time.Duration{"default": 365 * 24 * time.Hour, "recovered": 365 * 24 * time.Hour}

	got := modelConditions(c, nodes, stored, lifetimes,
		coord.StoreNowOn[coord.InNodeStatus](now.Add(time.Hour)), now)
	def := conditionOf(t, got, "default")
	if !def.RefusedAt.Equal(late) || def.RefusedOn != "node-2" || def.RefusedSaid != "Failed to authenticate" {
		t.Errorf("default's refusal = %v on %q %q, want node-2's, newer than any answer", def.RefusedAt,
			def.RefusedOn, def.RefusedSaid)
	}
	if def.SittingOut == nil || def.SittingOut.Window != "weekly" {
		t.Errorf("default's window = %+v, want the latest across nodes (node-2's weekly)", def.SittingOut)
	}
	if !def.WaitingSince.Equal(early) {
		t.Errorf("default's wait = %v, want the earliest park across nodes", def.WaitingSince)
	}
	if def.Variable != "CLAUDE_CODE_OAUTH_TOKEN" || !def.ExpiresAt.Equal(stored["CLAUDE_CODE_OAUTH_TOKEN"].Add(365*24*time.Hour)) {
		t.Errorf("default's expiry = %v of %q, want a year after the store wrote it", def.ExpiresAt, def.Variable)
	}
	if rec := conditionOf(t, got, "recovered"); !rec.RefusedAt.IsZero() || !rec.ExpiresAt.IsZero() {
		t.Errorf("recovered = %+v, want no refusal (an answer on node-2 is newer) and no expiry "+
			"(its token is read from the environment, not the store)", rec)
	}
	for key, want := range map[string][]string{"default": nil, "recovered": nil, "idle": nil,
		"unsigned-run": {"node-1", "node-3"}} {
		if on := conditionOf(t, got, key).NoSignInOn; !slices.Equal(on, want) {
			t.Errorf("nothing signs %s in on %v, want %v: each node that would run it and has no "+
				"sign-in for it", key, on, want)
		}
	}

	// AND THE TABLE JUDGES THEM: default is refused and waits past the grace.
	alarms := statelog.Evaluate(statelog.Reading{Models: got, ModelsAt: now})
	kinds := map[statelog.Kind]bool{}
	for _, a := range alarms {
		kinds[a.Kind] = true
	}
	if !kinds[statelog.KindLLMSignInRefused] || !kinds[statelog.KindLLMLimitWaiting] || !kinds[statelog.KindLLMCredentialExpiresSoon] {
		t.Errorf("the table raised %v, want a refusal, a wait and a token expiring within seven days", kinds)
	}
}

// A MEMBER OF A FLEET IS NOT MISSED ON A NODE THAT CAN'T RUN IT, where the others do its work: nobody is
// asked to sign it in there.
//
// Mutation: count every member wherever the agent may go.
func TestAFleetsMemberIsNotMissedWhereItCannotRun(t *testing.T) {
	t.Parallel()
	c := companyFor(t, needsDoc(onTheHost, "    llm: claude\n    llm_review: \"fleet:both\"", ""))
	atWorkOn(epochEngine(c), c)
	seats, err := placement.ParseRoles([]string{"seats"})
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]placement.NodeProfile{"whole": {ID: "whole", Roles: seats},
		"without": {ID: "without", Roles: seats, Lacks: []placement.Thing{"program:/opt/wrapped/claude"}}}
	runs := entriesRun(c, nodes, placement.Over(c.Seats(), slices.Collect(maps.Values(nodes))))
	for id, want := range map[string][]string{"whole": {"claude", "own"}, "without": {"claude"}} {
		if got := slices.Sorted(maps.Keys(runs[id])); !slices.Equal(got, want) {
			t.Errorf("the node %s runs %v, want %v", id, got, want)
		}
	}
}

// A MODEL NOTHING SIGNS IN IS JUDGED ON EVERY NODE THAT WOULD RUN IT, so every
// data node says the same of it, one that runs no model included: where an agent
// on it may go, which is none that it passes over for that sign-in while another has
// it, on the mail servers for each check of an email, nowhere while no agent has
// email, and where the API is served for every other helper that is on. What each
// node is outlives a listing that fails, as its rows do.
//
// Mutations, each red: judge the judging node alone; read every node as one with every role; leave the
// seat's placement out, or a node that is draining its seats; name one that the seat passes over; leave a
// helper out, count one that is off, or look for one where the duties run; look for the checks where the
// API is served, or for the others on a mail server; forget what the nodes are once a listing fails.
func TestAMissingSignInIsJudgedOnEveryNodeThatWouldRunTheModel(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t,
		chainMember{key: "works", agent: "claude-code", model: "opus"},
		chainMember{key: "asked", agent: "claude-code", model: "sonnet"},
		chainMember{key: "advises", agent: "claude-code", model: "haiku"},
		chainMember{key: "checks", agent: "claude-code", model: "opus"},
		chainMember{key: "agrees", agent: "claude-code", model: "haiku"},
		chainMember{key: "idle", agent: "claude-code", model: "opus"})
	seat.LLM = org.ProviderKeys{"works"}
	seat.Placement = placement.SeatPlacement{Labels: map[string]string{"gpu": "yes"}}
	c.Config.Assistant.Model, c.Config.Advisor.Model = "asked", "advises"
	c.Config.Email = config.Email{Enabled: true, Checks: config.EmailChecks{Model: "checks", SecondModel: "agrees"}}
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	node := func(id string, labels map[string]string, roles ...string) placement.NodeProfile {
		set, err := placement.ParseRoles(roles)
		if err != nil {
			t.Fatal(err)
		}
		return placement.NodeProfile{ID: id, Roles: set, Labels: labels}
	}
	gpu := map[string]string{"gpu": "yes"}
	judge := node("judge", gpu, "data", "workers")
	leaving := node("leaving", gpu, "seats")
	leaving.Withdrawn = true
	passed := node("passed-over", gpu, "seats")
	passed.Lacks = []placement.Thing{"sign-in:works"}
	leases, fleet := &flakyLeases{Backend: coordmemory.New()}, coordmemory.NewFleet()
	for _, n := range []placement.NodeProfile{judge, leaving, passed, node("other", nil, "seats"),
		node("serves", gpu, "data", "ingress"), node("mails", gpu, "data", "mail")} {
		lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(n.ID), coord.AcquireOptions{
			Owner: n.ID + ":1", TTL: time.Minute, Meta: n.Meta()})
		if err != nil || lease == nil {
			t.Fatalf("presence of %s: %v", n.ID, err)
		}
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: n.ID,
			Epoch: lease.Epoch, At: now, Models: []coord.ModelStatus{{Key: "works"}, {Key: "asked"},
				{Key: "advises"}, {Key: "checks"}, {Key: "agrees"}, {Key: "idle"}}}); err != nil {
			t.Fatalf("%s's record: %v", n.ID, err)
		}
	}
	e := epochEngine(c)
	atWorkOn(e, c)
	e.backends, e.testNode, e.profile = &Backends{Coord: leases, Fleet: fleet}, "judge", judge
	for _, step := range []struct {
		what         string
		fails, email bool
		checks       []string
	}{
		{"the fleet read", false, true, []string{"mails"}},
		{"the fleet not read again", true, true, []string{"mails"}},
		{"email off", true, false, nil},
	} {
		leases.fail.Store(step.fails)
		c.Config.Email.Enabled = step.email
		var got statelog.Reading
		e.entriesReading(t.Context(), now, &got)
		for key, want := range map[string][]string{"works": {"leaving"}, "asked": {"serves"},
			"advises": {"serves"}, "checks": step.checks, "agrees": step.checks, "idle": nil} {
			if on := conditionOf(t, got.Models, key).NoSignInOn; !slices.Equal(on, want) {
				t.Errorf("with %s, nothing signs %s in on %v, want %v", step.what, key, on, want)
			}
		}
	}
}

// A LIVE NODE WHOSE STATUS RECORD IS NOT COUNTED KEEPS THE ONE THE MODEL ALARMS
// LAST READ while its presence stands at the epoch it wrote it under: a record
// that aged out while its node lives is a node not saying, and read as one with
// no rows, a sit-out only that node held cleared for one evaluation and was
// raised again on the next, with its lines and its wakes. A node that claimed
// its presence again is a new incarnation, and keeps nothing its earlier one
// said.
//
// Mutation: read a live node whose record is not counted as one with no rows,
// or keep a node claimed again at a new epoch, and a step goes red.
func TestAModelSitOutAnUncountedLiveNodeHoldsStandsOnItsLastRecord(t *testing.T) {
	t.Parallel()
	live := t.Context()
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus", subscription: true})
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	leases := coordmemory.New()
	fleet := coordmemory.NewFleet()
	epoch := liveNode(t, leases, "node-b")
	window := &coord.ModelSitOut{Until: now.Add(time.Hour), Since: now.Add(-time.Minute), Left: time.Hour,
		Window: "weekly", Said: "You've hit your weekly limit"}
	if err := coordtest.PutNodeStatus(live, fleet, coord.NodeStatusRecord{Node: "node-b", Epoch: epoch, At: now,
		Models: []coord.ModelStatus{{Key: "plan", SittingOut: window}}}); err != nil {
		t.Fatalf("node-b's record: %v", err)
	}
	e := epochEngine(c)
	e.backends, e.testNode = &Backends{Coord: leases, Fleet: fleet}, "node-a"
	sitsOut := func(step string, want bool) {
		t.Helper()
		var got statelog.Reading
		e.entriesReading(live, now, &got)
		if out := conditionOf(t, got.Models, "plan").SittingOut; (out != nil) != want {
			t.Fatalf("%s: the plan entry sits out %+v, want a window: %v", step, out, want)
		}
	}
	sitsOut("node-b's record counted", true)
	if err := fleet.DeleteNodeStatus(live, "node-b", epoch); err != nil {
		t.Fatalf("remove node-b's record: %v", err)
	}
	sitsOut("node-b's record aged out while it lives", true)
	claimedAgain(t, leases, "node-b", epoch)
	sitsOut("node-b claimed its presence again", false)
}

// THIS NODE'S OWN MODEL ROWS ARE ITS MEMORY WHERE NO RECORD OF ITS OWN COUNTS,
// never a record of its own kept as a peer's is: a live peer whose record aged
// out keeps its last one because it is not saying ([coord.LiveNodeStatusesKept]),
// but this node holds what its record is written from, and kept, a sit-out its
// plan no longer held stood raised for as long as its record's writes failed.
//
// Mutation: keep this node's own last record as a peer's is kept, and the
// sit-out stays raised once its memory holds none.
func TestThisNodesOwnModelRowsAreItsMemoryWhereNoRecordOfItsCounts(t *testing.T) {
	t.Parallel()
	live := t.Context()
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus", subscription: true})
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	leases := coordmemory.New()
	fleet := coordmemory.NewFleet()
	epoch := liveNode(t, leases, "node-a")
	window := &coord.ModelSitOut{Until: now.Add(time.Hour), Since: now.Add(-time.Minute), Left: time.Hour,
		Window: "weekly", Said: "You've hit your weekly limit"}
	if err := coordtest.PutNodeStatus(live, fleet, coord.NodeStatusRecord{Node: "node-a", Epoch: epoch, At: now,
		Models: []coord.ModelStatus{{Key: "plan", SittingOut: window}}}); err != nil {
		t.Fatalf("node-a's record: %v", err)
	}
	e := epochEngine(c)
	e.backends, e.testNode = &Backends{Coord: leases, Fleet: fleet}, "node-a"
	if out := rowOf(t, e.modelStatus(live), "plan").SittingOut; out != nil {
		t.Fatalf("the premise: this node's own plan sits out %+v", out)
	}
	sitsOut := func(step string, want bool) {
		t.Helper()
		var got statelog.Reading
		e.entriesReading(live, now, &got)
		if out := conditionOf(t, got.Models, "plan").SittingOut; (out != nil) != want {
			t.Fatalf("%s: the plan entry sits out %+v, want a window: %v", step, out, want)
		}
	}
	sitsOut("this node's record counted", true)
	if err := fleet.DeleteNodeStatus(live, "node-a", epoch); err != nil {
		t.Fatalf("remove node-a's record: %v", err)
	}
	sitsOut("this node's record aged out while it lives", false)
}
