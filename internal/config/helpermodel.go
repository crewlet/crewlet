package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A HELPER (Ask Crewlet, the Advisor, a check of email) RUNS ON AN ENTRY THE COMPANY
// ALREADY HAS, never on one made for it. Its run is not the entry's: the engine builds it
// from [LLMProvider.HelperOverrides], which turns the harness's own web tools
// off whatever the entry says, so the helper's model has no tool but the
// engine's own while a seat on the same entry keeps its web (ADR-0050). What a
// helper refuses is a harness that cannot be run that way, never an entry's
// settings: [Company.HelperModelProblem].

// helpers is every setting that names a helper's model: THE ONE LIST, so whatever
// must not pass one over asks it. TestEverySettingThatNamesAModelIsInTheHelpersList
// fails on a model's setting that is not here.
var helpers = []struct {
	job  ProviderJob
	name string
	path string
	// field is the setting, and model where its model is handed out.
	field func(*Company) *string
	model func(*Company) (string, error)
	// part is whether the company has the part of Crewlet it works for, nil for a
	// helper that is a part of its own.
	part func(*Company) bool
}{
	{JobAssistant, "Ask Crewlet", "assistant.model",
		func(c *Company) *string { return &c.Assistant.Model }, (*Company).AssistantModel, nil},
	{JobAdvisor, "Advisor", "advisor.model",
		func(c *Company) *string { return &c.Advisor.Model }, (*Company).AdvisorModel, nil},
	{JobEmailCheck, "Email check", "email.checks.model",
		func(c *Company) *string { return &c.Email.Checks.Model }, (*Company).EmailCheckModel, (*Company).EmailOn},
	{JobEmailSecondCheck, "Second email check", "email.checks.second_model",
		func(c *Company) *string { return &c.Email.Checks.SecondModel }, (*Company).EmailSecondCheckModel, (*Company).EmailOn},
}

// HelperModel is one setting that names a helper's model.
type HelperModel struct {
	// Job is the work it points at a model, and Name whose that is, as every
	// screen and sentence names it.
	Job  ProviderJob
	Name string
	// Ref is the providers.llm entry or the fleet it names, "" where it is unset.
	Ref string
	// Path is where it is written.
	Path Path
	// Off is whether nothing runs on it whatever Ref names, since the company does
	// not have the part of Crewlet it works for: a check while no agent has email.
	Off bool
}

// HelperModels is every setting that names a helper's model, unset ones included,
// in one order.
func (c *Company) HelperModels() []HelperModel {
	out := make([]HelperModel, 0, len(helpers))
	for _, h := range helpers {
		out = append(out, HelperModel{Job: h.job, Name: h.name, Ref: *h.field(c), Path: field(h.path),
			Off: h.part != nil && !h.part(c)})
	}
	return out
}

// HelperModel is what the helper of job runs on now, or why it runs on nothing:
// the one place each helper's model is handed out ([Company.AssistantModel] and
// the others of its row), by its job.
func (c *Company) HelperModel(job ProviderJob) (string, error) {
	for _, h := range helpers {
		if h.job == job {
			return h.model(c)
		}
	}
	return "", fmt.Errorf("%q is no helper's job", job)
}

// SetHelperModel has the setting of job name ref, or nothing where ref is "". A job
// that is no helper's changes nothing.
func (c *Company) SetHelperModel(job ProviderJob, ref string) {
	for _, h := range helpers {
		if h.job == job {
			*h.field(c) = ref
		}
	}
}

// Helper reports whether j is a helper's work, and no seat's.
func (j ProviderJob) Helper() bool {
	for _, h := range helpers {
		if h.job == j {
			return true
		}
	}
	return false
}

// HelperOverrides is the entry's overrides as a helper's run takes them: its
// own, with `web_tools` forced to denied.
func (l LLMProvider) HelperOverrides() map[string]any {
	out := maps.Clone(l.Overrides)
	if out == nil {
		out = map[string]any{}
	}
	out["web_tools"] = string(harnessprofile.WebToolsDenied)
	return out
}

// SearchOverrides is the entry's overrides as Ask Crewlet's search run takes
// them: its own, with `web_tools` set to search, the harness's web search and
// no other tool.
func (l LLMProvider) SearchOverrides() map[string]any {
	out := maps.Clone(l.Overrides)
	if out == nil {
		out = map[string]any{}
	}
	out["web_tools"] = string(harnessprofile.WebToolsSearch)
	return out
}

// HelperModelProblem says why the providers.llm entry key cannot run a helper,
// or nil: an entry the document does not hold, or one whose harness cannot be
// run with no tool of its own. The one rule every helper's model is held to, at
// admission, where each is handed out, and on the Models screen.
func (c *Company) HelperModelProblem(key string) error {
	return c.helperModelProblem(entryPath(key), key)
}

