package try

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// Kit is what tests a module's program without an engine.
const Kit = "the test kit of the module library, moduletest (docs/guides/writing-an-integration.md, \"Test it\")"

// Settings are the answers of a module's forms that an author gives, by their places
// (`company.plan`, `agent.team`, and `base.region` for what a product rests on).
type Settings struct {
	of     *module.Definition
	values map[string]any

	// asked are the places that something asked for and nobody gave, in order, and untold
	// those that only the program would be told of.
	asked, untold []string
}

// Read holds each NAME=VALUE to the form of d that it is of.
func Read(d *module.Definition, given []string) (*Settings, error) {
	s := &Settings{of: d, values: map[string]any{}}
	halves := map[string]map[string]any{}
	for _, one := range given {
		place, value, ok := strings.Cut(one, "=")
		half, name, dotted := strings.Cut(place, ".")
		of, party := s.party(half)
		switch {
		case !ok || !dotted || name == "":
			return nil, fmt.Errorf("-set %s: write it as NAME=VALUE, such as company.plan=free", place)
		case party == nil:
			begins := "company or agent"
			if d.Base != nil {
				begins = "company, agent or base (what " + d.Base.Title + " asks, which it rests on)"
			}
			return nil, fmt.Errorf("-set %s: %s has no settings of that name. A setting's name begins with %s", place, d.Title, begins)
		}
		if _, kept := of.Find(own(place)); kept != nil {
			if of.Secret(own(place)) {
				return nil, fmt.Errorf("-set %s: it is a secret, and this command takes none: what is a secret stands by its name in what it shows", place)
			}
			s.values[place] = value
			continue
		}
		setting, _ := of.Find(own(place))
		if halves[half] == nil {
			halves[half] = map[string]any{}
		}
		if halves[half][name] = value; setting != nil {
			halves[half][name] = typed(setting, value)
		}
		s.values[place] = halves[half][name]
	}
	for _, half := range []string{"company", "agent", "base"} {
		_, party := s.party(half)
		if party == nil {
			continue
		}
		if wrong := party.Judge(module.Answered{Values: halves[half], NoSecrets: true}); len(wrong) > 0 {
			return nil, fmt.Errorf("-set %s.%s: %s", half, wrong[0].Setting, wrong[0].Says)
		}
	}
	return s, nil
}

// typed is a text of the command line as the setting holds its answer.
func typed(s *module.Setting, value string) any {
	switch s.Kind {
	case module.SettingToggle:
		if value == "true" || value == "false" {
			return value == "true"
		}
	case module.SettingList:
		items := []any{}
		for item := range strings.SplitSeq(value, ",") {
			items = append(items, strings.TrimSpace(item))
		}
		return items
	}
	return value
}

// own is a place as the definition that asks for it calls it.
func own(place string) string {
	if name, ok := strings.CutPrefix(place, "base."); ok {
		return "company." + name
	}
	return place
}

// party is the form that a place's first word means, and whose it is.
func (s *Settings) party(half string) (*module.Definition, *module.Party) {
	switch {
	case half == "company":
		return s.of, &s.of.Company
	case half == "agent" && s.of.Agent != nil:
		return s.of, &s.of.Agent.Party
	case half == "base" && s.of.Base != nil:
		return s.of.Base, &s.of.Base.Company
	}
	return nil, nil
}

// stored is what the engine would hold for a place, for the one agent there is.
func (s *Settings) stored(_ context.Context, agent, place string) (any, bool, error) {
	v, ok := s.held(agent, place)
	if !ok && !slices.Contains(s.asked, place) {
		s.asked = append(s.asked, place)
	}
	return v, ok, nil
}

func (s *Settings) held(agent, place string) (any, bool) {
	switch {
	case place == "agent.handle", place == "agent.name":
		return agent, true
	case s.of.IsGiven(place):
		if v, ok := s.of.Given(place, nil, nil, nil); ok {
			return v, true
		}
	}
	v, ok := s.values[place]
	return v, ok
}

// based is [Settings.stored] for the connection that a product rests on.
func (s *Settings) based(ctx context.Context, agent, place string) (any, bool, error) {
	return s.stored(ctx, agent, "base."+strings.TrimPrefix(place, "company."))
}

// text is a setting for whoever compares it with an agent's handle, or reads it in a line.
func (s *Settings) text(ctx context.Context, place string) (string, bool, error) {
	v, ok, err := s.of.Value(place, func(place string) (any, bool, error) { return s.stored(ctx, someone, place) })
	if err != nil || !ok {
		return "", false, err
	}
	return fmt.Sprint(v), true, nil
}

// lacking are the settings of places that were asked for, that a company has to answer and
// that nobody gave.
func (s *Settings) lacking() []string { return s.wanted(s.asked) }

// wanted are those of places that a company has to answer, or that are kept for it.
func (s *Settings) wanted(places []string) []string {
	var out []string
	for _, place := range places {
		half, name, _ := strings.Cut(place, ".")
		of, _ := s.party(half)
		if of == nil {
			continue
		}
		setting, kept := of.Find(own(place))
		if kept != nil && !of.Secret(own(place)) || setting != nil && !setting.Optional && setting.Default == "" &&
			setting.Kind != module.SettingToggle && setting.Kind != module.SettingSecret {
			out = append(out, half+"."+name)
		}
	}
	return out
}

// without says of an error that a value is missing how to give it, and hands on any other.
func (s *Settings) without(err error) error {
	no, ok := errors.AsType[*module.Missing](err)
	if !ok {
		return err
	}
	places := s.lacking()
	if !slices.Contains(places, no.Place) {
		places = append(places, no.Place)
	}
	how := make([]string, len(places))
	for i, place := range places {
		how[i] = "-set " + place + "=VALUE"
	}
	return fmt.Errorf("it can't be shown without %s: add %s", words.And(said(places)), strings.Join(how, " "))
}

func said(texts []string) []words.Said {
	out := make([]words.Said, len(texts))
	for i, t := range texts {
		out[i] = words.Said(t)
	}
	return out
}

// Pick is the definition that has what is named, d itself or one of its products: name is a
// tool's, or PRODUCT/TOOL where two have one of that name.
func Pick(d *module.Definition, name string) (*module.Definition, *module.Tool, error) {
	product, tool, qualified := strings.Cut(name, "/")
	if !qualified {
		product, tool = "", name
	}
	var of []*module.Definition
	var has, all []string
	for _, one := range append([]*module.Definition{d}, d.Products...) {
		for i := range one.Tools {
			all = append(all, one.Tools[i].Name)
		}
		if _, ok := one.Tool(tool); ok && (!qualified || one.Name == product) {
			of, has = append(of, one), append(has, one.Name+"/"+tool)
		}
	}
	switch {
	case len(all) == 0:
		return nil, nil, fmt.Errorf("%s has no tools", d.Title)
	case len(of) == 0:
		return nil, nil, fmt.Errorf("%s has no tool called %s. It has %s", d.Title, name, words.And(said(all)))
	case len(of) > 1:
		return nil, nil, fmt.Errorf("%s has several tools called %s: name %s", d.Title, tool, words.Or(said(has)))
	}
	t, _ := of[0].Tool(tool)
	return of[0], t, nil
}

// at is the app's name for a person, with the product's own where it is one.
func at(d *module.Definition) string { return cmp.Or(d.Title, d.Name) }
