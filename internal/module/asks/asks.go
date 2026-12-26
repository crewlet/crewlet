// Package asks says what a module asks of the company that installs it: where
// it sends requests, the secrets it is handed, what it puts in an agent's box,
// and every word of its author's that an agent reads.
//
// ONE ANSWER FOR EVERY PLACE THAT ASKS A PERSON, the command, the Integrations
// page and the store's index, so none of them leaves something out. It is
// read from the definition alone, never from what the author says about it.
package asks

import (
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
)

// Asks is what one version of a module asks for.
type Asks struct {
	// Hosts are the hosts its requests go to. One a choice completes is
	// listed once for each answer, and what somebody types stands there by
	// its label (`<Workspace>.example.com`).
	Hosts []string `json:"hosts"`

	// Secrets are what a person hands over, as the form names them.
	Secrets []Secret `json:"secrets"`

	// Box is the variables and files each agent's box gets.
	Box []string `json:"box"`

	// Told is every sentence an event puts before an agent.
	Told []string `json:"told"`

	// Tools are the requests an agent can make itself.
	Tools []Tool `json:"tools"`

	// Servers are the vendor's own MCP servers an agent is connected to,
	// whose tools and words are the vendor's to change.
	Servers []string `json:"servers"`
}

// Secret is one credential the form asks for.
type Secret struct {
	Label string `json:"label"`
	// Agents is one for each agent, and false for one of the company's.
	Agents bool `json:"agents"`
}

// Tool is one tool, and what an agent is told it is for.
type Tool struct {
	Name   string `json:"name"`
	About  string `json:"about"`
	Writes bool   `json:"writes"`
}

// Of is what d asks for.
func Of(d *module.Definition) Asks {
	a := Asks{Hosts: hosts(d), Secrets: secrets(d.Company, false)}.Beyond(Asks{})
	if d.Agent != nil {
		a.Secrets = append(a.Secrets, secrets(d.Agent.Party, true)...)
		for _, v := range d.Agent.Box.Env {
			a.Box = append(a.Box, v.Name)
		}
		for _, f := range d.Agent.Box.Files {
			a.Box = append(a.Box, f.Path)
		}
		for _, s := range d.Agent.Servers {
			a.Servers = append(a.Servers, s.Name)
		}
	}
	if d.Webhook != nil {
		for _, e := range d.Webhook.Events {
			told := []string{e.Did, e.Do}
			for _, f := range e.For {
				told = append(told, f.Because)
			}
			for _, sentence := range told {
				if sentence != "" && !slices.Contains(a.Told, sentence) {
					a.Told = append(a.Told, sentence)
				}
			}
		}
	}
	for _, t := range d.Tools {
		a.Tools = append(a.Tools, Tool{Name: t.Name, About: t.About, Writes: t.Request.Writes})
	}
	return a
}

// Beyond is what a asks for that before did not: what an update has to be
// agreed to for. A sentence that changed is a new one.
func (a Asks) Beyond(before Asks) Asks {
	// EVERY LIST IS ONE, never null: a page draws each without asking first.
	return Asks{
		Hosts: without(a.Hosts, before.Hosts), Secrets: without(a.Secrets, before.Secrets),
		Box: without(a.Box, before.Box), Told: without(a.Told, before.Told),
		Tools: without(a.Tools, before.Tools), Servers: without(a.Servers, before.Servers),
	}
}

// None reports that nothing is asked for.
func (a Asks) None() bool {
	return len(a.Hosts)+len(a.Secrets)+len(a.Box)+len(a.Told)+len(a.Tools)+len(a.Servers) == 0
}

func without[T comparable](all, known []T) []T {
	out := []T{}
	for _, v := range all {
		if !slices.Contains(known, v) {
			out = append(out, v)
		}
	}
	return out
}

func secrets(p module.Party, agents bool) []Secret {
	var out []Secret
	for _, s := range p.Settings {
		if s.Kind == module.SettingSecret {
			out = append(out, Secret{Label: s.Label, Agents: agents})
		}
	}
	return out
}

// hosts writes out every host d's list can come to.
func hosts(d *module.Definition) []string {
	var out []string
	for _, h := range d.Hosts {
		// EACH CHOICE ONCE, however many of its places the host names: one
		// answer fills them all.
		var choices []*module.Setting
		for _, place := range h.Places() {
			setting, _ := settingOf(d, place)
			if setting != nil && setting.Kind == module.SettingChoice && !slices.Contains(choices, setting) {
				choices = append(choices, setting)
			}
		}
		for _, picked := range picks(choices) {
			host, err := h.Fill(func(place string) (string, error) { return fills(d, place, picked), nil })
			// A HOST AN ANSWER LEAVES INCOMPLETE is none: that option has no
			// value for the place, so no request goes there.
			if err == nil && !strings.Contains(host, "\x00") && !slices.Contains(out, host) {
				out = append(out, host)
			}
		}
	}
	return out
}

// picks is every way to answer choices, by the setting's name.
func picks(choices []*module.Setting) []map[string]module.Option {
	all := []map[string]module.Option{{}}
	for _, setting := range choices {
		var next []map[string]module.Option
		for _, picked := range all {
			for _, o := range setting.Options {
				one := maps.Clone(picked)
				one[setting.Name] = o
				next = append(next, one)
			}
		}
		all = next
	}
	return all
}

// fills is what stands at a place of a host once the choices are picked.
func fills(d *module.Definition, place string, picked map[string]module.Option) string {
	setting, further := settingOf(d, place)
	if setting == nil {
		return "<" + place + ">"
	}
	option, chosen := picked[setting.Name]
	switch {
	case !chosen:
		return "<" + setting.Label + ">"
	case further == "":
		return option.Value
	}
	for _, w := range option.With {
		if w.Name == further {
			return w.Value
		}
	}
	return "\x00"
}

// settingOf is the company setting a place reads, and the further value of its
// answer the place names, if any.
func settingOf(d *module.Definition, place string) (*module.Setting, string) {
	half, rest, _ := strings.Cut(place, ".")
	name, further, _ := strings.Cut(rest, ".")
	if half != "company" {
		return nil, ""
	}
	for i := range d.Company.Settings {
		if d.Company.Settings[i].Name == name {
			return &d.Company.Settings[i], further
		}
	}
	return nil, ""
}
