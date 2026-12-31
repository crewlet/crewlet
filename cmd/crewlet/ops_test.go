package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/store"
)

// cli runs a command as an operator does, holding the fixture credential.
//
// THE CREDENTIAL COMES FROM THE ENVIRONMENT, exactly as it does for an
// operator: the CLI no longer helps itself to the first entry of the Tier A
// `api.auth.tokens` list, because that list is what a node ACCEPTS and a write
// authored by whichever entry came first landed under a name nobody chose.
//
// HANDED TO THE COMMAND ([runIn]) rather than set on the process, so the cases
// run side by side: Go refuses t.Setenv to a parallel test, and a variable set
// on the process by one case is the credential of every command running beside
// it. A case about another credential hands its own ([cliIn]); a case whose
// subject IS the process's environment calls [run], which reads it.
func cli(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return cliIn(t, tokenEnviron(cliFixtureToken), args...)
}

// cliIn is [cli] in the environment a case hands it.
func cliIn(t *testing.T, environ config.Source, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := runIn(invocation{environ: environ}, args, &out, &errs)
	return out.String(), errs.String(), err
}

// tokenEnviron is an invocation environment holding exactly one credential.
func tokenEnviron(token string) config.Source {
	return config.MapSource{apiTokenEnv: token}
}

// noEnviron is an invocation environment holding nothing — what a case hands a
// command it expects to need no credential, so the case cannot pass on
// whatever the machine running the suite happens to export.
var noEnviron config.Source = config.MapSource(nil)

// -check REPORTS AND APPLIES NOTHING. A command that migrated while
// answering "what would you migrate" could never answer it.
func TestMigrateCheckReportsPendingWithoutApplying(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)

	out, _, err := cli(t, "migrate", "-config", cfg, "-check")
	if err == nil {
		// NON-ZERO IS THE POINT: this is what a deploy gate calls, and a
		// gate that reported pending work and exited 0 stops nothing.
		t.Fatal("a database with pending migrations exited 0")
	}
	if !strings.Contains(out, "pending") {
		t.Errorf("output = %q", out)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "index.db")); statErr == nil {
		// Reading may create the file, but it must not create the
		// schema — which the next assertion proves.
		schemas, perr := store.Pending(context.Background(),
			filepath.Join(dir, "index.db"), store.Options{})
		if perr != nil {
			t.Fatalf("Pending: %v", perr)
		}
		node := schemaOf(t, schemas, store.EstateNode)
		if len(node.Applied) != 0 || len(node.Pending) == 0 {
			t.Errorf("-check applied %d migration(s)", len(node.Applied))
		}
	}
}

// MIGRATING IS WHAT OPENING DOES, so the command reports rather than
// reimplements — a second migrator is one that can disagree with the engine
// about what "applied" means.
func TestMigrateAppliesAndThenIsQuiet(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)

	out, _, err := cli(t, "migrate", "-config", cfg)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if !strings.Contains(out, "applied") {
		t.Errorf("output = %q", out)
	}

	// A SECOND RUN IS A NO-OP and says so, which is what makes it safe in
	// a deploy script that runs on every rollout.
	out, _, err = cli(t, "migrate", "-config", cfg)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if !strings.Contains(out, "up to date") {
		t.Errorf("second run = %q", out)
	}

	// And -check now passes, which is the gate a deploy actually reads.
	if _, _, err = cli(t, "migrate", "-config", cfg, "-check"); err != nil {
		t.Errorf("-check failed on a migrated database: %v", err)
	}
}

// --- the budget commands ---------------------------------------------------

// These talk to a RUNNING NODE, not to a file, because the counter they act
// on is the fleet's and lives in the coordination store. So the fake here is
// a node: an HTTP server answering the two routes the commands call.

// fakeNode stands in for a running engine.
type fakeNode struct {
	server  *httptest.Server
	budgets []byte
	durable bool
	tokens  []string
}

