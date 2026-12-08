package sandbox

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// podAnswer is a pod the stand-in API server answers every read with.
const podAnswer = `{"kind":"Pod","apiVersion":"v1","metadata":{"name":"box-000000000001","uid":"u"}}`

// readPod is one timed read of a pod through api.
func readPod(ctx context.Context, api *KubeAPI) (time.Time, error) {
	return api.dated(ctx, func(ctx context.Context) error {
		_, err := api.Core.CoreV1().Pods("acme-box").Get(ctx, "box-000000000001", metav1.GetOptions{})
		return err
	})
}

// A TIMED READ IS THE API SERVER'S CLOCK, NEVER THIS NODE'S: it answers the
// Date the API server's answer carries, and an answer with none is refused.
//
// Mutation: answer this node's clock where the Date is missing, or the read's
// start rather than the answer's Date, and this fails.
func TestATimedReadIsTheAPIServersClock(t *testing.T) {
	t.Parallel()
	served := time.Date(2031, 3, 4, 5, 6, 7, 0, time.UTC)
	var dated atomic.Bool
	dated.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if dated.Load() {
			w.Header().Set("Date", served.Format(http.TimeFormat))
		} else {
			w.Header()["Date"] = nil
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(podAnswer))
	}))
	t.Cleanup(srv.Close)
	api, err := newKubeAPI(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if at, err := readPod(t.Context(), api); err != nil || !at.Equal(served) {
		t.Fatalf("a timed read = %v, %v; want the answer's Date %v", at, err, served)
	}
	dated.Store(false)
	if at, err := readPod(t.Context(), api); !errors.Is(err, errNoServerTime) {
		t.Fatalf("a timed read of an answer with no Date = %v, %v; want it refused", at, err)
	}
}

// THE API CLIENT FOLLOWS NO REDIRECT, TAKES NO PROXY AND THROTTLES NOTHING:
// its token rides every request its transport sends, so a redirect to another
// host would carry it there; the engine dials its own cluster, whatever
// proxy the environment names; and the API server's own fairness bounds it.
//
// Mutation: follow redirects, keep client-go's proxy from the environment, or
// keep its default rate limit, and this fails.
func TestTheAPIClientFollowsNoRedirectTakesNoProxyAndThrottlesNothing(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(podAnswer))
	}))
	t.Cleanup(elsewhere.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	api, err := newKubeAPI(&rest.Config{Host: srv.URL, BearerToken: "a-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readPod(t.Context(), api); err == nil {
		t.Error("a read the API server redirected succeeded, want it refused")
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("the redirect was followed %d times, carrying the token to another host", n)
	}

	cfg := kubeConfig(&rest.Config{Host: srv.URL})
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil) //nolint:noctx // only handed to the proxy func
	if cfg.Proxy == nil {
		t.Fatal("the client keeps the environment's proxy")
	}
	if proxy, err := cfg.Proxy(req); proxy != nil || err != nil {
		t.Errorf("the client's proxy = %v, %v; want none", proxy, err)
	}
	if cfg.QPS >= 0 || cfg.RateLimiter != nil {
		t.Errorf("the client throttles at %v a second (%v), want no client-side limit", cfg.QPS, cfg.RateLimiter)
	}
}
