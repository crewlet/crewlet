package boxhelpertest

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// heldWithin bounds a wait on a page's held request: a model's call reaches
// its page well inside the bounds the pinned server keeps on a call, so past
// them (callWithin) it hangs, never a slow machine.
const heldWithin = callWithin

// HeldPage serves, on loopback, a page whose requests under /held/ the case
// holds open, each named: a model's browser_evaluate awaiting one
// ([HeldPage.Await]) runs until the case lets it answer
// ([HeldPage.Release]), never on a timer. It serves the pages a case gives
// it too ([HeldPage.Serve]), on its own site and another ([HeldPage.Other]),
// and keeps what they say of themselves under /beacon/ ([HeldPage.Beacons]).
type HeldPage struct {
	t   testing.TB
	srv *httptest.Server

	mu       sync.Mutex
	arrived  map[string]chan struct{}
	release  map[string]chan struct{}
	pages    map[string]string
	beacons  []string
	beaconed chan struct{}
}

// NewHeldPage serves a held page for t's life; t's end lets every request go.
func NewHeldPage(t testing.TB) *HeldPage {
	t.Helper()
	p := &HeldPage{t: t, arrived: map[string]chan struct{}{}, release: map[string]chan struct{}{},
		pages: map[string]string{}, beaconed: make(chan struct{}, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/held/", p.held)
	mux.HandleFunc("/beacon/", p.beacon)
	mux.HandleFunc("/", p.page)
	p.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		p.mu.Lock()
		for name := range p.release {
			p.releaseLocked(name)
		}
		p.mu.Unlock()
		p.srv.Close()
	})
	return p
}

// page is the page the case gave the path, or the page a case opens, whose
// script fetches the held requests.
func (p *HeldPage) page(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	html, given := p.pages[r.URL.Path]
	p.mu.Unlock()
	if !given {
		html = "<!doctype html><title>Held</title><p>held"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, html)
}

// Serve serves html at path from now on, on both of the page's sites.
func (p *HeldPage) Serve(path, html string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pages[path] = html
}

// held holds a request under /held/ until the case releases its name, then
// answers text naming it: a handler of its own, typed as plain text with
// nosniff as the engine's listeners answer, so no browser reads what a
// request named as a page.
func (p *HeldPage) held(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/held/")
	p.mu.Lock()
	arrived, release := p.chans(name)
	p.mu.Unlock()
	select {
	case arrived <- struct{}{}:
	default:
	}
	select {
	case <-release:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, "released "+name)
	case <-r.Context().Done():
	}
}

// beacon keeps a request under /beacon/, its path past it, and answers at
// once.
func (p *HeldPage) beacon(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.beacons = append(p.beacons, strings.TrimPrefix(r.URL.Path, "/beacon/"))
	p.mu.Unlock()
	select {
	case p.beaconed <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}

// Beacons waits for the page's nth request under /beacon/, failing the case
// on none within heldWithin, and answers every one so far, in order, each its
// path past /beacon/.
func (p *HeldPage) Beacons(n int) []string {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), heldWithin)
	defer cancel()
	for {
		p.mu.Lock()
		got := slices.Clone(p.beacons)
		p.mu.Unlock()
		if len(got) >= n {
			return got
		}
		select {
		case <-p.beaconed:
		case <-ctx.Done():
			p.t.Fatalf("the page made %d beacons within %s, %q, want %d", len(got), heldWithin, got, n)
		}
	}
}

// chans is name's arrival and release, made at their first asking.
func (p *HeldPage) chans(name string) (arrived, release chan struct{}) {
	if p.arrived[name] == nil {
		p.arrived[name] = make(chan struct{}, 1)
		p.release[name] = make(chan struct{})
	}
	return p.arrived[name], p.release[name]
}

func (p *HeldPage) releaseLocked(name string) {
	_, release := p.chans(name)
	select {
	case <-release:
	default:
		close(release)
	}
}

// URL is the page's address.
func (p *HeldPage) URL() string { return p.srv.URL + "/" }

// Other is the page's address on the other loopback site, localhost, which
// the suite's Chromium resolves beside 127.0.0.1: another origin, served
// alike.
func (p *HeldPage) Other() string {
	return "http://localhost:" + strconv.Itoa(p.srv.Listener.Addr().(*net.TCPAddr).Port) + "/"
}

// Await is a browser_evaluate function that fetches name's held request from
// the page and answers its text, "released " and name, once let go.
func (p *HeldPage) Await(name string) string {
	return "() => fetch(" + strconv.Quote("/held/"+name) + ").then((r) => r.text())"
}

// Arrived waits for the page's request of name, failing the case on none
// within heldWithin.
func (p *HeldPage) Arrived(name string) {
	p.t.Helper()
	p.mu.Lock()
	arrived, _ := p.chans(name)
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.t.Context(), heldWithin)
	defer cancel()
	select {
	case <-arrived:
	case <-ctx.Done():
		p.t.Fatalf("the page was asked no %s within %s", name, heldWithin)
	}
}

// Release lets name's request answer, and every later one of it at once.
func (p *HeldPage) Release(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLocked(name)
}
