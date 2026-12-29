package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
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

// savesAda syncs Ada's account at the desk as a save of her form does.
func savesAda(t *testing.T, e *Engine) *SeatAccessAPI {
	t.Helper()
	company := e.Company()
	api := e.SeatAccessAPI(func(context.Context) (*config.Company, string, error) {
		return company.Config, "rev-1", nil
	})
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
	return api
}

// adaAtDesk is what the Agents tab says of Ada's account at the desk once a save of her form
// has synced it.
func adaAtDesk(t *testing.T, e *Engine) seataccess.LaneAnswer {
	t.Helper()
	api, company := savesAda(t, e), e.Company()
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
	if reads, _ := e.seatReads("desk", e.Company().Config).(connection.Reads); reads.Sender != by.caller {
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

// ONE PASS SEES TO EVERY WEBHOOK THAT A PROGRAM REGISTERS: the company's, then each agent's
// own once it can sign in as that agent. What is wrong with one agent's is said of that agent
// and keeps no other from its turn, and an agent somebody saves has its own seen to at once.
func TestAPassSeesToEveryWebhookAProgramRegisters(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.webhookBase = "https://hooks.example.com"
	var (
		mu    sync.Mutex
		asked []string
	)
	(&standInHost{Program: asktest.Program{
		"company": func(context.Context, asktest.Question) (any, error) { return ask.CompanyAnswer{}, nil },
		"options": func(context.Context, asktest.Question) (any, error) { return ask.OptionsAnswer{}, nil },
		"accounts": func(_ context.Context, q asktest.Question) (any, error) {
			var about ask.AccountsQuestion
			err := q.Into(&about)
			all := map[string]*ask.Seen{}
			for _, m := range about.Agents {
				all[m.Handle] = &ask.Seen{There: true, On: true, ID: "rob-" + m.Handle, Name: m.Handle, Access: m.Access, Credential: ask.Good}
			}
			return ask.AccountsAnswer{Agents: all}, err
		},
		"webhook": func(_ context.Context, q asktest.Question) (any, error) {
			var about ask.WebhookQuestion
			err := q.Into(&about)
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, about.Address)
			if strings.HasSuffix(about.Address, "/ada") {
				return ask.WebhookAnswer{Refused: &ask.Refused{Said: "Acme lets this robot have no webhook"}}, err
			}
			return ask.WebhookAnswer{}, err
		},
	}}).on(e)
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{adasToken, "MODULE_DESK__HOOK__ADA", "MODULE_DESK__TOKEN__SAM", "MODULE_DESK__HOOK__SAM"} {
		if err := sink.Record(t.Context(), name, "s-of-"+name); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.refreshSecrets(t.Context())
	runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, level: build}}}, {name: Sam, integrations: {desk: {enabled: true, level: build}}}]
