package config_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// Three states, and a plain number has two. A seat that says nothing about the
// knob must inherit the provider default — reading its zero value as "never
// pause" would tear the box down the moment its run asked a question, losing
// the checkout the answer was going to resume.
func TestASeatThatSaysNothingAboutPausingInheritsTheDefault(t *testing.T) {
	c := parseSandboxSeat(t, `
    sandbox:
      env: {GITHUB_TOKEN: "${GITHUB_TOKEN}"}
`)
	if c.PauseTTLSeconds != nil {
		t.Fatalf("pause_ttl_seconds = %v, want unset so the provider default applies", *c.PauseTTLSeconds)
	}
}

// An explicit zero is a real instruction: never hold a blocked box.
func TestAnExplicitZeroPauseIsNotTheSameAsSayingNothing(t *testing.T) {
	c := parseSandboxSeat(t, `
    sandbox:
      pause_ttl_seconds: 0
`)
	if c.PauseTTLSeconds == nil {
		t.Fatal("an explicit 0 was read as unset")
	}
	if *c.PauseTTLSeconds != 0 {
		t.Fatalf("pause_ttl_seconds = %v, want 0", *c.PauseTTLSeconds)
	}
}

// A negative pause is refused, naming the field: it cannot mean a duration,
// "no expiry" would hold a paused box's disk and memory for good, and inherit
// is said by leaving the field out.
func TestANegativePauseIsRefused(t *testing.T) {
	_, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - name: SWE
    sandbox:
      pause_ttl_seconds: -1
`))
	if !errors.Is(err, config.ErrOutOfRange) {
		t.Fatalf("a negative pause = %v, want %v", err, config.ErrOutOfRange)
	}
	if !strings.Contains(err.Error(), "roles[0].sandbox.pause_ttl_seconds") {
		t.Fatalf("the error does not name the field: %v", err)
	}
}

func parseSandboxSeat(t *testing.T, roleBlock string) *config.RoleSandbox {
	t.Helper()
	doc := `
name: Nimbus
providers:
  llm:
    fast:
      model: claude-golden
  sandbox:
    local: {}
    default_run_in: direct
roles:
  - name: SWE
    llm: fast` + roleBlock
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Roles[0].Sandbox == nil {
		t.Fatal("the seat has no sandbox block")
	}
	return cfg.Roles[0].Sandbox
}

// The round cap has the same three states as the pause TTL above, and needs a
// pointer for the same reason: without one, the seat whose work legitimately
// runs long could not escape a cap set for everybody else, because its "no
// cap" and its "say nothing" would both be zero.
func TestASeatThatSaysNothingAboutRoundsInheritsTheDefault(t *testing.T) {
	c := parseSandboxSeat(t, `
    sandbox:
      env: {GITHUB_TOKEN: "${GITHUB_TOKEN}"}
`)
	if c.MaxTurns != nil {
		t.Fatalf("max_turns = %v, want unset so the provider default applies", *c.MaxTurns)
	}
}

// An explicit zero is how a seat opts OUT of a company-wide cap.
func TestAnExplicitZeroRoundCapIsNotTheSameAsSayingNothing(t *testing.T) {
	c := parseSandboxSeat(t, `
    sandbox:
      max_turns: 0
`)
	if c.MaxTurns == nil {
		t.Fatal("an explicit 0 was read as unset, so the seat cannot escape a company cap")
	}
	if *c.MaxTurns != 0 {
		t.Fatalf("max_turns = %v, want 0", *c.MaxTurns)
	}
}

// A negative cap is refused rather than clamped, as a negative pause is: a
// negative here is a mistake, and saying so is more use than silently reading
// it as uncapped.
func TestANegativeRoundCapIsRefused(t *testing.T) {
	_, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - name: SWE
    sandbox:
      max_turns: -2
`))
	if err == nil {
		t.Fatal("a negative round cap was accepted")
	}
	if !strings.Contains(err.Error(), "max_turns") {
		t.Fatalf("the error does not name the field: %v", err)
	}
}

