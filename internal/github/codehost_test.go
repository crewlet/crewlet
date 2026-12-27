package github_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/codehost/codehosttest"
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

// TestGitHubIsACodeHost holds GitHub to what every code host is held to.
func TestGitHubIsACodeHost(t *testing.T) {
	t.Parallel()
	apps := map[string]int64{"sre": 41, "dev": 42, "ci": 101, "lints": 102}
	codehosttest.Run(t, func(t *testing.T, at *codehosttest.At) codehosttest.Host {
		t.Helper()
		agent := func(r *http.Request) string {
			return map[string]string{"Bearer tok-41": "sre", "Bearer tok-42": "dev"}[r.Header.Get("Authorization")]
		}
		// as has the app that asks answered as at says, and with answers where it covers the repository.
		as := func(answers http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				switch at.As(agent(r)) {
				case codehosttest.Covered:
					answers(w, r)
				case codehosttest.Limited:
					refuse(http.StatusForbidden, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "4070908800")(w, r)
				default:
					http.NotFound(w, r)
				}
			}
		}
		author := at.Author
		if apps[author] != 0 {
			author += "[bot]"
		}
		var contexts, checks, runs []string
		for _, name := range at.Required {
			contexts = append(contexts, strconv.Quote(name))
			checks = append(checks, fmt.Sprintf(`{"context":%q,"app_id":null}`, name))
		}
		for i, r := range at.Reports {
			conclusion := map[codehost.Result]string{codehost.Passed: "success", codehost.Failed: "failure"}[r.Result]
			runs = append(runs, runJSON(int64(len(at.Reports)-i), r.Name, "completed", conclusion, apps[r.By]))
		}
		reported, posted := answer(runsJSON(runs...)), answer(`[]`)
		if at.Unread {
			reported, posted = refuse(http.StatusForbidden), refuse(http.StatusForbidden)
		}
		merged := map[codehosttest.Merge]http.HandlerFunc{
			codehosttest.Made:  answer(`{"merged":true,"sha":"` + strings.ToUpper(codehosttest.Base) + `"}`),
			codehosttest.Moved: refuse(http.StatusConflict), codehosttest.Held: refuse(http.StatusMethodNotAllowed),
			codehosttest.Forbidden: refuse(http.StatusForbidden),
		}[at.Merge]
		status := map[bool]string{true: "ahead", false: "diverged"}[at.Holds]
		const web = "/repos/acme/web/"
		api := newHostAPI(t, map[string]http.HandlerFunc{
			"GET " + web + "pulls/41":       as(answer(pullJSON(author, "true"))),
			"PUT " + web + "pulls/41/merge": as(merged),
			"GET " + web + "branches":       as(answer(`[{"name":"main"}]`)),
			"GET " + web + "branches/main": as(answer(fmt.Sprintf(`{"name":"main","commit":{"sha":%q},"protected":%v,`+
				`"protection":{"enabled":%[2]v,"required_status_checks":{"enforcement_level":"non_admins","contexts":[%s],"checks":[%s]}}}`,
				codehosttest.Head, len(contexts) > 0, strings.Join(contexts, ","), strings.Join(checks, ",")))),
			"GET " + web + "rules/branches/main":                                      as(answer(`[]`)),
			"GET " + web + "commits/main/check-runs":                                  as(reported),
			"GET " + web + "commits/" + codehosttest.Head + "/check-runs":             as(reported),
			"GET " + web + "commits/" + codehosttest.Head + "/statuses":               as(posted),
			"GET " + web + "compare/" + codehosttest.Base + "..." + codehosttest.Head: as(answer(`{"status":"` + status + `"}`)),
			"GET /installation/repositories": as(func(w http.ResponseWriter, r *http.Request) {
				var rows []string
				for _, l := range at.Lists[agent(r)] {
					rows = append(rows, fmt.Sprintf(`{"full_name":%q,"default_branch":%q,"archived":%v}`, l.Path, l.Branch, l.Archived))
				}
				answer(fmt.Sprintf(`{"total_count":%d,"repositories":%s}`, len(rows), jsonList(rows...)))(w, r)
			}),
		})
		return codehosttest.Host{Service: api.host(t, installedSeat(t, "sre", 41), installedSeat(t, "dev", 42)), Page: api.url + "/acme/web"}
	})
}

// WHAT AN APP IS MISSING IS NAMED as GitHub names it, for whoever has to give it.
func TestWhatAnAppIsMissingIsNamed(t *testing.T) {
	t.Parallel()
	api := newHostAPI(t, map[string]http.HandlerFunc{
		"PUT /repos/acme/web/pulls/41/merge":          refuse(http.StatusForbidden),
		"GET /repos/acme/web/commits/main/check-runs": refuse(http.StatusForbidden),
	})
	h := api.host(t, installedSeat(t, "sre", 41))
	_, names := h.CheckNames(t.Context(), codehost.Repository{Host: h.Host(), Path: "acme/web"}, "main")
	_, merged := h.Merge(t.Context(), "sre", webChange(h), factsHead, codehost.MethodMerge)
	for want, err := range map[string]error{"Give one Checks (Read-only)": names,
		"Give your app Contents write, and let the rules of the branch have it merge": merged} {
		if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Remedy != want {
			t.Errorf("%v, want %q", err, want)
		}
	}
}

// A MERGE IS ASKED FOR AT THE HEAD THAT WAS DECIDED ON, by the method that was. A request
// that GitHub can't make sense of is a change it does not merge as it stands.
func TestAMergeIsAskedForAtTheHeadDecidedOn(t *testing.T) {
	t.Parallel()
	var body string
	h := newHostAPI(t, map[string]http.HandlerFunc{"tok-41 PUT /repos/acme/web/pulls/41/merge": func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		body = string(sent)
		refuse(http.StatusUnprocessableEntity)(w, r)
	}}).host(t, installedSeat(t, "sre", 41))
	if _, err := h.Merge(t.Context(), "sre", webChange(h), factsHead, codehost.MethodSquash); !errors.Is(err, codehost.ErrHeld) {
		t.Errorf("a request GitHub refuses answers %v", err)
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
