package config_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// The stored form is the one an engine actually boots from: `crewlet config
// import` parses a person's YAML once, and every node from then on reads the
// JSON in company_config. A document that does not survive that trip is a
// company nobody can run — and the failure appears at a node's first boot,
// not at the import that caused it.

func TestTheAuthoredCompanySurvivesTheStoredForm(t *testing.T) {
	t.Parallel()
	// The EXAMPLE company, not a fixture: it is the largest config in the
	// repository and the one exercising most of the schema, so it is the
	// strongest available evidence that marshalling and re-reading is
	// lossless. A hand-written fixture proves the round trip for the
	// fields the author of the fixture happened to think of.
	authored, err := config.ParseCompany(exampleCompany(t))
	if err != nil {
		t.Fatalf("parse the example: %v", err)
	}
	payload, err := json.Marshal(authored)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	stored, err := config.DecodeCompany(payload)
	if err != nil {
		t.Fatalf("decode the stored form: %v", err)
	}
	if !reflect.DeepEqual(authored, stored) {
		t.Error("the company changed on its way through the store")
		// Narrow it down to a field rather than printing two enormous
		// structs: the whole document is thousands of lines.
		reportFirstDifference(t, authored, stored)
	}
}

func TestTheStoredFormCarriesTheDeclarationOrder(t *testing.T) {
	t.Parallel()
	// A Go map has no order, and per-phase resolution's last resort is
	// "the first provider configured". An order recovered only at
	// YAML-parse time is an order the running engine never sees, so two
	// nodes booted from one revision would resolve an unpinned seat to
	// different models.
	authored, err := config.ParseCompany([]byte(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu: {model: m}
    alpha: {model: m}
    mike: {model: m}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	payload, err := json.Marshal(authored)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := config.DecodeCompany(payload)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []string{"zulu", "alpha", "mike"}
	if got := stored.Providers.ProviderOrder(); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want the declared order %v", got, want)
	}

	// The AUTHORED reader must accept it too, and preserve the same order.
	// The config read surface emits this document and has to accept it
	// back: a reader that refused its own output would make GET-edit-PUT
	// reject every config that has providers, which is all of them.
	//
	// And the order has to come from the FIELD rather than the key order,
	// because Go marshals a map with sorted keys — so the document says
	// alpha, mike, zulu while the company means zulu, alpha, mike.
	reread, err := config.ParseCompany(payload)
	if err != nil {
		t.Fatalf("the authored reader refused the stored form: %v", err)
	}
	if got := reread.Providers.ProviderOrder(); !reflect.DeepEqual(got, want) {
		t.Errorf("order after the authored reader = %v, want %v — the key "+
			"order of the serialized form won over the recorded one", got, want)
	}
}

func TestAnAuthoredOrderWinsOverTheKeyOrder(t *testing.T) {
	t.Parallel()
	// Stating it explicitly is how an operator pins precedence without
	// re-arranging their document, and it is the same rule the round trip
	// depends on: the field wins, the key order is the fallback.
	_, err := config.ParseCompany([]byte(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    llm_order: ["mike", "zulu"]
    zulu: {model: m}
    mike: {model: m}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`))
	if err == nil {
		t.Fatal("llm_order inside the llm map was accepted; it belongs beside it")
	}

	cfg, err := config.ParseCompany([]byte(`
name: Acme
providers:
  sandbox: {fake: true}
  llm_order: ["mike", "zulu"]
  llm:
    zulu: {model: m}
    mike: {model: m}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []string{"mike", "zulu"}
	if got := cfg.Providers.ProviderOrder(); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want the stated %v rather than the key order", got, want)
	}
}

func TestAnUnknownFieldInAStoredRevisionIsToleratedNotFatal(t *testing.T) {
	t.Parallel()
	// A revision written by a NEWER build. Rejecting it makes a
	// mixed-version fleet an outage in the older direction — every node on
	// the previous build refuses to boot the moment one node upgrades and
	// activates.
	payload := []byte(`{"name":"Acme","some_future_setting":{"on":true},
	  "providers":{"llm":{"zulu":{"model":"m"}}},
	  "roles":[{"name":"CEO","handle":"ceo","llm":"zulu"}]}`)
	cfg, err := config.DecodeCompany(payload)
	if err != nil {
		t.Fatalf("a newer build's revision was refused: %v", err)
	}
	if cfg.Name != "Acme" {
		t.Errorf("name = %q", cfg.Name)
	}
}

// A SEAT'S PER-PHASE MAPPING IS AS LENIENT AS THE REST OF A STORED REVISION.
// Its decoder is the one place a stored company met a strict JSON decode, so a
// phase key this build does not know (a newer peer's, or the `subagent` key a
// build before the engine's sub-agents were dropped stored) failed the whole
// company on every node: no boot, no GET /config, no PATCH to repair it. The
// phases this build knows still come through.
func TestAStoredSeatsUnknownPhaseKeyIsToleratedNotFatal(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{
		"the retired sub-agent chain": "subagent",
		"a newer build's phase":       "some_future_phase",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.DecodeCompany([]byte(`{"name":"Acme",
			  "providers":{"llm":{"zulu":{"model":"m"},"yank":{"model":"n"}}},
			  "roles":[{"name":"CEO","handle":"ceo",
			    "llm":{"default":["zulu"],"review":["yank"],"` + key + `":["yank"]}}]}`))
			if err != nil {
				t.Fatalf("a stored seat with llm.%s was refused: %v", key, err)
			}
			llm := cfg.Roles[0].LLM
			if !slices.Equal(llm.Default, config.ProviderKeys{"zulu"}) ||
				!slices.Equal(llm.Review, config.ProviderKeys{"yank"}) {
				t.Errorf("llm = %+v, want default zulu and review yank kept", llm)
			}
		})
	}
}

