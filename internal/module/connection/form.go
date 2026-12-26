package connection

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// ModuleField is the hidden field that says which module a connection is of.
// The form writes it with every save, so a module that asks the company nothing
// is connected too. No setting can have this name, which holds a dot.
const ModuleField = "connection.module"

// kinds is the box each kind of setting is asked in.
var kinds = map[module.SettingKind]setup.Kind{
	module.SettingText: setup.KindText, module.SettingSecret: setup.KindSecret, module.SettingURL: setup.KindURL,
	module.SettingEmail: setup.KindEmail, module.SettingChoice: setup.KindChoice,
	module.SettingToggle: setup.KindToggle, module.SettingAgent: setup.KindHandle, module.SettingList: setup.KindText,
}

// Requirements is what the module asks of the company, with what is answered
// now. read may be nil, which says nothing of whether a variable is set.
func (c *Connection) Requirements(read Lookup) []setup.Requirement {
	named := setup.Requirement{
		Field: ModuleField, Label: "Module", Kind: setup.KindText, ConfigPath: c.path("module"),
		Hidden: true, Default: c.Installed,
		Judge: func(value string) string {
			if value != c.Installed {
				return "It has to be " + c.Installed + ", the module this form is of."
			}
			return ""
		},
	}
	named.Present, named.Resolved, named.Stored = c.Made, &c.Made, ""
	if c.Made {
		named.Stored = c.Installed
	}
	out := []setup.Requirement{named}
	checked := c.checked()
	for i := range c.Module.Company.Settings {
		s := &c.Module.Company.Settings[i]
		r := setup.Requirement{
			Field: s.Name, Label: s.Label, Kind: kinds[s.Kind], ConfigPath: c.path("settings", s.Name),
			Connect: !s.Optional, Required: !s.Optional && s.Default == "" && s.Kind != module.SettingToggle,
			Default: s.Default, Example: s.Example, Hint: wording(s.Hint), More: wording(s.More),
			Judge: func(value string) string { return c.judge(s, value) },
		}
		if s.Kind == module.SettingToggle {
			// A form opens a switch with no default as on.
			r.Default = strconv.FormatBool(s.Default == "true")
		}
		if s.Shape != nil {
			r.Format = s.Shape.Says
		}
		if s.Only != nil {
			r.AskedWhen = &setup.Gate{Field: s.Only.Setting, In: s.Only.Is}
		}
		if r.Required {
			r.Blocks = integration.FindingCredentialMissing
		}
		for _, o := range s.Options {
			choice := setup.Choice{Value: o.Value, Label: o.Label, Hint: o.Note, With: map[string]string{}}
			for _, w := range o.With {
				choice.With[w.Name] = w.Value
			}
			r.Choices = append(r.Choices, choice)
		}
		switch {
		case s.Kind == module.SettingList:
			r.Shape = setup.ShapeLines
		case c.signs(s.Name):
			r.Shape = setup.ShapePEM
		}
		r.Present, r.Resolved, r.Stored = held(s, c.answers[s.Name], read)
		if s.Kind == module.SettingSecret {
			r.SecretName = module.SecretName(c.Name, s.Name, "")
			r.CheckNote = "Nothing proves it before it is used."
			if c.proves(s.Name) {
				r.CheckNote = c.Module.Title + " proves it with the first event it sends."
			}
		}
		testable(&r, checked)
		out = append(out, r)
	}
	return out
}

// path is where the document holds a part of the connection.
func (c *Connection) path(of ...string) string {
	return "integrations." + c.Name + "." + strings.Join(of, ".")
}

// held is what the document holds for a setting, as the form shows it.
func held(s *module.Setting, v any, read Lookup) (present bool, resolves *bool, stored string) {
	switch v := v.(type) {
	case bool:
		return setup.Toggle(v)
	case []any:
		var lines []string
		for _, item := range v {
			if line, ok := item.(string); ok {
				lines = append(lines, line)
			}
		}
		return setup.Plain(strings.Join(lines, "\n"))
	case string:
		return setup.Held(v, read)
	}
	if s.Kind == module.SettingToggle {
		return setup.Toggle(s.Default == "true")
	}
	return setup.Plain("")
}

