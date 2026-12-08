package plan_test

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/admob"
	"github.com/crewlet/crewlet/internal/adsense"
	"github.com/crewlet/crewlet/internal/appleads"
	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/aws"
	"github.com/crewlet/crewlet/internal/cloudflare"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/digitalocean"
	"github.com/crewlet/crewlet/internal/expo"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/googleads"
	"github.com/crewlet/crewlet/internal/googleanalytics"
	"github.com/crewlet/crewlet/internal/googlecloud"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/mattermost"
	"github.com/crewlet/crewlet/internal/metaads"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/scaleway"
	"github.com/crewlet/crewlet/internal/searchconsole"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/slack"
	"github.com/crewlet/crewlet/internal/ssh"
)

const sreEmail = "sre@acme-id.iam.gserviceaccount.com"

// seated is Google Play's setup with the company reader invited and checked,
// and the goal SRE at Operate, like its App Store Connect access: what the
// person asked for, read as the engine reads SRE's row with read.
func seated(read plan.SeatRead) plan.Input {
	in := play()
	in.Setup.Requirements = googleplay.Requirements(&config.Company{Integrations: config.Integrations{
		GooglePlay: &config.GooglePlay{Enabled: true}}})
	in.Setup.Requirements = slices.Insert(in.Setup.Requirements, 1, play().Setup.Requirements[1])
	in.State = assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"reader": {Outcome: wire.PlanCheckDone, Said: "It reaches 2 apps."}}}
	in.Agent = func(handle, name string) wire.Link {
		return wire.Link{Label: name, Screen: "integration-agent", Href: "#/company/integrations/google_play/agents/" + handle}
	}
	in.Seat = &wire.PlanSeat{Handle: "sre", Name: "SRE", Lane: "google_play", LaneName: "Google Play",
		Level: "operate", LevelName: "Operate"}
	read.Integration = "Google Play"
	read.Listed = []string{"com.example.app", "com.example.other"}
	read.Levelled, read.Scoped, read.ScopeRequired = true, true, true
	in.SeatRead = read
	return in
}

// invited is SRE's own Google identity, at status.
func invited(status seataccess.IdentityStatus, said string) *plan.SeatIdentity {
	return &plan.SeatIdentity{Email: sreEmail, Needs: "View app information (read-only), Reply to reviews",
		Pages: []string{usersURL}, Status: status, Said: said}
}