// A COMPANY'S EXECUTOR RUNS ARE UNCAPPED UNLESS IT SETS A CAP, and a cap it
// sets survives the store.
//
// How many rounds a task takes is its harness's to judge, so a company that
// says nothing — or says 0 — runs every executor without a round cap, and one
// that names a cap has it on the revision it authored and on the revision
// decoded back from the store, which is the one every launch reads.
func TestACompanysExecutorRunsAreUncappedUnlessItSetsACap(t *testing.T) {
	const catalogue = `
name: Nimbus
providers:
  sandbox:
    fake: true
`
	silent, err := config.ParseCompany([]byte(catalogue))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := silent.Providers.Sandbox.MaxTurns(); got != 0 {
		t.Errorf("a catalogue that says nothing caps a run at %d, want uncapped (0)", got)
	}
	var none *config.SandboxProvider
	if got := none.MaxTurns(); got != 0 {
		t.Errorf("no catalogue at all reads a cap of %d, want uncapped (0)", got)
	}

	for _, tc := range []struct {
		line string
		want int
	}{
		{"    default_max_turns: 0\n", 0},
		{"    default_max_turns: 40\n", 40},
	} {
		authored, err := config.ParseCompany([]byte(catalogue + tc.line))
		if err != nil {
			t.Fatalf("parse %q: %v", tc.line, err)
		}
		stored, err := json.Marshal(authored)
		if err != nil {
			t.Fatal(err)
		}
		back, err := config.DecodeCompany(stored)
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]*config.Company{"authored": authored, "stored": back} {
			if got := c.Providers.Sandbox.MaxTurns(); got != tc.want {
				t.Errorf("%s %q: the company's cap reads %d, want %d",
					name, strings.TrimSpace(tc.line), got, tc.want)
			}
		}
	}
}

// A RUN'S COMMITS CREDIT CREWLET UNLESS THE COMPANY SAYS THEY DO NOT, and
// saying so survives the store.
//
// The credit is on by default, so a company that says nothing has its runs'
// commits credited, and a catalogue that is not there at all reads the same
// (it runs no box, so nothing reads it). An explicit false is a setting rather
// than an absence: a stored revision is decoded onto the defaults, so a false
// the encoder dropped would come back as the credit the company turned off.
//
// Mutation: read the field as a plain bool, or drop the pointer's false on
// encoding, and this goes red.
func TestARunsCommitsCreditCrewletUnlessTheCompanySaysNot(t *testing.T) {
	const catalogue = `
name: Nimbus
providers:
  sandbox:
    fake: true
`
	silent, err := config.ParseCompany([]byte(catalogue))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !silent.Providers.Sandbox.AttributesCommits() {
		t.Error("a catalogue that says nothing credits no commit, want the credit on")
	}
	var none *config.SandboxProvider
	if !none.AttributesCommits() {
		t.Error("no catalogue at all reads the credit off, want it on")
	}

	for value, want := range map[string]bool{"true": true, "false": false} {
		said, err := config.ParseCompany([]byte(catalogue + "    commit_attribution: " + value + "\n"))
		if err != nil {
			t.Fatalf("parse commit_attribution: %s: %v", value, err)
		}
		stored, err := json.Marshal(said)
		if err != nil {
			t.Fatal(err)
		}
		back, err := config.DecodeCompany(stored)
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]*config.Company{"authored": said, "stored": back} {
			if got := c.Providers.Sandbox.AttributesCommits(); got != want {
				t.Errorf("%s with commit_attribution: %s credits commits: %v, want %v", name, value, got, want)
			}
		}
	}
}

