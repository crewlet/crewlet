package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A typo'd key is the failure this whole package is shaped around: every
// field has a default, so an ignored key does not fail — it silently does
// nothing, and the company runs without the setting its operator believes
// they set.
func TestUnknownFieldIsRejected(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		yaml string
		key  string
	}{
		{"top level", "name: Acme\nmisson: typo\n", "misson"},
		{"nested block", "name: Acme\nturn_engine:\n  max_iteratons: 4\n", "max_iteratons"},
		{"seat", "name: Acme\nroles:\n  - name: CEO\n    backstroy: oops\n", "backstroy"},
		{"unit", "name: Acme\nunits:\n  - name: Core\n    lede: CEO\n", "lede"},
		{"seat inside a unit", "name: Acme\nunits:\n  - name: Core\n    roles:\n      - name: CEO\n        gaol: ship\n", "gaol"},
		{"mcp server", "name: Acme\nmcp_servers:\n  - name: calc\n    commnad: uvx\n", "commnad"},
		{"per-phase llm mapping", "name: Acme\nroles:\n  - name: CEO\n    llm:\n      default: fast\n      pln: big\n", "pln"},
		{"tool annotations", "name: Acme\nmcp_servers:\n  - name: calc\n    command: uvx\n    tool_annotations:\n      calc_add: {read_onl: true}\n", "read_onl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseCompany([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("a typo'd %q was accepted", tc.key)
			}
			if !errors.Is(err, ErrUnknownField) {
				t.Fatalf("want ErrUnknownField, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("the error must name the key the operator typed; got %v", err)
			}
		})
	}
}

// NO SEAT PASS RUNS ON A MODEL OF ITS OWN ANY MORE, A SEAT KEEPS NO MEMORY OF
// ITS OWN AND NO SEAT FANS OUT THROUGH THE ENGINE, so a setting written for
// any of them is refused at the path it was written at, not loaded and
// ignored: a document that still names `llm_auxiliary`, `llm_judge` or
// `llm_subagent` (flat or in the `llm` mapping), the `learning` block, a seat's
// `learning_enabled`, the onboarding pass's turn-engine rounds, a `workers`
// template or a delegation bound has an author who believes the setting does
// something. A seat fans out with its harness's own sub-agents, and a row
// written for the engine's own is refused BY NAME, saying so (removedKeys).
//
// Mutation: drop a sub-agent entry from removedKeys and its row reads as a
// misspelling.
func TestTheRetiredSettingsAreRefusedWhereTheyAreWritten(t *testing.T) {
	t.Parallel()
	removedByName := map[string]string{
		"roles[0].llm_subagent": "roles[].llm_subagent", "roles[0].llm.subagent": "roles[].llm.subagent",
		"roles[0].workers": "roles[].workers", "workers": "workers",
		"turn_engine.delegation": "turn_engine.delegation",
	}
	rows := []struct{ name, doc, path string }{
		{"flat", "name: Acme\nroles:\n  - name: CEO\n    llm: fast\n    llm_auxiliary: cheap\n",
			"roles[0].llm_auxiliary"},
		{"in the llm mapping", "name: Acme\nroles:\n  - name: CEO\n    llm:\n      default: fast\n" +
			"      auxiliary: cheap\n", "roles[0].llm.auxiliary"},
		{"the judge, flat", "name: Acme\nroles:\n  - name: CEO\n    llm: fast\n    llm_judge: cheap\n",
			"roles[0].llm_judge"},
		{"the judge, in the llm mapping", "name: Acme\nroles:\n  - name: CEO\n    llm:\n      default: fast\n" +
			"      judge: cheap\n", "roles[0].llm.judge"},
		{"the learning block", "name: Acme\nlearning:\n  enabled: true\n", "learning"},
		{"a seat's learning", "name: Acme\nroles:\n  - {name: CEO, learning_enabled: false}\n",
			"roles[0].learning_enabled"},
		{"the onboarding rounds", "name: Acme\nturn_engine:\n  onboarding_max_tool_rounds: 10\n",
			"turn_engine.onboarding_max_tool_rounds"},
		{"the onboarding ceiling", "name: Acme\nturn_engine:\n  onboarding_max_tool_rounds_ceiling: 20\n",
			"turn_engine.onboarding_max_tool_rounds_ceiling"},
		{"the extension switch", "name: Acme\nturn_engine:\n  extension_enabled: true\n",
			"turn_engine.extension_enabled"},
		{"the extension step", "name: Acme\nturn_engine:\n  extension_round_step: 8\n",
			"turn_engine.extension_round_step"},
		{"a sub-agent chain", "name: Acme\nroles:\n  - name: CEO\n    llm: fast\n    llm_subagent: cheap\n",
			"roles[0].llm_subagent"},
		{"a sub-agent chain in the llm mapping", "name: Acme\nroles:\n  - name: CEO\n    llm:\n" +
			"      default: fast\n      subagent: cheap\n", "roles[0].llm.subagent"},
		{"a seat's worker list", "name: Acme\nroles:\n  - name: CEO\n    workers: [researcher]\n",
			"roles[0].workers"},
		{"the worker templates", "name: Acme\nworkers:\n  researcher:\n    description: reads\n",
			"workers"},
		{"the delegation bounds", "name: Acme\nturn_engine:\n  delegation:\n    max_parallel: 2\n",
			"turn_engine.delegation"},
	}
	for path := range removedByName {
		if !slices.ContainsFunc(rows, func(r struct{ name, doc, path string }) bool { return r.path == path }) {
			t.Errorf("no row is written at %s, so its refusal by name is held by nothing", path)
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseCompany([]byte(tc.doc))
			problems := Problems(err)
			if !errors.Is(err, ErrUnknownField) || len(problems) != 1 || problems[0].Path != tc.path {
				t.Fatalf("err = %v, problems = %+v, want one unknown field at %s", err, problems, tc.path)
			}
			if key, named := removedByName[tc.path]; named {
				assertRemoved(t, err, key, "harness runs its own sub-agents")
			}
		})
	}
}

