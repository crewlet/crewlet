package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/codehost/codehosttest"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// forgeAt is the made-up forge as the code host of a company whose code is under acme and
// whose agents sre and dev are on there, unless roles says otherwise of them. Its program
// answers with p, and its API with api, where an agent's token is the agent's handle.
func forgeAt(t *testing.T, roles string, p asktest.Program, api http.HandlerFunc, agents func() ([]deliver.Agent, bool)) *connection.CodeHost {
	t.Helper()
	return forgeOf(t, moduletest.Forge, roles, p, api, agents)
}

// forgeOf is [forgeAt] with what file defines.
func forgeOf(t *testing.T, file, roles string, p asktest.Program, api http.HandlerFunc, agents func() ([]deliver.Agent, bool)) *connection.CodeHost {
	t.Helper()
	company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "forge") +
		"integrations: {forge: {settings: {group: Acme}}}\n" + roles))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	c, err := connection.Of(company, "forge")
	if err != nil {
		t.Fatal(err)
	}
	read := variables{"MODULE_FORGE__TOKEN__SRE": "sre", "MODULE_FORGE__TOKEN__DEV": "dev"}.read
	stored := c.Stored(read)
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored, HTTP: httpxtest.InProcess(t, api)})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Sender: sender, Stored: stored,
		Program: host.Program{Module: "forge"}, Runner: p})
	if err != nil {
		t.Fatal(err)
	}
	return connection.NewCodeHost(c, connection.CodeHostOptions{Asker: asker, Read: read, Agents: agents})
}

const bothOn = `roles:
  - {name: Sre, integrations: {forge: {enabled: true}}}
  - {name: Dev, integrations: {forge: {enabled: true}}}
`

// both have an account there.
func both() ([]deliver.Agent, bool) {
	return []deliver.Agent{{Handle: "sre", IDs: []string{"acct-sre"}, On: true}, {Handle: "dev", IDs: []string{"acct-dev"}, On: true}}, true
}

// TestAModuleIsACodeHost holds a module's code host to what every one is held to. Its
// program asks the API before it answers, as a real one does: what there is for an account
// is the app's to say, and so is that it has asked too often.
func TestAModuleIsACodeHost(t *testing.T) {
	t.Parallel()
	codehosttest.Run(t, func(t *testing.T, at *codehosttest.At) codehosttest.Host {
		t.Helper()
		api := func(w http.ResponseWriter, r *http.Request) {
			status := map[codehosttest.Answer]int{codehosttest.Covered: http.StatusOK, codehosttest.Limited: http.StatusTooManyRequests}
			if code := status[at.As(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))]; code != 0 {
				w.Header().Set("Retry-After", "3600") // longer than one request waits, so none does
				w.WriteHeader(code)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
		account := func(who string) string {
			if who == "sre" || who == "dev" {
				return "Acct-" + who
			}
			return who
		}
		checks := ask.CodeChecksAnswer{Required: []codehost.Required{}, Reports: []ask.CodeReport{}}
		for _, name := range at.Required {
			checks.Required = append(checks.Required, codehost.Required{Name: name})
		}
		for _, r := range at.Reports {
			checks.Reports = append(checks.Reports, ask.CodeReport{Account: account(r.By),
				Report: codehost.Report{Name: r.Name, By: "app-" + r.By, Result: r.Result}})
		}
		if at.Unread {
			checks.Unread = []codehost.Unread{{Needs: "Read reports"}}
		}
		no := func(said, remedy string) any {
			return map[string]any{"refused": map[string]string{"said": said, "remedy": remedy}}
		}
		merged := map[codehosttest.Merge]any{
			codehosttest.Made: map[string]string{"commit": strings.ToUpper(codehosttest.Base)}, codehosttest.Moved: map[string]string{"not_made": "moved"},
			codehosttest.Held: map[string]string{"not_made": "held"}, codehosttest.Forbidden: no("You may not merge here.", "Give it Maintainer."),
		}[at.Merge]
		repositories := func(agent string) any {
			rows := []ask.CodeRepository{}
			for _, l := range at.Lists[agent] {
				rows = append(rows, ask.CodeRepository{Path: l.Path, Branch: l.Branch, Archived: l.Archived})
			}
			return ask.CodeRepositoriesAnswer{Repositories: rows}
		}
		program := asktest.Program{}
		for do, answer := range map[string]func(agent string) any{
			"code_change": func(string) any {
				return ask.CodeChangeAnswer{Facts: codehost.Facts{Title: "Add a ceiling", State: codehost.Open, Author: account(at.Author),
					Head: codehosttest.Head, Base: "main", Labels: []string{}}}
			},
			"code_checks":       func(string) any { return checks },
			"code_contains":     func(string) any { return map[string]bool{"contains": at.Holds} },
			"code_merge":        func(string) any { return merged },
			"code_repositories": repositories,
			"code_branches":     func(string) any { return map[string][]string{"branches": {"main"}} },
		} {
			program[do] = func(ctx context.Context, q asktest.Question) (any, error) {
				var asked struct{ Agent struct{ Handle string } }
				if err := q.Into(&asked); err != nil {
					return nil, err
				}
				got, err := q.Get(ctx, "https://api.forge.example.com/projects/acme%2Fweb", "agent")
				switch {
				case err != nil:
					return nil, err
				case got.Status == http.StatusNotFound:
					return no("There is no such project.", ""), nil
				case got.Status != http.StatusOK:
					return nil, fmt.Errorf("the API answers %d", got.Status)
				}
				return answer(asked.Agent.Handle), nil
			}
		}
		return codehosttest.Host{Service: forgeAt(t, bothOn, program, api, both), Page: "https://forge.example.com/acme/web"}
	})
}

// forgeAnswering is a forge whose program answers a change's question as by says, by the agent
// it is asked as, and who asked it, in order.
func forgeAnswering(t *testing.T, roles string, agents func() ([]deliver.Agent, bool), by func(agent, repository string) (any, error)) (
	h *connection.CodeHost, asked func() string) {

	t.Helper()
	var mu sync.Mutex
	var who []string
	answer := func(_ context.Context, q asktest.Question) (any, error) {
		var asked struct {
			Agent      struct{ Handle string }
			Repository string
		}
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		who = append(who, asked.Agent.Handle)
		return by(asked.Agent.Handle, asked.Repository)
	}
	h = forgeAt(t, roles, asktest.Program{"code_change": answer, "code_repositories": answer}, func(http.ResponseWriter, *http.Request) {}, agents)
	return h, func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(who, " ")
		who = nil
		return out
	}
}