`, moduletest.Apps())
	about := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := asked
		asked = nil
		slices.Sort(got)
		return got
	}

	pass, _ := e.connectionPass("desk")
	findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty, WebhookBase: e.webhookBase})
	if err != nil {
		t.Fatal(err)
	}
	const inbox = "https://hooks.example.com/webhooks/desk"
	if got, want := about(), []string{inbox, inbox + "/ada", inbox + "/sam"}; !slices.Equal(got, want) {
		t.Errorf("a pass asks the program about %q, want %q", got, want)
	}
	if len(findings) != 1 || findings[0].Kind != integration.FindingIngressBlocked || findings[0].Subject != "ada" {
		t.Errorf("with Ada's refused the pass finds %+v", findings)
	}
	savesAda(t, e)
	if got, want := about(), []string{inbox + "/ada"}; !slices.Equal(got, want) {
		t.Errorf("a save of Ada's form asks the program about %q, want %q", got, want)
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
		"{enabled: true, settings: {signature: Yours}}":                    true,
		"{enabled: true, settings: {signature: Ours}}":                     false,
		"{enabled: false, settings: {signature: Yours}}":                   false,
		"{enabled: true, identity: company, settings: {signature: Yours}}": false,
		"{enabled: true}": false,
	} {
		if got := equalSettings(held, of(part)); got != same {
			t.Errorf("%s reads as the same settings: %t", part, got)
		}
	}
}

// AN AGENT WAITS FOR ITS OWN ACCOUNT ONLY WHERE THERE IS A CHOICE: there its calls are held until
// the account is, and it is never taken for the company. A module that gives none answers as it
// does with no such word, whatever became of the account.
//
// Mutations, each red: hold the calls at every module; hold those of an agent on the company's.
func TestAnAgentWaitsForItsAccountWhereItMayHaveTheCompanys(t *testing.T) {
	t.Parallel()
	const failed = "The vendor has no seat left"
	for name, tc := range map[string]struct {
		module, identity string
		state            seataccess.AccountState
		want             builtin.ModuleUse
	}{
		"its own, made":         {moduletest.Shared("allowed"), "own", seataccess.AccountActive, builtin.ModuleUse{}},
		"its own, not made":     {moduletest.Shared("allowed"), "own", "", builtin.ModuleUse{NotReady: true, Waits: failed + ". Buy one"}},
		"its own, turned off":   {moduletest.Shared("allowed"), "own", seataccess.AccountDisabled, builtin.ModuleUse{NotReady: true, Waits: failed + ". Buy one"}},
		"the company's":         {moduletest.Shared("allowed"), "company", seataccess.AccountDisabled, builtin.ModuleUse{AsCompany: true}},
		"nobody chose":          {moduletest.Shared("default"), "", "", builtin.ModuleUse{AsCompany: true}},
		"no choice, not made":   {moduletest.Robots, "", "", builtin.ModuleUse{}},
		"no choice, turned off": {moduletest.Robots, "", seataccess.AccountDisabled, builtin.ModuleUse{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := connectedEngine(t, "")
			(&standInHost{}).on(e)
			identity := ""
			if tc.identity != "" {
				identity = ", identity: " + tc.identity
			}
			runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, level: build`+identity+`}}}]
`, strings.NewReplacer("  keeps:\n", "  keeps:\n    account_id: {label: Account, by: program}\n", "\nauth:\n", `
  servers:
    notes: {url: "https://api.robots.example.com/notes"}
    board: {url: "https://api.robots.example.com/board", as: company}
    mine: {url: "https://api.robots.example.com/board", as: company, meta: {who: "{agent.account_id}"}}

auth:
`).Replace(tc.module))
			// Held for it whoever it works as, so what leaves a server out is not that it lacks one.
			sink, err := e.SetupSink(testParty)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__ACCOUNT_ID__ADA", "rob-1"), sink.Flush(t.Context())); err != nil {
				t.Fatal(err)
			}
			ledger, err := e.SeatAccessLedger()
			if err != nil {
				t.Fatal(err)
			}
			rec := seataccess.Record{Kind: "desk", Handle: "ada", Name: "Ada", Lanes: map[seataccess.Lane]seataccess.LaneRecord{
				desk: {Sync: &seataccess.SyncResult{Outcome: seataccess.OutcomeFailed, Error: &seataccess.Failure{Said: failed, Remedy: "Buy one"}}}}}
			if tc.state != "" {
				rec.Account = &seataccess.Account{ID: "rob-1", CreatedAt: time.Now(), CreatedByPass: "test", State: tc.state}
			}
			if err := ledger.Put(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
			e.refreshSecrets(t.Context())
			c := e.Company()
			if err := e.fileModuleTools(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			var servers []string
			for _, spec := range e.moduleServers(t.Context(), c, c.Org.AgentSeatByHandle("ada")) {
				servers = append(servers, spec.Name)
			}
			if held := !slices.ContainsFunc(servers, func(name string) bool { return strings.Contains(name, "board") }); held != tc.want.NotReady {
				t.Errorf("of the vendor's servers it has %q", servers)
			}
			if tc.want.AsCompany && len(servers) != 1 {
				t.Errorf("as the company it has %q, want none that signs as the agent", servers)
			}
			got, err := moduleTools{e}.Uses(t.Context(), "desk", "ada")
			if err != nil || !got.On || got.AsCompany != tc.want.AsCompany || got.NotReady != tc.want.NotReady || got.Waits != tc.want.Waits {
				t.Errorf("its calls are judged by %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

// AN AGENT READS ITS LEVEL AS THE COMPANY DOES: by the module's own words, or, of levels that the
// program lists, by those its last sync recorded. An id that nobody named is not said for a name.
func TestAnAgentsLevelIsNamedAsTheCompanyReadsIt(t *testing.T) {
	t.Parallel()
	before, rest, _ := strings.Cut(moduletest.Robots, "    levels:\n")
	_, after, _ := strings.Cut(rest, "    scope:")
	listed := before + "    levels: program\n    scope:" + after
	named := &seataccess.GrantWords{Levels: []seataccess.Level{{ID: "r7", Name: "Release manager"}}}
	for name, tc := range map[string]struct {
		module, level string
		words         *seataccess.GrantWords
		want          string
	}{
		"the module's":        {moduletest.Robots, "build", nil, "Build"},
		"the program's":       {listed, "r7", named, "Release manager"},
		"changed since":       {listed, "r8", named, ""},
		"nothing of it known": {listed, "r7", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := connectedEngine(t, "")
			(&standInHost{}).on(e)
			runs(t, e, `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}
roles: [{name: Ada, integrations: {desk: {enabled: true, level: `+tc.level+`}}}]
`, tc.module)
			ledger, err := e.SeatAccessLedger()
			if err != nil {
				t.Fatal(err)
			}
			if err := ledger.Put(t.Context(), seataccess.Record{Kind: "desk", Handle: "ada", Name: "Ada",
				Lanes: map[seataccess.Lane]seataccess.LaneRecord{desk: {Words: tc.words}}}); err != nil {
				t.Fatal(err)
			}
			if got, err := (moduleTools{e}).LevelName(t.Context(), "desk", "ada"); err != nil || got != tc.want {
				t.Errorf("it reads %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
