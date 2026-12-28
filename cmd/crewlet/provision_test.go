package main

import (
	"bytes"
	"errors"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/provision"
)

// storedOrgToken is GitHub's organization token as the fleet's store holds it
// in these cases.
const storedOrgToken = "ghp-stored-org-token"

// githubCompanyDoc is a company with a hook to register on an organization, a
// seat whose token is a whole ${VAR} and one whose token is written out.
const githubCompanyDoc = `
name: Nimbus
providers:
  sandbox: {fake: true}
  llm:
    main:
      model: claude-sonnet-5
integrations:
  github:
    enabled: true
    url: VENDOR
    token: "${GITHUB_ORG_TOKEN}"
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: nimbus
roles:
  - name: SWE
    handle: swe
    llm: main
  - name: PM
    handle: pm
    llm: main
    mcp_env:
      github:
        GITHUB_TOKEN: "ghp-managed-by-hand"
`

// githubCompanyFile writes githubCompanyDoc with its instance at vendor.
func githubCompanyFile(t *testing.T, vendor string) string {
	t.Helper()
	return companyAt(t, githubCompanyDoc, vendor)
}

// githubStub is a GitHub that says whose account each token is and holds no
// webhook, and records what it was asked.
type githubStub struct {
	*httptest.Server
	mu      sync.Mutex
	orgs    []string
	changed []string
}

