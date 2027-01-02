package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD REGISTERS THE WORKER THE ENGINE SERVES, for the address its
// answer lets it hold, through the one policy the page may make. Each is spelled
// on both sides, and apart they end in a browser that turns nothing on.
//
// Mutation: respell any of the three in `contract/push.ts`, or serve the worker
// without its header.
func TestTheDashboardRegistersTheWorkerTheEngineServes(t *testing.T) {
	t.Parallel()
	declared := func(name string) string {
		t.Helper()
		said, err := clientsource.Scalar(clientsource.Tree(t), name)
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	a := newApp(t, api.Options{Assets: tree()})
	scope := declared("PUSH_WORKER_SCOPE")

	worker := fetch(t, a, declared("PUSH_WORKER_URL"), nil)
	if worker.StatusCode != http.StatusOK || !strings.HasPrefix(worker.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("the worker's address answered %d %q, want a script", worker.StatusCode,
			worker.Header.Get("Content-Type"))
	}
	if got := worker.Header.Get("Service-Worker-Allowed"); got != scope {
		t.Errorf("the worker may hold %q and the dashboard registers it for %q", got, scope)
	}
	// NO OTHER SCRIPT MAY HOLD THE PAGE.
	if got := fetch(t, a, "/static/dashboard/js/app.js", nil).Header.Get("Service-Worker-Allowed"); got != "" {
		t.Errorf("a script that is no worker may hold %q", got)
	}

	page := fetch(t, a, scope, nil)
	if page.StatusCode != http.StatusOK || !strings.HasPrefix(page.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("%s answered %d %q, want the page the worker is for", scope, page.StatusCode,
			page.Header.Get("Content-Type"))
	}
	var policies []string
	for directive := range strings.SplitSeq(page.Header.Get("Content-Security-Policy"), ";") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(directive), "trusted-types "); ok {
			policies = strings.Fields(rest)
		}
	}
	if want := []string{declared("PUSH_WORKER_POLICY")}; !slices.Equal(policies, want) {
		t.Errorf("the page may make the policies %v and registers its worker through %v", policies, want)
	}
}

// THE BUILD CARRIES THE WORKER, THE MANIFEST AND THEIR PICTURES, each reached as
// a browser reaches it: without one, notifications can't be turned on or the
// dashboard can't go on a home screen, and no screen says why.
func TestTheBuiltDashboardCanBeInstalledAndTold(t *testing.T) {
	t.Parallel()
	c := builtDashboard(t).crawl
	for name, how := range map[string]route{
		"sw.js":                      fromLiteral,
		"recognizer.js":              fromLiteral,
		"manifest.webmanifest":       fromShell,
		"icons/app-180.png":          fromShell,
		"icons/app-192.png":          fromManifest,
		"icons/app-512.png":          fromManifest,
		"icons/app-maskable-512.png": fromManifest,
		"icons/badge-96.png":         fromLiteral,
	} {
		at := slices.IndexFunc(c.files, func(f reachedFile) bool { return f.url == dashboardBase+name })
		if at < 0 {
			t.Errorf("nothing the shell reaches names %s", name)
			continue
		}
		if got := c.files[at].how; got != how {
			t.Errorf("%s was reached through %s, want %s", name, got, how)
		}
	}
}