func newFakeNode(t *testing.T) *fakeNode {
	t.Helper()
	n := &fakeNode{durable: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /query/budgets", func(w http.ResponseWriter, r *http.Request) {
		n.tokens = append(n.tokens, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if n.budgets != nil {
			_, _ = w.Write(n.budgets)
			return
		}
		_, _ = fmt.Fprintf(w, `{"durable":%t,"timezone":"UTC","near_fraction":0.9,"org":{"windows":[]},"seats":[]}`,
			n.durable)
	})
	n.server = httptest.NewServer(mux)
	t.Cleanup(n.server.Close)
	return n
}

// bootstrapForNode writes a Tier A config naming this fake node's address and
// one token, which is what the commands read their defaults from.
func bootstrapForNode(t *testing.T, node *fakeNode) string {
	t.Helper()
	return bootstrapForURL(t, node.server.URL)
}

// bootstrapForURL is the same, for any test server. Split out because more
// than one kind of fake node needs it and a second copy of this would be one
// that drifts.
// cliFixtureToken is the credential every CLI fixture's Tier A carries. It
// clears the 26-character floor by construction: a shorter one is refused by
// `crewlet validate`, so a fixture using one would fail on its stand-in.
const cliFixtureToken = "cli-fixture-token-long-enough"

func bootstrapForURL(t *testing.T, serverURL string) string {
	t.Helper()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(serverURL, "http://"))
	if err != nil {
		t.Fatalf("split %q: %v", serverURL, err)
	}
	dir := brokertest.TempDir(t)
	// A COMPLETE SERVING POSTURE, because a served API now requires one:
	// an external URL, an admin posture, a credential of its own that
	// clears the entropy floor, and a keyring. A fixture short of any of
	// them is refused by `Validate` and the case fails on its own Tier A
	// rather than on its subject.
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n"+
		"api:\n  host: %s\n  port: %s\n"+
		"  external_url: \"http://%s:%s\"\n"+
		"  auth:\n"+
		"    admin: serve\n"+
		"    tokens:\n"+
		"      - id: ops\n        token: %s\n"+
		"        grants: [admin]\n"+
		fixtureStream(dir)+fixtureKeyring,
		filepath.Join(dir, "index.db"), host, port, host, port, cliFixtureToken)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write bootstrap: %v", err)
	}
	return path
}

// A COUNTER NOBODY COULD READ IS NOT ZERO SPEND. The query surface says so
// with `durable: false`, and printing a table of zeros for it would draw a
// company at 0% of its budget when the truth is that nobody looked.
func TestBudgetsShowRefusesToPrintZerosForAnUnreadableCounter(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	node.durable = false
	cfg := bootstrapForNode(t, node)

	_, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err == nil {
		t.Fatal("an unreadable counter was printed as spend")
	}
	if !strings.Contains(err.Error(), "durable") {
		t.Errorf("the error does not say what is wrong: %v", err)
	}
}

// budgetsAnswer is a budgets answer with an org and three seats, each stating
// the day, the week and the month as the node serves them.
const budgetsAnswer = `{"durable":true,"timezone":"Europe/Berlin","near_fraction":0.9,
  "org":{"windows":[
    {"period":"day","window":"2026-08-01","resets_at":"2026-08-01T22:00:00Z","used":1200,"limit":10000,"state":"ok"},
    {"period":"week","window":"2026-W31","resets_at":"2026-08-02T22:00:00Z","used":1200,"state":"ok"},
    {"period":"month","window":"2026-08","resets_at":"2026-08-31T22:00:00Z","used":1200,"state":"ok"}]},
  "seats":[
    {"handle":"swe","agent_id":"a1","windows":[
      {"period":"day","window":"2026-08-01","resets_at":"2026-08-01T22:00:00Z","used":497,"limit":500,
       "refused_at":"2026-08-01T00:05:00Z","state":"refusing"},
      {"period":"week","window":"2026-W31","resets_at":"2026-08-02T22:00:00Z","used":497,"state":"ok"},
      {"period":"month","window":"2026-08","resets_at":"2026-08-31T22:00:00Z","used":497,"state":"ok"}]},
    {"handle":"uncapped","agent_id":"a2","windows":[
      {"period":"day","window":"2026-08-01","resets_at":"2026-08-01T22:00:00Z","used":700,"state":"ok"},
      {"period":"week","window":"2026-W31","resets_at":"2026-08-02T22:00:00Z","used":700,"state":"ok"},
      {"period":"month","window":"2026-08","resets_at":"2026-08-31T22:00:00Z","used":700,"state":"ok"}]},
    {"handle":"idle","agent_id":"a3","windows":[
      {"period":"day","window":"2026-08-01","resets_at":"2026-08-01T22:00:00Z","used":0,"state":"ok"},
      {"period":"week","window":"2026-W31","resets_at":"2026-08-02T22:00:00Z","used":0,"state":"ok"},
      {"period":"month","window":"2026-08","resets_at":"2026-08-31T22:00:00Z","used":0,"state":"ok"}]}]}`

