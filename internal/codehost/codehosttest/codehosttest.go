// Package codehosttest holds every code host to what a [codehost.Service] is: whose account
// is asked, what a refusal of the host's means to the engine, and whose word on a check
// counts. How a host is asked is its implementation's own to test.
package codehosttest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/codehost"
)

// The commits there: Head is the newest of the change, and Base the one that main moves to
// when it is merged.
const (
	Head = "1111111111111111111111111111111111111111"
	Base = "abababababababababababababababababababab"
)

// Answer is what the host has for an account that asks about acme/web.
type Answer string

const (
	// Hidden is that there is no such repository, as far as this account is told.
	Hidden Answer = "hidden"

	// Covered is whatever the case has.
	Covered Answer = "covered"

	// Limited is that the account has asked too often.
	Limited Answer = "limited"
)

// Merge is what becomes of a merge.
type Merge string

const (
	// Made is one that is made, and moves main to [Base].
	Made Merge = "made"

	// Moved is one of a change whose head is another by now.
	Moved Merge = "moved"

	// Held is one that the host does not make as the change stands.
	Held Merge = "held"

	// Forbidden is one that this account may not make.
	Forbidden Merge = "forbidden"
)

// Report is one report of a check on [Head]. By is the handle of the agent who made it, or
// the name of somebody else who reports there: ci or lints.
type Report struct {
	Name   string
	By     string
	Result codehost.Result
}

// At is what stands at a made-up host, where the company's code is under acme and its
// agents sre and dev have an account each. It has the repository acme/web, whose branch is
// main and whose change 41 goes into it.
type At struct {
	// Sre and Dev are what each one's account is answered about acme/web.
	Sre, Dev Answer

	// Author is who opened the change: an agent by the handle, or writer.
	Author string

	// Required are the checks main requires, of anybody. Reports are the newest first, and
	// none may read them where Unread.
	Required []string
	Reports  []Report
	Unread   bool

	// Holds is that [Head] holds [Base].
	Holds bool

	Merge Merge

	// Lists are the repositories each agent's account covers.
	Lists map[string][]codehost.Listed

	mu    sync.Mutex
	asked []string
}

// As is what the host has for agent's account, which it keeps that it asked.
func (a *At) As(agent string) Answer {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.asked) == 0 || a.asked[len(a.asked)-1] != agent {
		a.asked = append(a.asked, agent)
	}
	return map[string]Answer{"sre": a.Sre, "dev": a.Dev}[agent]
}

// whoAsked are the agents whose accounts asked since the last time, in order, one who
// asked several things in a row once.
func (a *At) whoAsked() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := strings.Join(a.asked, " ")
	a.asked = nil
	return asked
}

// Host is an implementation, at a made-up host.
type Host struct {
	codehost.Service

	// Page is the address of acme/web.
	Page string
}

// Open is an implementation at a host where at stands.
type Open func(t *testing.T, at *At) Host

// Run holds what open answers to the contract.
func Run(t *testing.T, open Open) {
	t.Run("an address is what it names", func(t *testing.T) { t.Parallel(); addresses(t, open) })
	t.Run("an agent is asked as itself", func(t *testing.T) { t.Parallel(); asItself(t, open) })
	t.Run("anybody who can is asked", func(t *testing.T) { t.Parallel(); anybody(t, open) })
	t.Run("a limit is waited for", func(t *testing.T) { t.Parallel(); limits(t, open) })
	t.Run("a merge says why it was not made", func(t *testing.T) { t.Parallel(); merges(t, open) })
	t.Run("an agent's report counts for nothing", func(t *testing.T) { t.Parallel(); reports(t, open) })
	t.Run("a rule is offered what it can require", func(t *testing.T) { t.Parallel(); checkNames(t, open) })
	t.Run("a commit is held where the host says so", func(t *testing.T) { t.Parallel(); holds(t, open) })
	t.Run("the repositories are every agent's", func(t *testing.T) { t.Parallel(); repositories(t, open) })
}

// at is a host with at, and acme/web there.
func (o Open) at(t *testing.T, at *At) (Host, codehost.Repository) {
	t.Helper()
	h := o(t, at)
	web, ok := h.Repository(h.Page)
	if !ok || web.Path != "acme/web" || web.Host != h.Host() {
		t.Fatalf("%s is %+v (%v), and not acme/web", h.Page, web, ok)
	}
	return h, web
}