// A SETUP PLAN CARRIES THE PERSON'S SEAT GOAL TO THE END: with SRE named at
// Operate, the steps for every agent give way to SRE's own, all required: SRE
// turned on at Operate on the apps the company reader lists, a change
// proposed through the Agents tab's own save; SRE's own account invited at
// Play Console with the engine's email, permissions and apps, worked in the
// browser; and SRE's row read until it works. Each moves only with what the
// engine reads, and the plan's goal holds only once the row works.
// Mutation: keep the optional "Invite each agent's account", or let the goal
// hold while the row is Refused, and this fails.
func TestASetupPlanCarriesTheSeatGoalToTheEnd(t *testing.T) {
	t.Parallel()
	card := plan.Build(seated(plan.SeatRead{Identity: invited("none", "")}))
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=done reader=done seat-on=next "+
		"seat-invite=waiting google_sign_in=optional seat-ready=waiting"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	on, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).On)
	if on.Kind != wire.PlanChangeStep || on.Change.Tool != plan.SeatTool || on.Change.Args["handle"] != "sre" ||
		on.Change.Args["access"] != "operate" || !slices.Equal(on.Change.Args["scope"].([]string),
		[]string{"com.example.app", "com.example.other"}) || on.Title != "Turn SRE on at Operate" {
		t.Errorf("the turn-on step = %+v, want SRE at Operate on every listed app", on)
	}
	invite, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).Invite)
	if invite.Kind != wire.PlanOutside || invite.Browser == nil || invite.Outside == nil ||
		invite.Outside.URL != usersURL || len(invite.Copy) != 3 || invite.Copy[0].Value != sreEmail ||
		!strings.Contains(invite.Text, "not the company reader") {
		t.Errorf("the invite step = %+v, want SRE's own account at Users and permissions, in the browser", invite)
	}
	if card.Goal == nil || card.Goal.Met || card.Goal.Blocks != "SRE is not turned on at Google Play yet." ||
		card.Title != "Set up Google Play for SRE" {
		t.Errorf("the goal = %+v title %q, want SRE's not met yet", card.Goal, card.Title)
	}

	on.Change.Args["scope"] = []string{"com.example.app", "com.example.other"}
	read := plan.SeatRead{Enabled: true, Level: "operate", Scope: []string{"com.example.app", "com.example.other"},
		Status: "refused", StatusLabel: "Refused",
		Reason:   sreEmail + " is not added to com.example.app in Google Play yet.",
		Identity: invited("none", "")}
	card = plan.Build(seated(read))
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=done reader=done seat-on=done "+
		"seat-invite=next google_sign_in=optional seat-ready=waiting"; got != want {
		t.Fatalf("steps once SRE is on = %s, want %s", got, want)
	}
	if card.Goal.Met || !strings.Contains(card.Goal.Blocks, "row is still Refused: "+sreEmail+" is not added") {
		t.Errorf("the goal = %+v, want it blocked by the row's reason", card.Goal)
	}

	// AN IDENTITY GOOGLE CANNOT FIND YET starts no browser run: the plan waits.
	read.Identity = invited("preparing", "Getting ready: Crewlet made SRE's Google identity a moment ago.")
	card = plan.Build(seated(read))
	if invite, _ = plan.Step(card, plan.SeatStepsOf(*card.Seat).Invite); invite.Browser != nil || invite.Watch != wire.PlanWatchRead ||
		!strings.HasPrefix(invite.Text, "Getting ready") {
		t.Errorf("an identity not addable yet = %+v, want no browser run and a read watch", invite)
	}

	read.Identity, read.Status, read.StatusLabel, read.Reason = invited("unchecked", ""), "role_unchecked",
		"Role not checked", ""
	card = plan.Build(seated(read))
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=done reader=done seat-on=done "+
		"seat-invite=done google_sign_in=optional seat-ready=done"; got != want || !card.Goal.Met {
		t.Fatalf("steps once SRE works = %s goal %+v, want %s and met", got, card.Goal, want)
	}
	if !plan.SetupDone(card) {
		t.Error("a plan whose goal holds is not done")
	}
	if ready, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).Ready); ready.Text != "Invited. Google Play shows roles only to "+
		"an admin, so Crewlet cannot confirm SRE's permissions." {
		t.Errorf("a row whose role only an admin sees says %q, want it said plainly", ready.Text)
	}
}

// A CHOICE THE GOAL DOES NOT SETTLE IS ASKED, never guessed: with no level
// named, the turn-on step is Ask Crewlet's question, and the change is drawn
// once a level is named. Mutation: propose a change with no level, and this
// fails.
func TestASeatGoalWithNoLevelAsksForIt(t *testing.T) {
	t.Parallel()
	in := seated(plan.SeatRead{Identity: invited("none", "")})
	in.Seat.Level, in.Seat.LevelName = "", ""
	card := plan.Build(in)
	on, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).On)
	if on.Kind != wire.PlanCrewlet || on.Change != nil || !strings.Contains(on.Title, "Choose SRE's level") {
		t.Fatalf("an unsettled level = %+v, want a question, not a change", on)
	}
	for _, mode := range wire.PlanModes {
		card.Mode = mode
		if next := plan.Next(card, plan.Asked{Desktop: true}); !strings.Contains(next,
			"one question with at most three options") {
			t.Errorf("%s: the model is told %q, want it to ask one question", mode, next)
		}
	}
}