// rowsFor is the printed rows whose first column is scope, split into fields.
func rowsFor(out, scope string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == scope {
			rows = append(rows, fields)
		}
	}
	return rows
}

func TestBudgetsShowListsEveryWindowOfEachScope(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	node.budgets = []byte(budgetsAnswer)
	cfg := bootstrapForNode(t, node)

	out, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err != nil {
		t.Fatalf("budgets show: %v", err)
	}
	// THE CLOCK IS NAMED: every window below is cut on it.
	if !strings.Contains(out, "Europe/Berlin") {
		t.Errorf("the company clock is not named: %q", out)
	}
	org := rowsFor(out, "org")
	if len(org) != 3 {
		t.Fatalf("org rows = %v, want its day, week and month", org)
	}
	// SCOPE PERIOD WINDOW USED LIMIT STATE RESETS REFUSING
	if got := strings.Join(org[0], " "); got != "org day 2026-08-01 1200 10000 ok 2026-08-01T22:00:00Z -" {
		t.Errorf("org day = %q", got)
	}
	// AN UNCAPPED WINDOW IS UNLIMITED, never 0 or blank: either would read
	// as the exact opposite of what it means.
	if org[1][4] != "unlimited" {
		t.Errorf("the org's uncapped week = %v, want unlimited", org[1])
	}
	if len(rowsFor(out, "swe")) != 3 || len(rowsFor(out, "uncapped")) != 3 {
		t.Errorf("a seat with spend or a ceiling lost windows: %q", out)
	}
	// A seat with no ceiling and no spend contributes nothing: three
	// permanent zero rows per seat bury the seats that matter.
	if rows := rowsFor(out, "idle"); len(rows) != 0 {
		t.Errorf("a seat with nothing to report was printed: %v", rows)
	}
}

// WHAT THE CHECKS OF EMAIL SPENT IS SHOWN with the part of it that outsiders may use, and writers
// nobody has answered yet, since that part is what has their emails wait. A company whose checks
// neither spent anything nor have a ceiling has no such rows.
//
// Mutation: print the rows of a company without email, or leave out a part.
func TestBudgetsShowListsWhatTheChecksOfEmailSpent(t *testing.T) {
	t.Parallel()
	const day = `{"period":"day","window":"2026-08-01","resets_at":"2026-08-01T22:00:00Z",`
	node := newFakeNode(t)
	cfg := bootstrapForNode(t, node)
	for checks, want := range map[string][3]string{
		`{"windows":[` + day + `"used":5100,"limit":10000,"state":"ok"}],"shares":[{"of":"outsiders","windows":[` + day +
			`"used":5050,"limit":7500,"state":"ok"}]},{"of":"new","windows":[` + day +
			`"used":5000,"limit":5000,"refused_at":"2026-08-01T00:05:00Z","state":"refusing"}]}]}`: {
			"email_checks day 2026-08-01 5100 10000 ok 2026-08-01T22:00:00Z -",
			"email_checks_outsiders day 2026-08-01 5050 7500 ok 2026-08-01T22:00:00Z -",
			"email_checks_new day 2026-08-01 5000 5000 refusing 2026-08-01T22:00:00Z 2026-08-01T00:05:00Z"},
		`{"windows":[` + day + `"used":0,"state":"ok"}],"shares":[{"of":"outsiders","windows":[` + day + `"used":0,"state":"ok"}]}]}`: {},
		`{"windows":[],"shares":[]}`: {},
	} {
		node.budgets = []byte(`{"durable":true,"timezone":"Europe/Berlin","near_fraction":0.9,"org":{"windows":[]},"seats":[],"email_checks":` +
			checks + `}`)
		out, _, err := cli(t, "budgets", "show", "-config", cfg)
		if err != nil {
			t.Fatalf("budgets show: %v", err)
		}
		for i, scope := range []string{"email_checks", "email_checks_outsiders", "email_checks_new"} {
			got := ""
			if rows := rowsFor(out, scope); len(rows) > 0 {
				got = strings.Join(rows[0], " ")
			}
			if got != want[i] {
				t.Errorf("of %s the row of %s is %q, want %q", checks, scope, got, want[i])
			}
		}
	}
}

