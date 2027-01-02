package harnessprofile

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// Effort is how a harness takes a reasoning effort, and the levels it takes in
// its own spelling: {effort} stands in Args (after the model's), ModelSuffix
// (OpenCode's `provider/model#variant`) or Env. Nil: the harness has none.
type Effort struct {
	// Args carry the level after the model's.
	Args []string `yaml:"args,omitempty"`

	// ModelSuffix is added to the model where the model goes.
	ModelSuffix string `yaml:"model_suffix,omitempty"`

	// Env is set on every call.
	Env map[string]string `yaml:"env,omitempty"`

	// Levels are every level the harness accepts, lowest first. What one of
	// them does on a model is the harness's and its vendor's: no profile says
	// which model takes which.
	Levels []string `yaml:"levels,omitempty"`
}

// effortPlaceholder is what the effort's args, suffix and env carry the level as.
const effortPlaceholder = "{effort}"

// TakesEffort reports whether the harness has an effort setting the engine can
// pass: an arg, a model suffix or a variable carrying {effort}.
func (p *Profile) TakesEffort() bool {
	e := p.Effort
	if e == nil {
		return false
	}
	return hasPlaceholder(e.Args, effortPlaceholder) ||
		strings.Contains(e.ModelSuffix, effortPlaceholder) ||
		slices.ContainsFunc(slices.Collect(maps.Values(e.Env)), func(v string) bool {
			return strings.Contains(v, effortPlaceholder)
		})
}

// EffortLevels is the levels the harness takes, lowest first, nil where it
// takes none.
func (p *Profile) EffortLevels() []string {
	if !p.TakesEffort() {
		return nil
	}
	return slices.Clone(p.Effort.Levels)
}

// EffortArgs is the effort's argv for level, or nil for none.
func (p *Profile) EffortArgs(level string) []string {
	if level == "" || p.Effort == nil || len(p.Effort.Args) == 0 {
		return nil
	}
	out := make([]string, len(p.Effort.Args))
	for i, arg := range p.Effort.Args {
		out[i] = strings.ReplaceAll(arg, effortPlaceholder, level)
	}
	return out
}

// EffortModel is model as the harness is handed it with level: the model with
// the effort's suffix, where the harness takes the level there.
func (p *Profile) EffortModel(model, level string) string {
	if level == "" || model == "" || p.Effort == nil || p.Effort.ModelSuffix == "" {
		return model
	}
	return model + strings.ReplaceAll(p.Effort.ModelSuffix, effortPlaceholder, level)
}

// EffortEnv is the variables a call carries level in, or nil for none.
func (p *Profile) EffortEnv(level string) map[string]string {
	if level == "" || p.Effort == nil || len(p.Effort.Env) == 0 {
		return nil
	}
	out := make(map[string]string, len(p.Effort.Env))
	for name, value := range p.Effort.Env {
		out[name] = strings.ReplaceAll(value, effortPlaceholder, level)
	}
	return out
}

// clone deep-copies an effort.
func (e *Effort) clone() *Effort {
	if e == nil {
		return nil
	}
	return &Effort{Args: slices.Clone(e.Args), ModelSuffix: e.ModelSuffix,
		Env: maps.Clone(e.Env), Levels: slices.Clone(e.Levels)}
}

// validateEffort reports an effort the engine could not pass as written.
func (p *Profile) validateEffort(add func(string, ...any)) {
	e := p.Effort
	if e == nil {
		return
	}
	if !p.TakesEffort() {
		add("effort carries no {effort} in args, model_suffix or env, so no level would " +
			`reach the harness: declare where it goes, e.g. args: ["--effort", "{effort}"]`)
	}
	if e.ModelSuffix != "" && !p.TakesModel() {
		add("effort.model_suffix is added to the model, and model_args carry no {model}")
	}
	for name, value := range e.Env {
		switch {
		case p.IsCredentialOrIsolation(name):
			add("effort.env names %s, which the engine sets itself", name)
		case CarriesCredential(name, value):
			add("effort.env sets %s, %s, and overrides is stored and shown unredacted", name, saidToCarry(name))
		}
	}
	if len(e.Levels) == 0 {
		add("effort.levels is empty: list the levels the harness accepts")
	}
	seen := make(map[string]bool, len(e.Levels))
	for _, level := range e.Levels {
		switch {
		case strings.TrimSpace(level) == "" || strings.ContainsAny(level, " \t\r\n#/"):
			add("effort.levels holds %q: a level is one word", level)
		case seen[level]:
			add("effort.levels holds %q twice", level)
		}
		seen[level] = true
	}
}

// IsCredentialOrIsolation reports whether name is a variable the engine sets on
// a call itself: a sign-in's or one that keeps the harness in its home.
func (p *Profile) IsCredentialOrIsolation(name string) bool {
	if name == p.TokenEnv || name == p.APIKeyEnv || IsCredentialName(name) {
		return true
	}
	_, isolated := p.IsolationLayerOf(name)
	return isolated
}

// EffortProblem says why level is not one the harness takes, or "" where it is.
// harness names it for a person.
func (p *Profile) EffortProblem(harness, level string) string {
	if !p.TakesEffort() {
		said := fmt.Sprintf("%s has no reasoning effort setting the engine can pass, so the "+
			"level would reach nothing", harness)
		if p.EffortNote != "" {
			said += " (" + p.EffortNote + ")"
		}
		return said
	}
	if slices.Contains(p.Effort.Levels, level) {
		return ""
	}
	return fmt.Sprintf("%s takes %s, not %q", harness, words.Or(p.Effort.Levels), level)
}
