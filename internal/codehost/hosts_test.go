package codehost_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
)

// fake is a code host at https://<at>, whose changes are at /<path>/changes/<number>, and
// says who asked it for what.
type fake struct {
	connection, at string
	owners         []string
	agents         map[string]string
	facts          codehost.Facts
	checks         codehost.Checks
	listed         []codehost.Listed
	err            error
	asked          []string
}

// forge is the company's host in most cases, with its code under acme and acme-labs.
func forge() *fake {
	return &fake{connection: "forge", at: "forge.example.com", owners: []string{"acme", "Acme-Labs/tools"}}
}

func (f *fake) ask(agent, what string) error {
	f.asked = append(f.asked, strings.TrimSpace(agent+" "+what))
	return f.err
}

func (f *fake) Host() codehost.Host {
	return codehost.Host{Connection: f.connection, Title: "Forge", Noun: "merge request"}
}

func (f *fake) Owners() []string { return f.owners }

func (f *fake) Agent(account string) (string, bool) {
	handle, ok := f.agents[account]
	return handle, ok
}

func (f *fake) Repository(address string) (codehost.Repository, bool) {
	path, ok := strings.CutPrefix(address, "https://"+f.at+"/")
	return codehost.Repository{Host: f.Host(), Path: path}, ok && !strings.Contains(path, "/changes/")
}

func (f *fake) Change(address string) (codehost.Change, bool) {
	page, ok := strings.CutPrefix(address, "https://"+f.at+"/")
	path, number, found := strings.Cut(page, "/changes/")
	n, err := strconv.Atoi(number)
	if !ok || !found || err != nil {
		return codehost.Change{}, false
	}
	return f.ChangeOf(codehost.Repository{Host: f.Host(), Path: path}, n), true
}

func (f *fake) ChangeOf(r codehost.Repository, number int) codehost.Change {
	return codehost.Change{Repository: r, Number: number, Name: r.Path + "!" + strconv.Itoa(number),
		Address: "https://" + f.at + "/" + r.Path + "/changes/" + strconv.Itoa(number)}
}

func (f *fake) Settled(w types.RawWebhook) (codehost.Settled, bool) {
	return codehost.Settled{Address: string(w.BodyRaw), State: codehost.Merged}, len(w.BodyRaw) > 0
}

func (f *fake) Read(_ context.Context, agent string, change codehost.Change, _ codehost.Want) (codehost.Facts, error) {
	return f.facts, f.ask(agent, "reads "+change.Name)
}

func (f *fake) Checks(_ context.Context, agent string, r codehost.Repository, branch, _ string, declared bool) (
	codehost.Checks, error) {
	return f.checks, f.ask(agent, "reads the checks of "+r.Path+" at "+branch+", declared "+strconv.FormatBool(declared))
}

func (f *fake) Contains(_ context.Context, agent string, r codehost.Repository, _, _ string) (bool, error) {
	return true, f.ask(agent, "compares in "+r.Path)
}

func (f *fake) OnBranch(_ context.Context, agent string, r codehost.Repository, branch, _ string) (bool, error) {
	return true, f.ask(agent, "looks on "+r.Path+" "+branch)
}

func (f *fake) Merge(_ context.Context, agent string, change codehost.Change, head, method string) (string, error) {
	return "merged", f.ask(agent, "merges "+change.Name+" at "+head+" by "+method)
}

func (f *fake) Repositories(context.Context) ([]codehost.Listed, error) {
	return slices.Clone(f.listed), f.ask("", "lists")
}

func (f *fake) Branches(_ context.Context, r codehost.Repository) ([]string, bool, error) {
	return []string{"main"}, true, f.ask("", "lists the branches of "+r.Path)
}

func (f *fake) CheckNames(_ context.Context, r codehost.Repository, branch string) ([]string, error) {
	return []string{"ci"}, f.ask("", "lists the checks of "+r.Path+" at "+branch)
}

// hostsOf are the company's hosts, services.
func hostsOf(services ...codehost.Service) *codehost.Hosts {
	h := &codehost.Hosts{}
	for _, s := range services {
		h.Wire(s)
	}
	return h
}