// Tier A rejects a typo for the same reason, and it also rejects the Tier B
// keys that used to live beside it — a company config pointed at `crewlet
// run` must not half-load.
func TestBootstrapRejectsUnknownAndTierBKeys(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"logging:\n  level: debug\nstore:\n  paht: x.db\n",
		"name: Acme\nlogging:\n  level: debug\n",
		"roles:\n  - name: CEO\n",
	} {
		_, err := ParseBootstrap([]byte(doc), EnvOnly())
		if !errors.Is(err, ErrUnknownField) {
			t.Fatalf("want ErrUnknownField for %q, got %v", doc, err)
		}
	}
}

// A key written with nothing under it is ordinary authoring for "empty",
// and it is what a config API can produce. It must read as UNSET — the
// default applies — rather than as a wiped block.
func TestValuelessKeyIsUnset(t *testing.T) {
	t.Parallel()
	cfg, err := ParseCompany([]byte(`
name: Acme
policies:
turn_engine:
scheduling:
roles:
units:
`))
	if err != nil {
		t.Fatalf("valueless keys should load: %v", err)
	}
	if got := cfg.TurnEngine.MaxIterations; got != DefaultTurnEngine().MaxIterations {
		t.Fatalf("a valueless block wiped its defaults: max_iterations = %d", got)
	}
	if got := cfg.Scheduling; got != DefaultScheduling() {
		t.Fatalf("a valueless scheduling block wiped its defaults: %+v", got)
	}
	if len(cfg.Roles) != 0 || len(cfg.Policies) != 0 {
		t.Fatal("a valueless list should read as empty")
	}
}

func TestParseCompanyRejectsNonMappings(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{"", "- a\n- b\n", "just a string\n"} {
		if _, err := ParseCompany([]byte(doc)); err == nil {
			t.Fatalf("a %q document was accepted as a company config", doc)
		}
	}
}

func TestParseCompanyRequiresAName(t *testing.T) {
	t.Parallel()
	_, err := ParseCompany([]byte("mission: ship\n"))
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("want ErrMissing, got %v", err)
	}
	if !strings.Contains(err.Error(), "name") {
		t.Fatalf("the error must name the field; got %v", err)
	}
}

// AN EMPTY TIER A FILE IS REFUSED, NAMING THE ONE THING IT CANNOT DEFAULT.
//
// It used to load: every field defaulted, and a company ran on the defaults
// alone. The keyring has no default — a key the engine invented would be one
// no other node holds, and every record on every state log is signed under
// it — so an empty file is a node that cannot start, and saying so here is
// what `crewlet validate` is for.
func TestAnEmptyBootstrapIsRefusedForItsKeyring(t *testing.T) {
	t.Parallel()
	_, err := ParseBootstrap(nil, EnvOnly())
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("an empty bootstrap: err = %v, want ErrMissing", err)
	}
	if !strings.Contains(err.Error(), "secrets.keys") {
		t.Errorf("the refusal does not name the keyring: %v", err)
	}
}

