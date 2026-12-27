package github_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/github"
)

// hostAPI is a GitHub whose apps sign in as tok-<installation>, and answer what the case
// routes for them: by "<token> <method> <path>", else by "<method> <path>", any other as
// not found. asked is every request but the sign-ins, in order.
type hostAPI struct {
	url   string
	mu    sync.Mutex
	asked []string
}

func newHostAPI(t *testing.T, routes map[string]http.HandlerFunc) *hostAPI {
	t.Helper()
	api := &hostAPI{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutSuffix(r.URL.Path, "/access_tokens"); ok {
			_, _ = fmt.Fprintf(w, `{"token":"tok-%s","expires_at":"2099-01-01T00:00:00Z"}`, id[strings.LastIndex(id, "/")+1:])
			return
		}
		what := r.Method + " " + r.URL.Path
		as := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + " " + what
		api.mu.Lock()
		api.asked = append(api.asked, as)
		api.mu.Unlock()
		for _, route := range []string{as, what} {
			if handler, ok := routes[route]; ok {
				handler(w, r)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	api.url = server.URL
	return api
}

// host is the company's code host at the API, its code under acme, for seats.
func (a *hostAPI) host(t *testing.T, seats ...github.SeatApp) *github.CodeHost {
	t.Helper()
	return github.NewCodeHost(ruleLookup(t, a.url, seats...), []string{"acme"})
}

// webChange is acme/web#41 at h.
func webChange(h *github.CodeHost) codehost.Change {
	return h.ChangeOf(codehost.Repository{Host: h.Host(), Path: "acme/web"}, 41)
}

// AN ADDRESS IS READ ON THE COMPANY'S OWN GITHUB, its own server where it has one, and a
// pull request has one page whichever of its tabs a link opens. A path's step stands for
// no repository.
//
// Mutation: read addresses at github.com whatever the company's own is, and a pull request
// there of an owner by the same name is taken for the company's.
func TestAnAddressIsReadOnTheCompanysOwnGitHub(t *testing.T) {
	t.Parallel()
	for _, web := range []string{"https://github.com", "https://github.example.com"} {
		h := github.NewCodeHost(&github.SeatLookup{Opts: github.SeatAppOptions{WebBase: web}}, []string{"acme"})
		for _, address := range []string{"/Acme/Web/pull/5", "/Acme/Web/pull/5/files", "/Acme/Web/pull/5#discussion_r1"} {
			c, ok := h.Change(web + address)
			if !ok || c.Path != "Acme/Web" || c.Number != 5 || c.Name != "Acme/Web#5" || c.Address != web+"/Acme/Web/pull/5" ||
				c.Host != h.Host() || c.Ref() != web+"/acme/web/pull/5" {
				t.Errorf("%s%s is %+v (%v)", web, address, c, ok)
			}
		}
		for _, address := range []string{"https://github.example.net/acme/web/pull/5", web + "/acme/web/issues/5",
			web + "/acme/../pull/5", web + "/acme/web/pull/0", web + "/acme/web"} {
			if c, ok := h.Change(address); ok {
				t.Errorf("%s is the pull request %+v", address, c)
			}
		}
		for _, address := range []string{"/Acme/Web", "/Acme/Web.git", "/Acme/Web/"} {
			if r, ok := h.Repository(web + address); !ok || r.Path != "Acme/Web" || r.Host != h.Host() {
				t.Errorf("%s%s is %+v (%v)", web, address, r, ok)
			}
		}
		for _, address := range []string{"https://github.example.net/acme/web", web + "/acme/..", web + "/acme",
			web + "/acme/web/pull/5"} {
			if r, ok := h.Repository(address); ok {
				t.Errorf("%s is the repository %+v", address, r)
			}
		}
	}
}

// WHAT NAMES AN AGENT IS ASKED AS THAT AGENT'S OWN APP and no other stands in for it,
// since a merge is decided on what the agent may see. What names nobody is asked as the
// first app that covers the repository.
//
// Mutation: fall back to any app that can read, and an agent is told of code its own app
// was never given.
func TestAnAgentReadsAsItsOwnApp(t *testing.T) {
	t.Parallel()
	const pull = "GET /repos/acme/web/pulls/41"
	api := newHostAPI(t, map[string]http.HandlerFunc{"tok-42 " + pull: answer(pullJSON("writer", "true"))})
	h := api.host(t, installedSeat(t, "sre", 41), installedSeat(t, "dev", 42))
	for _, tc := range []struct {
		agent string
		reads bool
		asked []string
	}{
		{"sre", false, []string{"tok-41 " + pull}},
		{"dev", true, []string{"tok-42 " + pull}},
		{"", true, []string{"tok-41 " + pull, "tok-42 " + pull}},
	} {
		api.asked = nil
		f, err := h.Read(t.Context(), tc.agent, webChange(h), codehost.Want{})
		if tc.reads != (err == nil) || tc.reads && f.Title != "Add a ceiling" {
			t.Errorf("as %q it reads %+v (%v)", tc.agent, f, err)
		}
		if !slices.Equal(api.asked, tc.asked) {
			t.Errorf("as %q GitHub was asked %q, want %q", tc.agent, api.asked, tc.asked)
		}
	}
	if _, err := h.Read(t.Context(), "nobody", webChange(h), codehost.Want{}); err == nil {
		t.Error("an agent without an app read the pull request")
	}
	if handle, ok := h.Agent("dev[bot]"); !ok || handle != "dev" {
		t.Errorf("dev[bot] is the agent %q (%v)", handle, ok)
	}
	if handle, ok := h.Agent("writer"); ok {
		t.Errorf("writer is the agent %q", handle)
	}
}

// WHAT GITHUB REFUSES SAYS WHAT THE ENGINE DOES ABOUT IT: wait, ask for access, or tell
// which permission is missing. Anything else is the host's own failure.
func TestARefusalSaysWhatToDoAboutIt(t *testing.T) {
	t.Parallel()
	limited := refuse(http.StatusForbidden, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "4070908800")
	api := newHostAPI(t, map[string]http.HandlerFunc{
		"GET /repos/acme/web/pulls/41":                   limited,
		"GET /installation/repositories":                 limited,
		"GET /repos/acme/web/branches/main":              limited,
		"GET /repos/acme/web/branches":                   limited,
		"PUT /repos/acme/web/pulls/41/merge":             limited,
		"GET /repos/acme/locked/commits/main/check-runs": refuse(http.StatusForbidden),
	})
	h := api.host(t, installedSeat(t, "sre", 41))
	web, ctx := codehost.Repository{Host: h.Host(), Path: "acme/web"}, t.Context()
	waits := map[string]error{}
	_, waits["reading a pull request"] = h.Read(ctx, "sre", webChange(h), codehost.Want{})
	_, waits["reading one as anybody"] = h.Read(ctx, "", webChange(h), codehost.Want{})
	_, waits["what a branch requires"] = h.Checks(ctx, "sre", web, "main", factsHead, true)
	_, waits["a branch's tip"] = h.OnBranch(ctx, "sre", web, "main", factsHead)
	_, waits["merging"] = h.Merge(ctx, "sre", webChange(h), factsHead, codehost.MethodMerge)
	for what, err := range waits {
		if !errors.Is(err, codehost.ErrWait) {
			t.Errorf("%s at the limit answered %v, want that GitHub asks to wait", what, err)
		}
	}
	if _, _, err := h.Branches(ctx, codehost.Repository{Host: h.Host(), Path: "acme/gone"}); !errors.Is(err, codehost.ErrUnreached) {
		t.Errorf("a repository that no app covers answered %v", err)
	}
	_, err := h.CheckNames(ctx, codehost.Repository{Host: h.Host(), Path: "acme/locked"}, "main")
	if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Remedy != "give one Checks (Read-only)" {
		t.Errorf("checks no app may read answered %v", err)
	}
}

// AN APP AT ITS LIMIT MAY BE THE ONE THAT COVERS THE REPOSITORY, so where no other does,
// GitHub asks to wait: each app has a limit of its own. One that does cover it answers.
//
// Mutation: keep what the last app said, and a pass over a hundred changes asks the app at
// its limit for each of them.
func TestAnAppAtItsLimitIsWaitedForWhereNoOtherCovers(t *testing.T) {
	t.Parallel()
	const pull = "GET /repos/acme/web/pulls/41"
	routes := map[string]http.HandlerFunc{
		"tok-41 " + pull: refuse(http.StatusForbidden, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "4070908800")}
	h := newHostAPI(t, routes).host(t, installedSeat(t, "sre", 41), installedSeat(t, "dev", 42))
	if _, err := h.Read(t.Context(), "", webChange(h), codehost.Want{}); !errors.Is(err, codehost.ErrWait) {
		t.Errorf("with one app at its limit and none that covers it: %v, want that GitHub asks to wait", err)
	}
	routes["tok-42 "+pull] = answer(pullJSON("writer", "true"))
	h = newHostAPI(t, routes).host(t, installedSeat(t, "sre", 41), installedSeat(t, "dev", 42))
	if f, err := h.Read(t.Context(), "", webChange(h), codehost.Want{}); err != nil || f.Title != "Add a ceiling" {
		t.Errorf("with another that covers it: %+v (%v)", f, err)
	}
}

// A MERGE SAYS WHY IT WAS NOT MADE in the three ways a person acts on: ask again about the
// new head, repair what holds it, or give the app more. It is made at the head decided on,
// by the method asked, as the agent's own app.
func TestAMergeSaysWhyItWasNotMade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		to   http.HandlerFunc
		want error
	}{
		{"the head moved", refuse(http.StatusConflict), codehost.ErrMoved},
		{"held back", refuse(http.StatusMethodNotAllowed), codehost.ErrHeld},
		{"refused as a request", refuse(http.StatusUnprocessableEntity), codehost.ErrHeld},
	} {
		h := newHostAPI(t, map[string]http.HandlerFunc{"PUT /repos/acme/web/pulls/41/merge": tc.to}).
			host(t, installedSeat(t, "sre", 41))
		if _, err := h.Merge(t.Context(), "sre", webChange(h), factsHead, codehost.MethodMerge); !errors.Is(err, tc.want) {
			t.Errorf("%s: answered %v, want %v", tc.name, err, tc.want)
		}
	}
	h := newHostAPI(t, map[string]http.HandlerFunc{"PUT /repos/acme/web/pulls/41/merge": refuse(http.StatusForbidden)}).
		host(t, installedSeat(t, "sre", 41))
	_, err := h.Merge(t.Context(), "sre", webChange(h), factsHead, codehost.MethodMerge)
	if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || !strings.Contains(no.Remedy, "Contents write") {
		t.Errorf("an app that may not merge answered %v", err)
	}
	var body string
	api := newHostAPI(t, map[string]http.HandlerFunc{"tok-41 PUT /repos/acme/web/pulls/41/merge": func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		body = string(sent)
		answer(`{"merged":true,"sha":"`+strings.ToUpper(factsOlder[:39])+`F"}`)(w, r)
	}})
	h = api.host(t, installedSeat(t, "sre", 41))
	as, err := h.Merge(t.Context(), "sre", webChange(h), factsHead, codehost.MethodSquash)
	if err != nil || as != factsOlder[:39]+"f" {
		t.Errorf("merged as %q (%v)", as, err)
	}
	if !strings.Contains(body, `"sha":"`+factsHead+`"`) || !strings.Contains(body, `"merge_method":"squash"`) {
		t.Errorf("GitHub was asked to merge with %s", body)
	}
}