// guides are every integration's setup as a plan reads it with nothing set,
// so a rule about steps holds for each kind of step every guide draws.
func guides() []plan.Input {
	nothing := func(string) (string, bool) { return "", false }
	in := func(kind string, g setup.Guide, reqs []setup.Requirement) plan.Input {
		return plan.Input{Setup: plan.Setup{Kind: kind, Requirements: reqs, Prepare: g.Prepare},
			Values: outside.Values{}, Open: wire.Link{Label: "Setup", Screen: "integration-setup",
				Href: "#/company/integrations/" + kind + "?edit=settings"},
			Page: wire.Link{Label: "Integration", Screen: "integration", Href: "#/company/integrations/" + kind}}
	}
	seat := seated(plan.SeatRead{Identity: invited("none", "")})
	seat.Seat.Level, seat.Seat.LevelName = "", ""
	return []plan.Input{
		play(), seated(plan.SeatRead{Identity: invited("none", "")}), seat, datadogSeat(plan.SeatRead{}),
		slackSeat(plan.SeatRead{}),
		in("google_analytics", googleanalytics.Guide(), googleanalytics.Requirements(nil)),
		in("google_ads", googleads.Guide(), googleads.Requirements(nil)),
		in("search_console", searchconsole.Guide(), searchconsole.Requirements(nil)),
		in("admob", admob.Guide(), admob.Requirements(nil)),
		in("adsense", adsense.Guide(), adsense.Requirements(nil)),
		in("datadog", datadog.Guide(), datadog.Requirements(nil, nothing)),
		in("gitlab", gitlab.Guide(), gitlab.Requirements(nil, nothing)),
		in("cloudflare", cloudflare.Guide(), cloudflare.Requirements(nil, nothing)),
		in("digitalocean", digitalocean.Guide(), digitalocean.Requirements(nil, nothing)),
		in("expo", expo.Guide(), expo.Requirements(nil, nothing)),
		in("ssh", ssh.Guide(), ssh.Requirements(nil, nothing)),
		in("github", github.Guide(), github.Requirements(nil, nothing)),
		in("scaleway", scaleway.Guide(), scaleway.Requirements(nil, nothing)),
		in("meta_ads", metaads.Guide(), metaads.Requirements(nil, nothing)),
		in("apple_ads", appleads.Guide(), appleads.Requirements(nil, nothing)),
		in("google_cloud", googlecloud.Guide(), googlecloud.Requirements("Acme", nil, nothing)),
		in("aws", aws.Guide(), aws.Requirements(nil, "Acme", nothing)),
		in("mattermost", mattermost.Guide(), mattermost.Requirements(nil, nothing)),
		in("app_store_connect", appstoreconnect.Guide(), appstoreconnect.Requirements(nil, nothing)),
	}
}

// at is card with step i current: every step before it done, the rest waiting.
func at(card wire.PlanCard, i int) wire.PlanCard {
	out := card
	out.Steps = slices.Clone(card.Steps)
	for j := range out.Steps {
		switch {
		case j < i:
			out.Steps[j].State = wire.PlanDone
		case j == i:
			out.Steps[j].State = wire.PlanNext
		default:
			out.Steps[j].State = wire.PlanWaiting
		}
	}
	return out
}

// byHand reports a step only the person's word finishes on a running plan:
// one at a vendor that no browser works and nothing Crewlet checks or reads
// sees. A step in Crewlet never is: Ask Crewlet does it from the goal.
func byHand(s wire.PlanStep) bool {
	return s.Kind == wire.PlanOutside && s.Browser == nil && !s.Watch.Valid() && s.CheckSpec == nil &&
		s.Field == ""
}

// THE MODEL NEVER NAMES "I'VE DONE IT" FOR A STEP SEEN BY A CHECK OR A
// READ, and on a plan Let Ask Crewlet does, for nothing the dashboard works:
// across every integration's guide and every step of it made current, a
// running plan names the press only for a step only the person's word
// finishes, and a walked-through plan never for a step Crewlet checks or
// reads, or one its browser run already did. Mutation: drop the running
// sentence for a step that needs choices ("Turn agents on"), as it was, and
// this fails.
func TestNoStepTheEngineSeesIsThePersonsWord(t *testing.T) {
	t.Parallel()
	press := regexp.MustCompile(`then (press(ing)? )?“` + regexp.QuoteMeta(wire.PlanLabelDone) + `”`)
	done := func(next string) bool { return press.MatchString(next) }
	for _, in := range guides() {
		card := plan.Build(in)
		// ONLY A PLAN THE BROWSER CAN WORK asks how to work it, and so runs.
		runs := slices.ContainsFunc(card.Steps, func(s wire.PlanStep) bool { return s.Browser != nil })
		for i, s := range card.Steps {
			current := at(card, i)
			current.Mode = wire.PlanAuto
			if next := plan.Next(current, plan.Asked{Desktop: true}); runs && done(next) && !byHand(s) {
				t.Errorf("%s step %s (%s), running: %q", in.Setup.Kind, s.ID, s.Kind, next)
			}
			current.Mode = wire.PlanGuide
			seen := s.Watch.Valid() || s.CheckSpec != nil || s.Field != ""
			if next := plan.Next(current, plan.Asked{Desktop: true}); seen && done(next) {
				t.Errorf("%s step %s (%s), walked through: %q", in.Setup.Kind, s.ID, s.Kind, next)
			}
			if s.Kind == wire.PlanOutside && s.Browser != nil && s.Field != "" {
				ran := at(card, i)
				ran.Mode = wire.PlanGuide
				ran.Steps[i].Run = &wire.PlanRun{Outcome: wire.PlanRunDone, Said: "Done."}
				if next := plan.Next(ran, plan.Asked{Desktop: true}); done(next) {
					t.Errorf("%s step %s after its run, walked through: %q", in.Setup.Kind, s.ID, next)
				}
			}
		}
	}
}

