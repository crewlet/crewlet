package github_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// Words the probe fake carries where a probe must never take them from.
const (
	canaryLogLine   = "probe-canary-log-line"
	canarySignature = "probe-canary-archive-signature"
	headSHA         = "0123456789abcdef0123456789abcdef01234567"
)

// probeMint is one token the fake minted.
type probeMint struct {
	installation string
	perms        map[string]string
	repos        []string
	token        string
}

// probeForge is acme/web as GitHub serves it to the probes: an organization
// whose installations each cover some repositories. The path in limit answers
// GitHub's rate limit, and a token reads only what it was minted for.
type probeForge struct {
	installs    map[int64]*ghInstall
	runs        []map[string]any
	archive     []byte
	checkRuns   []map[string]any
	deployments []map[string]any
	statuses    map[int64][]map[string]any
	limit       string

	mu          sync.Mutex
	mints       []probeMint
	revoked     []string
	archiveAuth []string
}

var (
	probeRunsRoute     = regexp.MustCompile(`^/repos/acme/web/actions/workflows/([^/]+)/runs$`)
	probeLogsRoute     = regexp.MustCompile(`^/repos/acme/web/actions/runs/(\d+)/logs$`)
	probeArchiveRoute  = regexp.MustCompile(`^/logs/(\d+)\.zip$`)
	probeChecksRoute   = regexp.MustCompile(`^/repos/acme/web/commits/(.+)/check-runs$`)
	probeStatusesRoute = regexp.MustCompile(`^/repos/acme/web/deployments/(\d+)/statuses$`)
)

