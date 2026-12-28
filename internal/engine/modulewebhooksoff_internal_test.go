package engine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// A DISCONNECT TAKES THE WEBHOOK OF EACH AGENT'S OWN ADDRESS AWAY, of one that has left the
// company too, while there is something to sign in with. What the vendor keeps is told in the
// node's log, since the connection's row goes. A PERSON MADE THESE ACCOUNTS, so a disconnect that
// is to remove what Crewlet made has none to wait for.
func TestADisconnectTakesTheAgentsWebhooksAway(t *testing.T) {
	const desk = integration.Kind("desk")
	for name, remove := range map[string]bool{"as they are": false, "with the accounts removed": true} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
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
						all[m.Handle] = &ask.Seen{There: true, On: true, ID: "rob-" + m.Handle, Name: m.Handle, Access: m.Access}
					}
					return ask.AccountsAnswer{Agents: all}, err
				},
				"webhook": func(_ context.Context, q asktest.Question) (any, error) {
					var about ask.WebhookQuestion
					err := q.Into(&about)
					mu.Lock()
					defer mu.Unlock()
					asked = append(asked, string(about.Want)+" "+about.Agent.Name+" "+about.Address)
					if about.Want == ask.WantGone && about.Agent.Handle == "sam" {
						return ask.WebhookAnswer{Refused: &ask.Refused{Said: "It is locked."}}, err
					}
					return ask.WebhookAnswer{}, err
				},
			}}).on(e)
			about := func() []string {
				mu.Lock()
				defer mu.Unlock()
				got := asked
				asked = nil
				slices.Sort(got)
				return got
			}
			sink, err := e.sealer(testParty)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{adasToken, "MODULE_DESK__TOKEN__SAM"} {
				if err := sink.Record(t.Context(), secret, "s-of-"+secret); err != nil {
					t.Fatal(err)
				}
			}
			if err := sink.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			e.refreshSecrets(t.Context())
			const connected, ada, sam = `integrations: {desk: {settings: {key: "${DESK_KEY}"}}}` + "\nroles:\n",
				"  - {name: Ada, integrations: {desk: {enabled: true, level: build}}}\n", "  - {name: Sam, integrations: {desk: {enabled: true, level: build}}}\n"
			runs(t, e, connected+ada+sam, moduletest.Hooked())
			pass, _ := e.connectionPass("desk")
			const inbox = "https://hooks.example.com/webhooks/desk/"
			// The first makes each webhook's secret, which this node reads by the second.
			for range 2 {
				findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty, WebhookBase: e.webhookBase})
				if err != nil || len(findings) > 0 {
					t.Fatalf("the premise: a pass finds %+v, %v", findings, err)
				}
				e.refreshSecrets(t.Context())
			}
			if got := about(); !slices.Contains(got, "kept Ada "+inbox+"ada") || !slices.Contains(got, "kept Sam "+inbox+"sam") {
				t.Fatalf("the premise: the program is asked %q", got)
			}

			runs(t, e, connected+ada, moduletest.Hooked())
			from := len(logs.records(t))
			off := vendorDisconnect{engine: e, kind: desk, pass: pass.(teardown)}
			if _, err := off.Disconnect(t.Context(), integration.TeardownRequest{RemoveSeats: remove, By: testParty}); err != nil {
				t.Fatal(err)
			}
			if got, want := about(), []string{"gone Ada " + inbox + "ada", "gone Sam " + inbox + "sam"}; !slices.Equal(got, want) {
				t.Errorf("a disconnect asks the program %q, want %q", got, want)
			}
			e.refreshSecrets(t.Context())
			held, err := sink.store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range held {
				if strings.HasPrefix(secret.Name, "MODULE_DESK__") {
					t.Errorf("%s is still sealed", secret.Name)
				}
			}
			var told []string
			for _, line := range logs.records(t)[from:] {
				if line["msg"] == "seat_access_left_at_vendor" {
					told = append(told, line["agent"].(string)+": "+line["detail"].(string)+". "+line["remedy"].(string))
				}
			}
			if want := []string{"sam: Sam has left the company. Its webhook at Acme Robots may still be there: It is locked. Delete it at Acme Robots"}; !slices.Equal(told, want) {
				t.Errorf("the log tells %q, want %q", told, want)
			}
		})
	}
}