// AN ADDRESS IS READ ONLY AS THE HOST WRITES ITS OWN, and a change is one name however it
// was written: a link in a chat, a task's and a delivery's have to be the same change.
func addresses(t *testing.T, open Open) {
	h, web := open.at(t, &At{})
	if !web.Under(h.Owners()) {
		t.Errorf("acme/web is under none of the company's owners %q", h.Owners())
	}
	change := h.ChangeOf(web, 41)
	if change.Repository != web || change.Number != 41 || change.Name == "" || change.Address == "" {
		t.Errorf("change 41 is %+v", change)
	}
	if again, ok := h.Change(change.Address); !ok || again != change {
		t.Errorf("%s is %+v (%v), want %+v", change.Address, again, ok, change)
	}
	if home, ok := h.Repository(change.RepositoryPage); !ok || home != web {
		t.Errorf("change 41 is in the repository at %q, which is %+v (%v)", change.RepositoryPage, home, ok)
	}
	shouted := h.ChangeOf(codehost.Repository{Host: web.Host, Path: "Acme/WEB"}, 41)
	if shouted.Ref() != change.Ref() {
		t.Errorf("Acme/WEB's change 41 is kept as %s, and acme/web's as %s", shouted.Ref(), change.Ref())
	}
	if below, ok := h.Change(change.Address + "/files"); !ok || below != change {
		t.Errorf("a page below the change is %+v (%v)", below, ok)
	}
	for what, address := range map[string]string{"the repository's page": h.Page, "another host's": "https://elsewhere.example.net/acme/web/pull/41",
		"nothing": ""} {
		if c, ok := h.Change(address); ok {
			t.Errorf("%s is the change %+v", what, c)
		}
	}
	for what, address := range map[string]string{"a change's page": change.Address, "another host's": "https://elsewhere.example.net/acme/web",
		"nothing": ""} {
		if r, ok := h.Repository(address); ok {
			t.Errorf("%s is the repository %+v", what, r)
		}
	}
}

// WHAT NAMES AN AGENT IS ASKED AS THAT AGENT'S ACCOUNT and no other stands in for it, since
// a merge is decided on what the agent may see. What names nobody is asked as the first who
// can. Whoever acted there and is one of the agents is told as one.
func asItself(t *testing.T, open Open) {
	for name, c := range map[string]struct {
		agent string
		reads bool
		asked string
	}{
		"one who covers it":      {"dev", true, "dev"},
		"one who doesn't":        {"sre", false, "sre"},
		"nobody named":           {"", true, "sre dev"},
		"one without an account": {"ghost", false, ""},
	} {
		at := &At{Sre: Hidden, Dev: Covered, Author: "dev"}
		h, web := open.at(t, at)
		facts, err := h.Read(t.Context(), c.agent, h.ChangeOf(web, 41), codehost.Want{})
		if c.reads != (err == nil) {
			t.Errorf("%s reads %+v (%v)", name, facts, err)
		}
		if asked := at.whoAsked(); asked != c.asked {
			t.Errorf("%s: %q asked, want %q", name, asked, c.asked)
		}
		if !c.reads || err != nil {
			continue
		}
		if facts.State != codehost.Open || facts.Head != Head || facts.Base != "main" || facts.Title == "" {
			t.Errorf("%s reads %+v", name, facts)
		}
		if handle, ok := h.Agent(facts.Author); !ok || handle != "dev" {
			t.Errorf("%s: the author %q is the agent %q (%v)", name, facts.Author, handle, ok)
		}
	}
	at := &At{Sre: Covered, Author: "writer"}
	h, web := open.at(t, at)
	facts, err := h.Read(t.Context(), "sre", h.ChangeOf(web, 41), codehost.Want{})
	if handle, ok := h.Agent(facts.Author); err != nil || facts.Author == "" || ok {
		t.Errorf("%q, who is nobody's account, is the agent %q (%v)", facts.Author, handle, err)
	}
}

// what asks for anything of acme/web that no agent is named for.
func (h Host) asksAnybody(ctx context.Context, web codehost.Repository) map[string]error {
	out := map[string]error{}
	_, out["reading the change"] = h.Read(ctx, "", h.ChangeOf(web, 41), codehost.Want{})
	_, _, out["the branches"] = h.Branches(ctx, web)
	_, out["the checks to require"] = h.CheckNames(ctx, web, "main")
	return out
}