func refusal(said, remedy string) any {
	return map[string]any{"refused": map[string]string{"said": said, "remedy": remedy}}
}

// of is change 41 of the repository at path.
func of(h *connection.CodeHost, path string) codehost.Change {
	return h.ChangeOf(codehost.Repository{Host: h.Host(), Path: path}, 41)
}

var closedChange = ask.CodeChangeAnswer{Facts: codehost.Facts{Title: "Add a ceiling", State: codehost.Closed, Labels: []string{},
	At: time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)}}

// WHOEVER HAD THE ANSWER IS ASKED FIRST THE NEXT TIME, or every look at a hundred changes
// would ask each agent of the company about each. It is so for that repository alone, and
// for as long as the agent has it.
func TestWhoeverHadTheAnswerIsAskedFirst(t *testing.T) {
	t.Parallel()
	covers := map[string]string{"acme/web": "dev", "acme/api": "sre"}
	h, asked := forgeAnswering(t, bothOn, both, func(agent, repository string) (any, error) {
		if covers[strings.ToLower(repository)] == agent {
			return closedChange, nil
		}
		return refusal("There is no such project.", ""), nil
	})
	for _, c := range []struct{ path, asked string }{
		{"acme/web", "sre dev"}, {"Acme/Web", "dev"}, {"acme/api", "sre"}, {"acme/web", "dev"},
	} {
		if _, err := h.Read(t.Context(), "", of(h, c.path), codehost.Want{}); err != nil {
			t.Errorf("%s: %v", c.path, err)
		}
		if got := asked(); got != c.asked {
			t.Errorf("%s was asked for as %q, want %q", c.path, got, c.asked)
		}
	}
	covers["acme/web"] = "sre"
	for _, want := range []string{"dev sre", "sre"} {
		if _, err := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{}); err != nil {
			t.Error(err)
		}
		if got := asked(); got != want {
			t.Errorf("once dev has it no more it was asked for as %q, want %q", got, want)
		}
	}
}

