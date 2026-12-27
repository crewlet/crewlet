package setup_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// A FORM OPENS ON WHAT THE COMPANY ALREADY ANSWERED.
//
// Without the current value the settings dialog is a blank form over a live
// configuration, and saving it blanks every setting the operator did not
// retype. Observed: a Datadog dialog offering "Choose one" over a region and
// a fallback seat the document held.
func TestAPlainRequirementCarriesItsCurrentValue(t *testing.T) {
	t.Parallel()
	out, err := json.Marshal(setup.Requirement{
		Field: "route_to", Kind: setup.KindHandle, Stored: "sre-lead", Present: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["value"] != "sre-lead" {
		t.Errorf("value = %v, want the stored setting", got["value"])
	}
}

// AND A CREDENTIAL'S NEVER DOES. Stored can be a literal secret on a company
// that wrote one instead of a ${VAR}, which is the whole reason it is not
// serialised; the value field must not become the way it escapes.
func TestASecretRequirementNeverCarriesItsValue(t *testing.T) {
	t.Parallel()
	out, err := json.Marshal(setup.Requirement{
		Field: "api_key", Kind: setup.KindSecret, Stored: "a-literal-key", Present: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "a-literal-key") {
		t.Fatalf("a credential reached the wire: %s", out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["value"]; ok {
		t.Errorf("a secret carried a value field: %v", got["value"])
	}
}

// AND EVERY OTHER FIELD SURVIVES THE CUSTOM MARSHALLER. An alias type is easy
// to get wrong in a way that silently drops half the form.
func TestMarshallingKeepsTheRestOfTheRequirement(t *testing.T) {
	t.Parallel()
	out, err := json.Marshal(setup.Requirement{
		Field: "site", Label: "Datadog region", Kind: setup.KindChoice,
		ConfigPath: "integrations.datadog.provisioning.site",
		Required:   true, Connect: true, Hint: vendortext.Plain("h"), More: vendortext.Plain("m"),
		Stored: "datadoghq.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"field": "site", "label": "Datadog region", "kind": "choice",
		"config_path": "integrations.datadog.provisioning.site",
		"required":    true, "connect": true, "value": "datadoghq.com",
	} {
		if got[field] != want {
			t.Errorf("%s = %v, want %v", field, got[field], want)
		}
	}
	for field, want := range map[string]string{"hint": `[{"text":"h"}]`, "more": `[{"text":"m"}]`} {
		if b, _ := json.Marshal(got[field]); string(b) != want {
			t.Errorf("%s = %s, want %s", field, b, want)
		}
	}
}

// WHAT IS READ OFF THE WIRE ASKS WHAT THE SERVER'S OWN FORM ASKS. A reader of
// the setup's answer (Ask Crewlet's plans) judges which questions stand by the
// answers in it, so an answer the wire carries and its reader drops leaves every
// question under another answer than the default unasked.
func TestARequirementReadOffTheWireAsksTheSameQuestions(t *testing.T) {
	t.Parallel()
	form := []setup.Requirement{
		{Field: "plan", Label: "Plan", Kind: setup.KindChoice, Default: "team", Stored: "pro", Present: true,
			Hint: vendortext.Plain("The plan you pay for.")},
		{Field: "audit_key", Label: "Audit key", Kind: setup.KindSecret, Required: true,
			AskedWhen: &setup.Gate{Field: "plan", In: []string{"pro"}}},
		{Field: "team_name", Label: "Team name", Kind: setup.KindText, Required: true,
			AskedWhen: &setup.Gate{Field: "plan", In: []string{"team"}}},
	}
	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	var read []setup.Requirement
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	if len(read) != len(form) || read[0].Stored != "pro" || read[0].Hint.String() != "The plan you pay for." {
		t.Fatalf("the form read off the wire is %+v", read)
	}
	for i := range form {
		if got, want := read[i].Asked(read, nil), form[i].Asked(form, nil); got != want {
			t.Errorf("%s is asked: %v, and off the wire: %v", form[i].Field, want, got)
		}
	}
}

// AND A SECRET READ OFF THE WIRE HOLDS NO VALUE, whatever the document has in its
// place: the reader is told that it is there and no more.
func TestASecretReadOffTheWireHoldsNoValue(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(setup.Requirement{Field: "api_key", Kind: setup.KindSecret, Stored: "a-literal-key", Present: true})
	if err != nil {
		t.Fatal(err)
	}
	var read setup.Requirement
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	if read.Stored != "" || !read.Present {
		t.Errorf("read off the wire, it holds %q and is present: %v", read.Stored, read.Present)
	}
}
