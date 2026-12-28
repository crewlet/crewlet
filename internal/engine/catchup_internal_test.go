package engine

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/redeliver/redelivertest"
	"github.com/crewlet/crewlet/internal/setup"
)

// THE EDGE'S WORK STOPS WHEN TOLD, and a draining node starts none: a
// redelivery asked into a draining edge fails, and a vendor may count it toward
// switching the hook off.
func TestTheWebhookEdgeStopsWhenToldAndADrainingNodeStartsNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		e.StartWebhookEdge(t.Context(), neverReady)
		synctest.Wait()
		if rec, err := fleet.EdgeServing(t.Context()); err != nil || rec.StoredAt.IsZero() {
			t.Fatalf("the serving edge did not beat: %+v, %v", rec, err)
		}
		e.stopWebhookEdge()
		select {
		case <-e.edge.done:
		default:
			t.Fatal("stopWebhookEdge returned with the edge's work still running")
		}

		draining := coordmemory.NewFleet()
		d := &Engine{backends: &Backends{Fleet: draining}}
		d.shuttingDown.Store(true)
		d.StartWebhookEdge(t.Context(), neverReady)
		synctest.Wait()
		if rec, _ := draining.EdgeServing(t.Context()); !rec.StoredAt.IsZero() {
			t.Fatalf("a draining node reported its edge serving at %v", rec.StoredAt)
		}
	})
}

// onDeliveryClock is a fleet whose delivery memory stamps on a clock the case
// sets with the func it returns.
func onDeliveryClock(at time.Time) (*coordmemory.Fleet, func(time.Time)) {
	var registry atomic.Int64
	registry.Store(at.UnixNano())
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return time.Unix(0, registry.Load()).UTC() }
	return fleet, func(at time.Time) { registry.Store(at.UnixNano()) }
}

// A SLACK APP QUIET SINCE THE EDGE CAME BACK IS REPORTED, as events Slack may
// have switched off; an app that took an event since is not.
func TestASlackAppQuietSinceTheEdgeWasAwayIsReported(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	away := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	back := away.Add(2 * time.Hour)
	fleet, set := onDeliveryClock(back)
	company := &Company{}
	e := &Engine{backends: &Backends{Fleet: fleet}}
	e.epoch.current.Store(company)
	e.hooks.built = company
	e.hooks.material = webhooks.Secrets{Slack: map[string]string{"ceo": "s1", "sre": "s2"}}

	if got := e.slackDeliveriesMissed(ctx); got != nil {
		t.Fatalf("with no absence recorded, reported %+v", got)
	}
	for _, at := range []time.Time{away, back} {
		set(at)
		if err := redeliver.Beat(ctx, fleet); err != nil {
			t.Fatal(err)
		}
	}
	set(back.Add(time.Minute))
	if err := fleet.RememberDelivery(ctx, redeliver.AppKey("slack", "sre")); err != nil {
		t.Fatal(err)
	}
	set(back.Add(time.Hour))
	got := e.slackDeliveriesMissed(ctx)
	if len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed ||
		!slices.Equal(got[0].Subjects, []string{"ceo"}) {
		t.Fatalf("reported %+v, want one deliveries_missed naming ceo", got)
	}
}

// edgeFleet is embedded under a name of its own, since a fleet has a method Fleet.
type edgeFleet = coord.Fleet

// edgeless is a fleet whose record of its edge can't be read.
type edgeless struct{ edgeFleet }

func (edgeless) EdgeServing(context.Context) (coord.EdgeRecord, error) {
	return coord.EdgeRecord{}, errors.New("broker unreachable")
}

// A CONNECTION'S PASS SAYS WHICH OF ITS ADDRESSES HEARD NOTHING since no node was there for as
// long as the module's app bears it, and a memory that can't be read costs the pass nothing
// else: what it says is advice.
func TestAModulesQuietAddressIsReported(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	fleet, ok := e.backends.Fleet.(*coordmemory.Fleet)
	if !ok {
		t.Fatalf("the fleet is a %T", e.backends.Fleet)
	}
	away := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	now := away
	fleet.Clock = func() time.Time { return now }
	const steps = "    - Under **Webhooks**, add the address with the signing secret.\n"
	runs(t, e, `integrations: {desk: {settings: {url: "`+deskServer(t)+`", key: "${DESK_KEY}"}}}`+"\n",
		strings.Replace(moduletest.Desk, steps, steps+"  gives_up: {after: 2h, remedy: Switch the webhook on.}\n", 1))
	pass, _ := e.connectionPass("desk")
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	run := func() []integration.Finding {
		t.Helper()
		findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty, WebhookBase: "https://crewlet.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	for _, at := range []time.Time{away, away.Add(3 * time.Hour)} {
		if now = at; len(run()) > 0 {
			t.Errorf("before the absence is recorded the row says %+v", run())
		}
		if err := redeliver.Beat(t.Context(), fleet); err != nil {
			t.Fatal(err)
		}
	}
	if got := run(); len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed || got[0].Subject != "integrations.desk" ||
		got[0].Remedy != "Switch the webhook on" {
		t.Errorf("with nothing since three hours away the row says %+v", got)
	}
	e.backends.Fleet = edgeless{fleet}
	if got := run(); len(got) > 0 {
		t.Errorf("with a memory that can't be read the row says %+v", got)
	}
}