// every asks h for everything that names a repository, r's change 7 where it names one,
// and is what each answered.
func every(t *testing.T, h *codehost.Hosts, r codehost.Repository) map[string]error {
	t.Helper()
	ctx, change := t.Context(), h.ChangeOf(r, 7)
	out := map[string]error{}
	_, out["Read"] = h.Read(ctx, "sre", change, codehost.Want{})
	_, out["Preview"] = h.Preview(ctx, change)
	_, out["Checks"] = h.Checks(ctx, "sre", r, "main", "c0", nil)
	_, out["Contains"] = h.Contains(ctx, "sre", r, "c0", "c1")
	_, out["OnBranch"] = h.OnBranch(ctx, "sre", r, "main", "c0")
	_, out["Merge"] = h.Merge(ctx, "sre", change, "c0", codehost.MethodMerge)
	_, _, out["Branches"] = h.Branches(ctx, r)
	_, out["CheckNames"] = h.CheckNames(ctx, r, "main")
	return out
}

// NOTHING IS READ OR MERGED OUTSIDE THE COMPANY'S OWNERS: the host is not even asked,
// whatever asks and however the repository came to be named. Under them it is, as the
// agent named and nobody else.
//
// Mutation: leave the owners out of one of the ways, and the company's accounts read
// somebody else's code there.
func TestNothingIsReadOutsideTheCompanysOwners(t *testing.T) {
	t.Parallel()
	f := forge()
	h := hostsOf(f)
	for _, path := range []string{"other/web", "acme", "acme-labs/web", "acmes/web", ""} {
		for way, err := range every(t, h, codehost.Repository{Host: f.Host(), Path: path}) {
			if !errors.Is(err, codehost.ErrOutside) {
				t.Errorf("%s of %q answered %v, want it outside the company", way, path, err)
			}
		}
	}
	if len(f.asked) != 0 {
		t.Fatalf("the host was asked: %v", f.asked)
	}
	for _, path := range []string{"Acme/Web", "acme-labs/tools/lint"} {
		f.asked = nil
		for way, err := range every(t, h, codehost.Repository{Host: f.Host(), Path: path}) {
			if err != nil {
				t.Errorf("%s of %s answered %v", way, path, err)
			}
		}
		want := []string{"sre reads " + path + "!7", "reads " + path + "!7",
			"sre reads the checks of " + path + " at main, declared false", "sre compares in " + path,
			"sre looks on " + path + " main", "sre merges " + path + "!7 at c0 by merge",
			"lists the branches of " + path, "lists the checks of " + path + " at main"}
		if !slices.Equal(f.asked, want) {
			t.Errorf("the host was asked\n%q, want\n%q", f.asked, want)
		}
	}
}

// A REPOSITORY NAMED BY ITS WHOLE PATH IS THE COMPANY'S, and nothing beside it: a company
// names one project of a group that is somebody else's. The owner of all, `acme`, is no
// repository for that.
//
// Mutation: compare the path of a repository with the owners' groups alone, and the
// company's own project is refused as somebody else's.
func TestARepositoryNamedByItsWholePathIsTheCompanys(t *testing.T) {
	t.Parallel()
	owners := []string{"acme", " Other/Tools/Pump "}
	for path, want := range map[string]bool{
		"other/tools/pump": true, "Other/tools/PUMP": true, "acme/apps/web": true,
		"other/tools/hose": false, "other/tools/pumps": false, "other/tools": false, "tools/pump": false,
		"acme": false, "": false,
	} {
		if got := (codehost.Repository{Path: path}).Under(owners); got != want {
			t.Errorf("%q is the company's: %v, want %v", path, got, want)
		}
	}
}

// A COMPANY WITHOUT THE HOST SAYS SO, before it connected one and after it took it away,
// which a form reads as nothing to look at rather than as a host that failed.
func TestACompanyWithoutTheHostSaysSo(t *testing.T) {
	t.Parallel()
	f := forge()
	h := &codehost.Hosts{}
	gone := func(when string) {
		for way, err := range every(t, h, codehost.Repository{Host: f.Host(), Path: "acme/web"}) {
			if !errors.Is(err, codehost.ErrNone) {
				t.Errorf("%s: %s answered %v", when, way, err)
			}
		}
		if _, err := h.RepositoryAt("acme/web"); !errors.Is(err, codehost.ErrNone) {
			t.Errorf("%s: a rule's repository answered %v", when, err)
		}
		if h.Any() || len(h.Repositories(t.Context())) != 0 {
			t.Errorf("%s: the company has a host", when)
		}
		if _, ok := h.Change("https://forge.example.com/acme/web/changes/7"); ok {
			t.Errorf("%s: an address there is a change of the company's", when)
		}
		if _, ok := h.Settled("forge", types.RawWebhook{BodyRaw: []byte("x")}); ok {
			t.Errorf("%s: a delivery settled a change", when)
		}
	}
	gone("before")
	h.Wire(f)
	if !h.Any() {
		t.Error("the company has no host with one wired")
	}
	h.Retire("forge")
	gone("after")
}