// A STORED REVISION DECODES WHATEVER IT BREAKS, AND VALIDATION IS SEPARATE.
//
// A revision was valid under the build that wrote it, and a newer peer in a
// rolling upgrade can store one this build refuses. When the
// decode validated, such a revision was unreadable to every reader at once:
// GET /config, export, and the prior of the very write that would correct it.
// So the decode answers the document, and the refusal belongs to whoever is
// about to RUN it.
//
// The provider block has to be non-empty for the refusal to be the fault
// under test: a company with NO models at all is a documented authoring
// state, and validation deliberately skips the key check there.
func TestAStoredRevisionDecodesAndIsValidatedSeparately(t *testing.T) {
	t.Parallel()
	cfg, err := config.DecodeCompany([]byte(
		`{"name":"Acme","providers":{"llm":{"zulu":{"model":"m"}}},` +
			`"roles":[{"name":"CEO","handle":"ceo","llm":"nonexistent"}]}`))
	if err != nil {
		t.Fatalf("a stored revision this build would refuse did not decode: %v", err)
	}
	if cfg.Name != "Acme" || len(cfg.Roles) != 1 {
		t.Fatalf("the decode lost the document: %+v", cfg)
	}
	// Lenient about the READ is not lenient about running it: a seat naming
	// a provider the document does not configure is refused by every node
	// that builds it, which is the worst place to learn it.
	if err := cfg.Validate(); err == nil {
		t.Fatal("a seat naming an unconfigured provider validated")
	}
}

// THE ADMISSION RULES ARE A CLASS APART FROM THE RUNNABLE ONES.
//
// A document somebody submits is refused for two units on one key — here two
// teams called Platform, whose ids are both minted `platform` — and a stored
// revision carrying one is applied: it was admitted before the rule and runs
// as it always did. So Validate (the check for a submitted document) must
// include it and ValidateRunnable (the check for applying a revision) must
// not, and each class must be reachable on its own. The two seats named
// Engineer beside them are NOT a violation of either class: a name is prose.
func TestTheAdmissionRulesAreAClassApartFromTheRunnableOnes(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu: {model: m}
units:
  - name: Engineering
    children:
      - name: Platform
        roles: [{name: Engineer, handle: platform-engineer, llm: zulu}]
  - name: Product
    children:
      - name: Platform
        roles: [{name: Engineer, handle: product-engineer, llm: zulu}]
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted document with a duplicate unit key was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cfg.Validate(); !errors.Is(err, org.ErrDuplicateUnit) {
		t.Errorf("Validate() = %v, want it to include %v", err, org.ErrDuplicateUnit)
	}
	if err := cfg.ValidateAdmission(); !errors.Is(err, org.ErrDuplicateUnit) {
		t.Errorf("ValidateAdmission() = %v, want it to include %v", err, org.ErrDuplicateUnit)
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: a duplicate unit key is an admission rule", err)
	}
	// GIVE THE TEAMS TWO KEYS and the document is admitted, the two seats
	// called Engineer included.
	cfg.Units[1].Children[0].ID = "product-platform"
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil once the two units are keyed apart", err)
	}
	// AND THE RUNNABLE CLASS STILL HOLDS ITS OWN. A split that lost the
	// runnable rules would pass everything above.
	cfg.Units[1].Children[0].Roles[0].LLM = config.PhaseLLM{Default: config.ProviderKeys{"nonexistent"}}
	if err := cfg.ValidateRunnable(); err == nil {
		t.Error("ValidateRunnable() accepted a seat naming an unconfigured provider")
	}
}

