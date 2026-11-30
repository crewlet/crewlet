package check_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/httpx"
)

// site stands up one https server and a client that dials it for every host,
// so a test names company and stranger hosts while one server answers.
func site(t *testing.T, h http.HandlerFunc) (*http.Client, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.Host+r.URL.RequestURI()+" "+r.UserAgent())
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test's own server
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	return &http.Client{Transport: transport}, &asked
}

func urlEnv(client *http.Client) check.Env {
	e := env(nil)
	e.Hosts = bounds().Hosts
	e.Fetch = check.ClientFetch(client)
	return e
}

func urlSpec(path string, c check.Condition) check.Spec {
	return check.Spec{Kind: check.KindPublicURL, URL: &check.URL{Host: "www.acme.example", Path: path}, Cond: c}
}

// A PUBLIC URL CHECK REACHES ONLY THE COMPANY'S HOSTS: a GET with no cookie,
// every redirect held to https on a company host and to three hops, and the
// body kept inside the fetch; an address the guard finds private is refused
// at connect, even under a host the company lists.
func TestAPublicURLCheckReachesOnlyTheCompanysHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	client, asked := site(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte("<p>All systems normal</p> secret-token-in-page"))
		case "/hop":
			http.Redirect(w, r, "https://docs.acme.example/status", http.StatusFound)
		case "/away":
			http.Redirect(w, r, "https://evil.example/?q=what-it-read", http.StatusFound)
		case "/plain":
			http.Redirect(w, r, "http://www.acme.example/status", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "https://www.acme.example/loop", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	e := urlEnv(client)

	res, err := check.Evaluate(ctx, urlSpec("status", check.Condition{Op: check.OpContains, Value: "All systems normal"}), e, nil)
	if err != nil || res.Outcome != check.OutcomePassed || res.Observed != "200" {
		t.Fatalf("a held page = %+v, %v; want passed with status 200", res, err)
	}
	if strings.Contains(res.Said, "secret-token") || strings.Contains(res.Said, "<p>") {
		t.Errorf("the page's body left the fetch: %q", res.Said)
	}
	if res, _ := check.Evaluate(ctx, urlSpec("missing", check.Condition{Op: check.OpEquals, Value: "200"}), e, nil); res.Outcome != check.OutcomeFailed || res.Observed != "404" {
		t.Errorf("a missing page = %+v, want failed with 404", res)
	}
	if res, err := check.Evaluate(ctx, urlSpec("hop", check.Condition{Op: check.OpEquals, Value: "200"}), e, nil); err != nil || res.Outcome != check.OutcomePassed {
		t.Errorf("a redirect within the company's zone = %+v, %v; want followed", res, err)
	}
	for _, path := range []string{"away", "plain", "loop"} {
		if _, err := check.Evaluate(ctx, urlSpec(path, check.Condition{Op: check.OpExists}), e, nil); !errors.Is(err, check.ErrRedirect) {
			t.Errorf("/%s: %v, want ErrRedirect", path, err)
		}
	}
	for _, line := range *asked {
		if !strings.HasPrefix(line, "GET ") || !strings.HasSuffix(line, " Crewlet-Check/1.0") {
			t.Errorf("the server was asked %q, want a GET saying who asks", line)
		}
		if strings.Contains(line, "evil.example") {
			t.Errorf("a stranger's host was fetched: %q", line)
		}
	}
	if n := strings.Count(strings.Join(*asked, "\n"), "/loop"); n != check.MaxRedirects+1 {
		t.Errorf("a redirect loop was followed %d times, want the first hop and %d redirects", n, check.MaxRedirects)
	}

	// The default fetch is the guarded one: a company host that resolves to
	// loopback is refused at connect.
	guarded := env(nil)
	guarded.Hosts = check.PublicHosts{Exact: []string{"localhost"}}
	s := check.Spec{Kind: check.KindPublicURL, URL: &check.URL{Host: "localhost"}, Cond: check.Condition{Op: check.OpExists}}
	if _, err := check.Evaluate(ctx, s, guarded, nil); !errors.Is(err, httpx.ErrNotPublic) {
		t.Errorf("a private address under a listed host = %v, want httpx.ErrNotPublic", err)
	}
}