// WHO CAN'T BE ASKED IS NOT: an agent that is off at the connection, that has no account
// there, or whose account is not on there. Named, it is told what to do about that.
func TestWhoCanNotBeAskedIsNot(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		roles  string
		agents []deliver.Agent
	}{
		"off": {"roles: [{name: Sre, integrations: {forge: {enabled: false}}}, {name: Dev, integrations: {forge: {enabled: true}}}]\n",
			[]deliver.Agent{{Handle: "sre", IDs: []string{"acct-sre"}, On: true}, {Handle: "dev", IDs: []string{"acct-dev"}, On: true}}},
		"without an account": {bothOn, []deliver.Agent{{Handle: "sre"}, {Handle: "dev", IDs: []string{"acct-dev"}, On: true}}},
		"not on there":       {bothOn, []deliver.Agent{{Handle: "sre", IDs: []string{"acct-sre"}}, {Handle: "dev", IDs: []string{"acct-dev"}, On: true}}},
		"not in the company": {"roles: [{name: Dev, integrations: {forge: {enabled: true}}}]\n", []deliver.Agent{{Handle: "dev", IDs: []string{"acct-dev"}, On: true}}},
	} {
		h, asked := forgeAnswering(t, c.roles, func() ([]deliver.Agent, bool) { return c.agents, true },
			func(string, string) (any, error) { return closedChange, nil })
		if _, err := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{}); err != nil || asked() != "dev" {
			t.Errorf("%s: another one's answer is %v", name, err)
		}
		_, read := h.Read(t.Context(), "sre", of(h, "acme/web"), codehost.Want{})
		_, merged := h.Merge(t.Context(), "sre", of(h, "acme/web"), codehosttest.Head, codehost.MethodMerge)
		for what, err := range map[string]error{"reading": read, "merging": merged} {
			no, ok := errors.AsType[*codehost.Forbidden](err)
			if !ok || !errors.Is(err, codehost.ErrUnreached) || no.Said != "" || no.Remedy != "Turn sre on at Acme Forge, and finish its setup there" {
				t.Errorf("%s: %s as sre answers %v", name, what, err)
			}
		}
		if got := asked(); got != "" {
			t.Errorf("%s: %q asked", name, got)
		}
	}
}