func neverReady(context.Context) bool { return false }

// THE CATCH-UP WAITS FOR THE NODE'S OWN READINESS VERDICT, while the
// heartbeat starts with the listeners: a redelivery asked before the node is
// routable fails, and a vendor may count it toward switching the hook off.
func TestTheCatchUpStartsOnceTheNodeIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		var rounds atomic.Int32
		e.edge.targets = func(context.Context) []redeliver.Target {
			rounds.Add(1)
			return nil
		}
		var ready atomic.Bool
		e.StartWebhookEdge(t.Context(), func(context.Context) bool { return ready.Load() })
		defer e.stopWebhookEdge()
		time.Sleep(time.Minute)
		synctest.Wait()
		if rec, _ := fleet.EdgeServing(t.Context()); rec.StoredAt.IsZero() || rounds.Load() != 0 {
			t.Fatalf("before the node was ready the edge beat at %v and %d rounds ran, want a beat and none",
				rec.StoredAt, rounds.Load())
		}
		ready.Store(true)
		time.Sleep(readyPoll)
		synctest.Wait()
		if got := rounds.Load(); got != 1 {
			t.Fatalf("once the node was ready %d rounds ran, want the first", got)
		}
	})
}

// THE CATCH-UP'S HOOKS ARE THE COMPANY'S AS IT IS NOW: none with no active
// company or no public base, and of an organization's only a hook that
// delivers to its base, all spending the one organization token.
//
// Not parallel: the vendor client here takes the process's shared pool.
func TestCatchUpTargetsAreTheHooksThatDeliverHere(t *testing.T) {
	base := "https://engine.example"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/orgs/acme/hooks" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"id":1,"active":true,"config":{"url":%q}},
			{"id":2,"active":true,"config":{"url":"https://old.example/webhooks/github"}}]`,
			base+"/webhooks/github")
	}))
	t.Cleanup(srv.Close)
	e := &Engine{backends: &Backends{Fleet: coordmemory.NewFleet()}, webhookBase: base}
	if got := e.catchUpTargets(t.Context()); got != nil {
		t.Fatalf("with no active company, the targets were %v", got)
	}
	e.epoch.current.Store(&Company{Config: &config.Company{Integrations: config.Integrations{
		GitHub: &config.GitHub{Enabled: true, URL: srv.URL, Token: "ghp-fake",
			Provisioning: &config.GitHubProvisioning{Org: "acme"}},
	}}, Org: &org.Organization{}})
	got := e.catchUpTargets(t.Context())
	if len(got) != 1 || got[0].Name() != "github organization acme hook 1" ||
		got[0].Credential() != githubTokenCredential {
		t.Fatalf("the targets were %v, want the organization's hook 1 alone", got)
	}
	e.webhookBase = ""
	if got := e.catchUpTargets(t.Context()); got != nil {
		t.Fatalf("with no public base, the targets were %v", got)
	}
}

// ONLY A SEAT'S APP HOOK THAT DELIVERS HERE IS A TARGET, each app its own
// credential: a switched-off seat's app is not read, and a hook a person
// pointed elsewhere holds nothing of this engine's.
//
// Not parallel: the app client takes the process's shared pool.
func TestOnlyAnAppHookThatDeliversHereIsATarget(t *testing.T) {
	base := "https://engine.example"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	urls := map[string]string{"7": github.SeatHookTarget(base, "sre"), "8": "https://elsewhere.example/hook"}
	var mu sync.Mutex
	var read []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var claims jwt.RegisteredClaims
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if _, _, err := jwt.NewParser().ParseUnverified(bearer, &claims); err != nil || r.URL.Path != "/app/hook/config" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		read = append(read, claims.Issuer)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"url": urls[claims.Issuer]})
	}))
	t.Cleanup(srv.Close)
	seats := []github.SeatApp{
		{Handle: "sre", AppID: 7, Key: keyPEM},
		{Handle: "eng", AppID: 8, Key: keyPEM},
		{Handle: "off", AppID: 9, Key: keyPEM, Off: true},
		{Handle: "keyless", AppID: 10},
	}
	got := githubAppHooks(t.Context(), seats, srv.URL, base)
	if len(got) != 1 || got[0].Name() != "github app 7 hook" || got[0].Credential() != "github app 7" {
		t.Fatalf("the targets were %v, want app 7's hook alone, its own credential", got)
	}
	if !slices.Equal(read, []string{"7", "8"}) {
		t.Fatalf("read the hooks of apps %v, want 7 and 8 only", read)
	}
}

// GITHUB'S WEBHOOKS ARE HELD TO WHAT EVERY VENDOR'S ARE, an app's and an organization's.
//
// Not parallel: GitHub's client takes the process's shared pool.
func TestGitHubsWebhooksAreCaughtUpOnAlike(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	// refused writes the vendor's no, where it is one.
	refused := func(w http.ResponseWriter, no redelivertest.Answer) bool {
		switch no {
		case redelivertest.Limited:
			w.Header().Set("Retry-After", strconv.Itoa(int(redelivertest.Wait.Seconds())))
			w.WriteHeader(http.StatusTooManyRequests)
		case redelivertest.Refused:
			w.WriteHeader(http.StatusForbidden)
		default:
			return false
		}
		return true
	}
	number := func(t *testing.T, id string) int64 {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			t.Error(err)
		}
		return n
	}
	hub := func(t *testing.T, log string, at *redelivertest.At) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			try, sent := strings.CutPrefix(r.URL.Path, log+"/")
			switch {
			case r.Method == http.MethodPost && sent && strings.HasSuffix(try, "/attempts"):
				if no, _ := at.Resend(strings.TrimSuffix(try, "/attempts")); !refused(w, no) {
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte("{}"))
				}
			case r.Method == http.MethodGet && r.URL.Path == log:
				if refused(w, at.Look) {
					return
				}
				out := []github.Delivery{}
				for _, try := range at.Tries {
					out = append(out, github.Delivery{ID: number(t, try.ID), GUID: try.Delivery, DeliveredAt: try.At, Redelivery: try.Again, StatusCode: try.Status})
				}
				_ = json.NewEncoder(w).Encode(out)
			default:
				// Where an app's hook leads.
				_ = json.NewEncoder(w).Encode(map[string]string{"url": github.SeatHookTarget("https://engine.example", "sre")})
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for name, open := range map[string]redelivertest.Open{
		"an app's": func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
			got := githubAppHooks(t.Context(), []github.SeatApp{{Handle: "sre", AppID: 7, Key: keyPEM}},
				hub(t, "/app/hook/deliveries", at), "https://engine.example")
			if len(got) != 1 {
				t.Fatalf("the app's webhook is %v", got)
			}
			return redelivertest.Vendor{Target: got[0], Source: "github"} // One GUID at every hook, so no agent's own.
		},
		"the organization's": func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
			client, err := github.NewClient(github.ClientOptions{APIBase: hub(t, "/orgs/acme/hooks/1/deliveries", at), Token: "ghp_fake"})
			if err != nil {
				t.Fatal(err)
			}
			return redelivertest.Vendor{Target: githubTokenHook(client, github.HookRef{Target: github.Target{Org: "acme"}, ID: 1}), Source: "github"}
		},
	} {
		t.Run(name, func(t *testing.T) { redelivertest.Run(t, open) })
	}
}

// A VENDOR'S REFUSAL FOR ITS RATE LIMIT RESTS THE CREDENTIAL for the wait it
// named; any other refusal is the hook's own.
func TestAVendorsRateLimitReadsAsARest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want time.Duration
	}{
		"github's limit":   {&github.APIError{Status: 403, RateLimited: true, RetryAfter: 2 * time.Minute}, 2 * time.Minute},
		"github's refusal": {&github.APIError{Status: 403}, -1},
	} {
		var limited *redeliver.RateLimited
		got := errors.As(vendorLimited(fmt.Errorf("wrapped: %w", tc.err)), &limited)
		if got != (tc.want >= 0) || (got && limited.After != tc.want) {
			t.Errorf("%s: read as a rest %v (%+v), want %v", name, got, limited, tc.want)
		}
	}
	if vendorLimited(nil) != nil {
		t.Error("no error read as one")
	}
}
