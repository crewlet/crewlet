package api

import (
	_ "embed"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/words"
)

// What a person sees who opens the dashboard on a node that doesn't serve it yet, where a
// program gets the refusal as JSON: a page that asks again by itself. WHERE THE ENGINE IS DOWN
// IT IS ALSO HOW A NODE WITH NO OTHER BESIDE IT IS PUT RIGHT (ADR-3451): whoever holds a token of
// the node's own with admin is shown why there, and has the next engine started.
//
// ONE RENDERER, this one: the page's script asks for the page again as that token's holder, and
// puts in place what changed, so nothing is worded twice and nothing typed is lost. The token
// stays in the script for as long as the page is open. No session is made of it: another process
// answers here after every try, and none has an estate to keep one in.

// bootHTML is the page.
//
//go:embed bootpage.html
var bootHTML string

// bootPages is that page and the policies it is served under: still where its script only loads the
// page again, and asking where it asks this node.
type bootPages struct {
	*template.Template
	still, asking string
}

// bootPage is built at the first request that renders it: every process this binary starts runs
// every package's init, and one of them is Gitlet's hook, run once for every push.
var bootPage = sync.OnceValue(func() bootPages {
	page := template.Must(template.New("boot").Parse(bootHTML))
	return bootPages{Template: page, still: pagepolicy.MustForTemplate(page, bootView{}),
		asking: pagepolicy.AskingItsNode(pagepolicy.MustForTemplate(page, bootView{At: "/"}))}
})

type bootView struct {
	Title string
	Says  []string
	Node  string
	// Refresh is how many seconds pass before the page is loaded again, where nothing on it asks
	// this node sooner.
	Refresh int
	// At is the page's address as the node was asked for it, and set only where an administrator
	// can do something there: the page then takes a token, and its script asks this node.
	At string
	// Gives is what a token gets whoever has one, and Offer the button that sends it.
	Gives, Offer string
	// Start is the order that starts the next engine, as an address below the node's own, and
	// Then the page once it is taken. Why is what the last one, of Version, failed at, where it
	// did. All of them are an administrator's alone.
	Start, Why, Version string
	Then                *bootView
}

// browses reports whether r is a person opening an address, and not a program: a browser
// asks for a page by name, and nothing else that calls an engine does.
func browses(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}

// page is what the person who makes r is shown. orders is whether the node takes an
// administrator's on the listener r came to.
func (b *Boot) page(r *http.Request, orders bool) bootView {
	if b.stopping.Load() {
		return bootView{Node: b.node, Refresh: httpjson.RetrySeconds(DrainRetryAfter),
			Title: "Crewlet is stopping on this server",
			Says: []string{"It was told to stop before it had started. Open Crewlet on another server, or here " +
				"once this one is started again."}}
	}
	starting := bootView{Node: b.node, Refresh: httpjson.RetrySeconds(BootRetryAfter),
		Title: "Crewlet is starting", Says: []string{"This page opens by itself once it has."}}
	down := b.down()
	if how := b.moving.Load(); down == nil && how != nil {
		starting.Title = "The company’s data is moving"
		starting.Says = []string{"It goes onto three servers, and the company stands still until it has: " + *how + ".",
			"This page opens by itself once that is over."}
	}
	if down == nil {
		return starting
	}
	view := bootView{Node: b.node, Refresh: httpjson.RetrySeconds(down.pageAsks())}
	_, admin := b.standIn.admins.Caller(r)
	admin = admin && orders
	down.page(&view, admin)
	if orders && b.standIn.admins.Any() {
		view.At = r.URL.EscapedPath()
	}
	if admin {
		view.Start = strings.TrimPrefix(fleetNodePath(engine.NodeStart), "/") + b.node + "?confirm=" + b.node
		view.Then = &starting
	}
	return view
}

// servePage answers a person in the state the node is in: see [Boot.page].
func (b *Boot) servePage(w http.ResponseWriter, r *http.Request, orders bool) {
	view, pages := b.page(r, orders), bootPage()
	policy := pages.still
	if view.At != "" {
		policy = pages.asking
	}
	pagepolicy.Set(w.Header(), policy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", strconv.Itoa(httpjson.RetrySeconds(b.retryAfter())))
	w.WriteHeader(http.StatusServiceUnavailable)
	if err := pages.Execute(w, view); err != nil {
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

// ago is how long past something is, as a person reads it: in the largest unit there are two of.
func ago(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d < 2*time.Minute:
		return "just now"
	case d < 2*time.Hour:
		return words.Count(int(d/time.Minute), "minute", "minutes") + " ago"
	case d < 2*day:
		return words.Count(int(d/time.Hour), "hour", "hours") + " ago"
	}
	return words.Count(int(d/day), "day", "days") + " ago"
}