// AN ADDRESS IS A CHANGE OF THE COMPANY'S ONLY UNDER ITS OWNERS, and a task that would
// wait on another is told whose it is and whose it may be, in the host's own words. An
// address that is no change's at a host of the company's is nothing to say anything of.
func TestATaskWaitsOnlyOnAChangeOfTheCompanys(t *testing.T) {
	t.Parallel()
	f := forge()
	h := hostsOf(f)
	for _, tc := range []struct{ address, ref, says string }{
		{"https://forge.example.com/Acme/Web/changes/7", "https://forge.example.com/acme/web/changes/7", ""},
		{"https://forge.example.com/Other/Web/changes/7", "",
			"a merge request under other, which the company's Forge does not cover"},
		{"https://forge.example.com/acme/web", "", ""},
		{"https://elsewhere.example.com/acme/web/changes/7", "", ""},
		{"ENG-12", "", ""},
	} {
		ref, refused := h.ChangeRef(tc.address)
		if ref != tc.ref || (tc.says == "") != (refused == "") || !strings.Contains(refused, tc.says) {
			t.Errorf("%s is kept as %q (%q), want %q (%q)", tc.address, ref, refused, tc.ref, tc.says)
		}
		if change, ok := h.Change(tc.address); ok != (tc.ref != "") || ok && change.Ref() != tc.ref {
			t.Errorf("%s is the change %+v (%v)", tc.address, change, ok)
		}
	}
	if _, refused := h.ChangeRef("https://forge.example.com/other/web/changes/7"); !strings.Contains(refused, "acme") {
		t.Errorf("the refusal %q doesn't name the owners that a task may wait under", refused)
	}
	f.owners = nil
	if _, refused := h.ChangeRef("https://forge.example.com/acme/web/changes/7"); !strings.Contains(refused, "names no organization") {
		t.Errorf("without an owner of its own the company is told %q", refused)
	}
}

// TWO CONNECTIONS TO ONE HOST ARE TWO ACCOUNTS THERE, and a repository belongs to the one
// that covers it, by its address and by its path alone.
func TestARepositoryBelongsToTheConnectionThatCoversIt(t *testing.T) {
	t.Parallel()
	first, second := forge(), forge()
	second.connection, second.owners = "forge_eu", []string{"acme-eu"}
	h := hostsOf(first, second)
	change, ok := h.Change("https://forge.example.com/acme-eu/web/changes/7")
	if !ok || change.Host.Connection != "forge_eu" {
		t.Errorf("a change under acme-eu is at %+v (%v)", change.Host, ok)
	}
	if ref, refused := h.ChangeRef("https://forge.example.com/acme-eu/web/changes/7"); ref == "" || refused != "" {
		t.Errorf("a task can't wait on it: %q", refused)
	}
	if r, ok := h.Repository("https://forge.example.com/acme-eu/web"); !ok || r.Host.Connection != "forge_eu" {
		t.Errorf("the repository's page is at %+v (%v)", r.Host, ok)
	}
	if r, err := h.RepositoryAt("Acme-EU/web"); err != nil || r.Host.Connection != "forge_eu" {
		t.Errorf("the repository's path is at %+v (%v)", r.Host, err)
	}
	if _, err := h.RepositoryAt("other/web"); !errors.Is(err, codehost.ErrOutside) {
		t.Errorf("a path that neither covers answered %v", err)
	}
	if _, ok := h.Repository("https://forge.example.com/other/web"); ok {
		t.Error("a page that neither covers is a repository of the company's")
	}
}

