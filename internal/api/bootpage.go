package api

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/words"
)

// What a person sees who opens the dashboard on a node that doesn't serve it yet: a page
// that asks again by itself, where a program gets the refusal as JSON.

// bootPage is that page and its Content-Security-Policy, built at the first request that
// renders it: every process this binary starts runs every package's init, and one of them
// is Gitlet's hook, run once for every push.
var bootPage = sync.OnceValues(func() (*template.Template, string) {
	page := template.Must(template.New("boot").Parse(bootTemplate))
	return page, pagepolicy.MustForTemplate(page, bootView{})
})

// bootTemplate asks again without a script, and says no more than /health does: nobody has
// said who they are.
const bootTemplate = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <meta name="color-scheme" content="light dark">
    <meta http-equiv="refresh" content="{{.Refresh}}">
    <title>{{.Title}}</title>
    <style>
      body { font-family: system-ui, sans-serif; max-width: 34rem;
             margin: 20vh auto 0; padding: 0 1.25rem; line-height: 1.5; }
      h1 { font-size: 1.375rem; font-weight: 600; }
      .muted { opacity: .7; font-size: .9rem; }
    </style>
  </head>
  <body>
    <h1>{{.Title}}</h1>
    {{range .Says}}<p>{{.}}</p>
    {{end}}<p class="muted">{{.Node}}</p>
  </body>
</html>
`

type bootView struct {
	Title string
	Says  []string
	Node  string
	// Refresh is how many seconds pass before the browser asks again.
	Refresh int
}

// browses reports whether r is a person opening an address, and not a program: a browser
// asks for a page by name, and nothing else that calls an engine does.
func browses(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}

// servePage answers a person in the state the node is in.
func (b *Boot) servePage(w http.ResponseWriter, r *http.Request) {
	asks := BootRetryAfter
	view := bootView{Node: b.node}
	switch failed := b.failing(); {
	case b.stopping.Load():
		asks, view.Title = DrainRetryAfter, "Crewlet is stopping on this server"
		view.Says = []string{"It was told to stop before it had started. Open Crewlet on another server, or here " +
			"once this one is started again."}
	case failed != nil:
		view.Title, view.Says, asks = "Crewlet can't start on this server", failed.page(), failed.pageAsks()
	default:
		view.Title = "Crewlet is starting"
		view.Says = []string{"This page opens by itself once it has."}
	}
	view.Refresh = httpjson.RetrySeconds(asks)
	page, policy := bootPage()
	pagepolicy.Set(w.Header(), policy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", strconv.Itoa(httpjson.RetrySeconds(b.retryAfter())))
	w.WriteHeader(http.StatusServiceUnavailable)
	if err := page.Execute(w, view); err != nil {
		log.WarnContext(r.Context(), "boot_page_failed", "error", err)
	}
}

// spoken is a wait as a person reads it, rounded up: seconds below two minutes, and whole
// minutes from there.
func spoken(d time.Duration) string {
	if d < 2*time.Minute {
		return words.Count(max(httpjson.RetrySeconds(d), 1), "second", "seconds")
	}
	return words.Count(int((d+time.Minute-1)/time.Minute), "minute", "minutes")
}