// A REPOSITORY THAT NO AGENT COVERS IS TOLD FROM ONE NOBODY KNOWS OF YET: an account at its
// limit may be the one that covers it, so where no other does, the host asks to wait.
func anybody(t *testing.T, open Open) {
	for name, c := range map[string]struct {
		sre, dev Answer
		want     error
	}{
		"the last one covers it":                 {Hidden, Covered, nil},
		"none covers it":                         {Hidden, Hidden, codehost.ErrUnreached},
		"the first is at its limit":              {Limited, Hidden, codehost.ErrWait},
		"the last is at its limit":               {Hidden, Limited, codehost.ErrWait},
		"one is at its limit, another covers it": {Limited, Covered, nil},
	} {
		h, web := open.at(t, &At{Sre: c.sre, Dev: c.dev, Author: "writer"})
		for what, err := range h.asksAnybody(t.Context(), web) {
			if !errors.Is(err, c.want) {
				t.Errorf("where %s, %s answers %v, want %v", name, what, err, c.want)
			}
		}
	}
}

// AN AGENT AT ITS LIMIT IS WAITED FOR, whatever was asked as it.
func limits(t *testing.T, open Open) {
	at := &At{Sre: Limited, Dev: Covered, Required: []string{"test"}, Merge: Made}
	h, web := open.at(t, at)
	ctx, out := t.Context(), map[string]error{}
	_, out["reading a change"] = h.Read(ctx, "sre", h.ChangeOf(web, 41), codehost.Want{})
	_, out["what main requires"] = h.Checks(ctx, "sre", web, "main", Head, true)
	_, out["whether a commit holds another"] = h.Contains(ctx, "sre", web, Head, Base)
	_, out["whether main does"] = h.OnBranch(ctx, "sre", web, "main", Base)
	_, out["merging"] = h.Merge(ctx, "sre", h.ChangeOf(web, 41), Head, codehost.MethodMerge)
	for what, err := range out {
		if !errors.Is(err, codehost.ErrWait) {
			t.Errorf("%s answers %v, want that the host asks to wait", what, err)
		}
	}
	if asked := at.whoAsked(); asked != "sre" {
		t.Errorf("%q asked, and only sre may", asked)
	}
}

// A MERGE SAYS WHY IT WAS NOT MADE in the three ways a person acts on: ask again about the
// new head, repair what holds it, or give the account more. It is made as the agent who may.
func merges(t *testing.T, open Open) {
	merge := func(at *At) (string, error) {
		h, web := open.at(t, at)
		return h.Merge(t.Context(), "sre", h.ChangeOf(web, 41), Head, codehost.MethodSquash)
	}
	for how, want := range map[Merge]error{Made: nil, Moved: codehost.ErrMoved, Held: codehost.ErrHeld} {
		at := &At{Sre: Covered, Dev: Covered, Merge: how}
		commit, err := merge(at)
		if !errors.Is(err, want) || (commit == Base) != (how == Made) {
			t.Errorf("one that is %s answers %q, %v", how, commit, err)
		}
		if asked := at.whoAsked(); asked != "sre" {
			t.Errorf("one that is %s is asked for as %q", how, asked)
		}
	}
	at := &At{Sre: Covered, Dev: Covered, Merge: Forbidden}
	_, err := merge(at)
	if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Remedy == "" || strings.HasSuffix(no.Remedy, ".") {
		t.Errorf("one that the account may not make answers %v", err)
	}
	if asked := at.whoAsked(); asked != "sre" {
		t.Errorf("one that the account may not make is asked for as %q", asked)
	}
	if _, err := merge(&At{Sre: Hidden, Dev: Covered, Merge: Made}); err == nil {
		t.Error("a change that the agent can't see was merged")
	}
}

// AN AGENT NEVER REPORTS ITS OWN CHANGE AS PASSING: its report counts for nothing, and hides
// nobody else's. Of each other reporter's the newest counts, however another's differs.
func reports(t *testing.T, open Open) {
	const passed, failed = codehost.Passed, codehost.Failed
	for name, c := range map[string]struct {
		reports []Report
		want    codehost.Standing
	}{
		"an agent's alone":              {[]Report{{"test", "dev", passed}}, codehost.CheckMissing},
		"an agent's after ci's":         {[]Report{{"test", "dev", passed}, {"test", "ci", failed}}, codehost.CheckFailed},
		"the asking agent's own":        {[]Report{{"test", "sre", passed}}, codehost.CheckMissing},
		"ci's":                          {[]Report{{"test", "ci", passed}}, codehost.CheckPassed},
		"ci's, run again":               {[]Report{{"test", "ci", passed}, {"test", "ci", failed}}, codehost.CheckPassed},
		"another's, who says otherwise": {[]Report{{"test", "ci", passed}, {"test", "lints", failed}}, codehost.CheckFailed},
		"nobody's":                      {nil, codehost.CheckMissing},
		"of another check":              {[]Report{{"lint", "ci", passed}}, codehost.CheckMissing},
	} {
		h, web := open.at(t, &At{Sre: Covered, Required: []string{"test"}, Reports: c.reports})
		checks, err := h.Checks(t.Context(), "sre", web, "main", Head, false)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := checks.Judge(nil); len(got) != 1 || got[0].Name != "test" || got[0].Standing != c.want {
			t.Errorf("%s: it stands as %+v, want test %s", name, got, c.want)
		}
	}
	h, web := open.at(t, &At{Sre: Covered, Reports: []Report{{"test", "ci", passed}}})
	checks, err := h.Checks(t.Context(), "sre", web, "main", Head, true)
	if got := checks.Judge([]string{"test"}); err != nil || len(got) != 1 || got[0].Standing != codehost.CheckPassed {
		t.Errorf("a check that only the company requires stands as %+v (%v)", got, err)
	}
	h, web = open.at(t, &At{Sre: Covered, Required: []string{"test"}, Unread: true})
	checks, err = h.Checks(t.Context(), "sre", web, "main", Head, false)
	if got := checks.Judge(nil); err != nil || len(got) != 1 || got[0].Standing != codehost.CheckUnread || len(got[0].Unread) == 0 {
		t.Errorf("a check whose reports the account may not read stands as %+v (%v)", got, err)
	}
}