// A REFUSING WINDOW SAYS SO. The state is the engine's word and the refusal
// stamp is the gate's record of when it said no, and the table prints both:
// USED against LIMIT is a figure, and a reader should not have to work out
// from it which windows the park is holding a seat on.
func TestBudgetsShowNamesAWindowThatIsRefusing(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	node.budgets = []byte(budgetsAnswer)
	cfg := bootstrapForNode(t, node)

	out, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err != nil {
		t.Fatalf("budgets show: %v", err)
	}
	if !strings.Contains(out, "LAST REFUSED") || !strings.Contains(out, "STATE") {
		t.Fatalf("the table has no state or refusal column: %q", out)
	}
	for _, row := range rowsFor(out, "swe") {
		refusing := row[1] == "day"
		if got := row[len(row)-1]; refusing != (got == "2026-08-01T00:05:00Z") {
			t.Errorf("swe %s ends %q; only its day refuses", row[1], got)
		}
		if refusing && row[5] != "refusing" {
			t.Errorf("swe's day state = %q, want refusing", row[5])
		}
	}
	for _, row := range rowsFor(out, "org") {
		if row[len(row)-1] != "-" {
			t.Errorf("a window that is not refusing reads %v, want a dash last", row)
		}
	}
}

// A RAISED CEILING IS NOT A REFUSAL. A refusal stamp is cleared only by an
// admitted charge or by the window turning over, so a window whose ceiling was
// raised after it refused reads ok and still carries refused_at until the
// seat's next charge. The column prints the stamp only under a window that is
// still refusing, as every dashboard surface does: printed beside STATE ok it
// says the window is refusing while its state says it is not, and sends an
// operator to raise a ceiling that has already been raised.
func TestBudgetsShowPrintsNoRefusalUnderARaisedCeiling(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	node.budgets = []byte(`{"durable":true,"timezone":"Europe/Berlin","near_fraction":0.9,
  "org":{"windows":[
    {"period":"day","window":"2026-09-23","resets_at":"2026-09-23T22:00:00Z","used":102120,"state":"ok"}]},
  "seats":[
    {"handle":"eng","agent_id":"a1","windows":[
      {"period":"day","window":"2026-09-23","resets_at":"2026-09-23T22:00:00Z","used":102120,"limit":500000,
       "refused_at":"2026-09-23T07:29:51Z","state":"ok"},
      {"period":"week","window":"2026-W39","resets_at":"2026-09-27T22:00:00Z","used":102120,"limit":110000,
       "refused_at":"2026-09-23T07:29:51Z","state":"near"},
      {"period":"month","window":"2026-09","resets_at":"2026-09-30T22:00:00Z","used":102120,"limit":100000,
       "refused_at":"2026-09-23T07:29:51Z","state":"refusing"}]}]}`)
	cfg := bootstrapForNode(t, node)

	out, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err != nil {
		t.Fatalf("budgets show: %v", err)
	}
	want := map[string]string{"day": "-", "week": "-", "month": "2026-09-23T07:29:51Z"}
	rows := rowsFor(out, "eng")
	if len(rows) != 3 {
		t.Fatalf("eng rows = %v, want its day, week and month", rows)
	}
	for _, row := range rows {
		if got := row[len(row)-1]; got != want[row[1]] {
			t.Errorf("eng %s (state %s) ends %q under LAST REFUSED, want %q", row[1], row[5], got, want[row[1]])
		}
	}
}