// datadogSeat is Datadog's setup with SRE's goal at its Standard Role: a lane
// granted by a level that narrows nobody, read as read.
func datadogSeat(read plan.SeatRead) plan.Input {
	read.Levelled, read.Integration = true, "Datadog"
	return plan.Input{Setup: plan.Setup{Kind: "datadog", Requirements: datadog.Requirements(nil,
		func(string) (string, bool) { return "", false }), Prepare: datadog.Guide().Prepare},
		Values: outside.Values{},
		Seat: &wire.PlanSeat{Handle: "sre", Name: "SRE", Lane: "datadog", LaneName: "Datadog",
			Level: "role-std", LevelName: "Datadog Standard Role"},
		SeatRead: read}
}

// slackSeat is Slack's setup with SRE's goal: a lane that is on or off, with
// no level and no entries, read as read.
func slackSeat(read plan.SeatRead) plan.Input {
	read.Integration = "Slack"
	return plan.Input{Setup: plan.Setup{Kind: "slack", Prepare: slack.Guide().Prepare},
		Values:   outside.Values{},
		Seat:     &wire.PlanSeat{Handle: "sre", Name: "SRE", Lane: "slack", LaneName: "Slack"},
		SeatRead: read}
}

// A SEAT GOAL FOLLOWS ITS LANE'S SHAPE, AND EVERY SHAPE CAN FINISH: a lane
// granted by a level that narrows nobody turns the agent on at that level
// with no entries to choose, a lane with no level turns it on alone, and
// each reads done, its goal holding, once its row is in sync. Mutation:
// ask for entries on a lane that narrows nobody, or a level on one that has
// none, and the plan never finishes.
func TestASeatGoalFollowsItsLanesShapeAndCanFinish(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		seat  func(plan.SeatRead) plan.Input
		title string
		args  map[string]any
	}{
		{"a levelled lane", datadogSeat, "Turn SRE on at Datadog Standard Role",
			map[string]any{"handle": "sre", "integration": "datadog", "enabled": true, "access": "role-std"}},
		{"an on-or-off lane", slackSeat, "Turn SRE on",
			map[string]any{"handle": "sre", "integration": "slack", "enabled": true}},
	} {
		first := plan.Build(c.seat(plan.SeatRead{}))
		on, _ := plan.Step(first, plan.SeatStepsOf(*first.Seat).On)
		if on.Kind != wire.PlanChangeStep || on.Title != c.title || !maps.Equal(on.Change.Args, c.args) {
			t.Errorf("%s: the turn-on step = %q %s %v, want %q proposing %v", c.name, on.Title, on.Kind,
				on.Change, c.title, c.args)
			continue
		}
		in := c.seat(plan.SeatRead{Enabled: true, Status: "in_sync", StatusLabel: "In sync"})
		in.SeatRead.Level = in.Seat.Level
		card := plan.Build(in)
		for _, id := range []string{plan.SeatStepsOf(*card.Seat).On, plan.SeatStepsOf(*card.Seat).Ready} {
			if s, _ := plan.Step(card, id); s.State != wire.PlanDone {
				t.Errorf("%s: %s reads %s once the row is in sync, want done", c.name, id, s.State)
			}
		}
		if card.Goal == nil || !card.Goal.Met {
			t.Errorf("%s: the goal = %+v once the row is in sync, want it met", c.name, card.Goal)
		}
	}
}

