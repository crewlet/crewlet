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
		URL: "https://forge.example.com/code",
		// Two groups, and a repository of one that the company named by itself.
		Owners: []string{"other/tools/REPOMARK", "acme/GROUPBELOWMARK", "acme"},
		App: queries.LinkApp{Title: "Acme Forge", Logo: "<svg/>", Forms: []queries.LinkForm{
			{Address: "https://forge.example.com/code/{repository}/changes/{number}", Shown: "{repository}!{number}", Change: true},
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
// reaching the wire, and on any field beside a row's three.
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
	// The one row here is a code host's. Every other app sends no owners, so the
	// client has to declare that they may be missing.
	members, err := clientsource.Interface(clientsource.Tree(t), "LinkHost")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(members, func(m clientsource.Member) bool { return m.Name == "owners" && m.Optional }) {
		t.Error("the client declares a link host's owners as always there; an app that is no code host sends none")
	}

	var got []string
	for _, row := range rows {
		if len(row) != 3 {
			t.Errorf("a row carries %d fields, want 3: %v", len(row), row)
		}
		line := row["url"].(string)
		if owners, ok := row["owners"].([]any); ok {
			for _, owner := range owners {
				line += " " + owner.(string)
			}
		}
		got = append(got, line)
	}
	want := []string{
		// As the engine says it, and its owners no further than their first part.
		"https://forge.example.com/code acme other",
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

// EVERY CONNECTED APP IS SENT AS PEOPLE KNOW IT, one that has no links too: the
// atlas draws the vendors of its entries by it.
func TestEveryConnectedAppIsSentAsPeopleKnowIt(t *testing.T) {
	t.Parallel()
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, company(t)),
		ModuleApps: func(context.Context) map[string]queries.ModuleApp {
			return map[string]queries.ModuleApp{"desk": {Title: "Acme Desk", Logo: "<svg/>"}}
		}}, "link_hosts", nil))
	apps := asMap(t, body["apps"])
	desk := asMap(t, apps["desk"])
	holdShape(t, "ModuleApp", []map[string]any{desk}, false)
	if len(apps) != 1 || desk["title"] != "Acme Desk" || desk["logo"] != "<svg/>" {
		t.Errorf("the apps are %v", apps)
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
	if apps, sent := body["apps"].(map[string]any); !sent || len(apps) != 0 {
		t.Errorf("apps = %v, want an empty object", body["apps"])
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