// typed is what a box holds, as the document would.
func typed(s *module.Setting, value string) any {
	switch s.Kind {
	case module.SettingToggle:
		on, _ := strconv.ParseBool(value)
		return on
	case module.SettingList:
		var out []any
		for _, line := range setup.Lines(value) {
			out = append(out, line)
		}
		return out
	default:
		return value
	}
}

// judge is the module's own rule for what is typed for s.
func (c *Connection) judge(s *module.Setting, value string) string {
	for _, fault := range c.Module.Company.Judge(module.Answered{
		Values: map[string]any{s.Name: typed(s, value)}, Later: envref.Has, Agent: c.HasAgent,
	}) {
		return fault.Says + "."
	}
	return ""
}

// checked is every setting the company's check is made with, in the form's
// order: what its request names, what signs it, and what decides whether one of
// them is asked at all.
func (c *Connection) checked() []*module.Setting {
	if c.Module.Company.Check == nil {
		return nil
	}
	needs := map[string]bool{}
	var add func(places []string)
	request := func(r *module.Request) {
		add(r.Places())
		for i := range c.Module.Auths {
			if c.Module.Auths[i].Name == r.As {
				add(c.Module.Auths[i].Places())
			}
		}
	}
	add = func(places []string) {
		for _, place := range places {
			s, keep := c.Module.Find(place)
			switch {
			case s != nil && !needs[s.Name]:
				needs[s.Name] = true
				if s.Only != nil {
					add([]string{"company." + s.Only.Setting})
				}
			case keep != nil && keep.Issued != nil && !needs["{"+keep.Name+"}"]:
				needs["{"+keep.Name+"}"] = true
				request(&keep.Issued.Request)
			}
		}
	}
	request(&c.Module.Company.Check.Request)
	var out []*module.Setting
	for i := range c.Module.Company.Settings {
		if s := &c.Module.Company.Settings[i]; needs[s.Name] {
			out = append(out, s)
		}
	}
	return out
}

// tested is where the form has its Test, of the settings a check is made with:
// beside the last secret, since a person has everything typed by then. A secret
// a choice brings up is not always asked, so it has one only where every secret
// is such, and then each choice's last does. A check made with no secret is
// tested beside a setting by the same rule.
func tested(checked []*module.Setting) []*module.Setting {
	of := slices.DeleteFunc(slices.Clone(checked), func(s *module.Setting) bool { return s.Kind != module.SettingSecret })
	if len(of) == 0 {
		of = checked
	}
	var out []*module.Setting
	for _, s := range slices.Backward(of) {
		if s.Only == nil {
			return []*module.Setting{s}
		}
		if !slices.ContainsFunc(out, func(o *module.Setting) bool { return reflect.DeepEqual(o.Only, s.Only) }) {
			out = append(out, s)
		}
	}
	return out
}

// testable puts the check's Test on r where it belongs there, with what else has
// to be typed first, and says of another secret of the check what it is tested
// with.
func testable(r *setup.Requirement, checked []*module.Setting) {
	i := slices.IndexFunc(checked, func(s *module.Setting) bool { return s.Name == r.Field })
	if i < 0 {
		return
	}
	for _, on := range tested(checked) {
		if on.Only != nil && !reflect.DeepEqual(on.Only, checked[i].Only) {
			continue
		}
		if on != checked[i] {
			if r.Kind == setup.KindSecret {
				r.CheckNote = "It is tested with the " + (setup.Requirement{Field: on.Name, Label: on.Label}).Noun() + "."
			}
			return
		}
		r.Checkable, r.CheckNote = true, ""
		for _, s := range checked {
			if s != on && !s.Optional && s.Kind != module.SettingToggle && (s.Only == nil || reflect.DeepEqual(s.Only, on.Only)) {
				r.CheckWith = append(r.CheckWith, s.Name)
			}
		}
		return
	}
}