// helperModelProblem is [Company.HelperModelProblem], located at path, the
// field that names key. A fleet reference holds every member to the rule.
func (c *Company) helperModelProblem(path Path, key string) error {
	var p problems
	if c.fleetReferenceProblem(&p, path, []string{key}) {
		for _, member := range c.FleetMembers(key) {
			p.wrap(c.helperEntryProblem(path, member))
		}
		return p.err()
	}
	return c.helperEntryProblem(path, key)
}

// helperEntryProblem is [Company.helperModelProblem] for one entry key.
func (c *Company) helperEntryProblem(path Path, key string) error {
	var p problems
	entry, ok := c.Providers.LLM[key]
	if !ok {
		configured := "none"
		if known := slices.Sorted(maps.Keys(c.Providers.LLM)); len(known) > 0 {
			configured = strings.Join(known, ", ")
		}
		p.addSaying(path, ErrUnknownValue, "This model is not one of the company's models.",
			"%q is not a configured provider: providers.llm has %s", key, configured)
		return p.err()
	}
	if entry.Harness != "" && !entry.Harness.Valid() {
		return nil // the entry's own rule names the harness; there is no profile
	}
	if problem := helperRunProblem(&entry); problem != "" {
		p.addSaying(path, ErrConflict, helperRefusal,
			"providers.llm.%s runs the %s harness, which %s, so a helper's run of it could "+
				"reach what the engine did not hand it: a helper runs only on a harness the "+
				"engine can run with no tool of its own, which of the built-in profiles is %s",
			key, entry.HarnessName(), problem,
			strings.Join(harnessprofile.HelperEligible(), ", "))
	}
	return p.err()
}

// helperRefusal is a refused harness in a person's words.
const helperRefusal = "This model runs with tools of its own that Crewlet cannot turn off, " +
	"so it cannot run Ask Crewlet, the Advisor or a check of email."

// helperRunProblem says why the run a helper makes of entry would leave its
// model a tool of its own, or "": judged on the argv, the files and the
// environment that run is given ([harnessprofile.Profile.ToolsOffProblem]), never
// on the profile's claim.
func helperRunProblem(entry *LLMProvider) string {
	own, err := harnessprofile.Load(entry.HarnessName(), entry.Overrides)
	if err != nil {
		return "" // the entry's own rule reports why its profile does not load
	}
	if !own.CanDenyWeb() {
		return "has no measured way to turn its own web tools off (" +
			strings.TrimSpace(own.WebToolsNote) + ")"
	}
	profile, err := harnessprofile.Load(entry.HarnessName(), entry.HelperOverrides())
	switch {
	case err != nil:
		return "does not load with its web tools off (" + err.Error() + ")"
	case profile.LocalTools != harnessprofile.LocalToolsDenied:
		return fmt.Sprintf("keeps its own local tools %s (%s)", localToolsWord(profile.LocalTools),
			strings.TrimSpace(profile.LocalToolsNote))
	}
	if problem := profile.ToolsOffProblem(entry.Env); problem != "" {
		return "is not shown to run with no tool of its own: " + problem
	}
	// THE HELPER'S RUN SHARES THE ENTRY'S HOME, its sign-in and the settings files
	// in it, so a denial that a file there makes cannot hold. One in the call's own
	// directory is that call's alone.
	if !slices.Equal(homeSeeds(profile), homeSeeds(own)) {
		return "turns its web tools off only through settings files of its own in the home, which a run " +
			"sharing the entry's sign-in cannot keep apart"
	}
	return ""
}

// homeSeeds is the settings files that a profile's calls share, those of a seat's home.
func homeSeeds(p harnessprofile.Profile) []harnessprofile.SeedFile {
	seeds := slices.Clone(p.SeedFiles)
	if p.MCP != nil {
		seeds = append(seeds, p.MCP.Seed...)
	}
	return slices.DeleteFunc(seeds, func(f harnessprofile.SeedFile) bool { return f.Scope() != harnessprofile.SeedHome })
}

// HelperKeys are the providers.llm entries that the helpers of jobs run on, every helper's
// where none is named, each once and a fleet's members included: what the engine builds a
// helper's run of. A helper that is off runs on none.
func (c *Company) HelperKeys(jobs ...ProviderJob) []string {
	var out []string
	for _, h := range c.HelperModels() {
		if h.Ref == "" || h.Off || len(jobs) > 0 && !slices.Contains(jobs, h.Job) {
			continue
		}
		for _, key := range c.FleetMembers(h.Ref) {
			if !slices.Contains(out, key) {
				out = append(out, key)
			}
		}
	}
	return out
}

// HelpersOn is the helpers that run on the providers.llm entry key, by itself or as a
// member of their fleet. A helper that is off runs on none.
func (c *Company) HelpersOn(key string) []HelperModel {
	return slices.DeleteFunc(c.HelperModels(), func(h HelperModel) bool {
		return h.Ref == "" || h.Off || !slices.Contains(c.FleetMembers(h.Ref), key)
	})
}

// localToolsWord renders a local-tools stance inside a sentence.
func localToolsWord(t harnessprofile.LocalTools) string {
	if t == "" {
		return "undeclared"
	}
	return "at the " + string(t) + " stance"
}
