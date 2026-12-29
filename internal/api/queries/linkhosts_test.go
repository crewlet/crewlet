package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// forgeLinks are what the engine says of links to a module's code host.
func forgeLinks(context.Context) []queries.LinkHost {
	return []queries.LinkHost{{
		Kind: queries.LinkHostModule, URL: "https://forge.example.com/code",
		// Two groups, and a repository of one that the company named by itself.
		Owners: []string{"other/tools/REPOMARK", "acme/GROUPBELOWMARK", "acme"},
		App: &queries.LinkApp{Title: "Acme Forge", Logo: "<svg/>", Forms: []queries.LinkForm{
			{Address: "https://forge.example.com/code/{repository}/changes/{number}", Shown: "{repository}!{number}"},
			{Address: "https://forge.example.com/code/{repository}", Shown: "{repository}"},
		}},
	}}
}

// THE ANSWER EVERY READER GETS CARRIES HOSTS, A CODE HOST'S OWNERS, WHAT A
// MODULE SAYS OF ITS APP, AND NOTHING ELSE.
//
// `link_hosts` is everybody's because it is the least a reader needs to link a
// reference; one more field and it is a second `integrations` answer without
// the administrator's gate. So the fixture's connection holds what a reader must
// not read (a credential, the repositories), and the case fails on any of it
// reaching the wire, on any field a row's kind doesn't have, and on any kind outside
// the closed set.
func TestTheLinkHostsAnswerCarriesHostsAndNothingElse(t *testing.T) {
	t.Parallel()
	const secret = "SECRETMARK"
	cfg := attached(t, moduletest.Installed+`integrations: {desk: {settings: {key: "`+secret+"\"}}}\n",
		moduletest.Packages{moduletest.Digest: moduletest.Desk})
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company:     companySource(t, cfg),
		ModuleLinks: forgeLinks,
	}, "link_hosts", nil))

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{secret, "REPOMARK", "GROUPBELOWMARK"} {
		if strings.Contains(string(raw), mark) {
			t.Errorf("the answer every reader gets carries %q: %s", mark, raw)
		}
	}
	rows := rowsOf(t, body["hosts"])
	holdShape(t, "LinkHostsAnswer", []map[string]any{body}, false)
	holdShape(t, "LinkHost", rows, false)

	var got []string
	for _, row := range rows {
		kind, _ := row["kind"].(string)
		if len(row) != 4 {
			t.Errorf("a %s row carries %d fields, want 4: %v", kind, len(row), row)
		}
		if !queries.LinkHostKind(kind).Valid() {
			t.Errorf("a host row names kind %q, outside the closed set", kind)
		}
		line := kind + " " + row["url"].(string)
		if owners, ok := row["owners"].([]any); ok {
			for _, owner := range owners {
				line += " " + owner.(string)
			}
		}
		got = append(got, line)
	}
	want := []string{
		// As the engine says it, and its owners no further than their first part.
		"module https://forge.example.com/code acme other",
	}
	if !slices.Equal(got, want) {
		t.Errorf("hosts:\n got %q\nwant %q", got, want)
	}
}

// THE DASHBOARD KNOWS NO APP, so a connection's row says all that
// drawing a link to it takes, its forms in the order the engine has them: the
// first with a sign is where a reference with that sign goes.
func TestAModulesRowSaysHowItsAppsLinksAreDrawn(t *testing.T) {
	t.Parallel()
	cfg := company(t)
	cfg.Integrations = config.Integrations{}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, cfg), ModuleLinks: forgeLinks}, "link_hosts", nil))
	rows := rowsOf(t, body["hosts"])
	if len(rows) != 1 {
		t.Fatalf("a company with nothing but a module's code host has the hosts %v", rows)
	}
	app := asMap(t, rows[0]["app"])
	holdShape(t, "LinkApp", []map[string]any{app}, false)
	forms := rowsOf(t, app["forms"])
	holdShape(t, "LinkForm", forms, false)
	if app["title"] != "Acme Forge" || app["logo"] != "<svg/>" {
		t.Errorf("the app is %v", app)
	}
	got := make([]string, 0, len(forms))
	for _, f := range forms {
		got = append(got, f["shown"].(string)+" at "+f["address"].(string))
	}
	want := []string{
		"{repository}!{number} at https://forge.example.com/code/{repository}/changes/{number}",
		"{repository} at https://forge.example.com/code/{repository}",
	}
	if !slices.Equal(got, want) {
		t.Errorf("its links are drawn as\n%q\nwant\n%q", got, want)
	}
}

// A COMPANY WITH NO APPS ANSWERS AN EMPTY LIST, never nothing.
func TestACompanyWithNoAppsHasNoLinkHosts(t *testing.T) {
	t.Parallel()
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, company(t)), ModuleLinks: func(context.Context) []queries.LinkHost { return nil },
	}, "link_hosts", nil))
	if hosts, sent := body["hosts"].([]any); !sent || len(hosts) != 0 {
		t.Errorf("hosts = %v, want an empty list", body["hosts"])
	}
}

// THE DASHBOARD KNOWS EXACTLY THE KINDS THIS ANSWER SENDS: a kind it has not
// heard of is a host it draws no mark for, and one it declares that the
// engine never sends is a branch nothing reaches.
func TestTheDashboardKnowsExactlyTheLinkHostKinds(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Union(clientsource.Tree(t), "LinkHostKind")
	if err != nil {
		t.Fatalf("%v: this gate cannot run without the client's declaration", err)
	}
	want := make([]string, 0, len(queries.LinkHostKinds))
	for _, k := range queries.LinkHostKinds {
		want = append(want, string(k))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the dashboard's LinkHostKind is %v; the engine sends %v", got, want)
	}
}

// NOBODY ASKING IS REFUSED, AND AN UNREADABLE IDENTITY ESTATE IS A RETRY: the
// registry's two unresolved arms, held for this question on the production
// registration rather than on a stand-in, since "everybody" is the posture
// most easily read as "anybody".
func TestTheLinkHostsAreAnsweredOnlyToSomebody(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company(t))})

	_, anonymous := r.Answer(iam.WithAnonymous(t.Context()), "link_hosts", nil)
	if !errors.Is(anonymous, queries.ErrUnauthenticated) {
		t.Errorf("a caller presenting nothing was not refused as nobody: %v", anonymous)
	}
	_, unread := r.Answer(iam.WithUnresolved(t.Context(), errors.New("estate behind")), "link_hosts", nil)
	if !errors.Is(unread, queries.ErrUnavailable) || errors.Is(unread, queries.ErrUnauthorized) {
		t.Errorf("an unreadable identity estate was not a retry: %v", unread)
	}
	// A PERSON HOLDING NOTHING is somebody, and the hosts are theirs.
	nothing := iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: "jane", Kind: iam.KindPerson, Stage: iam.StageActive,
	})
	if _, err := r.Answer(nothing, "link_hosts", nil); err != nil {
		t.Errorf("a person holding no app was refused the hosts: %v", err)
	}
}
