package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
)

// visitsWithEvents is [moduletest.Visits] at an address that the company gives, with the desk's webhook.
func visitsWithEvents(t *testing.T) string {
	t.Helper()
	_, webhook, ok := strings.Cut(moduletest.Desk, "\nwebhook:\n")
	webhook, _, ends := strings.Cut(webhook, "\ntools:\n")
	if !ok || !ends {
		t.Fatal("the desk's webhook is somewhere else")
	}
	return strings.NewReplacer(
		"hosts: [api.robots.example.com]", `hosts: ["{company.url}"]`,
		"  settings:\n", "  settings:\n    url: {kind: url, label: Address}\n    triage: {kind: agent, label: Who gets the rest, optional: true}\n",
		"  check: {by: program}\n", "  keeps:\n    signing_secret: {secret: true, make: token}\n  check: {by: program}\n",
	).Replace(moduletest.Visits()) + "webhook:\n" + webhook + "\n"
}

// SOMEBODY MAKES AN AGENT'S ACCOUNT AT THE APP, FROM ITS ROW. The program hears where they come back
// to and where the app sends its events, and what the store holds for the agent as they leave,
// whichever node put it there. What they bring is sealed as theirs and signs the agent in from there
// on, which the sync after them finds out, being told that they are back and brought it.
func TestSomebodyMakesAnAgentsAccountAtTheApp(t *testing.T) {
	t.Parallel()
	made := 0
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/codes/c0de" || r.Header.Get("X-Admin") != "sk-1" {
			t.Errorf("the vendor is asked %s %s as %q", r.Method, r.URL, r.Header.Get("X-Admin"))
		}
		made++
		fmt.Fprintf(w, `{"token": "tok-%d"}`, made)
	}))
	defer vendor.Close()
	settings := fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}}}
