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
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/redeliver/redelivertest"
)

// A GITLAB RESEND IS AN ASK: GitLab logs it as a fresh event under the same
// delivery id, so every event of an id but its oldest counts toward MaxAsks.
func TestAGitLabResendCountsAsAnAskOfItsDelivery(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	event := func(id int64, delivery, status string, after time.Duration) gitlab.HookEvent {
		return gitlab.HookEvent{ID: id, ResponseStatus: status, CreatedAt: at.Add(after),
			RequestHeaders: map[string]string{"Webhook-Id": delivery}}
	}
	events := []gitlab.HookEvent{
		event(4, "a", "internal error", 3*time.Hour),
		event(3, "a", "503", 2*time.Hour),
		event(2, "b", "502", time.Hour),
		event(1, "a", "500", 0),
	}
	got := redeliver.Pending("gitlab", "", gitlabAttempts(events))
	want := []redeliver.Failure{
		{Key: redeliver.DeliveryKey("gitlab", "", "a"), Attempt: "4", At: at.Add(3 * time.Hour), Asked: 2},
		{Key: redeliver.DeliveryKey("gitlab", "", "b"), Attempt: "2", At: at.Add(time.Hour), Asked: 0},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pending = %+v, want %+v", got, want)
	}
}

// THE EDGE'S WORK STOPS WHEN TOLD, and a draining node starts none: a
// redelivery asked into a draining edge fails, and GitLab counts it toward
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

// A HOOK SWITCHED BACK ON IS REPORTED BY THE PASS, whoever woke it, for as
// long as GitLab keeps the failures that switched it off, counted on the
// delivery memory's clock: a catch-up wakes hooks outside any pass.
func TestAHookAWakeSwitchedBackOnIsReportedForGitLabsWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	fleet, set := onDeliveryClock(at)
	e := &Engine{backends: &Backends{Fleet: fleet}}
	woken := gitlab.HookRef{Group: 7, ID: 41}
	quiet := gitlab.HookRef{Project: "acme/api", ID: 42}
	e.noteHookWoken(ctx, woken)

	set(at.Add(time.Hour))
	got := e.gitlabWokenFindings(ctx, []gitlab.HookRef{woken, quiet})
	if len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed || got[0].Subject != woken.String() {
		t.Fatalf("reported %+v, want one deliveries_missed for %s", got, woken)
	}
	set(at.Add(gitlab.EventHorizon))
	if late := e.gitlabWokenFindings(ctx, []gitlab.HookRef{woken}); late != nil {
		t.Fatalf("past GitLab's window, reported %+v", late)
	}
}

func neverReady(context.Context) bool { return false }

// THE CATCH-UP WAITS FOR THE NODE'S OWN READINESS VERDICT, while the
// heartbeat starts with the listeners: a redelivery asked before the node is
// routable fails, and GitLab counts it toward switching the hook off.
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

// fakeGitLab is a GitLab holding group 7 at acme, its hooks, the failed
// events of hook 1, and what it was asked to resend.
type fakeGitLab struct {
	mu     sync.Mutex
	hooks  []gitlab.Hook
	failed []gitlab.HookEvent
	resent []string
	onSend func(eventID string)
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v4")
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/resend"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/groups/7/hooks/1/events/"), "/resend")
		f.resent = append(f.resent, id)
		if f.onSend != nil {
			f.onSend(id)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("{}"))
	case path == "/groups/acme":
		_, _ = w.Write([]byte(`{"id":7,"full_path":"acme"}`))
	case path == "/groups/7/hooks":
		_ = json.NewEncoder(w).Encode(f.hooks)
	case path == "/groups/7/hooks/1":
		_, _ = w.Write([]byte(`{"id":1,"alert_status":"executable"}`))
	case path == "/groups/7/hooks/1/events" && r.URL.Query().Get("status") == "server_failure":
		_ = json.NewEncoder(w).Encode(f.failed)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func gitlabEvent(id int64, delivery string, at time.Time) gitlab.HookEvent {
	return gitlab.HookEvent{ID: id, ResponseStatus: "503", CreatedAt: at,
		RequestHeaders: map[string]string{"Webhook-Id": delivery}}
}