// AND A KEYRING IS ALL A TIER A FILE NEEDS: everything else defaults, and a
// company runs on the defaults alone.
func TestAKeyringAloneTakesEveryOtherDefault(t *testing.T) {
	t.Parallel()
	cfg, err := ParseRunnableBootstrap(nil, EnvOnly())
	if err != nil {
		t.Fatalf("a bootstrap holding only its keyring should load: %v", err)
	}
	want := DefaultBootstrap()
	if cfg.Store.Path != want.Store.Path || cfg.Stream.Type != want.Stream.Type ||
		cfg.API.Host != want.API.Host || cfg.ServesAPI() {
		t.Fatalf("a keyring-only bootstrap did not take the defaults: %+v", cfg)
	}
}

func TestLoadFromDisk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "company.yaml")
	if err := os.WriteFile(path, []byte("name: Acme\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadCompany(t.Context(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "Acme" {
		t.Fatalf("name = %q", cfg.Name)
	}
	if _, err := LoadCompany(t.Context(), filepath.Join(dir, "missing.yaml"), nil, nil); err == nil {
		t.Fatal("a missing file should fail")
	}
}

// A FILE IS RESTORED AGAINST ITS PRIOR REVISION ONLY WHEN IT IS A REDACTED
// READ, and the prior is asked for nothing otherwise: answering it opens a
// store, which a file with no mask has no reason to do. A prior that cannot be
// read fails the load, saying the file's masks are why it was asked; one that
// answers restores each mask before the rules judge it, under both loaders.
func TestAFileIsRestoredAgainstItsPriorOnlyWhenItCarriesAMask(t *testing.T) {
	t.Parallel()
	const doc = `name: Acme
providers:
  sandbox: {fake: true}
  llm:
    main:
      model: sonnet
      auth: {mode: api-key, api_key: "%s"}
roles:
  - name: CEO
    handle: ceo
    llm: main
`
	write := func(t *testing.T, key string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "company.yaml")
		if err := os.WriteFile(path, []byte(strings.Replace(doc, "%s", key, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	prior, err := ParseCompany([]byte(strings.Replace(doc, "%s", "sk-ant-the-stored-one", 1)))
	if err != nil {
		t.Fatal(err)
	}
	loaders := map[string]func(string, PriorRevision) (*Company, error){
		"LoadCompany": func(path string, prior PriorRevision) (*Company, error) {
			return LoadCompany(t.Context(), path, prior, nil)
		},
		"LoadCompanyToRun": LoadCompanyToRun,
	}
	for name, load := range loaders {
		t.Run(name, func(t *testing.T) {
			asked := 0
			answer := func() (*Company, error) { asked++; return prior, nil }

			if _, err := load(write(t, "${ANTHROPIC_API_KEY}"), answer); err != nil {
				t.Fatalf("a file with no mask: %v", err)
			}
			if asked != 0 {
				t.Errorf("a file with no mask asked for its prior %d times", asked)
			}

			got, err := load(write(t, Redacted), answer)
			if err != nil {
				t.Fatalf("a redacted read with a prior to restore it from: %v", err)
			}
			if key := got.Providers.LLM["main"].Auth.APIKey; key != "sk-ant-the-stored-one" {
				t.Errorf("the restored key is %q, not the prior's", key)
			}

			unreadable := errors.New("the store is held by another process")
			_, err = load(write(t, Redacted), func() (*Company, error) { return nil, unreadable })
			if !errors.Is(err, unreadable) || !strings.Contains(err.Error(), "redacted") {
				t.Errorf("an unreadable prior = %v, want its error and why it was asked", err)
			}

			for what, none := range map[string]PriorRevision{
				"no prior":      nil,
				"no active one": func() (*Company, error) { return nil, nil },
			} {
				_, err := load(write(t, Redacted), none)
				if err == nil || !strings.Contains(err.Error(), "providers.llm.main.auth.api_key") {
					t.Errorf("%s: a mask nothing answers = %v, want a refusal naming its field", what, err)
				}
			}
		})
	}
}

// Every validator reports EVERY failure it finds. A config author fixing
// one field at a time through a validate-edit loop pays a round trip per
// mistake, and the mistakes here are usually made together.
func TestValidationReportsEveryFailureAtOnce(t *testing.T) {
	t.Parallel()
	_, err := ParseCompany([]byte(`
name: Acme
token_budget: {week: -1}
notification_coalesce_max_batch: 0
turn_engine:
  max_iterations: 0
  delegation_depth_limit: 0
`))
	if err == nil {
		t.Fatal("expected failures")
	}
	for _, want := range []string{
		"token_budget.week", "notification_coalesce_max_batch",
		"turn_engine.max_iterations", "turn_engine.delegation_depth_limit",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should name %s; got:\n%v", want, err)
		}
	}
}

// A FRACTION IN A WHOLE-NUMBER FIELD IS REFUSED, NAMING THE FIELD — never
// truncated.
//
// The decoder read `api.port: 8080.9` as 8080 and `max_iterations: 3.7` as 3
// without a word, so a config ran on a value its author never wrote. A number
// that IS whole in another spelling (`8080.0`, `1e3`) is the number it spells,
// and a field that takes fractions takes one.
func TestAFractionInAWholeNumberFieldIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		parse func() error
		path  string
	}{
		{"a Tier A port", func() error {
			_, err := ParseRunnableBootstrap([]byte("api:\n  port: 8080.9\n"), NewResolver(MapSource{}))
			return err
		}, "api.port"},
		{"a Tier B round cap", func() error {
			_, err := ParseCompany([]byte("name: Acme\nturn_engine:\n  max_iterations: 3.7\n"))
			return err
		}, "turn_engine.max_iterations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.parse()
			if !errors.Is(err, ErrShape) {
				t.Fatalf("err = %v, want a wrong shape — the fraction would be dropped", err)
			}
			problems := Problems(err)
			if len(problems) != 1 || problems[0].Path != tc.path || problems[0].Line == 0 {
				t.Fatalf("problems = %+v, want one at %s with its line", problems, tc.path)
			}
			if !strings.Contains(problems[0].Message, "not a whole number") {
				t.Errorf("message = %q, want it to say the value is not a whole number", problems[0].Message)
			}
		})
	}

	for _, whole := range []string{"8080.0", "8.08e3"} {
		cfg, err := ParseRunnableBootstrap([]byte(Served("api:\n  port: "+whole+"\n")), NewResolver(MapSource{}))
		if err != nil || cfg.API.Port != 8080 {
			t.Errorf("api.port: %s = (%v, %v), want 8080 — a whole number in another spelling", whole, cfg, err)
		}
	}
	cfg, err := ParseRunnableBootstrap([]byte("coordination:\n  lease_ttl_seconds: 22.5\n"), NewResolver(MapSource{}))
	if err != nil || cfg.Coordination.LeaseTTLSeconds != 22.5 {
		t.Errorf("a fractional lease TTL = (%v, %v), want 22.5 — that field takes fractions", cfg, err)
	}
}