// A SEAT GOAL'S STEPS ARE ITS AGENT'S AND LEVEL'S ALONE: keyed by the agent,
// its lane and its level, the steps of a goal revised to another level (SRE
// at Read where Administer was pending) or another agent (QA for SRE) are new
// steps, which carry no proposal, browser run or check the old goal's
// recorded; the revision names the old steps dropped, with the proposal it
// withdraws, and forgetting them leaves nothing of them on the plan. A step
// carries a proposal only while its change is the one it was prepared for,
// so one prepared before the connection listed other apps is not the step's.
// An old proposal already applied leaves the new step to be read from what
// is set up now. Mutation: key the ids by role alone, or bind a proposal
// without its change key, and this fails.
func TestASeatGoalsStepsInheritNothingFromAnotherGoal(t *testing.T) {
	t.Parallel()
	administer := seated(plan.SeatRead{Identity: invited("none", "")})
	administer.Seat.Level, administer.Seat.LevelName = "administer", "Administer"
	old := plan.Build(administer)
	was := plan.SeatStepsOf(*old.Seat)
	on, _ := plan.Step(old, was.On)
	pending := uuid.New()
	state := plan.CloneState(administer.State)
	state.Prepared = map[string]uuid.UUID{was.On: pending}
	state.PreparedFor = map[string]string{was.On: plan.ChangeKey(*on.Change)}
	state.Runs = map[string]wire.PlanRun{was.Invite: {TurnID: uuid.New(), Outcome: wire.PlanRunDone,
		Said: "Invited SRE.", At: "2026-12-01T10:00:00Z"}}
	state.Checks[was.Ready] = wire.PlanCheck{Outcome: wire.PlanCheckMissing, Said: "SRE is not in sync."}
	proposals := map[uuid.UUID]wire.ProposalState{pending: wire.ProposalProposed}
	administer.State, administer.Proposals = state, proposals
	old = plan.Build(administer)
	if on, _ := plan.Step(old, was.On); on.Change.ProposalID == nil || *on.Change.ProposalID != pending {
		t.Fatalf("the premise: SRE at Administer's step carries %+v, want its pending proposal", on.Change)
	}
	for _, id := range []string{was.On, was.Invite, was.Ready} {
		if len(id) > 40 || !plan.IsSeatStep(id) {
			t.Errorf("seat step id %q: want a seat step id a tool's step argument takes", id)
		}
	}
	if plan.IsSeatStep("seat-on") || plan.IsSeatStep("seat-sre") {
		t.Error("an agent's guide step reads as a seat goal's step")
	}

	for _, c := range []struct {
		name string
		seat wire.PlanSeat
	}{
		{"another level", wire.PlanSeat{Handle: "sre", Name: "SRE", Lane: "google_play", LaneName: "Google Play",
			Level: "read", LevelName: "Read"}},
		{"another agent", wire.PlanSeat{Handle: "qa", Name: "QA", Lane: "google_play", LaneName: "Google Play",
			Level: "administer", LevelName: "Administer"}},
	} {
		in := seated(plan.SeatRead{Identity: invited("none", "")})
		in.Seat, in.State, in.Proposals = &c.seat, state, proposals
		card := plan.Build(in)
		now := plan.SeatStepsOf(c.seat)
		if now.On == was.On || now.Invite == was.Invite || now.Ready == was.Ready {
			t.Fatalf("%s: the steps keep the old goal's ids %+v", c.name, now)
		}
		on, _ := plan.Step(card, now.On)
		invite, _ := plan.Step(card, now.Invite)
		ready, _ := plan.Step(card, now.Ready)
		if on.Change == nil || on.Change.ProposalID != nil || on.Change.ProposalState != "" {
			t.Errorf("%s: the turn-on step carries %+v, want no proposal of the old goal's", c.name, on.Change)
		}
		if invite.Run != nil || invite.State == wire.PlanDone || ready.Check != nil {
			t.Errorf("%s: the new steps carry the old goal's marks: invite %+v, ready %+v", c.name, invite, ready)
		}
		rev := plan.Revised(old, card, "your goal")
		if got := plan.DroppedProposals(rev, state); !slices.Equal(got, []uuid.UUID{pending}) {
			t.Errorf("%s: the revision withdraws %v, want the old goal's pending proposal", c.name, got)
		}
	}

	forgot := plan.CloneState(state)
	plan.ForgetSteps(&forgot, was.On, was.Invite, was.Ready)
	if len(forgot.Prepared) != 0 || len(forgot.PreparedFor) != 0 || len(forgot.Runs) != 0 ||
		forgot.Checks[was.Ready].Outcome != "" || forgot.Checks["reader"].Outcome != wire.PlanCheckDone {
		t.Errorf("forgetting the replaced steps left %+v", forgot)
	}

	// THE CHANGE MOVED UNDER THE SAME STEP: the proposal is not the step's.
	moved := seated(plan.SeatRead{Identity: invited("none", "")})
	moved.Seat.Level, moved.Seat.LevelName = "administer", "Administer"
	moved.SeatRead.Listed = []string{"com.example.app"}
	moved.State, moved.Proposals = state, proposals
	if on, _ := plan.Step(plan.Build(moved), was.On); on.Change.ProposalID != nil {
		t.Errorf("a step whose apps moved since its proposal carries it: %+v", on.Change)
	}

	// THE OLD GOAL'S CHANGE ALREADY APPLIED: SRE reads at Administer, so the
	// step for Read is read from that, not watched as the old change's.
	applied := seated(plan.SeatRead{Enabled: true, Level: "administer", Status: "in_sync",
		StatusLabel: "In sync", Scope: []string{"com.example.app", "com.example.other"},
		Identity: invited("ready", "")})
	applied.Seat.Level, applied.Seat.LevelName = "read", "Read"
	applied.State = state
	applied.Proposals = map[uuid.UUID]wire.ProposalState{pending: wire.ProposalApplied}
	card := plan.Build(applied)
	if on, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).On); on.State != wire.PlanNext ||
		on.Change.ProposalID != nil {
		t.Errorf("after the old goal's change applied, the step for Read = %s %+v, want next to prepare",
			on.State, on.Change)
	}
	if ready, _ := plan.Step(card, plan.SeatStepsOf(*card.Seat).Ready); ready.State == wire.PlanDone ||
		card.Goal.Met || card.Goal.Blocks != "SRE works on Google Play at another level than Read yet." {
		t.Errorf("a row in sync at Administer = ready %s goal %+v, want SRE at Read's goal unmet", ready.State,
			card.Goal)
	}
}

