package config

import (
	"errors"
	"fmt"
)

// Advisor is the Advisor's settings: the model it runs on (ADR-0164), what one
// investigation may spend, and whether it may act unasked. Its detectors run
// whether or not a model is assigned. Everything else is a constant beside its
// use (internal/advisor/duty and internal/advisor/modelpass).
type Advisor struct {
	Model string `yaml:"model,omitempty" json:"model,omitempty" desc:"The providers.llm entry the Advisor's model runs on: it explains findings, adds what no rule names, and looks by itself into what causes a finding with no ready fix, each checked against the engine's records before it is listed. Absent: the Advisor's rules still run, and its model does not."`
	// Deep bounds the Advisor's investigation on its model (ADR-0166).
	Deep AdvisorDeep `yaml:"deep,omitempty" json:"deep,omitzero" desc:"What one investigation by the Advisor's model may spend. It runs nightly, early on Monday before the weekly report, and when an administrator asks. A look into what causes a finding may spend a quarter of its tokens and half its minutes, up to 6 times a day."`
	// ActsAlone is whether the Advisor may act with nobody asked, absent for
	// yes ([Advisor.MayActAlone]). A PERSON'S TO CHANGE on every write that
	// carries it (authz.ActionAdvisorAlone): it says what an AI does unasked.
	ActsAlone *bool `yaml:"acts_alone,omitempty" json:"acts_alone,omitempty" desc:"Whether the Advisor's model may do by itself, while it looks into a finding, the few things that change no setting and stop nothing that works: check a model or a tool server, ask a model's vendor again, try again what is down of a tool server, and repair damaged copies of repositories. It proposes everything else, and a person decides. Absent: true. Only an administrator signed in as themselves can change it."`
}

// MayActAlone reports whether the Advisor may act with nobody asked: yes unless
// the document says no. What it may do is the authority table's
// (authz.AloneOf), never this setting's.
func (a Advisor) MayActAlone() bool { return a.ActsAlone == nil || *a.ActsAlone }

// AdvisorDeep is what one deep run may spend; zero takes the default.
type AdvisorDeep struct {
	Ceiling int `yaml:"tokens,omitempty" json:"tokens,omitempty" desc:"The most tokens one investigation may spend, charged to the company and no seat: 100000 to 20000000. Absent: 2000000."`
	Minutes int `yaml:"minutes,omitempty" json:"minutes,omitempty" desc:"The most minutes one investigation may run: 1 to 120. Absent: 20."`
}

// The bounds an investigation's settings are held to.
const (
	MinAdvisorDeepTokens  = 100_000
	MaxAdvisorDeepTokens  = 20_000_000
	MaxAdvisorDeepMinutes = 120
)

// ErrAdvisorModelOff is what [Company.AdvisorModel] answers for a company that
// assigns the Advisor no model.
var ErrAdvisorModelOff = errors.New("advisor.model names no model, so the Advisor's model is off: " +
	"assign a providers.llm entry, e.g. model: assistant")

// AdvisorModel is the one place `advisor.model` is handed out: the entry, held
// to the rule both helpers' models are held to, or why there is none.
func (c *Company) AdvisorModel() (string, error) {
	key := c.Advisor.Model
	if key == "" {
		return "", ErrAdvisorModelOff
	}
	if err := c.validateAdvisor(); err != nil {
		return "", err
	}
	return key, nil
}

// validateAdvisor holds `advisor.model` to the one rule both helpers' models
// are held to ([Company.HelperModelProblem]): an admission rule, since no seat
// depends on it and the entry is judged again where it is handed out.
func (c *Company) validateAdvisor() error {
	if t := c.Advisor.Deep.Ceiling; t != 0 && (t < MinAdvisorDeepTokens || t > MaxAdvisorDeepTokens) {
		return fmt.Errorf("advisor.deep.tokens: %d is outside %d to %d", t, MinAdvisorDeepTokens, MaxAdvisorDeepTokens)
	}
	if m := c.Advisor.Deep.Minutes; m < 0 || m > MaxAdvisorDeepMinutes {
		return fmt.Errorf("advisor.deep.minutes: %d is outside 1 to %d", m, MaxAdvisorDeepMinutes)
	}
	if c.Advisor.Model == "" {
		return nil
	}
	return c.helperModelProblem(field("advisor.model"), c.Advisor.Model)
}
