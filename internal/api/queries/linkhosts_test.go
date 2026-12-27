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
// the administrator's gate. So the fixture configures every app with
// everything a reader must not read (credentials, repositories, projects,
// team) and a credential, query and fragment in an instance URL, and the case
// fails on any of them reaching the wire, on any field a row's kind doesn't
// have, and on any kind outside the closed set. The owners (an organization, a
// group, the owner part of every repository named) stand only on a code host,
// and an app only on a module's.
func TestTheLinkHostsAnswerCarriesHostsAndNothingElse(t *testing.T) {
	t.Parallel()
	const secret = "SECRETMARK"
	cfg := company(t)
	cfg.Integrations.GitHub = &config.GitHub{
		Enabled: true, URL: "${GHE_URL}", WebhookSecret: secret + "-gh-hook", Token: secret + "-gh-token",
		Provisioning: &config.GitHubProvisioning{Org: "ORGMARK", Repos: []string{"ORGMARK/REPOMARK"}},
	}
	cfg.Integrations.GitLab = &config.GitLab{
		Enabled: true, URL: "https://deploy:" + secret + "@GitLab.Example.com/scm/?private_token=" + secret + "#frag",
		SigningSecret: secret + "-gl-sign", Token: secret + "-gl-token",
		Provisioning: &config.GitLabProvisioning{
			Group: "GROUPMARK", AdminToken: secret + "-gl-admin",
			// A NUMERIC PROJECT ID AND A BARE NAME ARE NO OWNER: only a
			// path's first segment is one.
			Projects: []string{"GROUPMARK/PROJECTMARK", "4242", "BARENAME"},
		},
	}
	cfg.Integrations.Jira = &config.Jira{
		CloudID: "CLOUDMARK", SiteURL: "https://acme.atlassian.net", Token: secret + "-jira", Email: "EMAILMARK@example.com",
		WebhookSecret: secret + "-jira-hook",
	}
	cfg.Integrations.Confluence = &config.Confluence{
		URL: "https://wiki.example.com/confluence", Token: secret + "-wiki", WebhookSecret: secret + "-wiki-hook",
	}
	// A SEAT'S REPOSITORIES NAME OWNERS TOO, and a value no owner can be is
	// dropped rather than sent.
	if len(cfg.Roles) == 0 {
		t.Fatal("the shared fixture has no role to give a GitHub app")
	}
	cfg.Roles[0].Integrations.GitHub = &config.RoleGitHub{
		Repos: []string{"SeatOwner/SEATREPOMARK", "orgmark/REPOMARK", "-bad/x", "BARENAME"},
	}
	env := map[string]string{"GHE_URL": "https://github.example.com/api/v3"}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company:     companySource(t, cfg),
		Env:         func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		ModuleLinks: forgeLinks,
	}, "link_hosts", nil))

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{secret, "REPOMARK", "SEATREPOMARK", "PROJECTMARK", "CLOUDMARK", "EMAILMARK", "frag", "private_token", "deploy", "${", "-bad", "4242", "barename", "GROUPBELOWMARK"} {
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
		fields := 2
		switch kind {
		case "github", "gitlab":
			fields = 3
		case "module":
			fields = 4
		}
		if len(row) != fields {
			t.Errorf("a %s row carries %d fields, want %d: %v", kind, len(row), fields, row)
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
		// RESOLVED, and the browser's address rather than the REST base;
		// the organization and every repository's owner, lower case, once.
		"github https://github.example.com orgmark seatowner",
		// The credential, query and fragment gone; the host lowercased and
		// the path prefix kept, since a GitLab can live under one.
		"gitlab https://gitlab.example.com/scm groupmark",
		// A cloud id's site, never its API gateway.
		"jira https://acme.atlassian.net",
		"confluence https://wiki.example.com/confluence",
		// As the engine says it, after the ones the dashboard knows, and its
		// owners no further than their first part.
		"module https://forge.example.com/code acme other",
	}
	if !slices.Equal(got, want) {
		t.Errorf("hosts:\n got %q\nwant %q", got, want)
	}
}

// A MODULE'S APP IS ONE THAT NOTHING ELSE KNOWS, so its row says all that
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

// AN ADDRESS A BROWSER CANNOT OPEN IS NO HOST: a cloud id with no site URL
// has only an API gateway, and a URL with no http scheme is not a link a
// reader should be handed. Neither adds a row, and a company with no apps
// answers an empty list rather than nothing.
func TestALinkHostIsOnlyAnAddressABrowserOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*config.Integrations)
		want []string
	}{
		{"no apps", func(*config.Integrations) {}, nil},
		{"github.com when no url is given", func(in *config.Integrations) {
			in.GitHub = &config.GitHub{Enabled: true}
		}, []string{"github https://github.com"}},
		{"a cloud id with no site", func(in *config.Integrations) {
			in.Jira = &config.Jira{CloudID: "abc"}
		}, nil},
		{"a scheme no browser follows", func(in *config.Integrations) {
			in.GitLab = &config.GitLab{URL: "javascript:alert(1)"}
			in.Confluence = &config.Confluence{URL: "ftp://wiki.example.com"}
		}, nil},
		{"a reference nothing resolves", func(in *config.Integrations) {
			in.GitLab = &config.GitLab{URL: "${UNSET_GITLAB_URL}"}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := company(t)
			// FROM NOTHING: the shared fixture configures apps of its own.
			cfg.Integrations = config.Integrations{}
			tc.set(&cfg.Integrations)
			body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
				Company: companySource(t, cfg),
				Env:     func(string) (string, bool) { return "", false },
			}, "link_hosts", nil))
			var got []string
			for _, row := range rowsOf(t, body["hosts"]) {
				got = append(got, row["kind"].(string)+" "+row["url"].(string))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("hosts = %q, want %q", got, tc.want)
			}
		})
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