roles: [{name: Ada, handle: ada, integrations: {desk: {enabled: true}}}]
`, vendor.URL)
	e := connectedEngine(t, settings)
	e.externalBase, e.webhookBase = "https://crewlet.example.com", "https://hooks.example.com"
	var told []ask.TripQuestion
	var looked []ask.Member
	(&standInHost{Program: asktest.Program{
		"options": func(context.Context, asktest.Question) (any, error) { return ask.OptionsAnswer{}, nil },
		"accounts": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.AccountsQuestion
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			out := map[string]*ask.Seen{}
			for _, m := range asked.Agents {
				looked = append(looked, m)
				out[m.Handle] = &ask.Seen{}
				if made > 0 {
					out[m.Handle] = &ask.Seen{There: true, On: true, ID: "robot-1", Name: "robot-ada", Access: m.Access, Credential: ask.Good}
				}
			}
			return ask.AccountsAnswer{Agents: out}, nil
		},
		"change": func(context.Context, asktest.Question) (any, error) {
			return ask.ChangeAnswer{Waits: &ask.Waits{For: "Its robot has to be there", Trip: "create"}}, nil
		},
		"trip": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.TripQuestion
			err := q.Into(&asked)
			told = append(told, asked)
			return ask.TripAnswer{Send: &ask.Form{URL: "https://console.robots.example.com/new?state=" + asked.State, Fields: map[string]string{"for": asked.Agent.Handle}}}, err
		},
		"trip_back": func(ctx context.Context, q asktest.Question) (any, error) {
			var asked ask.TripBackQuestion
			if err := q.Into(&asked); err != nil {
				return nil, err
			}
			got, err := q.Post(ctx, vendor.URL+"/codes/"+asked.Query["code"], "company", map[string]any{}, map[string]string{"agent.token": "token"})
			if err != nil || got.Unkept != "" || strings.Contains(got.Body, "tok-") {
				return nil, fmt.Errorf("the exchange came to %+v: %w", got, err)
			}
			return ask.TripBackAnswer{Then: "approve"}, nil
		},
	}}).on(e)
	runs(t, e, settings, visitsWithEvents(t))
	company := e.Company()
	api := e.SeatAccessAPI(func(context.Context) (*config.Company, string, error) { return company.Config, "rev-1", nil })
	q := setupapi.AccessQuery{Kind: "desk", Company: company.Config, Roster: company.Org}
	// synced is the agent's row after a sync that by starts with asks.
	synced := func(by iam.Actor, asks ...setupapi.SeatAsk) seataccess.LaneAnswer {
		t.Helper()
		done := make(chan struct{})
		if err := api.Sync(t.Context(), setupapi.AccessSync{Kind: "desk", Handles: []string{"ada"}, AfterSave: true, By: by, Asks: asks,
			Then: func(context.Context) { close(done) }}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatal("the sync never ran")
		}
		eventually(t, "the desk stops reading as syncing", func() bool { return !syncingNow(api, "desk") })
		answer, err := api.Answer(t.Context(), q)
		if err != nil || len(answer.Seats) != 1 {
			t.Fatalf("the desk's agents read as %+v, %v", answer, err)
		}
		return answer.Seats[0].Lanes[desk]
	}
	if row := synced(testParty); row.Sync == nil || row.Sync.Error == nil || row.Sync.Error.Trip == nil ||
		*row.Sync.Error.Trip != (seataccess.Trip{Name: "create", Label: "Create the robot at Acme"}) {
		t.Fatalf("with no robot the agent's row says %+v", row.Sync)
	}

	create := trips.Trip{Connection: "desk", Agent: "ada", Name: "create"}
	leaves := func() ask.TripQuestion {
		t.Helper()
		way, err := api.SetOut(t.Context(), q, create, "the-state")
		if err != nil || way.URL != "https://console.robots.example.com/new?state=the-state" || way.Form["for"] != "ada" {
			t.Fatalf("they set out to %+v: %v", way, err)
		}
		return told[len(told)-1]
	}
	if got := leaves(); got.Back != "https://crewlet.example.com/trips/desk" || got.Webhook != "https://hooks.example.com/webhooks/desk" ||
		got.Trip != "create" || !got.Agent.On || got.Agent.Settings["token"] == true {
		t.Errorf("as they leave the program is told %+v", got)
	}
	if err := fleetsecrets.New(e.backends.Fleet, e.Cipher()).Set(t.Context(), adasToken, "tok-0", testAuthor, secrets.SourceSetup, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := leaves(); got.Agent.Settings["token"] != true {
		t.Errorf("with a token that another node has just sealed the program is told %+v", got.Agent)
	}

	const setOutIn = "session:the-one-they-set-out-in"
	var over error
	e.starterAsks = func(_ context.Context, name string) error {
		if name != setOutIn {
			t.Errorf("what they bring is kept while %q stands, want %q", name, setOutIn)
		}
		return over
	}
	lands := func(name string, want string) seataccess.LaneAnswer {
		t.Helper()
		by := iam.Actor{Name: name, Kind: iam.ActorOperator}
		landed, err := api.CameBack(t.Context(), q, create, url.Values{"state": {"the-state"}, "code": {"c0de"}}, by, setOutIn)
		if err != nil || landed != (connection.Landed{Then: "approve", Brought: true}) {
			t.Fatalf("%s lands with %+v: %v", name, landed, err)
		}
		if got, _ := e.LookupSecret(adasToken); got != want {
			t.Errorf("after %s this node reads %q for the agent's token, want %q", name, got, want)
		}
		if row, held, err := e.backends.Fleet.Secret(t.Context(), adasToken); err != nil || !held || row.UpdatedBy != name {
			t.Errorf("the token is sealed by %q, %v", row.UpdatedBy, err)
		}
		return synced(by, setupapi.SeatAsk{Handle: "ada", Lane: desk, Ask: seataccess.Ask{Back: true, Brought: landed.Brought}})
	}
	looked = nil
	row := lands("ada.admin", "tok-1")
	if row.Status != seataccess.StatusInSync || row.Observed.AccountID != "robot-1" || row.Observed.Credential == nil || row.Observed.Credential.By != "ada.admin" {
		t.Errorf("after the first one the agent is %s: %+v", row.Status, row.Observed)
	}
	if len(looked) == 0 || looked[0].Tried.IsZero() {
		t.Errorf("the program is not told that an account may be there: %+v", looked)
	}
	if row = lands("bob.admin", "tok-2"); row.Observed.Credential == nil || row.Observed.Credential.By != "bob.admin" {
		t.Errorf("after the second the agent signs in with %+v", row.Observed.Credential)
	}

	over = errStarterOut
	landed, err := api.CameBack(t.Context(), q, create, url.Values{"state": {"the-state"}, "code": {"c0de"}},
		iam.Actor{Name: "eve", Kind: iam.ActorOperator}, setOutIn)
	if refusal, refused := seataccess.RefusalOf(err); !refused || refusal.Said != errStarterOut.Error() || landed != (connection.Landed{}) {
		t.Errorf("signed out meanwhile, they land with %+v and %v", landed, err)
	}
	if got, _ := e.LookupSecret(adasToken); got != "tok-2" {
		t.Errorf("signed out meanwhile, they leave the agent the token %q, want the one before", got)
	}
	if row, _, err := e.backends.Fleet.Secret(t.Context(), adasToken); err != nil || row.UpdatedBy != "bob.admin" {
		t.Errorf("signed out meanwhile, they leave it as sealed by %q, %v, want whoever did", row.UpdatedBy, err)
	}
	// NO LONGER THAN THEIR BROWSER WAITS, where this node can't tell.
	e.landingWait = time.Nanosecond
	over = errStarterUnknown
	e.starterAsks = func(context.Context, string) error { defer func() { over = nil }(); return over }
	_, err = api.CameBack(t.Context(), q, create, url.Values{"state": {"the-state"}, "code": {"c0de"}},
		iam.Actor{Name: "eve", Kind: iam.ActorOperator}, setOutIn)
	if refusal, refused := seataccess.RefusalOf(err); !refused || refusal.Said != errStarterUnknown.Error() {
		t.Errorf("where this node can't tell while their browser waits, they land with %v", err)
	}

	if _, err := api.SetOut(t.Context(), q, trips.Trip{Connection: "desk", Agent: "nobody", Name: "create"}, "s"); !errors.Is(err, setupapi.ErrNoSuchAccessSeat) {
		t.Errorf("for an agent nobody has, setting out answers %v", err)
	}
}