// AN AGENT'S APPS ARE A SET: the connection listing the same apps in another
// order is the same change, so the proposal prepared for it stays the turn-on
// step's, and the change names the apps in one order whatever the vendor's.
// Mutation: hand the turn-on step the apps in the vendor's order, and this
// fails.
func TestAConnectionListingTheSameAppsInAnotherOrderKeepsTheSeatsProposal(t *testing.T) {
	t.Parallel()
	listed := func(apps ...string) plan.Input {
		in := seated(plan.SeatRead{Identity: invited("none", "")})
		in.SeatRead.Listed = apps
		return in
	}
	first := listed("com.example.other", "com.example.app")
	ids := plan.SeatStepsOf(*first.Seat)
	on, _ := plan.Step(plan.Build(first), ids.On)
	pending := uuid.New()
	state := plan.CloneState(first.State)
	state.Prepared = map[string]uuid.UUID{ids.On: pending}
	state.PreparedFor = map[string]string{ids.On: plan.ChangeKey(*on.Change)}
	proposals := map[uuid.UUID]wire.ProposalState{pending: wire.ProposalProposed}

	again := listed("com.example.app", "com.example.other")
	again.State, again.Proposals = state, proposals
	now, _ := plan.Step(plan.Build(again), ids.On)
	if now.Change.ProposalID == nil || *now.Change.ProposalID != pending {
		t.Errorf("the apps listed in another order unbind the prepared proposal: the step carries %+v", now.Change)
	}
	if got, want := now.Change.Args["scope"], []string{"com.example.app", "com.example.other"}; !slices.Equal(
		got.([]string), want) || !slices.Equal(on.Change.Args["scope"].([]string), want) {
		t.Errorf("the change gives the apps as %v, then %v, want %v both times", on.Change.Args["scope"], got, want)
	}
}