func (f *probeForge) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	if path == f.limit {
		w.Header().Set("X-RateLimit-Remaining", "0")
		answer(http.StatusForbidden, map[string]string{"message": "API rate limit exceeded"})
		return
	}
	q := r.URL.Query()
	first := func(rows []map[string]any) []map[string]any {
		if n, err := strconv.Atoi(q.Get("per_page")); err == nil && n < len(rows) {
			return rows[:n]
		}
		return rows
	}
	may := func(key string) bool {
		for _, m := range f.mints {
			if m.token == bearer && !slices.Contains(f.revoked, bearer) &&
				(m.perms[key] == "read" || m.perms[key] == "write") && slices.Contains(m.repos, "web") {
				return true
			}
		}
		answer(http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"})
		return false
	}
	switch {
	case installRoute.MatchString(path):
		id, _ := strconv.ParseInt(installRoute.FindStringSubmatch(path)[1], 10, 64)
		in, ok := f.installs[id]
		if !ok {
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		body := map[string]any{"id": id, "permissions": in.perms,
			"account": map[string]any{"login": in.login, "type": "Organization"}}
		if in.suspended {
			body["suspended_at"] = "2026-11-01T00:00:00Z"
		}
		answer(http.StatusOK, body)
	case tokenRoute.MatchString(path):
		id := tokenRoute.FindStringSubmatch(path)[1]
		n, _ := strconv.ParseInt(id, 10, 64)
		var asked struct {
			Permissions  map[string]string `json:"permissions"`
			Repositories []string          `json:"repositories"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		for key := range asked.Permissions {
			if key != "metadata" && f.installs[n].perms[key] == "" {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "not granted"})
				return
			}
		}
		for _, name := range asked.Repositories {
			if !slices.Contains(f.installs[n].repos, "acme/"+name) {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "not accessible"})
				return
			}
		}
		token := "probe-token-" + id + "-" + strconv.Itoa(len(f.mints))
		f.mints = append(f.mints, probeMint{installation: id, perms: asked.Permissions,
			repos: asked.Repositories, token: token})
		answer(http.StatusCreated, map[string]any{"token": token, "expires_at": "2026-11-12T08:00:00Z"})
	case path == "/installation/token" && r.Method == http.MethodDelete:
		f.revoked = append(f.revoked, bearer)
		w.WriteHeader(http.StatusNoContent)
	case probeRunsRoute.MatchString(path):
		if !may("actions") {
			return
		}
		if probeRunsRoute.FindStringSubmatch(path)[1] != "deploy.yml" {
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		var rows []map[string]any
		for _, run := range f.runs {
			if (q.Get("branch") == "" || run["head_branch"] == q.Get("branch")) &&
				(q.Get("status") == "" || run["status"] == q.Get("status")) {
				rows = append(rows, run)
			}
		}
		answer(http.StatusOK, map[string]any{"total_count": len(rows), "workflow_runs": first(rows)})
	case probeLogsRoute.MatchString(path):
		if !may("actions") {
			return
		}
		run := probeLogsRoute.FindStringSubmatch(path)[1]
		w.Header().Set("Location", "https://results.example/logs/"+run+".zip?sig="+canarySignature)
		w.WriteHeader(http.StatusFound)
	case probeArchiveRoute.MatchString(path):
		f.archiveAuth = append(f.archiveAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(f.archive)
	case probeChecksRoute.MatchString(path):
		if !may("checks") {
			return
		}
		if q.Get("filter") != "latest" {
			answer(http.StatusBadRequest, map[string]string{"message": "the read asked for every run"})
			return
		}
		answer(http.StatusOK, map[string]any{"total_count": len(f.checkRuns), "check_runs": f.checkRuns})
	case path == "/repos/acme/web/deployments":
		if !may("deployments") {
			return
		}
		var rows []map[string]any
		for _, d := range f.deployments {
			if d["environment"] == q.Get("environment") {
				rows = append(rows, d)
			}
		}
		answer(http.StatusOK, first(rows))
	case probeStatusesRoute.MatchString(path):
		if !may("deployments") {
			return
		}
		id, _ := strconv.ParseInt(probeStatusesRoute.FindStringSubmatch(path)[1], 10, 64)
		answer(http.StatusOK, first(f.statuses[id]))
	default:
		answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

// logArchive is a run's log archive as GitHub zips it: a folder per job, a
// file per step, and the whole job's log beside it.
func logArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if _, err := zw.Create("deploy/"); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// acmeWeb is acme/web with a deploy workflow whose newest run, on a feature
// branch, is still going and whose newest on main succeeded; check runs on
// main, one of them an agent's own; and a production deployment that
// succeeded. Every row carries words a probe must leave behind.
func acmeWeb(t *testing.T) *probeForge {
	t.Helper()
	commit := map[string]any{"message": canaryText, "author": person()}
	return &probeForge{
		installs: map[int64]*ghInstall{
			7: {login: "Acme", repos: []string{"acme/web"},
				perms: map[string]string{"metadata": "read", "actions": "write", "checks": "read",
					"deployments": "read", "contents": "write"}},
		},
		runs: []map[string]any{
			{"id": 103, "name": canaryText, "display_title": canaryText, "head_branch": "feature/x",
				"status": "in_progress", "conclusion": nil, "head_sha": headSHA,
				"updated_at": "2026-11-12T06:59:00Z", "actor": person(), "head_commit": commit},
			{"id": 102, "name": canaryText, "display_title": canaryText, "head_branch": "main",
				"status": "completed", "conclusion": "success", "head_sha": headSHA,
				"updated_at": "2026-11-12T08:30:00+02:00", "actor": person(), "head_commit": commit},
			{"id": 101, "head_branch": "main", "status": "completed", "conclusion": "failure"},
		},
		archive: logArchive(t, map[string]string{
			"0_deploy.txt":            "2026-11-12T06:30:00Z " + canaryLogLine + "\n2026-11-12T06:31:00Z Deployed to production\n",
			"deploy/1_Set up job.txt": "2026-11-12T06:30:00Z " + canaryLogLine + "\n",
		}),
		checkRuns: []map[string]any{
			{"id": 1, "name": canaryText, "head_sha": headSHA, "status": "completed", "conclusion": "success",
				"app": map[string]any{"id": 900, "owner": person()}, "output": map[string]any{"title": canaryText}},
			{"id": 2, "name": "lint", "head_sha": headSHA, "status": "completed", "conclusion": "neutral",
				"app": map[string]any{"id": 900}},
			// An agent's own app, whose report counts for nothing.
			{"id": 3, "name": "review", "head_sha": headSHA, "status": "completed", "conclusion": "failure",
				"app": map[string]any{"id": 41}},
		},
		deployments: []map[string]any{
			{"id": 31, "environment": "staging", "sha": headSHA},
			{"id": 30, "environment": "production", "sha": headSHA, "creator": person(),
				"description": canaryText, "payload": map[string]any{"secret": canaryPayload}},
			{"id": 29, "environment": "production", "sha": strings.Repeat("f", 40)},
		},
		statuses: map[int64][]map[string]any{
			30: {{"state": "success", "updated_at": "2026-11-12T06:40:00Z", "description": canaryText,
				"creator": person(), "log_url": "https://ci.acme.example/" + canaryText,
				"environment_url": "https://deploy:hunter2@web.acme.example/?token=" + canaryPayload},
				{"state": "in_progress", "updated_at": "2026-11-12T06:35:00Z"}},
		},
	}
}

// prober is a Prober reading f through roles' apps, with the address every
// request asked for recorded.
func (f *probeForge) prober(t *testing.T, roles ...config.Role) (*github.Prober, *httpxtest.Rewriter) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	if len(roles) == 0 {
		roles = []config.Role{agent("sre", 41, 7)}
	}
	company := &config.Company{Name: "Acme", Roles: roles}
	company.Integrations.GitHub = &config.GitHub{Enabled: true,
		Provisioning: &config.GitHubProvisioning{Org: "Acme"}}
	env := config.MapSource{}
	for _, role := range roles {
		env["GITHUB_APP_KEY_"+strings.ToUpper(role.Handle)] = atlasKey()
	}
	rw := httpxtest.Rewrite(t, srv)
	p, err := github.NewProber(company, config.NewResolver(env), &http.Client{Transport: rw})
	if err != nil {
		t.Fatalf("NewProber: %v", err)
	}
	return p, rw
}

// probeCases are a run of every probe against acmeWeb, with what it observes.
var probeCases = []struct {
	name, probe string
	target      map[string]string
	want        map[string]string
	permission  string
}{
	{"the latest run on a branch", "workflow_run",
		map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "branch": "main"},
		map[string]string{"conclusion": "success", "status": "completed", "head_sha": headSHA,
			"updated_at": "2026-11-12T06:30:00Z"}, "actions"},
	{"the latest run, still going", "workflow_run",
		map[string]string{"repo": "acme/web", "workflow": "deploy.yml"},
		map[string]string{"status": "in_progress", "head_sha": headSHA, "updated_at": "2026-11-12T06:59:00Z"},
		"actions"},
	{"a literal in the latest completed run's logs", "run_log_contains",
		map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": "Deployed to production"},
		map[string]string{"found": "true", "run_id": "102"}, "actions"},
	{"a literal missing from them", "run_log_contains",
		map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": "Rolled back"},
		map[string]string{"found": "false", "run_id": "102"}, "actions"},
	{"the check runs on a branch", "checks",
		map[string]string{"repo": "acme/web", "ref": "main"},
		map[string]string{"conclusion": "success", "total": "2"}, "checks"},
	{"the latest deployment to an environment", "deployment",
		map[string]string{"repo": "acme/web", "environment": "production"},
		map[string]string{"state": "success", "updated_at": "2026-11-12T06:40:00Z", "sha": headSHA},
		"deployments"},
	{"an environment nothing was deployed to", "deployment",
		map[string]string{"repo": "acme/web", "environment": "eu west"}, map[string]string{}, "deployments"},
}

// A READING OF SOMETHING STILL IN PROGRESS IS PENDING, AND ONLY THAT: a run
// queued or running, a log search that missed while a newer run is still
// going, check runs not all finished with none failed, and a deployment whose
// newest status is queued, in progress or not reported yet; a settled reading
// never is. Mutation: drop Pending from any probe, or set it on a settled
// reading, and this fails.
func TestAProbeOfSomethingStillInProgressIsPending(t *testing.T) {
	t.Parallel()
	settled := func(f *probeForge) { f.runs = f.runs[1:] }
	checkRunning := func(f *probeForge) {
		f.checkRuns = append(f.checkRuns, map[string]any{"id": 4, "name": "e2e", "head_sha": headSHA,
			"status": "in_progress", "app": map[string]any{"id": 900}})
	}
	checkFailed := func(f *probeForge) {
		checkRunning(f)
		f.checkRuns = append(f.checkRuns, map[string]any{"id": 5, "name": "unit", "head_sha": headSHA,
			"status": "completed", "conclusion": "failure", "app": map[string]any{"id": 900}})
	}
	firstRun := func(f *probeForge) { f.runs = f.runs[:1] }
	deploying := func(f *probeForge) {
		f.statuses[30] = append([]map[string]any{{"state": "queued", "updated_at": "2026-11-12T06:50:00Z"}},
			f.statuses[30]...)
	}
	logs := func(text string) map[string]string {
		return map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": text}
	}
	for _, c := range []struct {
		name, probe string
		target      map[string]string
		edit        func(*probeForge)
		pending     bool
	}{
		{"a run still going", "workflow_run", map[string]string{"repo": "acme/web", "workflow": "deploy.yml"},
			nil, true},
		{"a run that finished", "workflow_run",
			map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "branch": "main"}, nil, false},
		{"a literal found while a newer run goes", "run_log_contains", logs("Deployed to production"), nil, false},
		{"a literal missed while a newer run goes", "run_log_contains", logs("Rolled back"), nil, true},
		{"a literal missed with no run going", "run_log_contains", logs("Rolled back"), settled, false},
		{"no run finished yet", "run_log_contains", logs("Rolled back"), firstRun, true},
		{"check runs that all finished", "checks", map[string]string{"repo": "acme/web", "ref": "main"}, nil,
			false},
		{"a check run still going", "checks", map[string]string{"repo": "acme/web", "ref": "main"}, checkRunning,
			true},
		{"a check run failed while another goes", "checks", map[string]string{"repo": "acme/web", "ref": "main"},
			checkFailed, false},
		{"a deployment that succeeded", "deployment",
			map[string]string{"repo": "acme/web", "environment": "production"}, nil, false},
		{"a deployment queued", "deployment",
			map[string]string{"repo": "acme/web", "environment": "production"}, deploying, true},
		{"a deployment nothing reported on yet", "deployment",
			map[string]string{"repo": "acme/web", "environment": "staging"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := acmeWeb(t)
			if c.edit != nil {
				c.edit(f)
			}
			p, _ := f.prober(t)
			obs, err := p.Run(t.Context(), c.probe, c.target)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if obs.Pending != c.pending || obs.Said == "" {
				t.Errorf("Pending = %v (%q), want %v with a sentence", obs.Pending, obs.Said, c.pending)
			}
		})
	}
}

func TestEveryGitHubProbeIsAValidDeclarationOfThisIntegration(t *testing.T) {
	t.Parallel()
	want := map[string]string{"checks": "Checks (Read-only)", "deployment": "Deployments (Read-only)",
		"run_log_contains": "Actions (Read-only)", "workflow_run": "Actions (Read-only)"}
	got := map[string]string{}
	for _, p := range github.Probes() {
		if err := p.Check(); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
		if p.Integration != "github" {
			t.Errorf("%s names integration %q, want github", p.Name, p.Integration)
		}
		got[p.Name] = p.Permission
	}
	if !maps.Equal(got, want) {
		t.Errorf("probes and their permissions = %v, want %v", got, want)
	}
}

// A run answers the fields its probe declares, each a typed value, and
// leaves out a field it found nothing for: a run still going has no
// conclusion, an environment never deployed to has nothing.
func TestAProbeRunAnswersItsDeclaredFieldsAsTypedValues(t *testing.T) {
	t.Parallel()
	for _, c := range probeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, _ := acmeWeb(t).prober(t)
			obs, err := p.Run(t.Context(), c.probe, c.target)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !maps.Equal(obs.Values, c.want) {
				t.Errorf("Values = %v, want %v", obs.Values, c.want)
			}
			decl, _ := github.Probes().Lookup("github", c.probe)
			for field, value := range obs.Values {
				if !slices.Contains(decl.Fields, field) || !check.Typed(value) {
					t.Errorf("%s = %q is not a typed value of a declared field (%v)", field, value, decl.Fields)
				}
			}
			if obs.Said == "" || !strings.Contains(obs.Said, "acme/web") {
				t.Errorf("Said = %q, want a sentence about acme/web", obs.Said)
			}
		})
	}
}

// What GitHub carries beside the typed fields (a run's title, actor and
// commit message, a check's name and output, a deployment's description and
// payload, a status's addresses, the log text and the archive's signature)
// reaches neither a value nor the sentence.
func TestWordsGitHubCarriesNeverReachAnObservation(t *testing.T) {
	t.Parallel()
	canaries := []string{canaryText, canaryPerson, canaryEmail, canaryPayload, canaryLogLine, canarySignature,
		"hunter2"}
	for _, c := range probeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, _ := acmeWeb(t).prober(t)
			obs, err := p.Run(t.Context(), c.probe, c.target)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			seen := obs.Said + " " + strings.Join(slices.Collect(maps.Values(obs.Values)), " ")
			for _, canary := range canaries {
				if strings.Contains(seen, canary) {
					t.Errorf("%q reached the observation: %q %v", canary, obs.Said, obs.Values)
				}
			}
		})
	}
}

// Every run reads under a token of its own carrying Read-only of the probe's
// one permission and Metadata, narrowed to the repository and minted from the
// installation that covers it, and withdrawn when the run ends.
func TestAProbeRunReadsUnderARevokedTokenOfOneReadOnlyPermission(t *testing.T) {
	t.Parallel()
	for _, c := range probeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := acmeWeb(t)
			// The first agent in handle order holds every permission and
			// covers another repository only.
			f.installs[6] = &ghInstall{login: "Acme", repos: []string{"acme/api"},
				perms: map[string]string{"actions": "read", "checks": "read", "deployments": "read"}}
			p, _ := f.prober(t, agent("ci", 40, 6), agent("sre", 41, 7))
			if _, err := p.Run(t.Context(), c.probe, c.target); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(f.mints) != 1 {
				t.Fatalf("minted %d tokens, want 1: %+v", len(f.mints), f.mints)
			}
			m := f.mints[0]
			want := map[string]string{c.permission: "read", "metadata": "read"}
			if m.installation != "7" || !maps.Equal(m.perms, want) || !slices.Equal(m.repos, []string{"web"}) {
				t.Errorf("minted %+v, want installation 7 with %v for [web]", m, want)
			}
			if !slices.Equal(f.revoked, []string{m.token}) {
				t.Errorf("revoked %v, want the run's token %s", f.revoked, m.token)
			}
		})
	}
}

// The log archive is fetched from the address GitHub's redirect names,
// without the token, which is GitHub's API's alone.
func TestARunsLogArchiveIsFetchedWithoutTheToken(t *testing.T) {
	t.Parallel()
	f := acmeWeb(t)
	p, rw := f.prober(t)
	_, err := p.Run(t.Context(), "run_log_contains",
		map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": "Deployed"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !rw.SawHost("https://results.example") {
		t.Errorf("the archive was not fetched from where GitHub redirected: %v", rw.Hosts())
	}
	if len(f.archiveAuth) != 1 || f.archiveAuth[0] != "" {
		t.Errorf("the archive request carried %q, want no credential", f.archiveAuth)
	}
}

// A search reads every log file, a literal across two reads of one file
// included, and an archive past its cap is refused rather than answered "not
// found" from the part read.
func TestALogSearchAnswersOnlyFromTheWholeLog(t *testing.T) {
	t.Parallel()
	target := map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": "needle in the log"}

	f := acmeWeb(t)
	// The literal straddles the 64 KiB a search reads at a time.
	f.archive = logArchive(t, map[string]string{"0_deploy.txt": "",
		"deploy/2_Build.txt": strings.Repeat("x", 64<<10-5) + "needle in the log\n"})
	p, _ := f.prober(t)
	obs, err := p.Run(t.Context(), "run_log_contains", target)
	if err != nil || obs.Values["found"] != "true" {
		t.Errorf("a literal across two reads: %v, %v; want found", obs.Values, err)
	}

	f = acmeWeb(t)
	f.archive = bytes.Repeat([]byte("x"), 8<<20+1)
	p, _ = f.prober(t)
	if obs, err := p.Run(t.Context(), "run_log_contains", target); !errors.Is(err, github.ErrLogsTooLarge) {
		t.Errorf("an archive past 8 MiB: %v, %v; want ErrLogsTooLarge", obs.Values, err)
	}
	if len(f.revoked) != 1 {
		t.Errorf("revoked %v after a refused archive, want the run's token", f.revoked)
	}
}

func TestHoldsIsWhatAnInstallationIsGranted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		install *ghInstall
		want    map[string]bool
	}{
		"checks alone, written": {&ghInstall{login: "Acme", perms: map[string]string{"checks": "write"}},
			map[string]bool{"checks": true, "workflow_run": false, "run_log_contains": false, "deployment": false}},
		"actions and deployments": {&ghInstall{login: "Acme",
			perms: map[string]string{"actions": "read", "deployments": "read"}},
			map[string]bool{"checks": false, "workflow_run": true, "run_log_contains": true, "deployment": true}},
		"suspended": {&ghInstall{login: "Acme", suspended: true, perms: map[string]string{"actions": "read"}},
			map[string]bool{"workflow_run": false}},
		"on another account": {&ghInstall{login: "Elsewhere", perms: map[string]string{"actions": "read"}},
			map[string]bool{"workflow_run": false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := acmeWeb(t)
			f.installs[7] = c.install
			p, _ := f.prober(t)
			for probe, want := range c.want {
				if got, err := p.Holds(t.Context(), probe); err != nil || got != want {
					t.Errorf("Holds(%s) = %v, %v; want %v", probe, got, err, want)
				}
			}
		})
	}
}

// A probe this integration does not declare, a target off its patterns and a
// repository outside the organization are refused before GitHub is asked.
func TestAProbeOutsideItsDeclarationIsRefused(t *testing.T) {
	t.Parallel()
	f := acmeWeb(t)
	p, _ := f.prober(t)
	if _, err := p.Holds(t.Context(), "pages"); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Holds of an unknown probe: %v, want ErrInvalid", err)
	}
	for _, c := range []struct {
		probe  string
		target map[string]string
		want   error
	}{
		{"pages", map[string]string{"repo": "acme/web"}, check.ErrInvalid},
		{"workflow_run", map[string]string{"repo": "acme/web", "workflow": "../../deploy.yml"}, check.ErrInvalid},
		{"run_log_contains", map[string]string{"repo": "acme/web", "workflow": "deploy.yml", "text": "a\nb"},
			check.ErrInvalid},
		{"checks", map[string]string{"repo": "acme/web", "ref": "main..HEAD"}, check.ErrInvalid},
		{"checks", map[string]string{"repo": "web", "ref": "main"}, check.ErrInvalid},
		{"checks", map[string]string{"repo": "acme/..", "ref": "main"}, check.ErrInvalid},
		{"checks", map[string]string{"repo": "other/web", "ref": "main"}, check.ErrNotBound},
	} {
		if _, err := p.Run(t.Context(), c.probe, c.target); !errors.Is(err, c.want) {
			t.Errorf("Run(%s, %v) = %v, want %v", c.probe, c.target, err, c.want)
		}
	}
	if len(f.mints) != 0 {
		t.Errorf("a refused run minted %+v", f.mints)
	}
}

// GitHub's rate limit is answered as its own error, so a watch can tell it
// from a refusal and wait, and the run's token is still withdrawn.
func TestARateLimitedProbeAnswersGitHubsRateLimit(t *testing.T) {
	t.Parallel()
	f := acmeWeb(t)
	f.limit = "/repos/acme/web/actions/workflows/deploy.yml/runs"
	p, _ := f.prober(t)
	_, err := p.Run(t.Context(), "workflow_run", map[string]string{"repo": "acme/web", "workflow": "deploy.yml"})
	if apiErr, ok := errors.AsType[*github.APIError](err); !ok || !apiErr.RateLimited {
		t.Errorf("Run = %v, want GitHub's rate limit", err)
	}
	if len(f.revoked) != 1 {
		t.Errorf("revoked %v, want the run's token", f.revoked)
	}
}
