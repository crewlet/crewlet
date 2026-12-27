package config_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// modelSettings is the path of every setting of t under at that names a model: a text
// written `model` or `..._model`.
func modelSettings(t reflect.Type, at string) []string {
	var out []string
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if !field.IsExported() || name == "" || name == "-" {
			continue
		}
		of := field.Type
		for of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		switch {
		case of.Kind() == reflect.Struct:
			out = append(out, modelSettings(of, at+name+".")...)
		case of.Kind() == reflect.String && (name == "model" || strings.HasSuffix(name, "_model")):
			out = append(out, at+name)
		}
	}
	return out
}

// EVERY SETTING OF THE COMPANY THAT NAMES A MODEL IS IN THE HELPERS' LIST, which is what
// a removed model, a fleet, the list of who runs on what and the engine's own runs ask.
// One that is not there is passed over by all of them: its entry is removed from under
// it, and nothing builds a run of it. A seat's `llm` and the entries themselves are no
// helper's, and are in lists and maps this does not walk.
//
// Mutation: leave a row out of config's list, or add a `model` to a block with no row.
func TestEverySettingThatNamesAModelIsInTheHelpersList(t *testing.T) {
	t.Parallel()
	settings := modelSettings(reflect.TypeFor[config.Company](), "")
	var listed []string
	for _, h := range new(config.Company).HelperModels() {
		listed = append(listed, h.Path.String())
		if h.Name == "" || !h.Job.Valid() || !h.Job.Helper() {
			t.Errorf("%s is listed as %+v: want a name, and a job of the closed set that is a helper's", h.Path, h)
		}
	}
	slices.Sort(settings)
	slices.Sort(listed)
	if len(settings) == 0 || !slices.Equal(settings, listed) {
		t.Errorf("the settings that name a model are %q, and the helpers' list has %q", settings, listed)
	}
	for _, job := range []config.ProviderJob{config.JobExecutor, config.JobReview, config.JobIntake, "", "chat"} {
		if job.Helper() {
			t.Errorf("%q is a helper's job, want a seat's or none", job)
		}
	}
}

// A HELPER'S SETTING IS WRITTEN AND READ BY ITS JOB: what is set for one is that one's
// reference, at its path, and no other's, and setting nothing takes it off.
//
// Mutation: give two rows of the list one field.
func TestAHelpersModelIsSetByItsJobAlone(t *testing.T) {
	t.Parallel()
	for _, h := range new(config.Company).HelperModels() {
		company := config.DefaultCompany()
		company.SetHelperModel(h.Job, "big")
		for _, other := range company.HelperModels() {
			want := ""
			if other.Job == h.Job {
				want = "big"
			}
			if other.Ref != want {
				t.Errorf("with %s set, %s names %q, want %q", h.Path, other.Path, other.Ref, want)
			}
		}
		refs := company.ProviderReferences("big")
		if len(refs) != 1 || refs[0].Job != h.Job || refs[0].Segments.String() != h.Path.String() {
			t.Errorf("%s's references = %+v, want the one at its path", h.Path, refs)
		}
		company.SetHelperModel(h.Job, "")
		if refs := company.ProviderReferences("big"); len(refs) != 0 {
			t.Errorf("%s set to nothing still names a model: %+v", h.Path, refs)
		}
	}
	company := config.DefaultCompany()
	company.SetHelperModel(config.JobExecutor, "big")
	if refs := company.ProviderReferences("big"); len(refs) != 0 {
		t.Errorf("a seat's job set a helper's model: %+v", refs)
	}
	if ref, err := company.HelperModel(config.JobExecutor); err == nil {
		t.Errorf("a seat's job was handed the helper's model %q", ref)
	}
}

// A HELPER ON A FLEET WITH NO MODEL IS SAID TO WAIT BY ITS OWN NAME, at its own setting, so
// whoever reads it knows what doesn't run.
//
// Mutation: leave a helper out of config's referenceSubject, or give two one name.
func TestAHelperOnAFleetWithNoModelIsNamed(t *testing.T) {
	t.Parallel()
	named := map[string]string{}
	for _, h := range new(config.Company).HelperModels() {
		company := parsed(t, "name: Acme\nproviders: {llm_fleets: {none: {name: Nobody}}}\n")
		company.SetHelperModel(h.Job, config.FleetRef("none"))
		var got []string
		for _, w := range company.AdvisoryWarnings() {
			if w.Path == h.Path.String() {
				got = append(got, w.Message)
			}
		}
		if want := "Nobody has no members yet: " + h.Name + " waits until one joins"; !slices.Equal(got, []string{want}) {
			t.Errorf("%s on a fleet with no model is warned of as %q, want %q", h.Path, got, want)
		}
		if other, twice := named[h.Name]; twice {
			t.Errorf("%s and %s are both called %s", h.Path, other, h.Name)
		}
		named[h.Name] = h.Path.String()
	}
}

// EACH HELPER'S MODEL IS HANDED OUT BY ITS OWN RULE, by its job as by its name: each
// answers what its own function does ([config.Company.AssistantModel] and the others),
// unset, set, and set to a model no helper runs on, and what is off runs on nothing.
//
// Mutation: give one row the other's.
func TestAHelpersModelIsHandedOutByItsOwnRule(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"unset":            "",
		"all set":          "assistant: {model: one}\nadvisor: {model: two}\nemail: {checks: {model: one, second_model: two}}\n",
		"one on a refused": "assistant: {model: tools}\nadvisor: {model: two}\nemail: {checks: {model: tools}}\n",
	} {
		c, err := config.ParseCompanyDocument([]byte("name: Acme\nproviders:\n  llm:\n    one: {model: sonnet}\n" +
			"    two: {model: haiku}\n    tools: {model: gpt-5.6-sol, harness: codex}\n" + body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		own := map[config.ProviderJob]func() (string, error){
			config.JobAssistant: c.AssistantModel, config.JobAdvisor: c.AdvisorModel,
			config.JobEmailCheck: c.EmailCheckModel, config.JobEmailSecondCheck: c.EmailSecondCheckModel}
		for _, h := range c.HelperModels() {
			if own[h.Job] == nil {
				t.Errorf("nothing here says what hands out the model of %s", h.Path)
				continue
			}
			want, wantErr := own[h.Job]()
			got, err := c.HelperModel(h.Job)
			if got != want || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
				t.Errorf("%s: %s is handed %q (%v), want %q (%v)", name, h.Job, got, err, want, wantErr)
			}
			if h.Off && err == nil {
				t.Errorf("%s: %s is off and is handed %q", name, h.Job, got)
			}
		}
	}
}