// AN AGENT THE HOST NO LONGER LETS IN keeps nobody else from reading: its app is suspended,
// and what the company has there is the others' to see as well.
func TestASuspendedAgentKeepsNobodyFromReading(t *testing.T) {
	t.Parallel()
	const typed, own = "    token: {kind: secret, label: Token}\n", "  agent:\n    headers: {Authorization: \"Bearer {agent.token}\"}\n"
	if strings.Count(moduletest.Forge, typed) != 1 || strings.Count(moduletest.Forge, own) != 1 {
		t.Fatal("the premise: an agent's token is typed in one place and signs in one")
	}
	file := strings.NewReplacer(
		typed, typed+"  keeps:\n    pass: {secret: true, issued: {post: https://api.forge.example.com/passes, as: app, value: pass, expires: ends}}\n",
		own, strings.Replace(own, "agent:", "app:", 1)+strings.Replace(own, "agent.token", "agent.pass", 1),
	).Replace(moduletest.Forge)
	h := forgeOf(t, file, bothOn, asktest.Program{"code_change": func(ctx context.Context, q asktest.Question) (any, error) {
		got, err := q.Get(ctx, "https://api.forge.example.com/changes/41", "agent")
		if err != nil {
			return nil, err
		}
		if got.Outcome == "refused" {
			return refusal("The forge lets it in no more.", ""), nil
		}
		return closedChange, nil
	}}, func(w http.ResponseWriter, r *http.Request) {
		switch as := r.Header.Get("Authorization"); {
		case r.URL.Path == "/passes" && as == "Bearer sre":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"suspended"}`)
		case r.URL.Path == "/passes":
			fmt.Fprint(w, `{"pass":"p-1","ends":3600}`)
		}
	}, both)
	if got, err := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{}); err != nil || got.Title != closedChange.Title {
		t.Errorf("with one of them suspended a change reads as %+v, %v", got, err)
	}
	_, err := h.Read(t.Context(), "sre", of(h, "acme/web"), codehost.Want{})
	if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Said != "The forge lets it in no more" {
		t.Errorf("as the one who is suspended it says %v", err)
	}
}

// NOBODY IS ASKED BEFORE THIS NODE KNOWS WHO IS WHO THERE, since an agent's word on its own
// change would count as somebody else's. That is not the same as nobody who can see it.
func TestNobodyIsAskedBeforeTheAccountsAreRead(t *testing.T) {
	t.Parallel()
	h, asked := forgeAnswering(t, bothOn, func() ([]deliver.Agent, bool) { return nil, false },
		func(string, string) (any, error) { return closedChange, nil })
	_, named := h.Read(t.Context(), "sre", of(h, "acme/web"), codehost.Want{})
	_, any := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{})
	_, merged := h.Merge(t.Context(), "sre", of(h, "acme/web"), codehosttest.Head, codehost.MethodMerge)
	_, listed := h.Repositories(t.Context())
	for what, err := range map[string]error{"named": named, "anybody": any, "merging": merged, "listing": listed} {
		if err == nil || errors.Is(err, codehost.ErrUnreached) || !strings.Contains(err.Error(), "not read yet who each agent is") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := asked(); got != "" {
		t.Errorf("%q asked", got)
	}
}

// A RUN THAT COMES TO NOTHING IS NO ANSWER ABOUT THE REPOSITORY, and is not tried with one
// account after another. In a list of what all of them cover, it takes nothing away.
func TestARunThatComesToNothingIsNoAnswer(t *testing.T) {
	t.Parallel()
	broken := errors.New("it broke")
	fails := map[string]bool{"sre": true}
	h, asked := forgeAnswering(t, bothOn, both, func(agent, repository string) (any, error) {
		switch {
		case fails[agent]:
			return nil, broken
		case repository == "":
			return ask.CodeRepositoriesAnswer{Repositories: []ask.CodeRepository{{Path: "acme/web", Branch: "main"}}}, nil
		}
		return closedChange, nil
	})
	if _, err := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{}); err == nil || errors.Is(err, codehost.ErrUnreached) ||
		!strings.Contains(err.Error(), "it broke") {
		t.Errorf("the answer is %v", err)
	}
	if got := asked(); got != "sre" {
		t.Errorf("%q asked, and after sre's run nobody should have", got)
	}
	want := []codehost.Listed{{Path: "acme/web", Branch: "main"}}
	if got, err := h.Repositories(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Errorf("the repositories are %+v (%v)", got, err)
	}
	fails["dev"] = true
	if got, err := h.Repositories(t.Context()); err == nil || errors.Is(err, codehost.ErrUnreached) || !strings.Contains(err.Error(), "it broke") {
		t.Errorf("where every run fails they are %+v (%v)", got, err)
	}
}

// WHERE THE HOST ASKED ONE OF THEM TO WAIT, that is what is told: it says when to look again,
// and a run that came to nothing doesn't.
func TestAHostThatAsksToWaitIsToldBeforeARunThatFailed(t *testing.T) {
	t.Parallel()
	h := forgeAt(t, bothOn, asktest.Program{"code_repositories": func(ctx context.Context, q asktest.Question) (any, error) {
		if _, err := q.Get(ctx, "https://api.forge.example.com/projects", "agent"); err != nil {
			return nil, err
		}
		return nil, errors.New("it broke")
	}}, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer dev" {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}, both)
	if got, err := h.Repositories(t.Context()); !errors.Is(err, codehost.ErrWait) {
		t.Errorf("the repositories are %+v (%v)", got, err)
	}
}

// ONE REPOSITORY IS LISTED ONCE, however each agent's account has it written.
func TestARepositoryThatTwoAgentsSeeIsListedOnce(t *testing.T) {
	t.Parallel()
	h, _ := forgeAnswering(t, bothOn, both, func(agent, _ string) (any, error) {
		path := map[string]string{"sre": "Acme/Web", "dev": "acme/web"}[agent]
		return ask.CodeRepositoriesAnswer{Repositories: []ask.CodeRepository{{Path: path, Branch: "main"}}}, nil
	})
	if got, err := h.Repositories(t.Context()); err != nil || !slices.Equal(got, []codehost.Listed{{Path: "Acme/Web", Branch: "main"}}) {
		t.Errorf("the repositories are %+v (%v)", got, err)
	}
}

// WHAT THE AGENTS COVER SAYS WHO HAS EACH, for it is read as that one, and whether it is all:
// what is missing from a whole list is taken for gone. One who could not be asked leaves it
// open, as does one whose account was turned off there. One whose setup nobody finished covers
// nothing, nor does one that nobody has let in yet.
func TestWhatTheAgentsCoverSaysWhoHasItAndWhetherItIsAll(t *testing.T) {
	t.Parallel()
	const three = bothOn + "  - {name: Ops, integrations: {forge: {enabled: true}}}\n"
	sre, dev, ops := deliver.Agent{Handle: "sre", IDs: []string{"acct-sre"}, On: true}, deliver.Agent{Handle: "dev", IDs: []string{"acct-dev"}, On: true}, deliver.Agent{Handle: "ops"}
	covers := map[string][]string{"sre": {"acme/web", "acme/api"}, "dev": {"Acme/Web", "acme/app"}}
	for name, c := range map[string]struct {
		roles   string
		agents  []deliver.Agent
		refuses string
		want    string
		whole   bool
	}{
		"both":                         {bothOn, []deliver.Agent{sre, dev}, "", "acme/api of sre, acme/app of dev, acme/web of sre and dev", true},
		"in the other order":           {bothOn, []deliver.Agent{dev, sre}, "", "acme/api of sre, acme/app of dev, Acme/Web of dev and sre", true},
		"one that gets no answer":      {bothOn, []deliver.Agent{sre, dev}, "dev", "acme/api of sre, acme/web of sre", false},
		"one whose account is unread":  {bothOn, []deliver.Agent{sre, {Handle: "dev"}}, "", "acme/api of sre, acme/web of sre", false},
		"one nobody finished":          {three, []deliver.Agent{sre, dev, ops}, "", "acme/api of sre, acme/app of dev, acme/web of sre and dev", true},
		"one that is off":              {strings.Replace(bothOn, "true", "false", 1), []deliver.Agent{sre, dev}, "", "acme/app of dev, Acme/Web of dev", true},
		"one nobody let in yet":        {bothOn, []deliver.Agent{sre, {Handle: "dev", IDs: []string{"acct-dev"}}}, "", "acme/api of sre, acme/web of sre", true},
		"one turned off there":         {bothOn, []deliver.Agent{sre, {Handle: "dev", IDs: []string{"acct-dev"}, Lost: true}}, "", "acme/api of sre, acme/web of sre", false},
		"nobody there":                 {bothOn, nil, "", "", true},
		"nobody whose account is read": {bothOn, []deliver.Agent{{Handle: "sre"}}, "", "", false},
	} {
		h, _ := forgeAnswering(t, c.roles, func() ([]deliver.Agent, bool) { return c.agents, true }, func(agent, _ string) (any, error) {
			if agent == c.refuses {
				return refusal("The token has ended.", ""), nil
			}
			rows := []ask.CodeRepository{}
			for _, path := range covers[agent] {
				rows = append(rows, ask.CodeRepository{Path: path, Branch: "main"})
			}
			return ask.CodeRepositoriesAnswer{Repositories: rows}, nil
		})
		all, whole, err := h.Covered(t.Context())
		var got []string
		for _, r := range all {
			got = append(got, r.Path+" of "+strings.Join(r.Agents, " and "))
		}
		if err != nil || strings.Join(got, ", ") != c.want || whole != c.whole {
			t.Errorf("%s: they cover %q, whole: %v (%v)", name, got, whole, err)
		}
	}
	h, _ := forgeAnswering(t, bothOn, func() ([]deliver.Agent, bool) { return nil, false }, nil)
	if all, whole, err := h.Covered(t.Context()); err == nil || whole {
		t.Errorf("before anybody's account is read they cover %+v, whole: %v (%v)", all, whole, err)
	}
	h, _ = forgeAnswering(t, bothOn, both, func(string, string) (any, error) { return refusal("The token has ended.", ""), nil })
	if all, whole, err := h.Covered(t.Context()); err == nil || whole {
		t.Errorf("where nobody gets an answer they cover %+v, whole: %v (%v)", all, whole, err)
	}
}

// A REPOSITORY'S FILES AND ITS MIRROR MEET ON ONE ENTRY OF THE ATLAS, whose key is what its
// address comes down to for both.
func TestTheAtlasKnowsARepositoryByItsAddress(t *testing.T) {
	t.Parallel()
	h, _ := forgeAnswering(t, bothOn, both, nil)
	for path, want := range map[string]string{"Acme/Web": "forge.example.com/acme/web", "acme/platform/api": "forge.example.com/acme/platform/api"} {
		if got, err := h.AtlasKey(path); err != nil || got != want {
			t.Errorf("%s is %q (%v), want %q", path, got, err, want)
		}
	}
}

// A COMPANY WITHOUT AN AGENT THERE CAN READ NOTHING, which is no answer and no fault.
func TestWithNobodyToAskNothingIsReached(t *testing.T) {
	t.Parallel()
	h, asked := forgeAnswering(t, bothOn, func() ([]deliver.Agent, bool) { return nil, true },
		func(string, string) (any, error) { return closedChange, nil })
	_, read := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{})
	_, listed := h.Repositories(t.Context())
	for what, err := range map[string]error{"reading": read, "listing": listed} {
		if !errors.Is(err, codehost.ErrUnreached) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := asked(); got != "" {
		t.Errorf("%q asked", got)
	}
}

// WHAT AN AGENT REPORTS COUNTS FOR NOTHING, and hides nothing: what another account said of
// the same check before is still its newest word. A rule can require a check only where the
// host names who reported it, so no other is offered.
func TestWhatAnAgentReportsHidesNobodysWord(t *testing.T) {
	t.Parallel()
	report := func(name, by, account string, result codehost.Result) ask.CodeReport {
		return ask.CodeReport{Report: codehost.Report{Name: name, By: by, Result: result}, Account: account}
	}
	h := forgeAt(t, bothOn, asktest.Program{"code_checks": func(context.Context, asktest.Question) (any, error) {
		return ask.CodeChecksAnswer{Required: []codehost.Required{{Name: "build", By: "ci"}}, Unsaid: true, Reports: []ask.CodeReport{
			report("build", "ci", "Acct-Sre", codehost.Passed), report("build", "ci", "acct-ci", codehost.Failed),
			report("build", "ci", "acct-ci", codehost.Passed), report("docs", "", "", codehost.Passed),
		}}, nil
	}}, func(http.ResponseWriter, *http.Request) {}, both)
	r := codehost.Repository{Host: h.Host(), Path: "acme/web"}
	got, err := h.Checks(t.Context(), "dev", r, "main", codehosttest.Head, false)
	if want := (codehost.Checks{Required: []codehost.Required{{Name: "build", By: "ci"}}, Unsaid: true, Reports: []codehost.Report{
		{Name: "build", By: "ci", Result: codehost.Failed}, {Name: "docs", Result: codehost.Passed}}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the checks are %+v (%v), want %+v", got, err, want)
	}
	if names, err := h.CheckNames(t.Context(), r, "main"); err != nil || !slices.Equal(names, []string{"build"}) {
		t.Errorf("a rule can require %q (%v)", names, err)
	}
}

// A COMMIT IS LOOKED FOR IN WHAT WAS ASKED ABOUT: another commit's history, or a branch's.
func TestACommitIsLookedForWhereItWasAskedAbout(t *testing.T) {
	t.Parallel()
	type question struct{ Repository, Ancestor, Commit, Branch string }
	var asked question
	h := forgeAt(t, bothOn, asktest.Program{"code_contains": func(_ context.Context, q asktest.Question) (any, error) {
		asked = question{}
		return map[string]bool{"contains": true}, q.Into(&asked)
	}}, func(http.ResponseWriter, *http.Request) {}, both)
	r := codehost.Repository{Host: h.Host(), Path: "acme/web"}
	if _, err := h.Contains(t.Context(), "sre", r, codehosttest.Head, codehosttest.Base); err != nil ||
		asked != (question{"acme/web", codehosttest.Base, codehosttest.Head, ""}) {
		t.Errorf("of a commit it asks %+v (%v)", asked, err)
	}
	if _, err := h.OnBranch(t.Context(), "sre", r, "main", codehosttest.Base); err != nil || asked != (question{"acme/web", codehosttest.Base, "", "main"}) {
		t.Errorf("of a branch it asks %+v (%v)", asked, err)
	}
}

// A HOST TELLS OF A CHANGE'S END ONLY WHERE THE FILE SAYS WHICH EVENT DOES: where none does,
// nobody waits for a delivery that never comes.
func TestAHostTellsWhereItsFileSaysSo(t *testing.T) {
	t.Parallel()
	const merged, closed = "      tells: {change: {address: change.url, state: merged, at: change.ended_at}}\n",
		"      tells: {change: {address: change.url, state: closed}}\n"
	quiet := moduletest.Forge
	for _, tells := range []string{merged, closed} {
		if strings.Count(quiet, tells) != 1 {
			t.Fatalf("the made-up forge does not have %q once", tells)
		}
		quiet = strings.Replace(quiet, tells, "      for: {mention: change.id, as: \"@{account}\"}\n      by: writer\n      about: change.id\n", 1)
	}
	for file, want := range map[string]bool{moduletest.Forge: true, quiet: false} {
		host := forgeOf(t, file, bothOn, asktest.Program{}, func(http.ResponseWriter, *http.Request) {}, both).Host()
		if host.Tells != want {
			t.Errorf("it tells: %v, want %v", host.Tells, want)
		}
	}
}

// WHAT AN APP SAYS TO A NO IS PASSED ON WITH IT, and what its program has somebody do about
// it, as a sentence that another goes behind.
func TestANoIsToldInTheAppsWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ said, remedy, wantSaid, wantRemedy string }{
		{"There is no such project.", "Invite {it} to the project.", "There is no such project", "Invite {it} to the project"},
		{"There is no such project", "", "There is no such project", "Look at Acme Forge"},
	} {
		h, _ := forgeAnswering(t, bothOn, both, func(string, string) (any, error) { return refusal(c.said, c.remedy), nil })
		for _, agent := range []string{"sre", ""} {
			_, err := h.Read(t.Context(), agent, of(h, "acme/web"), codehost.Want{})
			no, ok := errors.AsType[*codehost.Forbidden](err)
			if !ok || no.Said != c.wantSaid || no.Remedy != c.wantRemedy || errors.Is(err, codehost.ErrUnreached) != (agent == "") {
				t.Errorf("asked as %q: %+v (%v)", agent, no, err)
			}
		}
	}
	// WHO COVERS THE REPOSITORY AND LACKS SOMETHING IS TOLD OF, and not whoever has nothing there.
	h, _ := forgeAnswering(t, bothOn, both, func(agent, _ string) (any, error) {
		if agent == "sre" {
			return refusal("There is no such project.", ""), nil
		}
		return refusal("The token may not read changes.", "Give it the scope read_api."), nil
	})
	_, err := h.Read(t.Context(), "", of(h, "acme/web"), codehost.Want{})
	if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Said != "The token may not read changes" || no.Remedy != "Give it the scope read_api" {
		t.Errorf("of two that may not it says %+v (%v)", no, err)
	}
}

// A DELIVERY SETTLES A CHANGE AS THE FILE SAYS, by its page, at the time it names or else
// the delivery's own. One that tells of anything else settles nothing.
func TestADeliverySettlesAChange(t *testing.T) {
	t.Parallel()
	h := forgeAt(t, bothOn, asktest.Program{}, func(http.ResponseWriter, *http.Request) {}, both)
	const change = `"change":{"url":"https://forge.example.com/acme/web/changes/41","id":41,"ended_at":"2026-03-06T09:00:00Z"}`
	merged := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	for body, want := range map[string]codehost.Settled{
		`{"id":"1","type":"merged","sent_at":"2026-03-06T10:00:00Z",` + change + `}`:   {Address: "https://forge.example.com/acme/web/changes/41", State: codehost.Merged, At: merged},
		`{"id":"2","type":"closed","sent_at":"2026-03-06T10:00:00Z",` + change + `}`:   {Address: "https://forge.example.com/acme/web/changes/41", State: codehost.Closed, At: merged.Add(time.Hour)},
		`{"id":"3","type":"comment","text":"@acct-dev","writer":"ada",` + change + `}`: {},
		`{"id":"4","type":"merged"}`: {},
		`{"id":"5","type":`:          {},
	} {
		got, ok := h.Settled(types.RawWebhook{BodyRaw: []byte(body)})
		if ok != (want.Address != "") || ok && got != want {
			t.Errorf("%s\nsettles %+v (%v), want %+v", body, got, ok, want)
		}
	}
}