// newGitHubStub serves the reads a dry run makes. The seat's own token is told
// apart from the organization's, which is the only one bearers lists.
func newGitHubStub(t *testing.T) *githubStub {
	t.Helper()
	stub := &githubStub{}
	stub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		stub.mu.Lock()
		if token != "ghp-managed-by-hand" && !slices.Contains(stub.orgs, token) {
			stub.orgs = append(stub.orgs, token)
		}
		if r.Method != http.MethodGet {
			stub.changed = append(stub.changed, r.Method+" "+r.URL.Path)
		}
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/user") {
			_, _ = io.WriteString(w, `{"login":"nimbus-bot","id":9}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(stub.Close)
	return stub
}

// bearers is each organization credential the stub was asked with, once.
func (s *githubStub) bearers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.orgs)
}

// writes is every request that would have changed something at GitHub.
func (s *githubStub) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.changed)
}

func provisionCmd(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := run(append([]string{"github", "provision"}, args...), &out, &errs)
	return out.String(), errs.String(), err
}

// A DRY RUN READS THE VENDOR AND CHANGES NOTHING THERE, and says so. It needs
// no sink, because it mints nothing: requiring one would make the safe command
// harder to run than the dangerous one.
func TestADryRunReportsAndChangesNothing(t *testing.T) {
	t.Setenv("GITHUB_ORG_TOKEN", storedOrgToken)
	vendor := newGitHubStub(t)
	out, errs, err := provisionCmd(t, githubCompanyFile(t, vendor.URL), "-dry-run",
		"-public-url", "https://crewlet.example.com")
	if err != nil {
		t.Fatalf("dry run: %v (%s)", err, errs)
	}
	if got := vendor.writes(); len(got) != 0 {
		t.Errorf("a dry run changed GitHub: %v", got)
	}
	if !strings.Contains(out, "no webhook will be registered") {
		t.Errorf("the dry run does not say it registers nothing:\n%s", out)
	}
	if !strings.Contains(out, "Authenticated as nimbus-bot") {
		t.Errorf("the dry run does not report what it read:\n%s", out)
	}
	// AND NO CREDENTIAL APPEARS. This output is pasted into tickets.
	if strings.Contains(out, "ghp-") {
		t.Errorf("the report leaked a credential:\n%s", out)
	}
}

// A REAL RUN WITH NOWHERE TO PUT WHAT IT MINTS IS REFUSED BEFORE IT TOUCHES
// ANYTHING. The alternative creates live credentials at the third-party app and
// prints none of them, and every one has to be found and revoked by hand.
func TestARealRunWithoutASinkIsRefused(t *testing.T) {
	t.Parallel()
	_, _, err := provisionCmd(t, githubCompanyFile(t, untouchedVendor(t)))
	if err == nil {
		t.Fatal("a run with no sink was accepted")
	}
	for _, want := range []string{"-secret-store", "-env-file", "-print"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not offer %s: %v", want, err)
		}
	}
}

// TWO SINKS ARE REFUSED RATHER THAN ORDERED: writing to both doubles the
// copies of a live credential, and a precedence rule would put it somewhere
// the operator did not ask for.
func TestTwoSinksAreRefused(t *testing.T) {
	t.Parallel()
	_, _, err := provisionCmd(t, githubCompanyFile(t, untouchedVendor(t)),
		"-print", "-env-file", filepath.Join(t.TempDir(), ".env"))
	if err == nil {
		t.Fatal("two sinks at once were accepted")
	}
	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("the refusal is unclear: %v", err)
	}
}

// THE PRINT SINK'S DESTINATION IS PER RUN, NOT PER PROCESS.
//
// It used to be per process: each provision command assigned the writer to a
// package variable just before opening its sink, and open read it back. Two
// runs in one process therefore shared one destination and raced on the
// pointer getting there, which is what the race detector reported once the
// CLI's own tests started running in parallel. Opening two sinks here is the
// whole assertion — under the old shape neither would have had a writer at
// all, because nothing outside a command ever set the variable.
func TestEachRunPrintsToTheWriterItWasGiven(t *testing.T) {
	t.Parallel()
	openPrintSink := func(t *testing.T, w io.Writer) provision.TokenSink {
		t.Helper()
		fs := flag.NewFlagSet("provision", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		sinks := addSinkFlags(fs)
		if err := fs.Parse([]string{"-print"}); err != nil {
			t.Fatalf("parse: %v", err)
		}
		companySecrets, err := openCompanyStore(noEnviron, sinks.store,
			"crewlet github provision")
		if err != nil {
			t.Fatalf("open the run's store: %v", err)
		}
		t.Cleanup(companySecrets.Close)
		sink, err := sinks.open(t.Context(), companySecrets, w)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		return sink
	}

	var first, second bytes.Buffer
	runs := []struct {
		out  *bytes.Buffer
		sink provision.TokenSink
		name string
	}{
		{out: &first, sink: openPrintSink(t, &first), name: "CREWLET_GITHUB_TOKEN_CEO"},
		{out: &second, sink: openPrintSink(t, &second), name: "CREWLET_GITHUB_TOKEN_CTO"},
	}
	for _, run := range runs {
		if err := run.sink.Record(t.Context(), run.name, "ghp-"+run.name); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	for i, run := range runs {
		other := runs[1-i]
		if !strings.Contains(run.out.String(), run.name) {
			t.Errorf("the run's own credential did not reach its writer: %q", run.out.String())
		}
		if strings.Contains(run.out.String(), other.name) {
			t.Errorf("one run's credential was printed into the other run's "+
				"output, so an operator is handed a secret they did not mint: %q",
				run.out.String())
		}
	}
}

// THE ORGANIZATION'S TOKEN IS WHAT THE RUN REGISTERS HOOKS WITH, so a run
// where it resolves to nothing is refused naming the field and its variable,
// before GitHub's first 401.
func TestARunWithoutTheOrganizationsTokenSaysWhy(t *testing.T) {
	t.Setenv("GITHUB_ORG_TOKEN", "")
	_, _, err := provisionCmd(t, githubCompanyFile(t, untouchedVendor(t)), "-print")
	if err == nil {
		t.Fatal("a run with no organization token was accepted")
	}
	for _, want := range []string{"integrations.github.token", "GITHUB_ORG_TOKEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
}

func TestProvisionNeedsExactlyOneCompanyDocument(t *testing.T) {
	t.Parallel()
	company := githubCompanyFile(t, untouchedVendor(t))
	for _, args := range [][]string{
		{},
		{company, company},
		{"-dry-run"},
	} {
		if _, _, err := provisionCmd(t, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestAnUnknownIntegrationCommandIsRefused(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	if err := run([]string{"github", "nonesuch"}, &out, &errs); err == nil {
		t.Fatal("an unknown github command was accepted")
	}
}

// EVERY VENDOR THE BINARY ROUTES HAS COMMANDS, AND EVERY VENDOR WITH
// COMMANDS IS ROUTED.
//
// run()'s case list and [vendorCommands] are two hand-written lists naming
// the same thing, and a vendor in one and not the other fails in a way
// nobody sees: added to run() alone, `crewlet <vendor>` answers "no commands
// for" instead of a usage line; added to the table alone, the whole vendor
// is unreachable and the table reads as though it works.
func TestEveryRoutedVendorHasCommands(t *testing.T) {
	t.Parallel()

	routed := map[string]bool{}
	for _, cmd := range dispatchedCommands(t) {
		if _, ok := vendorCommands[cmd]; ok {
			routed[cmd] = true
		}
	}
	for vendor := range vendorCommands {
		if !routed[vendor] {
			t.Errorf("vendorCommands has %q but run() never dispatches to "+
				"runIntegration for it, so none of its commands can be reached",
				vendor)
		}
	}
	// The other direction: a vendor run() routes with nothing behind it.
	// Read off the same case clause, so a vendor added there is caught
	// whether or not anyone remembered this test.
	for _, cmd := range dispatchedCommands(t) {
		if !isVendorCase(t, cmd) {
			continue
		}
		if len(vendorCommands[cmd]) == 0 && len(retiredCommands[cmd]) == 0 {
			t.Errorf("run() dispatches %q to runIntegration but vendorCommands "+
				"has no entry, so every invocation answers an internal error", cmd)
		}
	}
}

// isVendorCase reports whether a command in run() is one of the vendor
// cases — the clause whose body calls runIntegration.
func isVendorCase(t *testing.T, command string) bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing main.go: %v", err)
	}
	var vendor bool
	ast.Inspect(file, func(n ast.Node) bool {
		clause, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		var calls bool
		ast.Inspect(clause, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "runIntegration" {
				calls = true
			}
			return true
		})
		if !calls {
			return true
		}
		for _, expr := range clause.List {
			lit, ok := expr.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquoting %s: %v", lit.Value, err)
			}
			if value == command {
				vendor = true
			}
		}
		return true
	})
	return vendor
}

// A VENDOR'S USAGE NAMES THE COMMANDS IT ACTUALLY HAS — no more.
//
// The usage text used to be written by hand beside the dispatch switch, and
// it opened with a `provision` line for every vendor. Confluence has an
// import and no provision, so `crewlet confluence` advertised a command that
// answers "unknown confluence command" when you run it.
func TestVendorUsageNamesOnlyRealCommands(t *testing.T) {
	t.Parallel()

	for vendor, commands := range vendorCommands {
		var out bytes.Buffer
		if err := runIntegration(invocation{environ: noEnviron}, vendor, nil, io.Discard, &out); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%s: bare invocation returned %v, want the help sentinel", vendor, err)
		}
		usage := out.String()
		for _, command := range commands {
			if !strings.Contains(usage, "crewlet "+vendor+" "+command.sub) {
				t.Errorf("%s: usage never names %q:\n%s", vendor, command.sub, usage)
			}
			if command.run == nil {
				// An advertised row with nothing behind it is the same
				// defect one level in: usage names it, and running it
				// panics instead of answering.
				t.Errorf("%s: %q is advertised and runs nothing", vendor, command.sub)
				continue
			}
			// AND IT REACHES THAT RUNNER. `-h` makes every subcommand
			// print its flags and stop, which is the cheapest proof that
			// the dispatch found it rather than falling through.
			if err := runIntegration(invocation{environ: noEnviron}, vendor, []string{command.sub, "-h"},
				io.Discard, io.Discard); errors.Is(err, errUnknownSub) {
				t.Errorf("%s: usage names %q but dispatch does not reach it",
					vendor, command.sub)
			}
		}
		// AN UNKNOWN SUBCOMMAND IS AN ERROR, not a usage dump: a typo
		// answered with help reads as though the command was accepted.
		if err := runIntegration(invocation{environ: noEnviron}, vendor, []string{"nonesuch"},
			io.Discard, io.Discard); !errors.Is(err, errUnknownSub) {
			t.Errorf("%s: an unknown subcommand returned %v, want an unknown-command error",
				vendor, err)
		}
		// Every subcommand spelled in the usage must be dispatchable, and
		// every one it lists as retired must answer with its retirement.
		for line := range strings.SplitSeq(strings.TrimSpace(usage), "\n") {
			if rest, retired := strings.CutPrefix(line, "retired: "); retired {
				fields := strings.Fields(rest)
				if len(fields) < 3 || retiredCommands[vendor][strings.TrimSuffix(fields[2], ":")] == "" {
					t.Errorf("%s: usage lists %q as retired, which is not", vendor, line)
					continue
				}
				err := runIntegration(invocation{environ: noEnviron}, vendor,
					[]string{strings.TrimSuffix(fields[2], ":")}, io.Discard, io.Discard)
				if err == nil || errors.Is(err, errUnknownSub) || errors.Is(err, flag.ErrHelp) {
					t.Errorf("%s: retired %q answered %v, want its retirement", vendor, fields[2], err)
				}
				continue
			}
			// "usage: crewlet <vendor> <sub> …", and the continuation
			// lines are the same without the lead — so the subcommand is
			// found relative to "crewlet", not from the start of the line.
			fields := strings.Fields(line)
			at := slices.Index(fields, "crewlet")
			if at < 0 || len(fields) < at+3 {
				t.Fatalf("%s: unreadable usage line %q", vendor, line)
			}
			sub := fields[at+2]
			if !slices.ContainsFunc(commands, func(c vendorCommand) bool {
				return c.sub == sub
			}) {
				t.Errorf("%s: usage advertises %q, which dispatches to nothing:\n%s",
					vendor, sub, usage)
			}
		}
	}
}

// A REFUSAL NAMES WHAT TO CHANGE, and there are two different answers.
//
// The message said "no -public-url" and named nothing else, which was already
// only one of the ways to reach it: the value comes from the flag OR from the
// deployment's own `api.external_url`. There used to be a THIRD — the address
// was a Tier B field, so it could be SET and still resolve to nothing, a whole
// ${VAR} this process could not see becoming "" rather than the text of the
// variable — and moving it to Tier A, which resolves before it decodes,
// removed that state rather than the message for it.
func TestTheMissingPublicBaseRefusalNamesTheRightThing(t *testing.T) {
	t.Parallel()
	t.Run("no Tier A was read at all", func(t *testing.T) {
		got := noPublicBase(nil)
		if !strings.Contains(got, "-public-url") || !strings.Contains(got, "-config") {
			t.Errorf("the refusal names only one of the two sources: %q", got)
		}
	})
	t.Run("a Tier A that sets no address", func(t *testing.T) {
		boot := config.DefaultBootstrap()
		got := noPublicBase(&boot)
		if !strings.Contains(got, "api.external_url") {
			t.Errorf("the refusal does not name the field it came from: %q", got)
		}
		if !strings.Contains(got, "-public-url") {
			t.Errorf("the refusal does not name the one-off override: %q", got)
		}
	})
	t.Run("the flag wins only when it was typed", func(t *testing.T) {
		boot := config.DefaultBootstrap()
		boot.API.ExternalURL = "https://from-the-file.example.com/"
		if got := webhookBase("", &boot); got != "https://from-the-file.example.com" {
			t.Errorf("an untyped flag took the deployment's address as %q", got)
		}
		if got := webhookBase("https://typed.example.com/", &boot); got != "https://typed.example.com" {
			t.Errorf("a typed flag did not win: %q", got)
		}
		if got := webhookBase("", nil); got != "" {
			t.Errorf("no flag and no Tier A produced %q, want empty", got)
		}
		if got := webhookBaseKey(nil); got != "api.external_url" {
			t.Errorf("with no Tier A a pass is told to set %q, want the "+
				"key of a deployment with no public listener", got)
		}
	})
}

// BEHIND A PUBLIC LISTENER A VENDOR IS HANDED THE PUBLIC ADDRESS, and a refusal
// names the key that address is read from.
//
// Once `api.public` is set every webhook route is served only on that listener
// and `api.external_url` answers 404 for each of them — so a command that built
// its hooks, manifests and redirects on the person's address registered every
// one of them where nothing delivers, while the reconcile loop, reading the
// vendors' address, re-pointed them on its next tick. And a Tier A with a public
// listener and no address of its own was told to set `api.external_url`, which
// was set, and which nothing building a vendor URL reads.
func TestBehindAPublicListenerAVendorIsHandedThePublicAddress(t *testing.T) {
	t.Parallel()
	boot := config.DefaultBootstrap()
	boot.API.ExternalURL = "https://admin.example.com/"
	boot.API.Public = config.APIPublic{Port: 8443, ExternalURL: "https://hooks.example.com/"}

	if got := webhookBase("", &boot); got != "https://hooks.example.com" {
		t.Errorf("an untyped flag built vendor URLs on %q, want the public "+
			"listener's address", got)
	}
	if got := webhookBase("https://typed.example.com", &boot); got != "https://typed.example.com" {
		t.Errorf("a typed flag did not win over the public listener: %q", got)
	}
	if got := webhookBaseKey(&boot); got != "api.public.external_url" {
		t.Errorf("a pass with no address is told to set %q, want the public "+
			"listener's key", got)
	}

	// THE PUBLIC LISTENER WITH NO ADDRESS OF ITS OWN, which Tier A allows
	// off an ingress node: there is no vendor address at all — never the
	// person's borrowed — and the refusal names the key that is missing.
	boot.API.Public.ExternalURL = ""
	if got := webhookBase("", &boot); got != "" {
		t.Errorf("a public listener with no address built vendor URLs on %q, "+
			"want none", got)
	}
	got := noPublicBase(&boot)
	if !strings.Contains(got, "`api.public.external_url`") {
		t.Errorf("the refusal does not name the key the address is read from: %q", got)
	}
	if strings.Contains(got, "`api.external_url`") {
		t.Errorf("the refusal names the person's address, which is set and "+
			"which no vendor URL is built on: %q", got)
	}
}

// outrankRoute is a store a provisioning run reads through that holds held:
// the args that send the run there and the environment it runs in, and the
// node, where the route is one.
type outrankRoute struct {
	name string
	open func(t *testing.T, held map[string]string) (args []string, node *revealNode)
	// says is what a refusal names the store by.
	says func(args []string, node *revealNode) string
}

var outrankRoutes = []outrankRoute{
	{
		name: "through a running node",
		open: func(t *testing.T, held map[string]string) ([]string, *revealNode) {
			node := newRevealNode(t, held)
			return []string{"-api", node.server.URL,
				"-config", filepath.Join(t.TempDir(), "absent.yaml")}, node
		},
		says: func(_ []string, node *revealNode) string {
			return "read through the running node at " + node.server.URL
		},
	},
	{
		name: "on the fleet's store, with the engine stopped",
		open: func(t *testing.T, held map[string]string) ([]string, *revealNode) {
			cfg := bootstrapWithKeyring(t, "k1")
			for name, value := range held {
				if _, errs, err := secretsCmd(t, cfg, "set", name, "-value", value); err != nil {
					t.Fatalf("seed %s: %v (%s)", name, err, errs)
				}
			}
			return []string{"-config", cfg}, nil
		},
		says: func(args []string, _ *revealNode) string {
			boot, err := loadBootstrapForStore(args[len(args)-1])
			if err != nil {
				return err.Error()
			}
			return "the fleet's store, reached through this node's broker on " +
				boot.Stream.StoreDir + " (this node's engine is stopped)"
		},
	},
}

// A SINK THE COMPANY'S STORE OUTRANKS IS REFUSED BEFORE THE VENDOR, where the
// store holds a name the run can mint into: the engine resolves ${VAR} from
// the store first, so an -env-file or -print value minted for a stored name is
// never read. Each provisioner, through a running node and on the fleet's
// store reached directly alike, refuses such a run naming the store, the
// names, the sink and -secret-store, reaching no vendor, printing only the
// route line, writing no env file and nothing through the node.
//
// Mutation: let refuseOutranked through and every row goes red; leave seats'
// tokens or a fresh webhook secret out of what can be minted, or count Slack's
// signing secret only where an install runs, and that row does.
func TestASinkTheStoreOutranksIsRefusedBeforeTheVendor(t *testing.T) {
	t.Parallel()
	const public = "-public-url=https://crewlet.example.com"
	for _, tc := range []struct {
		name   string
		args   []string
		held   map[string]string
		vendor string
	}{
		{"github provision -recreate-webhooks",
			[]string{"github", "provision", public, "-recreate-webhooks"},
			map[string]string{"GITHUB_WEBHOOK_SECRET": "a-stored-secret"}, "GitHub"},
		{"jira provision -recreate-webhook",
			[]string{"jira", "provision", public, "-recreate-webhook"},
			map[string]string{"JIRA_WEBHOOK_SECRET": "a-stored-secret"}, "Jira"},
		{"confluence provision -recreate-webhooks",
			[]string{"confluence", "provision", public, "-recreate-webhooks"},
			map[string]string{"CONFLUENCE_WEBHOOK_SECRET": "a-stored-secret"}, "Confluence"},
	} {
		for _, route := range outrankRoutes {
			for _, sinkName := range []string{"-print", "-env-file"} {
				t.Run(tc.name+", "+route.name+", "+sinkName, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					envFile := filepath.Join(dir, "minted.env")
					ledger := filepath.Join(dir, "slack-apps.json")
					sink, says := []string{"-print"}, "this run's output (-print)"
					if sinkName == "-env-file" {
						sink, says = []string{"-env-file", envFile}, "the env file "+envFile
					}
					storeArgs, node := route.open(t, maps.Clone(tc.held))
					args := append(slices.Clone(tc.args[:2]),
						companyAt(t, readerCompanyDoc, untouchedVendor(t)))
					args = append(append(args, tc.args[2:]...), sink...)
					args = append(args, storeArgs...)

					out, errs, err := cli(t, args...)
					if !errors.Is(err, errOutrankedSink) {
						t.Fatalf("err = %v, want the outranked-sink refusal\n%s%s", err, out, errs)
					}
					want := []string{"crewlet " + tc.args[0] + " provision", says,
						route.says(storeArgs, node), "-secret-store",
						"Nothing was sent to " + tc.vendor + "."}
					for name := range tc.held {
						want = append(want, "${"+name+"}")
					}
					for _, w := range want {
						if !strings.Contains(err.Error(), w) {
							t.Errorf("the refusal omits %q: %v", w, err)
						}
					}
					if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 1 ||
						!strings.Contains(lines[0], "fleet's store") &&
							!strings.Contains(lines[0], "running node") || errs != "" {
						t.Errorf("a refused run printed more than its route line:\n%s%s", out, errs)
					}
					for _, path := range []string{envFile, ledger} {
						if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
							t.Errorf("a refused run wrote %s: %v", path, statErr)
						}
					}
					if node != nil {
						node.mu.Lock()
						stored := len(node.stored)
						node.mu.Unlock()
						if stored != 0 {
							t.Errorf("a refused run wrote %d value(s) through the node", stored)
						}
					}
				})
			}
		}
	}
}

// reachedVendor is a vendor that refuses every request with a 401, and how
// many it has had: a run that reached it was not refused before it.
func reachedVendor(t *testing.T) (string, func() int) {
	t.Helper()
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"401 Unauthorized"}`)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() int {
		mu.Lock()
		defer mu.Unlock()
		return requests
	}
}