func TestAStoredRevisionGetsTheSameDefaults(t *testing.T) {
	t.Parallel()
	// Onto the defaults, not onto a zero value: the same company must not
	// behave differently depending on which door it came in through.
	authored, err := config.ParseCompany([]byte(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu: {model: m}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := config.DecodeCompany([]byte(
		`{"name":"Acme","providers":{"llm":{"zulu":{"model":"m"}}},` +
			`"roles":[{"name":"CEO","handle":"ceo","llm":"zulu"}]}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(authored.TurnEngine, stored.TurnEngine) {
		t.Errorf("turn-engine defaults differ:\n authored %+v\n stored   %+v",
			authored.TurnEngine, stored.TurnEngine)
	}
}

// exampleCompany reads the Nimbus example, the repository's largest config.
//
// AN ABSENT EXAMPLE FAILS. It used to t.Skipf "the example company is not
// readable from here", and since CI does a full checkout that skip has never
// fired — so the only event it could ever respond to was the one it must not
// hide, somebody renaming or moving the file it certifies. Its own copy rather
// than examples_test.go's readRepoFile, because that one lives in `package
// config` and this suite is `package config_test`.
func exampleCompany(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(sourcetree.Root(t), "examples", "nimbus.company.yaml")
	data, err := os.ReadFile(path) //nolint:gosec // a path this repository ships
	if err != nil {
		t.Fatalf("read %s: %v — this suite certifies a file this repository "+
			"ships, so a missing one is a rename that was not swept", path, err)
	}
	return data
}

// reportFirstDifference names the field that changed, walking the two values
// in parallel. Printing the whole document instead would bury the answer.
func reportFirstDifference(t *testing.T, want, got any) {
	t.Helper()
	var walk func(path string, a, b reflect.Value)
	walk = func(path string, a, b reflect.Value) {
		if t.Failed() && path != "" && a.IsValid() && b.IsValid() &&
			reflect.DeepEqual(a.Interface(), b.Interface()) {
			return
		}
		switch a.Kind() {
		case reflect.Pointer, reflect.Interface:
			if a.IsNil() != b.IsNil() {
				t.Errorf("%s: one side is nil (want nil=%v, got nil=%v)", path, a.IsNil(), b.IsNil())
				return
			}
			if !a.IsNil() {
				walk(path, a.Elem(), b.Elem())
			}
		case reflect.Struct:
			for i := range a.NumField() {
				field := a.Type().Field(i)
				if field.IsExported() {
					walk(path+"."+field.Name, a.Field(i), b.Field(i))
				}
			}
		default:
			if !reflect.DeepEqual(a.Interface(), b.Interface()) {
				t.Errorf("%s: want %v, got %v", path, a.Interface(), b.Interface())
			}
		}
	}
	walk("", reflect.ValueOf(want), reflect.ValueOf(got))
}

// DUPLICATE SETUP STEP NAMES ARE AN ADMISSION RULE, PER LIST.
//
// A step's env and files are credentials restored by the step's name, so two
// steps of one name in one list make every write that carries the list fail
// on a mask nobody edited. A submitted document is refused for it, naming
// every step; a stored one still runs, since its steps apply as they always
// did. The same name in two different lists is two identities and is fine.
func TestDuplicateSetupStepNamesAreAnAdmissionRule(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  llm:
    zulu: {model: m}
  sandbox:
    fake: true
    setup:
      - {name: registry, env: {TOKEN: "${FIRST}"}}
      - {name: registry, env: {TOKEN: "${SECOND}"}}
      - {name: tools, commands: ["true"]}
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    sandbox:
      setup:
        - {name: registry, env: {TOKEN: "${SEAT}"}}
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted document with duplicate setup step names was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	admission := cfg.ValidateAdmission()
	if admission == nil {
		t.Fatal("ValidateAdmission() accepted two steps called \"registry\" in one list")
	}
	faults := config.Problems(admission)
	if len(faults) != 1 {
		t.Fatalf("%d admission faults, want exactly one for the one duplicated name in "+
			"one list (the seat's own list reuses the name legitimately): %v", len(faults), admission)
	}
	for _, want := range []string{
		"providers.sandbox.setup", `"registry"`, "2 steps",
		"providers.sandbox.setup[0]", "providers.sandbox.setup[1]",
	} {
		if !strings.Contains(admission.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, admission)
		}
	}
	if !errors.Is(cfg.Validate(), config.ErrConflict) {
		t.Errorf("Validate() = %v, want it to include the duplicate step name", cfg.Validate())
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: duplicate step names are an admission rule", err)
	}
}

// AN INTEGRATION'S ACCOUNT ON A HUMAN SEAT IS AN ADMISSION RULE.
//
// The block is an account the engine manages for an agent, and every path that
// makes one skips a person, so on a human seat it reads as a setting
// and does nothing. A submitted document is refused for it at the block, in a
// unit as well as at the root; a stored one that already carries it runs as it
// always did; and the same block on an agent seat is the ordinary case.
func TestAnAccountOnAHumanSeatIsAnAdmissionRule(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
roles:
  - name: Founder
    kind: human
    contact: {atlassian_account_id: founder}
    integrations:
      jira: {enabled: false}
  - name: Builder
    integrations:
      jira: {enabled: false}
units:
  - name: Engineering
    roles:
      - name: Lead
        kind: human
        contact: {atlassian_account_id: acc-lead}
        integrations:
          jira: {enabled: false}
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted document with an account on a human seat was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	admission := cfg.ValidateAdmission()
	if !errors.Is(admission, config.ErrConflict) {
		t.Fatalf("ValidateAdmission() = %v, want the human seats' accounts refused", admission)
	}
	for _, want := range []string{
		"roles[0].integrations.jira", "units[0].roles[0].integrations.jira",
	} {
		if !strings.Contains(admission.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, admission)
		}
	}
	if strings.Contains(admission.Error(), "roles[1]") {
		t.Errorf("the agent seat's account was refused: %v", admission)
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: the rule is an admission rule", err)
	}
}

// A CRON THE GRAMMAR REFUSES IS REFUSED WHERE IT WAS WRITTEN, on admission.
//
// Load counted a cron's fields and never parsed one, so `61 * * * *` and
// `0 9 * * MON-FRY` validated clean and then failed on every scheduler tick —
// a schedule that never fired, and an error line nobody had been told to look
// for. A submitted document is refused for one, on a seat's schedule and a
// unit's alike, at the cron and naming what the parser found. A stored revision
// carrying one ran exactly that way, the rest of the company untouched, so it
// still runs; and a cron without five fields stays the runnable rule it always
// was, reported once.
func TestACronTheGrammarRefusesIsAnAdmissionRule(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
roles:
  - name: CEO
    schedules:
      - {name: standup, cron: "61 * * * *", task: post a status note}
      - {name: review, cron: "0 9 * * MON-FRI", task: review the week}
units:
  - name: Engineering
    roles:
      - name: Dev
    schedules:
      - {name: triage, cron: "0 9 * * MON-FRY", task: triage the queue}
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted document with a cron the grammar refuses was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	admission := cfg.ValidateAdmission()
	if !errors.Is(admission, org.ErrInvalidSchedule) {
		t.Fatalf("ValidateAdmission() = %v, want the crons refused", admission)
	}
	problems := config.Problems(admission)
	var paths []string
	for _, p := range problems {
		paths = append(paths, p.Path)
	}
	for _, want := range []string{"roles[0].schedules[0].cron", "units[0].schedules[0].cron"} {
		if !slices.Contains(paths, want) {
			t.Errorf("no refusal at %s: %v", want, paths)
		}
	}
	if len(problems) != 2 {
		t.Errorf("%d problems, want the two crons alone: %v", len(problems), paths)
	}
	for _, said := range []string{"value 61 is outside 0-59", `"FRY" is not a number or a name`} {
		if !strings.Contains(admission.Error(), said) {
			t.Errorf("the refusal does not say what the parser found (%q): %v", said, admission)
		}
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: the grammar is an admission rule", err)
	}

	// FOUR FIELDS is the runnable rule, and only the runnable rule: one
	// mistake, said once.
	short, err := config.ParseCompanyDocument([]byte(`
name: Acme
roles:
  - name: CEO
    schedules:
      - {name: standup, cron: "0 9 * *", task: post a status note}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := short.ValidateRunnable(); !errors.Is(err, org.ErrInvalidSchedule) {
		t.Errorf("ValidateRunnable() = %v, want a four-field cron refused", err)
	}
	if err := short.ValidateAdmission(); err != nil {
		t.Errorf("ValidateAdmission() = %v, want nothing: the field count is the runnable rule's", err)
	}
}

// A UNIT REFERENCE ON A NESTED SEAT IS REFUSED WHERE IT WAS WRITTEN, on
// admission only. A stored revision carrying one runs exactly as it did, since
// the reference never moved anything.
func TestAUnitReferenceOnANestedSeatIsAnAdmissionRule(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
units:
  - name: Engineering
    id: engineering
    roles:
      - name: Dev
        unit: product
  - name: Product
    id: product
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted document with a stray unit reference was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	problems := config.Problems(cfg.ValidateAdmission())
	if len(problems) != 1 || problems[0].Path != "units[0].roles[0].unit" ||
		problems[0].Kind != "conflict" || problems[0].Seat != "dev" {
		t.Fatalf("admission problems = %+v, want one conflict at units[0].roles[0].unit", problems)
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: the rule is an admission rule", err)
	}
}