// A NUMBER THAT IS NOT FINITE IS REFUSED, NAMING THE FIELD, in both tiers and
// through a Tier A reference.
//
// YAML spells NaN and infinity (`.nan`, `.inf`), the decoder reads either
// into a fractional field faithfully, and NaN then fails every comparison a
// validator bounds a value with — so `lease_ttl_seconds: .nan` passed "not
// negative", `notification_coalesce_window_seconds: .nan` passed "0..60",
// and each became a duration Go leaves undefined. Every spelling the decoder
// reads as one is asked, and a finite fraction beside them still loads.
//
// Mutation: drop refuseNonFinite from decodeNode, and every case loads.
func TestANumberThatIsNotFiniteIsRefused(t *testing.T) {
	t.Parallel()
	parsers := []struct {
		name  string
		path  string
		parse func(value string) error
	}{
		{"a Tier A lease TTL", "coordination.lease_ttl_seconds", func(v string) error {
			_, err := ParseRunnableBootstrap([]byte("coordination:\n  lease_ttl_seconds: "+v+"\n"),
				NewResolver(MapSource{}))
			return err
		}},
		{"a Tier A reference", "store.busy_timeout_seconds", func(v string) error {
			_, err := ParseRunnableBootstrap([]byte("store:\n  busy_timeout_seconds: \"${BUSY}\"\n"),
				NewResolver(MapSource{"BUSY": v}))
			return err
		}},
		{"a Tier B window", "notification_coalesce_window_seconds", func(v string) error {
			_, err := ParseCompany([]byte("name: Acme\nnotification_coalesce_window_seconds: " + v + "\n"))
			return err
		}},
	}
	for _, p := range parsers {
		for _, value := range []string{".nan", ".NaN", ".NAN", ".inf", "+.Inf", "-.INF"} {
			t.Run(p.name+"/"+value, func(t *testing.T) {
				t.Parallel()
				err := p.parse(value)
				if !errors.Is(err, ErrShape) {
					t.Fatalf("%s: %s = %v, want a wrong shape — no setting has a meaning for it",
						p.path, value, err)
				}
				problems := Problems(err)
				if len(problems) != 1 || problems[0].Path != p.path || problems[0].Line == 0 {
					t.Fatalf("problems = %+v, want one at %s with its line", problems, p.path)
				}
				if !strings.Contains(problems[0].Message, "not a finite number") {
					t.Errorf("message = %q, want it to say the value is not a finite number",
						problems[0].Message)
				}
			})
		}
		if err := p.parse("2.5"); err != nil && errors.Is(err, ErrShape) {
			t.Errorf("%s: a finite fraction was refused as a wrong shape: %v", p.path, err)
		}
	}
}