// ON A FREE PLAN A PRIVATE BRANCH REQUIRES NOTHING AT GITHUB, and stands on the checks a
// rule declares for it: test, which the repository's CI reported, passes, and lint, which
// only an agent's own app reported, is missing. Where a rule declares none either, the
// reports are not read, for there is nothing to judge.
//
// Mutation: count the agent's own report, and it lets its own change through.
func TestAFreePlansBranchStandsOnTheChecksARuleDeclares(t *testing.T) {
	t.Parallel()
	const runs = "tok-41 GET /repos/acme/web/commits/" + factsHead + "/check-runs"
	api := newHostAPI(t, map[string]http.HandlerFunc{
		"GET /repos/acme/web/branches/main": answer(`{"name":"main","protected":false,"protection":{"enabled":false,` +
			`"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}`),
		"GET /repos/acme/web/rules/branches/main": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`))
		},
		"GET /repos/acme/web/commits/" + factsHead + "/check-runs": answer(runsJSON(
			runJSON(1, "test", "completed", "success", 101), runJSON(2, "lint", "completed", "success", 41))),
	})
	hosts := &codehost.Hosts{}
	hosts.Wire(api.host(t, installedSeat(t, "dev", 41)))
	web, ok := hosts.Repository(api.url + "/acme/web")
	if !ok {
		t.Fatal("acme/web is not a repository of the company's")
	}
	got, err := hosts.Checks(t.Context(), "dev", web, "main", factsHead, []string{"test", "lint"})
	if err != nil || len(got) != 2 || got[0].Name != "lint" || got[0].Standing != codehost.CheckMissing ||
		got[1].Name != "test" || got[1].Standing != codehost.CheckPassed || !got[0].Declared || !got[1].Declared {
		t.Errorf("the declared checks stand as %+v (%v), want lint missing and test passed", got, err)
	}
	if !slices.Contains(api.asked, runs) {
		t.Errorf("GitHub was asked %q, and not for the reports", api.asked)
	}
	api.asked = nil
	if got, err := hosts.Checks(t.Context(), "dev", web, "main", factsHead, nil); err != nil || len(got) != 0 {
		t.Errorf("with nothing declared the branch requires %+v (%v)", got, err)
	}
	if slices.Contains(api.asked, runs) {
		t.Error("the reports were read with nothing to judge")
	}
}

// A BRANCH HOLDS A COMMIT WHERE ITS TIP DOES, which is asked anew: a tip moves.
func TestABranchHoldsWhatItsTipHolds(t *testing.T) {
	t.Parallel()
	for status, holds := range map[string]bool{"ahead": true, "identical": true, "behind": false, "diverged": false} {
		h := newHostAPI(t, map[string]http.HandlerFunc{
			"GET /repos/acme/web/branches/main":                             answer(`{"name":"main","commit":{"sha":"` + factsHead + `"}}`),
			"GET /repos/acme/web/compare/" + factsOlder + "..." + factsHead: answer(`{"status":"` + status + `"}`),
		}).host(t, installedSeat(t, "sre", 41))
		web := codehost.Repository{Host: h.Host(), Path: "acme/web"}
		if got, err := h.OnBranch(t.Context(), "sre", web, "main", factsOlder); err != nil || got != holds {
			t.Errorf("a branch whose tip is %s of the commit holds it: %v (%v), want %v", status, got, err, holds)
		}
	}
}

// A DELIVERY SETTLES A PULL REQUEST AS MERGED OR AS CLOSED, by its page.
func TestADeliverySettlesAPullRequest(t *testing.T) {
	t.Parallel()
	h := github.NewCodeHost(&github.SeatLookup{Opts: github.SeatAppOptions{WebBase: "https://github.com"}}, []string{"acme"})
	at := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	for merged, state := range map[string]codehost.State{"true": codehost.Merged, "false": codehost.Closed} {
		s, ok := h.Settled(types.RawWebhook{Headers: map[string]string{"x-github-event": "pull_request"},
			BodyRaw: []byte(`{"action":"closed","pull_request":{"number":12,"html_url":"https://github.com/Acme/Web/pull/12",` +
				`"merged":` + merged + `,"merged_at":"2026-03-06T09:00:00Z","closed_at":"2026-03-06T09:00:00Z"}}`)})
		if !ok || s.State != state || !s.At.Equal(at) || !strings.EqualFold(s.Address, "https://github.com/acme/web/pull/12") {
			t.Errorf("merged %s settles %+v (%v), want %s", merged, s, ok, state)
		}
	}
	if s, ok := h.Settled(types.RawWebhook{Headers: map[string]string{"x-github-event": "push"}, BodyRaw: []byte(`{}`)}); ok {
		t.Errorf("a push settled %+v", s)
	}
}