// AN AGENT'S ACCOUNT IS THAT AGENT wherever a change names it, and anybody else is named
// as the host does. What the host handed over is left as it was.
func TestAnAgentsAccountIsNamedByItsHandle(t *testing.T) {
	t.Parallel()
	f := forge()
	f.agents = map[string]string{"sre-bot": "sre", "dev-bot": "dev"}
	f.facts = codehost.Facts{Author: "dev-bot", WaitsFor: []string{"sre-bot", "team:web"},
		Reviewed: []string{"ada", "sre-bot"}, Approved: []string{"sre-bot"}}
	h := hostsOf(f)
	change, _ := h.Change("https://forge.example.com/acme/web/changes/7")
	got, err := h.Read(t.Context(), "", change, codehost.Want{Reviews: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Author != "dev" || !slices.Equal(got.WaitsFor, []string{"sre", "team:web"}) ||
		!slices.Equal(got.Reviewed, []string{"ada", "sre"}) || !slices.Equal(got.Approved, []string{"sre"}) {
		t.Errorf("the change names %+v", got)
	}
	if f.facts.Approved[0] != "sre-bot" {
		t.Error("the host's own answer was written over")
	}
}

// WHAT A BRANCH REQUIRES IS READ OR SAID NOT TO BE, never taken for nothing, and the
// host is told whether the company declares a check there itself.
//
// Mutation: judge the checks of a branch that doesn't say what it requires, and a merge
// it blocks reads as one that requires nothing.
func TestABranchThatDoesNotSayWhatItRequiresIsNotOneThatRequiresNothing(t *testing.T) {
	t.Parallel()
	f := forge()
	f.checks = codehost.Checks{Reports: []codehost.Report{report("ci", "7", codehost.Passed)}}
	h := hostsOf(f)
	r := codehost.Repository{Host: f.Host(), Path: "acme/web"}
	got, err := h.Checks(t.Context(), "sre", r, "main", "c0", []string{"ci"})
	if err != nil || len(got) != 1 || !got[0].Declared || got[0].Standing != codehost.CheckPassed {
		t.Errorf("the declared check stands as %+v (%v)", got, err)
	}
	if want := "sre reads the checks of acme/web at main, declared true"; !slices.Equal(f.asked, []string{want}) {
		t.Errorf("the host was asked %q, want %q", f.asked, want)
	}
	f.checks.Unsaid = true
	if _, err := h.Checks(t.Context(), "sre", r, "main", "c0", []string{"ci"}); !errors.Is(err, codehost.ErrUnsaid) {
		t.Errorf("a branch that doesn't say what it requires answered %v", err)
	}
}

// THE COMPANY'S REPOSITORIES ARE THOSE UNDER ITS OWNERS AT EACH HOST, and a host that
// failed says so beside what the others answered.
func TestTheCompanysRepositoriesAreListedByHost(t *testing.T) {
	t.Parallel()
	first, second := forge(), forge()
	first.listed = []codehost.Listed{{Path: "Acme/api", Branch: "main"}, {Path: "elsewhere/tool"}}
	second.connection, second.err = "forge_eu", codehost.ErrUnreached
	got := hostsOf(second, first).Repositories(t.Context())
	if len(got) != 2 || got[0].Host.Connection != "forge" || got[0].Err != nil ||
		!slices.Equal(got[0].Repositories, []codehost.Listed{{Path: "Acme/api", Branch: "main"}}) {
		t.Errorf("the first host lists %+v", got)
	}
	if len(got) == 2 && (!errors.Is(got[1].Err, codehost.ErrUnreached) || len(got[1].Repositories) != 0) {
		t.Errorf("the host that failed lists %+v", got[1])
	}
	if all := hostsOf(second, first).Connected(); len(all) != 2 || all[0].Connection != "forge" || all[1].Connection != "forge_eu" {
		t.Errorf("the hosts are %+v", all)
	}
}

// WHAT A DELIVERY SETTLES IS ASKED OF ITS OWN HOST.
func TestADeliveryIsReadByItsOwnHost(t *testing.T) {
	t.Parallel()
	h := hostsOf(forge())
	w := types.RawWebhook{BodyRaw: []byte("https://forge.example.com/acme/web/changes/7")}
	if s, ok := h.Settled("forge", w); !ok || s.State != codehost.Merged {
		t.Errorf("its delivery settled %+v (%v)", s, ok)
	}
	if _, ok := h.Settled("mail", w); ok {
		t.Error("another source's delivery settled a change")
	}
}
