package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/store"
)

// storePathOf is the database the Tier A at cfg names.
func storePathOf(t *testing.T, cfg string) string {
	t.Helper()
	boot, err := loadBootstrapForStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return boot.Store.Path
}

// fleetRowsOf is every value the fleet's store holds, read straight off it the
// way a command reaches it on the node the Tier A at cfg describes with its
// engine stopped ([openFleetStore]).
//
// It starts a broker of its own on the node's store directory, so a case
// closes the run it inspects first: a second broker there is refused, in this
// process as in any other — and a value read once the run has let the store
// go is one that outlived the run that wrote it.
func fleetRowsOf(t *testing.T, cfg string) map[string]string {
	t.Helper()
	boot, err := loadBootstrapForStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fs, closeFleet, err := openFleetStore(t.Context(), boot, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFleet()
	values, err := fleetSecrets(fs, boot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := values.All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Values
}

// harnessCompanyFile is a company whose one entry, "sub", names no credential
// of its own — so it reads its bundle under the conventional name — and whose
// harness is `true` for every command, and the entry as the run builds it.
func harnessCompanyFile(t *testing.T) (string, *harness.Provider) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	path := writeFile(t, dir, "company.yaml", fmt.Sprintf(`name: Acme
providers:
  sandbox: {fake: true}
  llm:
    sub:
      harness: custom
      model: m
      state_dir: %q
      overrides:
        binary: "true"
        complete_args: ["-p"]
        model_args: ["--model", "{model}"]
        output: text
        credential_paths: [".fake/creds.json"]
        host_credential_paths: [".fake/creds.json"]
        status_args: ["status"]
roles:
  # A person's seat: the custom entry stands in for a harness this suite
  # cannot install, and it can run no seat's executor.
  - name: CEO
    handle: ceo
    kind: human
`, state))
	p, err := harness.New(harness.Config{
		Key: "sub", Harness: "custom", StateDir: state,
		Timeout: time.Second, MaxConcurrent: 1,
		Overrides: map[string]any{
			"binary": "true", "complete_args": []any{"-p"},
			"model_args":            []any{"--model", "{model}"},
			"output":                "text",
			"credential_paths":      []any{".fake/creds.json"},
			"host_credential_paths": []any{".fake/creds.json"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return path, p
}

// aBundle is a credential bundle of the entry harnessCompanyFile declares,
// exported from a login of its own.
func aBundle(t *testing.T) string {
	t.Helper()
	source := bundleProvider(t)
	creds := filepath.Join(source[0].provider.Workspace().CredentialsDir(), "creds.json")
	if err := os.MkdirAll(filepath.Dir(creds), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(creds, []byte(`{"token":"from-the-rows"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := source[0].provider.ExportBundle(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// readersOfTheCompany is each `crewlet llm` report: a command that reads the
// company's stored values, and restores an entry's bundle from them into its
// credentials directory.
func readersOfTheCompany() [][]string {
	return [][]string{
		{"list"},
		{"status"},
		{"export"},
		{"export", "-secret-store"},
		{"doctor", "-no-smoke"},
	}
}

// A CLUSTER MEMBER WITH ITS ENGINE STOPPED REFUSES EVERY READER OF THE COMPANY,
// before it reads, plans or changes anything.
//
// Started alone, a member cannot reach the quorum the fleet's store needs, and
// beside running peers it would rejoin the cluster for one value, so its
// command is sent to a running member ([engine.ErrNoFleetStoreHere]). Going on
// would read every value as unset and report on a sign-in the engine does not
// use. So each such run is refused, naming `-api` and this node's Tier A: nothing
// is printed but the error, no broker is started on the store directory, and the
// entry's credentials directory is left as it was.
// Mutation: let a reader on, past a store it could not reach, and every row
// goes red.
func TestAClusterMemberWithItsEngineStoppedRefusesEveryReaderOfTheCompany(t *testing.T) {
	t.Parallel()
	cfg := clusterMemberConfig(t)
	for _, reader := range readersOfTheCompany() {
		t.Run(strings.Join(reader, " "), func(t *testing.T) {
			t.Parallel()
			company, entry := harnessCompanyFile(t)
			out, errs, err := cli(t, append([]string{"llm", reader[0], "sub", "-company", company,
				"-config", cfg}, reader[1:]...)...)
			if !errors.Is(err, engine.ErrNoFleetStoreHere) {
				t.Fatalf("err = %v, want the cluster member's refusal\n%s%s", err, out, errs)
			}
			for _, want := range []string{"-api", cfg} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal omits %q: %v", want, err)
				}
			}
			if out != "" || errs != "" {
				t.Errorf("a refused run printed:\n%s%s", out, errs)
			}
			if has, _ := entry.Workspace().HasLogin(t.Context()); has {
				t.Error("a refused report wrote a login into the entry's credentials directory")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfg), "stream")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a broker was started on the member's store directory: %v", err)
	}
}

// A STOPPED NODE READS THE FLEET'S STORE ITSELF.
//
// With the engine stopped there is no node to go through, and the store is
// still the fleet's: the command reaches it through this node's own broker
// ([openFleetStore]). It reads what the store holds, a value set while the
// engine was stopped, as here, or through a running node, and says on its first
// line which store it reached, and how.
//
// Mutation: answer a stopped node from anywhere but the fleet's store, and the
// run finds no bundle to restore.
func TestAStoppedNodeReadsTheFleetsStoreItself(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	if _, errs, err := secretsCmd(t, cfg, "set", "CREWLET_LLM_CLI_SUB_CREDENTIALS",
		"-value", aBundle(t)); err != nil {
		t.Fatalf("seed: %v (%s)", err, errs)
	}
	company, entry := harnessCompanyFile(t)
	out, errs, err := cli(t, "llm", "list", "-company", company, "-config", cfg)
	if err != nil {
		t.Fatalf("llm list with the engine stopped: %v\n%s%s", err, out, errs)
	}
	first, _, _ := strings.Cut(errs, "\n")
	for _, want := range []string{"the fleet's store", "engine is stopped", "1 of the stored values"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line does not say %q: %q", want, first)
		}
	}
	if has, _ := entry.Workspace().HasLogin(t.Context()); !has {
		t.Error("the stored bundle was not restored into the entry, which the engine would do")
	}
}

// A LOGIN WITH THE ENGINE STOPPED STORES ITS TOKEN ON THE FLEET'S STORE, and
// says who reads it when: this node's engine at its start, and a node already
// running on the same store at its next apply ([secretsStoppedNote]).
//
// Mutation: write it anywhere but the store the run read the company from, and
// the fleet's store does not hold it.
func TestALoginWithTheEngineStoppedStoresOnTheFleetsStore(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	store := llmStoreAt(t, noEnviron, "login", "-config", cfg)
	company := writeFile(t, t.TempDir(), "company.yaml",
		"name: Acme\nproviders:\n  sandbox: {fake: true}\n  llm:\n"+healthyDoctorEntry(t, "claude", "m")+
			"roles:\n  - name: CEO\n    handle: ceo\n    kind: human\n")
	var notes bytes.Buffer
	doc, keys, resolver, err := loadLLMConfig(t.Context(), company, store, "login", "claude", &notes)
	if err != nil {
		t.Fatalf("a login with the engine stopped was refused: %v", err)
	}
	providers, err := harnessProviders(doc, keys, resolver)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := loginLLM(t.Context(), loginRequest{providers: providers, key: "claude",
		tokenStdin: true, companySecrets: store, stdin: strings.NewReader("fake-pasted\n")},
		&out, &notes); err != nil {
		t.Fatalf("login -token-stdin: %v", err)
	}
	if !strings.Contains(out.String(), secretsStoppedNote) {
		t.Errorf("the write does not say who reads it when:\n%s", out.String())
	}
	store.Close()
	if got := fleetRowsOf(t, cfg)["FAKE_HARNESS_TOKEN"]; got != "fake-pasted" {
		t.Errorf("the token did not land on the fleet's store: %q", got)
	}
}

// A BROKER LOGIN OR AN IMPORT NAMES THE DOCTOR AS IT CAN BE RUN FROM WHERE IT
// RAN, with the -company, -config and -api the run was given: the doctor reads
// the company document and the store the run did, and a bare one after a run
// through -api reads this machine's Tier A instead, which may be another
// node's, or another store altogether.
//
// Mutation: leave out a flag the run was given, and every row does, the -api
// one beside a Tier A among them.
func TestALoginNamesTheDoctorAsItCanBeRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  func(t *testing.T) string
		// api is whether the run names a node with -api.
		api bool
	}{
		{name: "-api beside a Tier A", cfg: func(t *testing.T) string {
			return bootstrapWithKeyring(t, "k1")
		}, api: true},
		{name: "a node whose engine is stopped", cfg: func(t *testing.T) string {
			return bootstrapWithKeyring(t, "k1")
		}},
		{name: "no Tier A", cfg: func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "absent.yaml")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := tc.cfg(t)
			environ, flags := noEnviron, []string{"-config", cfg}
			if tc.api {
				environ = tokenEnviron("ops-token")
				flags = append(flags, "-api", newRevealNode(t, nil).server.URL)
			}
			check := func(t *testing.T, company, out string) {
				t.Helper()
				doctor := strings.Join(append([]string{"crewlet llm doctor sub -company", company},
					flags...), " ")
				lines := strings.Split(strings.TrimSpace(out), "\n")
				if last := lines[len(lines)-1]; last != "Verify it with `"+doctor+"`." {
					t.Fatalf("the run does not end on the doctor with its own flags, `%s`:\n%s",
						doctor, out)
				}
			}
			t.Run("import", func(t *testing.T) {
				company, _ := harnessCompanyFile(t)
				store := llmStoreAt(t, environ, "import", flags...)
				doc, keys, resolver, err := loadLLMConfig(t.Context(), company, store,
					"import", "sub", io.Discard)
				if err != nil {
					t.Fatalf("an import was refused: %v", err)
				}
				providers, err := harnessProviders(doc, keys, resolver)
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				if err := importLLM(t.Context(), providers, "sub", company, store,
					strings.NewReader(aBundle(t)), &out, io.Discard); err != nil {
					t.Fatalf("import: %v", err)
				}
				check(t, company, out.String())
			})
			t.Run("login", func(t *testing.T) {
				dir := t.TempDir()
				company := writeFile(t, dir, "company.yaml", fmt.Sprintf(`name: Acme
providers:
  sandbox: {fake: true}
  llm:
    sub:
      harness: custom
      model: m
      state_dir: %q
      overrides:
        binary: sh
        complete_args: ["-p"]
        model_args: ["--model", "{model}"]
        output: text
        credential_paths: [".fake/creds.json"]
        status_args: ["-c", "exit 0"]
        login_args: ["-c", 'mkdir -p "$HOME/.fake" && echo {} > "$HOME/.fake/creds.json"']
roles:
  # A person's seat: the custom entry stands in for a harness this suite
  # cannot install, and it can run no seat's executor.
  - name: CEO
    handle: ceo
    kind: human
`, filepath.Join(dir, "state")))
				out, errs, err := cliIn(t, environ, append([]string{"llm", "login", "sub",
					"-company", company}, flags...)...)
				if err != nil {
					t.Fatalf("login: %v\n%s%s", err, out, errs)
				}
				check(t, company, out)
			})
		})
	}
}

// A MISTAKE IN THE COMMAND LINE IS ANSWERED AS ONE, before any route is
// decided: on a cluster member whose engine is stopped, where every route is
// refused, a mistyped subcommand, a missing name or a `get` without -reveal is
// told what is wrong with it — not to name a running member or start the
// engine, which would not fix it. (On a solo node, a route would start its
// broker for a command line that was never going to run.)
//
// Mutation: check the command line after the store is routed, and each of
// these gets the cluster member's refusal instead.
func TestASecretsUsageErrorIsAnsweredBeforeAnyRoute(t *testing.T) {
	t.Parallel()
	cfg := clusterMemberConfig(t)
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"lsit"}, `unknown secrets command "lsit"`},
		{[]string{"get", "TOKEN"}, "pass -reveal"},
		{[]string{"get", "-reveal"}, "secrets get needs a name"},
		{[]string{"unset"}, "secrets unset needs a name"},
		{[]string{"set", "-value", "v"}, "secrets set needs a name"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			_, _, err := secretsCmd(t, cfg, tc.args...)
			if err == nil || errors.Is(err, engine.ErrNoFleetStoreHere) ||
				!strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %v, want %q", err, tc.says)
			}
		})
	}
}

// A RUN ON A NODE WHOSE ENGINE IS UP READS THE FLEET THROUGH IT.
//
// The engine holds this node's database for as long as it runs, so the lock
// routes the whole run through the node's API and the values come from the
// fleet's store: the listing, then one batch of exactly the names the command
// reads that the node lists, the entry's conventional bundle here, under the
// operator's own token.
//
// Mutation: reach the store directly whatever the lock says, and the run is
// refused a broker on the directory the engine holds — or, here, reads no
// value the node holds.
func TestARunOnARunningNodeReadsTheFleetThroughIt(t *testing.T) {
	t.Parallel()
	node := newRevealNode(t, map[string]string{"CREWLET_LLM_CLI_SUB_CREDENTIALS": aBundle(t),
		"UNREAD": "x"})
	cfg := bootstrapForURL(t, node.server.URL)
	holdTheStore(t, storePathOf(t, cfg), store.EstateNode)

	company, entry := harnessCompanyFile(t)
	if out, errs, err := cli(t, "llm", "list", "-company", company, "-config", cfg); err != nil {
		t.Fatalf("llm list on a running node: %v\n%s%s", err, out, errs)
	}
	if has, _ := entry.Workspace().HasLogin(t.Context()); !has {
		t.Error("the fleet's bundle was not restored into the entry, which the engine would do")
	}
	asked, gets := node.batches()
	if want := []string{"CREWLET_LLM_CLI_SUB_CREDENTIALS"}; len(asked) != 1 ||
		!slices.Equal(asked[0], want) || len(gets) != 0 {
		t.Errorf("asked %v and %v, want one batch of %v", asked, gets, want)
	}
	for _, token := range node.tokens {
		if token != "Bearer "+cliFixtureToken {
			t.Errorf("a request carried %q, not the operator's own token", token)
		}
	}
}

// A READ THE NODE REFUSES SAYS BOTH WHY, AND WHAT THE READ NEEDS.
//
// A machine token is refused every reveal, whatever it carries, and the
// command has no other way to the values while the engine runs. So the lock
// and the refusal are both in the error, with the token a reveal takes — and
// stopping the engine is NOT offered: it would let the command reach the store
// itself, but a node taken down to read a value is an outage to save a token.
// Nothing is printed.
func TestARefusedReadThroughTheNodeSaysBothWhyAndWhatItTakes(t *testing.T) {
	t.Parallel()
	node := newRevealNode(t, map[string]string{"CREWLET_LLM_CLI_SUB_CREDENTIALS": aBundle(t)})
	node.refuse = http.StatusForbidden
	cfg := bootstrapForURL(t, node.server.URL)
	holdTheStore(t, storePathOf(t, cfg), store.EstateNode)

	company, _ := harnessCompanyFile(t)
	out, _, err := cliIn(t, tokenEnviron("pat-of-a-person"), "llm", "list", "-company", company,
		"-config", cfg)
	if err == nil {
		t.Fatalf("a refused reveal resolved anyway:\n%s", out)
	}
	if !errors.Is(err, store.ErrLocked) {
		t.Fatalf("the lock's sentinel was lost: %v", err)
	}
	for _, want := range []string{storePathOf(t, cfg), cfg, "403", apiTokenEnv, "Tier A"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal omits %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "stop `crewlet run`") {
		t.Errorf("the refusal offers stopping the engine: %v", err)
	}
	if out != "" {
		t.Errorf("a run whose read was refused printed:\n%s", out)
	}
}

// A RUN THAT CANNOT GET THROUGH A RUNNING NODE IS TOLD ITS OWN WAY PAST.
//
// The refusal used to be the one written for `crewlet secrets set`: stop the
// engine (an outage to read a value), use "an access token" (which the reveal
// every one of these runs makes refuses), or let the environment stand in
// (which a routed read never does, and the store outranks). Through the lock
// and through -api alike, it now names the bearer the reveal takes and the
// node to take it to instead, and asks the node nothing.
func TestARunReadingTheCompanysValuesIsToldItsOwnWayPast(t *testing.T) {
	t.Parallel()
	node := newRevealNode(t, nil)
	cfg := bootstrapForURL(t, node.server.URL)
	holdTheStore(t, storePathOf(t, cfg), store.EstateNode)
	company, _ := harnessCompanyFile(t)

	for _, tc := range []struct {
		name string
		args []string
		also []string
	}{
		// THROUGH THE LOCK, -api is the way to another node; given -api,
		// the node is already chosen and the bearer is all that is missing.
		{"through the lock", []string{"-config", cfg}, []string{"-api", "api.auth.admin"}},
		{"through -api", []string{"-config", cfg, "-api", node.server.URL}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := cliIn(t, noEnviron, append([]string{"llm", "list",
				"-company", company}, tc.args...)...)
			if err == nil {
				t.Fatal("a run with no bearer for the node read its values")
			}
			for _, want := range append([]string{"crewlet llm list", apiTokenEnv,
				"Tier A", "machine token"}, tc.also...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal omits %q: %v", want, err)
				}
			}
			for _, wrong := range []string{"access token", "environment",
				"or stop `crewlet run`"} {
				if strings.Contains(err.Error(), wrong) {
					t.Errorf("the refusal offers %q, which does not get this "+
						"run past it: %v", wrong, err)
				}
			}
		})
	}
	if len(node.tokens) != 0 {
		t.Errorf("a run with no bearer asked the node %d time(s)", len(node.tokens))
	}
}

// A SCRATCH NODE IS REFUSED BY THE COMMAND THAT WAS RUN.
//
// A node without `data` has no store of the company's to reach — the fleet's
// is its members' — and the refusal names what the operator ran rather than
// `crewlet secrets`, a command they had not typed.
func TestAScratchStoreIsRefusedByTheCommandThatWasRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := seatsNodeTierA(t, dir)
	company, _ := harnessCompanyFile(t)
	_, _, err := cli(t, "llm", "list", "-company", company, "-config", cfg)
	if err == nil || !strings.Contains(err.Error(), "crewlet llm list") ||
		!strings.Contains(err.Error(), "store.scratch") || !strings.Contains(err.Error(), "-api") {
		t.Errorf("err = %v, want a refusal naming the command, store.scratch and -api", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "config.yaml" {
			t.Errorf("a refused run left %s behind", entry.Name())
		}
	}
}

// AN ENVIRONMENT-ONLY RUN DECIDES NO ROUTE. `crewlet llm list` with no Tier A
// at -config and no -api — a machine that is not a node, every reference
// exported — resolves from the environment alone, says so, and reaches no
// store: there is no node here, and no broker to start.
//
// Mutation: route a run with no Tier A and no -api, and it is refused.
func TestAnEnvironmentOnlyRunDecidesNoRoute(t *testing.T) {
	t.Parallel()
	company, _ := harnessCompanyFile(t)
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	out, errs, err := cli(t, "llm", "list", "-company", company, "-config", absent)
	if err != nil {
		t.Fatalf("llm list with no Tier A: %v\n%s", err, errs)
	}
	if !strings.Contains(errs, "no "+absent+": resolving ${VAR} from the environment only.") {
		t.Errorf("the run does not say it read the environment alone:\n%s", errs)
	}
	if !strings.Contains(out, "PROVIDER") {
		t.Errorf("the listing did not print:\n%s", out)
	}
}