// A TURN-ENGINE ZERO THAT MEANS SOMETHING SURVIVES THE STORE.
//
// executor_min_budget_tokens: 0 is no launch floor. A stored revision is
// decoded onto the defaults and an encoder drops a zero int, so the zero, held
// as a plain number, came back from the store as the default the company had
// turned off — the floor back in place — on the first read after the write.
// Unset still takes the default.
func TestATurnEngineZeroSurvivesTheStore(t *testing.T) {
	t.Parallel()
	silent := mustCompany(t, "name: Acme\n")
	if got := silent.TurnEngine.ExecutorFloor(); got != defaultExecutorMinBudgetTokens {
		t.Errorf("an unset launch floor is %d, want the shipped %d", got, defaultExecutorMinBudgetTokens)
	}

	off := mustCompany(t, "name: Acme\nturn_engine:\n"+
		"  executor_min_budget_tokens: 0\n")
	stored, err := json.Marshal(off)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeCompany(stored)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*Company{"authored": off, "stored": back} {
		if got := c.TurnEngine.ExecutorFloor(); got != 0 {
			t.Errorf("%s: an explicit 0 launch floor reads %d", name, got)
		}
	}
}

// EVERY SETTING OF A NODE IS READ BACK AS IT WAS WRITTEN, its keys among them: a server that joins has that file
// alone to start with.
//
// Mutation: leave a field out of the file (`yaml:"-"`).
func TestEverySettingOfANodeIsReadBackAsItWasWritten(t *testing.T) {
	t.Parallel()
	var written, read Bootstrap
	setEach(t, reflect.ValueOf(&written).Elem(), new(int))
	text, err := EncodeBootstrapYAML(&written)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(text, &read); err != nil {
		t.Fatalf("the file isn't read: %v\n%s", err, text)
	}
	eachThatDiffers(reflect.ValueOf(written), reflect.ValueOf(read), "", func(path string, was, is any) {
		t.Errorf("%s was written as %v and is read as %v", path, was, is)
	})
	if len(read.Secrets.Keys) != 1 || read.Secrets.Keys[0].Material == "" {
		t.Errorf("the keys are read as %+v, want the one that was written", read.Secrets.Keys)
	}
}

// setEach gives each setting below v a value that no other has, and each list and map one entry. n counts them.
func setEach(t *testing.T, v reflect.Value, n *int) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				setEach(t, v.Field(i), n)
			}
		}
		return
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		setEach(t, v.Elem(), n)
		return
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setEach(t, v.Index(0), n)
		return
	case reflect.Map:
		key, entry := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		setEach(t, key, n)
		setEach(t, entry, n)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, entry)
		return
	}
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString("value-" + strconv.Itoa(*n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	default:
		t.Fatalf("a setting is a %s, which this test can't give a value", v.Type())
	}
}

// eachThatDiffers tells found of each setting, by its path, that isn't the same below a and b.
func eachThatDiffers(a, b reflect.Value, path string, found func(path string, was, is any)) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if f := a.Type().Field(i); f.IsExported() {
				eachThatDiffers(a.Field(i), b.Field(i), path+"."+f.Name, found)
			}
		}
	case reflect.Pointer:
		if b.IsNil() {
			found(path, a.Elem(), nil)
			return
		}
		eachThatDiffers(a.Elem(), b.Elem(), path, found)
	case reflect.Slice:
		if b.Len() != a.Len() {
			found(path, a, b)
			return
		}
		for i := range a.Len() {
			eachThatDiffers(a.Index(i), b.Index(i), path+"["+strconv.Itoa(i)+"]", found)
		}
	default: // A map's entries are plain, so it compares whole.
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			found(path, a, b)
		}
	}
}