// A RUN THE STORE DOES NOT OUTRANK GOES ON TO THE VENDOR: one whose store holds
// nothing it can mint into — a webhook secret that resolves, registered as it
// is; a secret it would mint with no hook to register, for want of an address
// or, on GitHub, of a provisioning block naming where; a run whose store holds
// none of its names — one whose sink is the store itself, which reads each
// value back and records over it, and one with no store at all, which nothing
// outranks.
//
// Mutation: count a webhook secret as one the run mints whatever its flag,
// or wherever it registers no hook — no address, or no GitHub provisioning
// block — and that GitHub row is refused; ask a -secret-store run, and its row
// is; refuse on a name the store does not hold, and the empty store's row is.
func TestARunTheStoreDoesNotOutrankGoesOnToTheVendor(t *testing.T) {
	t.Parallel()
	const public = "-public-url=https://crewlet.example.com"
	const githubProvisioning = "    provisioning:\n      org: nimbus\n"
	unprovisioned := strings.Replace(readerCompanyDoc,
		"\"${GITHUB_WEBHOOK_SECRET}\"\n"+githubProvisioning, "\"${GITHUB_WEBHOOK_SECRET}\"\n", 1)
	if unprovisioned == readerCompanyDoc {
		t.Fatal("readerCompanyDoc's github block has no provisioning block to leave out")
	}
	for _, tc := range []struct {
		name  string
		args  []string
		held  map[string]string
		route bool
		// doc is the company the run reads, where it is not readerCompanyDoc.
		doc string
	}{
		{name: "github provision, a stored webhook secret it registers as it is",
			args: []string{"github", "provision", "-print", public},
			held: map[string]string{"GITHUB_WEBHOOK_SECRET": "a-stored-secret"}, route: true},
		{name: "github provision -recreate-webhooks with no address to register a hook at",
			args: []string{"github", "provision", "-print", "-recreate-webhooks"},
			held: map[string]string{"GITHUB_WEBHOOK_SECRET": "a-stored-secret"}, route: true},
		{name: "github provision -recreate-webhooks with no provisioning block to register a hook on",
			args: []string{"github", "provision", "-print", public, "-recreate-webhooks"},
			held: map[string]string{"GITHUB_WEBHOOK_SECRET": "a-stored-secret"}, route: true,
			doc: unprovisioned},
		{name: "github provision -recreate-webhooks, a store holding none of its names",
			args: []string{"github", "provision", "-env-file", "ENVFILE", public, "-recreate-webhooks"},
			held: map[string]string{"UNRELATED": "x"}, route: true},
		{name: "github provision -secret-store -recreate-webhooks, its webhook secret held",
			args: []string{"github", "provision", "-secret-store", public, "-recreate-webhooks"},
			held: map[string]string{"GITHUB_WEBHOOK_SECRET": "a-stored-secret"}, route: true},
		{name: "github provision -recreate-webhooks with no store",
			args: []string{"github", "provision", "-print", public, "-recreate-webhooks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			vendor, reached := reachedVendor(t)
			doc := tc.doc
			if doc == "" {
				doc = readerCompanyDoc
			}
			args := append(slices.Clone(tc.args[:2]), companyAt(t, doc, vendor))
			for _, arg := range tc.args[2:] {
				if arg == "ENVFILE" {
					arg = filepath.Join(t.TempDir(), "minted.env")
				}
				args = append(args, arg)
			}
			if tc.route {
				storeArgs, _ := outrankRoutes[0].open(t, maps.Clone(tc.held))
				args = append(args, storeArgs...)
			} else {
				args = append(args, "-config", filepath.Join(t.TempDir(), "absent.yaml"))
			}
			out, errs, err := cli(t, args...)
			if errors.Is(err, errOutrankedSink) {
				t.Fatalf("a run the store does not outrank was refused: %v\n%s%s", err, out, errs)
			}
			if reached() == 0 {
				t.Errorf("the run never reached the vendor: %v\n%s%s", err, out, errs)
			}
		})
	}
}