// proves reports that a delivery is proven with the company's setting name.
func (c *Connection) proves(name string) bool {
	return c.Module.Webhook != nil && slices.Contains(c.Module.Webhook.Proof.Secret.Places(), "company."+name)
}

// signs reports that the company's setting name is a key file, which signs a
// token for each request.
func (c *Connection) signs(name string) bool {
	return slices.ContainsFunc(c.Module.Auths, func(a module.Auth) bool {
		return a.JWT != nil && a.JWT.Algorithm != module.HS256 && slices.Contains(a.JWT.Key.Places(), "company."+name)
	})
}

// Guide is the module's introduction and what a person does at the vendor
// before the form.
func (c *Connection) Guide() setup.Guide {
	return setup.Guide{Summary: c.Module.Summary, Prepare: steps("setup", c.Module.Company.Steps)}
}

// Announce is what a person does at the vendor for its events to arrive at the
// company's own address ([Connection.Inbound]), which is once the connection is
// made: the address and what proves a delivery are the engine's to give.
func (c *Connection) Announce() []setup.Step {
	if c.Inbound("") == "" {
		return nil
	}
	return steps("webhook", c.Module.Webhook.Steps)
}

// Inbound is the path the connection's events arrive at: the company's, or
// agent's own where one is named. A module has one kind of address or none, so
// it is "" for the other.
func (c *Connection) Inbound(agent string) string {
	path := "/webhooks/" + c.Name
	if agent != "" {
		path += "/" + agent
	}
	if w := c.Module.Webhook; w == nil || (w.Address == module.AddressAgent) != (agent != "") {
		return ""
	}
	return path
}

func steps(id string, texts []vendortext.Text) []setup.Step {
	var out []setup.Step
	for i, text := range texts {
		out = append(out, setup.Step{ID: id + "-" + strconv.Itoa(i+1), Text: wording(text)})
	}
	return out
}

// wording is one of the definition's texts on the company's form. All that one may
// name is what the form asks, and each stays there as `{name}`, which the form
// fills as it is typed. What a choice stands for (`{name.further}`) is with each
// of its choices.
func wording(text vendortext.Text) vendortext.Text {
	return module.Words(text, func(place string, _ bool) (string, bool) {
		return "{" + strings.TrimPrefix(place, "company.") + "}", true
	})
}

// Kept is a value the engine keeps for the connection that nobody typed.
type Kept struct {
	Label string `json:"label"`

	// Made says that the engine made it, for a person to paste at the vendor.
	Made bool `json:"made"`

	// Value is empty for a secret, which SecretName is the name of.
	Value string `json:"value,omitempty"`

	SecretName string `json:"secret_name"`
	Present    bool   `json:"present"`
}

// Kept is every value the engine keeps for the connection itself: what it made,
// and what its checks brought. They go with the connection, unlike what the
// company pasted. One the vendor issues for an hour is kept nowhere.
func (c *Connection) Kept(read Lookup) []Kept {
	var out []Kept
	for _, keep := range c.Module.Company.Keeps {
		if keep.Issued != nil {
			continue
		}
		k := Kept{Label: keep.Label, Made: keep.Make != "", SecretName: module.SecretName(c.Name, keep.Name, "")}
		if k.Label == "" {
			k.Label = strings.ToUpper(keep.Name[:1]) + strings.ReplaceAll(keep.Name[1:], "_", " ")
		}
		if read != nil {
			k.Value, _ = read(k.SecretName)
		}
		k.Present = k.Value != ""
		if keep.Secret || k.Made {
			k.Value = ""
		}
		out = append(out, k)
	}
	return out
}
