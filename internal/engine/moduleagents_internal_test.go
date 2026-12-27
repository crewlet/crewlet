package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

const (
	desk      = seataccess.Lane("desk")
	adasToken = "MODULE_DESK__TOKEN__ADA"
)

// atDesk is the desk at url connected, with Ada on there or off.
func atDesk(url, on string) string {
	return `integrations: {desk: {settings: {url: "` + url + `", key: "${DESK_KEY}"}}}
roles: [{name: Ada, handle: ada, integrations: {desk: {enabled: ` + on + `}}}]
`
}

// adaAtDesk syncs Ada's account as a save of her form does, and is what the
// Agents tab then says of it.
func adaAtDesk(t *testing.T, e *Engine) seataccess.LaneAnswer {
	t.Helper()
	company := e.Company()
	api := e.SeatAccessAPI(func(context.Context) (*config.Company, string, error) {
		return company.Config, "rev-1", nil
	}, nil, func() bool { return false })
	synced := make(chan struct{})
	if err := api.Sync(t.Context(), setupapi.AccessSync{
		Kind: "desk", Handles: []string{"ada"}, AfterSave: true, By: testParty, Then: func(context.Context) { close(synced) },
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-synced:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the sync of a save never ran")
	}
	// THE FOLLOW-UP'S END IS NOT THE SYNC'S: the desk reads as syncing until it has returned.
	eventually(t, "the desk stops reading as syncing", func() bool { return !syncingNow(api, "desk") })
	answer, err := api.Answer(t.Context(), setupapi.AccessQuery{Kind: "desk", Company: company.Config, Roster: company.Org})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Name != "Acme Desk" || len(answer.Seats) != 1 {
		t.Fatalf("the desk's agents read as %+v", answer)
	}
	return answer.Seats[0].Lanes[desk]
}

// AN AGENT HAS ITS OWN ACCOUNT AT AN INSTALLED MODULE from the moment its form is
// saved: this node reads at once what the form sealed, signs in with it and says
// who that is, in what the agent's turns are told as well. Turned off, nothing of
// it is left here.
func TestAnAgentSignsInAtAModuleOnceItsFormIsSaved(t *testing.T) {
	t.Parallel()
	url := deskServer(t)
	e := connectedEngine(t, atDesk(url, "true"))
	if got := adaAtDesk(t, e); got.Status != seataccess.StatusNeedsYou || got.Observed.Exists {
		t.Errorf("with nothing filled in it is %s: %+v", got.Status, got.Observed)
	}

	forms := e.SetupSecrets(fleetsecrets.New(e.backends.Fleet, e.Cipher()))
	if err := forms.Set(t.Context(), adasToken, "pat-ada", testAuthor, secrets.SourceSetup, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.LookupSecret(adasToken); got != "pat-ada" {
		t.Errorf("this node reads %q for what its own form sealed", got)
	}
	if got := adaAtDesk(t, e); got.Status != seataccess.StatusInSync || got.Observed.AccountID != "U-ada" {
		t.Errorf("signed in it is %s: %+v", got.Status, got.Observed)
	}
	if told, err := e.capabilityInput(t.Context(), e.Company(), "ada"); err != nil || told.Observed[desk].AccountID != "U-ada" {
		t.Errorf("signed in, its turns are told of %+v there, %v", told.Observed, err)
	}

	runs(t, e, atDesk(url, "false"), moduletest.Desk)
	if got := adaAtDesk(t, e); got.Status != seataccess.StatusOff {
		t.Errorf("turned off it is %s: %+v", got.Status, got.Observed)
	}
	e.refreshSecrets(t.Context())
	if got, held := e.LookupSecret(adasToken); held {
		t.Errorf("turned off, %q is still sealed for it", got)
	}
}

// THE CONNECTION'S OWN PASS LOOKS AFTER ITS AGENTS TOO, as the one account at the
// vendor they are to it: who is told to wait there is waited for by all. When the
// connection goes, so does what is recorded of them.
func TestAConnectionsPassLooksAfterItsAgents(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, atDesk(deskServer(t), "true"))
	pass, _ := e.connectionPass("desk")
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	run := func() []string {
		t.Helper()
		findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty, WebhookBase: "https://crewlet.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		var of []string
		for _, f := range findings {
			of = append(of, string(f.Kind)+" "+f.Subject)
		}
		return of
	}
	if got, want := run(), []string{string(integration.FindingApprovalRequired) + " ada"}; !slices.Equal(got, want) {
		t.Errorf("with nothing filled in for Ada the connection's row says %q, want %q", got, want)
	}
	if err := errors.Join(sink.Record(t.Context(), adasToken, "pat-ada"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	if got := run(); len(got) > 0 {
		t.Errorf("with Ada signed in the connection's row says %q", got)
	}

	c, err := e.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	by, err := e.moduleSender(c)
	if err != nil {
		t.Fatal(err)
	}
	if reads, _ := e.seatReads(t.Context(), "desk", e.Company().Config).(connection.Reads); reads.Sender != by.caller {
		t.Error("a sync a person starts has a sender of its own, which knows of no wait the vendor asked for")
	}

	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	if held, err := ledger.Records(t.Context(), "desk"); err != nil || held["ada"].Account == nil || held["ada"].Account.ID != "U-ada" {
		t.Errorf("the ledger has %+v, %v", held, err)
	}
	if _, err := pass.(setup.Teardowner).Teardown(t.Context(), setup.TeardownInput{By: testParty}); err != nil {
		t.Fatal(err)
	}
	if left, err := ledger.Records(t.Context(), "desk"); err != nil || len(left) > 0 {
		t.Errorf("after the teardown the ledger has %+v, %v", left, err)
	}
}

// A SAVE'S SYNC WAITS FOR ALL IT WROTE: an answer changed alone is a change the
// sync would otherwise be made without, and judge the agent by the old one.
func TestTheSettingsASaveWaitsForHoldAnAgentsAnswers(t *testing.T) {
	t.Parallel()
	of := func(part string) map[string]seatSettings {
		t.Helper()
		c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
			"integrations: {desk: {}}\nroles: [{name: Ada, handle: ada, integrations: {desk: " + part + "}}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return settingsOf(c, "desk")
	}
	held := of("{enabled: true, settings: {signature: Yours}}")
	for part, same := range map[string]bool{
		"{enabled: true, settings: {signature: Yours}}":  true,
		"{enabled: true, settings: {signature: Ours}}":   false,
		"{enabled: false, settings: {signature: Yours}}": false,
		"{enabled: true}": false,
	} {
		if got := equalSettings(held, of(part)); got != same {
			t.Errorf("%s reads as the same settings: %t", part, got)
		}
	}
}