// THERE IS NO RESET. A budget's ceilings are per calendar window and each
// window's allowance comes back when it turns over; room before then is made
// by raising a ceiling. A `reset` that still parsed would be a verb with no
// route behind it, and one that reached a node would find nothing to call.
func TestBudgetsHasNoReset(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	cfg := bootstrapForNode(t, node)
	_, _, err := cli(t, "budgets", "reset", "-config", cfg)
	if err == nil || !strings.Contains(err.Error(), "unknown budgets command") {
		t.Fatalf("budgets reset = %v, want it refused as an unknown command", err)
	}
	if len(node.tokens) != 0 {
		t.Fatalf("a refused command still reached the node %d time(s)", len(node.tokens))
	}
}

// THE TOKEN IS SENT. The counters are read through the node's guarded query
// surface, and every route there is guarded, so a command that dropped the
// token would be refused by every node.
func TestABudgetCommandSendsTheExportedToken(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	cfg := bootstrapForNode(t, node)

	if _, _, err := cli(t, "budgets", "show", "-config", cfg); err != nil {
		t.Fatalf("budgets show: %v", err)
	}
	if len(node.tokens) == 0 || node.tokens[len(node.tokens)-1] != "Bearer "+cliFixtureToken {
		t.Errorf("Authorization = %v, want the exported token", node.tokens)
	}
}

// THE CREDENTIAL IS THE ENVIRONMENT'S AND NOTHING ELSE. The config file this
// command reads its node's address from also lists the tokens that node
// ACCEPTS, and a CLI that helped itself to one of them would author an
// operator's write under a name they had not chosen; the token sent is the
// one exported, however the file's list reads.
//
// NOT PARALLEL, and through [run] rather than [cli]: its subject is the
// PROCESS's environment, which is what every run of the binary reads.
func TestTheCredentialIsTheEnvironmentsAndNeverTheConfigs(t *testing.T) {
	node := newFakeNode(t)
	cfg := bootstrapForNode(t, node)
	t.Setenv(apiTokenEnv, "exported")

	var out, errs bytes.Buffer
	if err := run([]string{"budgets", "show", "-config", cfg}, &out, &errs); err != nil {
		t.Fatalf("budgets show: %v\n%s", err, errs.String())
	}
	if got := node.tokens[len(node.tokens)-1]; got != "Bearer exported" {
		t.Errorf("Authorization = %q, want the exported token", got)
	}
}

// AN EXPORTED TOKEN AND -api NEED NO CONFIG. The Tier A file is read for the
// node's ADDRESS alone, and the token is the invocation's environment and
// nothing else, so an operator who named the node and exported a token has
// supplied both and can act on a node whose config this machine does not hold
// — a laptop, a CI job. One who exported nothing reaches the node all the
// same, sending no credential: a node that requires one answers the 401 that
// names the variable, and a development principal on a loopback bind needs
// none.
//
// Mutation: read Tier A whenever the token is absent, or before -api is
// consulted, and the command fails on a config file nothing needed.
func TestAnExportedTokenAndAURLNeedNoConfig(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	missing := filepath.Join(t.TempDir(), "nowhere.yaml")

	if _, _, err := cliIn(t, tokenEnviron("exported"),
		"budgets", "show", "-config", missing, "-api", node.server.URL); err != nil {
		t.Fatalf("budgets show with -api and an exported token = %v, want no config read", err)
	}
	if got := node.tokens[len(node.tokens)-1]; got != "Bearer exported" {
		t.Errorf("Authorization = %q, want the exported token", got)
	}

	if _, _, err := cliIn(t, noEnviron,
		"budgets", "show", "-config", missing, "-api", node.server.URL); err != nil {
		t.Fatalf("budgets show with -api and no token = %v, want no config read", err)
	}
	if got := node.tokens[len(node.tokens)-1]; got != "" {
		t.Errorf("Authorization = %q with nothing exported, want no credential sent", got)
	}
}