// A DELIVERY A PERSON RESENT BEFORE THE MEMORY BEGAN IS NOT RESENT AGAIN:
// GitLab lists its failure and not the resend that succeeded, and the memory
// never saw it, so only the instant the memory began can leave it.
func TestAGitLabDeliveryResentBeforeTheMemoryBeganIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now()
	began := now.Add(-3 * 24 * time.Hour)
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return began }
	if err := redeliver.Beat(ctx, fleet); err != nil {
		t.Fatal(err)
	}
	fleet.Clock = nil
	f := &fakeGitLab{failed: []gitlab.HookEvent{
		gitlabEvent(20, "after", now.Add(-time.Hour)),
		gitlabEvent(10, "resent-by-a-person", now.Add(-4*24*time.Hour)),
	}}
	f.onSend = func(string) {
		// The edge takes the resend, as the synchronous answer requires.
		_ = fleet.RememberDelivery(ctx, redeliver.DeliveryKey("gitlab", "", "after"))
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	client, err := gitlab.NewClient(gitlab.ClientOptions{URL: srv.URL, Token: "glpat-fake", HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := fleet.EdgeServing(ctx)
	if err != nil || !rec.RememberedSince.Equal(coord.StoredOn[coord.InDeliveries](began)) {
		t.Fatalf("the first beat recorded the memory beginning at %v (%v), want %v", rec.RememberedSince, err, began)
	}
	hook := &gitlabHook{client: client, hook: gitlab.HookRef{Group: 7, ID: 1},
		woken: func(context.Context, gitlab.HookRef) {}}
	c := redeliver.CatchUp{Memory: fleet, Claims: fleet, Edge: fleet}
	outs := c.Drain(ctx, rec.RememberedSince.Shown(), hook)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.resent, []string{"20"}) || len(outs) != 1 || outs[0].Older != 1 || outs[0].Stopped != nil {
		t.Fatalf("resent %v (outcomes %+v), want only the failure after the memory began", f.resent, outs)
	}
}

// THE CATCH-UP'S HOOKS ARE THE COMPANY'S AS IT IS NOW: none with no active
// company or no public base, and of GitLab's only a hook of this engine's
// name that delivers to its base, all spending the one GitLab token.
//
// Not parallel: the vendor client here takes the process's shared pool.
func TestCatchUpTargetsAreTheHooksThatDeliverHere(t *testing.T) {
	base := "https://engine.example"
	f := &fakeGitLab{hooks: []gitlab.Hook{
		{ID: 1, URL: base + "/webhooks/gitlab", Name: "crewlet"},
		{ID: 2, URL: "https://old.example/webhooks/gitlab", Name: "crewlet"},
		{ID: 3, URL: base + "/webhooks/gitlab", Name: "someone-else"},
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	e := &Engine{backends: &Backends{Fleet: coordmemory.NewFleet()}, webhookBase: base}
	if got := e.catchUpTargets(t.Context()); got != nil {
		t.Fatalf("with no active company, the targets were %v", got)
	}
	e.epoch.current.Store(&Company{Config: &config.Company{Integrations: config.Integrations{
		GitLab: &config.GitLab{Enabled: true, URL: srv.URL, Provisioning: &config.GitLabProvisioning{
			Group: "acme", AdminToken: "glpat-fake",
		}},
	}}})
	got := e.catchUpTargets(t.Context())
	if len(got) != 1 || got[0].Name() != "gitlab group 7 hook 1" || got[0].Credential() != gitlabTokenCredential {
		t.Fatalf("the targets were %v, want group 7's hook 1 alone", got)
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

// EVERY VENDOR'S WEBHOOK IS HELD TO THE SAME: GitHub's of an app and of an organization,
// and GitLab's, which lists its failures alone and answers a resend once this engine has.
//
// Not parallel: the vendors' clients take the process's shared pool.
func TestTheVendorsWebhooksAreCaughtUpOnAlike(t *testing.T) {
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
	serving := func(t *testing.T, log, again string, at *redelivertest.At, said func() any) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			try, sent := strings.CutPrefix(r.URL.Path, log+"/")
			switch {
			case r.Method == http.MethodPost && sent && strings.HasSuffix(try, again):
				if no, _ := at.Resend(strings.TrimSuffix(try, again)); !refused(w, no) {
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte("{}"))
				}
			case r.Method == http.MethodGet && r.URL.Path == log:
				if !refused(w, at.Look) {
					_ = json.NewEncoder(w).Encode(said())
				}
			default:
				// An app's hook and a hook that GitLab still calls, by what is asked for.
				_ = json.NewEncoder(w).Encode(map[string]string{"url": github.SeatHookTarget("https://engine.example", "sre"), "alert_status": gitlab.HookExecutable})
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	hub := func(t *testing.T, log string, at *redelivertest.At) string {
		return serving(t, log, "/attempts", at, func() any {
			out := []github.Delivery{}
			for _, try := range at.Tries {
				out = append(out, github.Delivery{ID: number(t, try.ID), GUID: try.Delivery, DeliveredAt: try.At, Redelivery: try.Again, StatusCode: try.Status})
			}
			return out
		})
	}
	for name, open := range map[string]redelivertest.Open{
		"an app's at GitHub": func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
			got := githubAppHooks(t.Context(), []github.SeatApp{{Handle: "sre", AppID: 7, Key: keyPEM}},
				hub(t, "/app/hook/deliveries", at), "https://engine.example")
			if len(got) != 1 {
				t.Fatalf("the app's webhook is %v", got)
			}
			return redelivertest.Vendor{Target: got[0], Source: "github"} // One GUID at every hook, so no agent's own.
		},
		"the organization's at GitHub": func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
			client, err := github.NewClient(github.ClientOptions{APIBase: hub(t, "/orgs/acme/hooks/1/deliveries", at), Token: "ghp_fake"})
			if err != nil {
				t.Fatal(err)
			}
			return redelivertest.Vendor{Target: githubTokenHook(client, github.HookRef{Target: github.Target{Org: "acme"}, ID: 1}), Source: "github"}
		},
		"the group's at GitLab": func(t *testing.T, at *redelivertest.At) redelivertest.Vendor {
			client, err := gitlab.NewClient(gitlab.ClientOptions{Token: "glpat-fake", URL: serving(t, "/api/v4/groups/7/hooks/1/events", "/resend", at, func() any {
				out := []gitlab.HookEvent{}
				for _, try := range at.Tries {
					if redeliver.Retryable(try.Status) {
						e := gitlabEvent(number(t, try.ID), try.Delivery, try.At)
						if try.Status == 0 {
							e.ResponseStatus = "internal error"
						}
						out = append(out, e)
					}
				}
				return out
			})})
			if err != nil {
				t.Fatal(err)
			}
			return redelivertest.Vendor{Source: "gitlab", Tells: true, Target: &gitlabHook{client: client,
				hook: gitlab.HookRef{Group: 7, ID: 1}, woken: func(context.Context, gitlab.HookRef) {}}}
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
		"gitlab's limit":   {&gitlab.APIError{Status: 429, RetryAfter: 30 * time.Second}, 30 * time.Second},
		"gitlab's refusal": {&gitlab.APIError{Status: 422}, -1},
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