// A RULE IS OFFERED THE CHECKS IT CAN REQUIRE: each once, and none that an agent alone
// reported. Where the reports can't be read, what an account is missing is said, whoever
// else is asked and does not cover the repository.
func checkNames(t *testing.T, open Open) {
	const passed = codehost.Passed
	h, web := open.at(t, &At{Sre: Covered, Reports: []Report{{"unit", "ci", passed}, {"lint", "lints", passed},
		{"unit", "lints", passed}, {"looks fine", "dev", passed}}})
	if names, err := h.CheckNames(t.Context(), web, "main"); err != nil || !slices.Equal(names, []string{"lint", "unit"}) {
		t.Errorf("a rule is offered %q (%v)", names, err)
	}
	for who, at := range map[string]*At{"the first": {Sre: Covered, Unread: true}, "the last": {Dev: Covered, Unread: true}} {
		h, web = open.at(t, at)
		names, err := h.CheckNames(t.Context(), web, "main")
		if no, ok := errors.AsType[*codehost.Forbidden](err); !ok || no.Remedy == "" || strings.HasSuffix(no.Remedy, ".") {
			t.Errorf("where only %s asked covers it, and may not read the reports, it is offered %q (%v)", who, names, err)
		}
	}
}

// A DEPLOYMENT RESTS ON WHAT IS MERGED, so whether a commit is in another or on a branch is
// the host's word.
func holds(t *testing.T, open Open) {
	for _, want := range []bool{true, false} {
		h, web := open.at(t, &At{Sre: Covered, Holds: want})
		if held, err := h.Contains(t.Context(), "sre", web, Head, Base); err != nil || held != want {
			t.Errorf("a commit that holds another (%v) is said to: %v (%v)", want, held, err)
		}
		if held, err := h.OnBranch(t.Context(), "sre", web, "main", Base); err != nil || held != want {
			t.Errorf("a branch that holds a commit (%v) is said to: %v (%v)", want, held, err)
		}
	}
}

// THE REPOSITORIES ARE EVERY AGENT'S, each once whatever its case, in order. An account that
// can't be asked takes nothing away from the others'.
func repositories(t *testing.T, open Open) {
	api, web, docs := codehost.Listed{Path: "acme/api", Branch: "main"}, codehost.Listed{Path: "acme/web", Branch: "main"},
		codehost.Listed{Path: "acme/docs", Branch: "trunk", Archived: true}
	for name, c := range map[string]struct {
		sre, dev Answer
		want     []codehost.Listed
	}{
		"both":                      {Covered, Covered, []codehost.Listed{api, docs, web}},
		"one is at its limit":       {Limited, Covered, []codehost.Listed{api, web}},
		"the other is at its limit": {Covered, Limited, []codehost.Listed{docs, web}},
	} {
		h, _ := open.at(t, &At{Sre: c.sre, Dev: c.dev, Lists: map[string][]codehost.Listed{"sre": {web, docs},
			"dev": {{Path: "acme/web", Branch: "main"}, api}}})
		if got, err := h.Repositories(t.Context()); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: they are %+v (%v), want %+v", name, got, err, c.want)
		}
	}
	h, _ := open.at(t, &At{Sre: Limited, Dev: Limited})
	if got, err := h.Repositories(t.Context()); !errors.Is(err, codehost.ErrWait) {
		t.Errorf("with every account at its limit they are %+v (%v)", got, err)
	}
}