// A NODE THAT IS NOT THERE says what to do about it. "connection refused"
// alone sends an operator to the network; the actual answer is usually that
// the engine is not running, because that is where this state lives.
func TestReachingANodeThatIsDownExplainsItself(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n"+
		"api:\n  host: 127.0.0.1\n  port: 1\n"+
		"  external_url: \"http://127.0.0.1:1\"\n"+
		"  auth:\n    admin: serve\n"+
		"    tokens:\n      - id: ops\n        token: %s\n"+
		"        grants: [worklet]\n"+
		fixtureStream(dir)+fixtureKeyring,
		filepath.Join(dir, "index.db"), cliFixtureToken)
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err == nil {
		t.Fatal("a command against a node that is not listening succeeded")
	}
	if !strings.Contains(err.Error(), "RUNNING engine") {
		t.Errorf("the error does not name the likely cause: %v", err)
	}
}

// A CONFIG THAT SERVES NO HTTP has no node to ask, and saying so beats
// dialling port 0 and reporting whatever the network layer makes of it.
func TestAConfigWithNoHTTPSurfaceSaysThereIsNoNode(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n",
		filepath.Join(dir, "index.db")) + fixtureStream(dir) + fixtureKeyring
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := cli(t, "budgets", "show", "-config", cfg)
	if err == nil {
		t.Fatal("a config with api.port 0 was dialled anyway")
	}
	if !strings.Contains(err.Error(), "api.port") {
		t.Errorf("the error does not name the field to change: %v", err)
	}
}

// A WILDCARD BIND IS NOT AN ADDRESS. `host: 0.0.0.0` says "every interface",
// which nothing can dial — so the default has to become the loopback one,
// which is the interface a command running beside the config is on.
func TestAWildcardBindResolvesToSomethingDialable(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"", "0.0.0.0", "::", "[::]"} {
		got, err := nodeBaseURL(&config.Bootstrap{
			API: config.API{Host: host, Port: 8000},
		}, "", "this node")
		if err != nil {
			t.Fatalf("host %q: %v", host, err)
		}
		if got != "http://127.0.0.1:8000" {
			t.Errorf("host %q resolved to %q, want the loopback address", host, got)
		}
	}
}

func TestBudgetsRejectsAnUnknownSubcommand(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	cfg := bootstrapForNode(t, node)
	if _, _, err := cli(t, "budgets", "explode", "-config", cfg); err == nil {
		t.Fatal("an unknown subcommand was accepted")
	}
}

var _ = time.Now

// TWO CONFIG DOCUMENTS IS A REFUSAL, and it must be reachable.
//
// The guard used to be conjoined with "a positional subject was already
// taken", which made it unreachable on the exact input it was written for:
// `crewlet migrate a.yaml b.yaml` puts both names in the tail with no
// subject, so neither branch fired and the command fell through to
// ./crewlet.yaml — migrating, for real and without -check, a database the
// operator never named.
func TestMigrateRefusesLeftoverPositionalArguments(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)
	other := filepath.Join(dir, "other.yaml")
	if err := os.WriteFile(other, []byte("node:\n  id: other\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"two positionals after the flag", []string{"migrate", "-check", cfg, other}},
		{"two positionals before the flag", []string{"migrate", cfg, other, "-check"}},
		{"two positionals, no flag at all", []string{"migrate", cfg, other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := cli(t, tc.args...)
			if err == nil {
				t.Fatal("two config documents were accepted; the command silently " +
					"acted on ./crewlet.yaml instead of either file named")
			}
			if !strings.Contains(err.Error(), "at most one config document") {
				t.Errorf("error = %v, want the one-document refusal", err)
			}
		})
	}
}

// AND NAMING IT TWICE, once positionally and once with -config, is refused
// rather than silently resolved — they would have to agree and nothing
// checks that they do. `run` already had this guard; migrate did not.
func TestMigrateRefusesAConfigNamedTwice(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)

	_, _, err := cli(t, "migrate", cfg, "-config", cfg, "-check")
	if err == nil {
		t.Fatal("the config document was accepted twice over")
	}
	if !strings.Contains(err.Error(), "named twice") {
		t.Errorf("error = %v, want the named-twice refusal", err)
	}
}