// A SEAT DECIDES WHAT IT TAKES ON ONLY WHERE ITS DOCUMENT SAYS SO: unset and
// `fixed` start another run whenever there is room, `auto` has the seat decide,
// and anything else is refused naming the field and both values, never read as
// the default.
//
// Mutation: read an unset field as auto, or drop the refusal, and this goes red.
func TestASeatDecidesItsIntakeOnlyWhereItsDocumentSaysSo(t *testing.T) {
	seatOf := func(sandbox string) (*config.Company, error) {
		return config.ParseCompany([]byte("name: Acme\nroles:\n  - name: SWE\n    sandbox:\n      " + sandbox + "\n"))
	}
	for sandbox, want := range map[string]bool{"max_turns: 4": false, "concurrency: fixed": false,
		"concurrency: auto": true} {
		cfg, err := seatOf(sandbox)
		if err != nil {
			t.Fatalf("parse %q: %v", sandbox, err)
		}
		if got := cfg.Roles[0].Seat().Sandbox.DecidesIntake(); got != want {
			t.Errorf("a seat with %q decides what it takes on: %v, want %v", sandbox, got, want)
		}
	}
	if (*org.RoleSandbox)(nil).DecidesIntake() {
		t.Error("a seat with no sandbox block decides what it takes on")
	}
	for _, bad := range []string{"Auto", "automatic", "2"} {
		_, err := seatOf("concurrency: " + bad)
		if !errors.Is(err, config.ErrUnknownValue) {
			t.Fatalf("concurrency: %s gave %v, want ErrUnknownValue", bad, err)
		}
		for _, said := range []string{"sandbox.concurrency", `"fixed" or "auto"`} {
			if !strings.Contains(err.Error(), said) {
				t.Errorf("the refusal of %s does not say %q: %v", bad, said, err)
			}
		}
	}
}

// A SEAT THAT NAMES NO RUN CAP HOLDS TWO RUNS AT ONCE, and one that names a cap
// below one is refused naming the field: a seat that could hold no run could
// take no turn, and reading 0 as "the default" would hide the mistake.
func TestASeatsRunCapDefaultsToTwoAndRefusesLessThanOne(t *testing.T) {
	cfg, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - name: SWE
    sandbox:
      max_turns: 4
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got, limited := cfg.Roles[0].Seat().Sandbox.ConcurrentRuns(); got != 2 || !limited {
		t.Fatalf("an unset cap reads %d runs at once (limited %v), want 2", got, limited)
	}
	if got, limited := (*org.RoleSandbox)(nil).ConcurrentRuns(); got != 2 || !limited {
		t.Fatalf("a seat with no sandbox block reads %d runs at once (limited %v), want 2", got, limited)
	}
	for _, bad := range []string{"0", "-1"} {
		_, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - name: SWE
    sandbox:
      max_concurrent_runs: ` + bad + `
`))
		if err == nil {
			t.Fatalf("max_concurrent_runs: %s was accepted", bad)
		}
		if !strings.Contains(err.Error(), "max_concurrent_runs") {
			t.Fatalf("the refusal of %s does not name the field: %v", bad, err)
		}
	}
}

// A SEAT THAT DECIDES WHAT IT TAKES ON IS HELD TO NO NUMBER BUT ONE IT NAMES. Its
// node's room and its own choice hold it back, so the default of two, which stands
// where nothing asks whether another run is worth starting, is not its. A number it
// names holds it as any other seat, one included.
//
// Mutation: give it the default, or drop the number it names, and this goes red.
func TestASeatThatDecidesForItselfIsHeldToNoNumberButItsOwn(t *testing.T) {
	type answer struct {
		runs    int
		limited bool
	}
	for sandbox, want := range map[string]answer{
		"{concurrency: fixed}":                        {2, true},
		"{concurrency: auto}":                         {0, false},
		"{concurrency: auto, max_concurrent_runs: 1}": {1, true},
		"{concurrency: auto, max_concurrent_runs: 6}": {6, true},
	} {
		cfg, err := config.ParseCompany([]byte("name: Acme\nroles:\n  - name: SWE\n    sandbox: " + sandbox + "\n"))
		if err != nil {
			t.Fatalf("parse %s: %v", sandbox, err)
		}
		var got answer
		if got.runs, got.limited = cfg.Roles[0].Seat().Sandbox.ConcurrentRuns(); got != want {
			t.Errorf("a seat with %s is held to %+v, want %+v", sandbox, got, want)
		}
	}
}
