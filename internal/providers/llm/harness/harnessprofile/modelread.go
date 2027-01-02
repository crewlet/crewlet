package harnessprofile

import (
	"maps"
	"slices"
	"strings"
)

// ModelRead asks a harness which models its own names run today ("opus" is
// Claude Code's latest Opus), signed in to nothing and with no model call. The
// names and what they run move with every release of the harness, so it is
// asked, and no profile lists them.
type ModelRead struct {
	// Args runs the read, and Stdin is the one line it is handed.
	Args  []string `yaml:"args,omitempty"`
	Stdin string   `yaml:"stdin,omitempty"`

	// Fence is set in the read's environment, as [PlanRead.Fence] is: a
	// request the harness makes to a model fails on this host.
	Fence map[string]string `yaml:"fence,omitempty"`

	// Models is where one line of the harness's JSON carries its list; ID, Name
	// and Model are where an entry of it says the name the harness takes, how
	// the harness writes that name, and the model it runs.
	Models Path `yaml:"models,omitempty"`
	ID     Path `yaml:"id,omitempty"`
	Name   Path `yaml:"name,omitempty"`
	Model  Path `yaml:"model,omitempty"`

	// Except are ids that name no one model: Claude Code's `default` runs
	// whatever the account is recommended.
	Except []string `yaml:"except,omitempty"`
}

// validateModelRead holds [Profile.ModelRead] to a read the engine can run and
// an answer it can find.
func (p *Profile) validateModelRead(add func(string, ...any)) {
	r := p.ModelRead
	if r == nil {
		return
	}
	if len(r.Args) == 0 {
		add("model_read.args is empty: name the command that lists the harness's models")
	}
	if strings.ContainsAny(r.Stdin, "\r\n") {
		add("model_read.stdin is one line, and the engine ends it")
	}
	if len(r.Models) == 0 || len(r.ID) == 0 || len(r.Model) == 0 {
		add("model_read needs models, id and model: where the harness's JSON carries its list, " +
			"and where an entry of it says the name it takes and the model that name runs")
	}
	p.validateFence("model_read.fence", r.Fence, add)
}

// validateFence refuses a fence that names a credential: a fence only keeps a
// read's model requests on this host.
func (p *Profile) validateFence(field string, fence map[string]string, add func(string, ...any)) {
	for _, name := range slices.Sorted(maps.Keys(fence)) {
		if name == p.TokenEnv || name == p.APIKeyEnv || CarriesCredential(name, fence[name]) {
			add("%s sets %s, a credential: the fence only keeps model requests on this host", field, name)
		}
	}
}

// clone is r sharing nothing a caller can write through, nil for nil.
func (r *ModelRead) clone() *ModelRead {
	if r == nil {
		return nil
	}
	out := *r
	out.Args = slices.Clone(r.Args)
	out.Fence = maps.Clone(r.Fence)
	out.Models = slices.Clone(r.Models)
	out.ID = slices.Clone(r.ID)
	out.Name = slices.Clone(r.Name)
	out.Model = slices.Clone(r.Model)
	out.Except = slices.Clone(r.Except)
	return &out
}