// The single positional still WORKS, so the cases above are the refusal
// firing rather than positional support being removed.
func TestMigrateAcceptsASinglePositionalConfig(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapForStore(t, dir)

	if _, _, err := cli(t, "migrate", cfg); err != nil {
		t.Fatalf("a single positional config was refused: %v", err)
	}
	schemas, err := store.Pending(context.Background(),
		filepath.Join(dir, "index.db"), store.Options{})
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	node := schemaOf(t, schemas, store.EstateNode)
	if len(node.Applied) == 0 || len(node.Pending) != 0 {
		t.Errorf("applied %d, pending %d: the named document was not the one migrated",
			len(node.Applied), len(node.Pending))
	}
}

// schemaOf picks one estate's report out of Pending's answer.
func schemaOf(t *testing.T, schemas []store.Schema, want store.Estate) store.Schema {
	t.Helper()
	for _, s := range schemas {
		if s.Estate == want {
			return s
		}
	}
	t.Fatalf("Pending reported no %s estate: %+v", want, schemas)
	return store.Schema{}
}

// AN OFFLINE COMMAND AGAINST A SCRATCH STORE IS REFUSED, AND CREATES NOTHING.
// The store is deleted at the node's next boot, so a revision, a secret or a
// migration written into it would be lost without a word — and opening it at
// all would create the replicated estate a node without `data` must not have.
func TestOfflineStoreCommandsRefuseAScratchStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := fmt.Sprintf("node:\n  id: agent-1\n  roles: [seats]\nstore:\n  path: %s\n"+
		"  scratch: true\nstream:\n  leaf:\n    urls: [\"nats-leaf://data-a.example.com:7422\"]\n"+
		"coordination:\n  type: embedded-kv\n"+fixtureKeyring,
		filepath.Join(dir, "index.db"))
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"migrate", "-config", cfg},
		{"config", "show", "-config", cfg},
	} {
		_, _, err := cli(t, args...)
		if err == nil || !strings.Contains(err.Error(), "store.scratch") {
			t.Errorf("%v: err = %v, want a refusal naming store.scratch", args, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "config.yaml" {
			t.Errorf("a refused command left %s behind", entry.Name())
		}
	}
}

// THE OFFLINE COMMANDS TOUCH THE REPLICATED ESTATE WHERE THE CONFIG PUTS IT, OR
// NOT AT ALL.
//
// store.replicated_path moves that database to another volume, and a command
// that derived its path from store.path alone reported and migrated a fresh
// database it had just created beside the node's own — leaving the one the
// engine opens exactly as far behind as it found it, and a stray estate on the
// wrong disk. `config` and `secrets` read nothing a state log applies, so they
// must not open it at all.
func TestOfflineCommandsHonourTheReplicatedPath(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	elsewhere := filepath.Join(t.TempDir(), "estate.db")
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n  replicated_path: %s\n"+
		"secrets:\n  active_key_id: k1\n  keys:\n    - id: k1\n      material: %q\n",
		filepath.Join(dir, "index.db"), elsewhere,
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))) + fixtureStream(dir)
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := cli(t, "migrate", "-config", cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	schema, err := store.PendingEstate(context.Background(), store.EstateReplicated,
		elsewhere, store.Options{})
	if err != nil {
		t.Fatalf("read the configured replicated estate: %v", err)
	}
	if len(schema.Applied) == 0 || len(schema.Pending) != 0 {
		t.Errorf("the configured replicated estate has %d applied and %d pending: "+
			"migrate did not migrate the file the engine opens",
			len(schema.Applied), len(schema.Pending))
	}

	stray := filepath.Join(dir, "crewlet-replicated.db")
	for _, args := range [][]string{
		{"config", "show", "-config", cfg},
		{"secrets", "list", "-config", cfg},
	} {
		_, _, _ = cli(t, args...)
		if _, err := os.Stat(stray); err == nil {
			t.Errorf("%v created %s beside store.path, which "+
				"store.replicated_path moved elsewhere", args, stray)
			_ = store.RemoveCopy(stray)
		}
	}
}
