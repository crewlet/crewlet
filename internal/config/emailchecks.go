package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/words"
)

// EmailChecks is `email.checks`: the models that read every email, in and out, before it
// goes any further, what they may spend, and what the company never wants sent.
//
// TWO MODELS, since what turns somebody away is never one model's word: an email is
// refused only where the second agrees with the first. Each is a helper's
// (helpermodel.go), so it runs with no tool of its own, and reads what the engine hands
// it and nothing else.
type EmailChecks struct {
	Model       string `yaml:"model,omitempty" json:"model,omitempty" desc:"The model that reads every email, in and out, before it goes any further: a providers.llm key or fleet:<key>, on a harness the engine can run with no tool of its own (Claude Code or pi), which turns the harness's own web tools off for the checks whatever the entry says."`
	SecondModel string `yaml:"second_model,omitempty" json:"second_model,omitempty" desc:"The model that has to agree before an email is refused, held to the same rule. It shares no entry with model, and is best another maker's, since what tricks one model often tricks others from the same maker."`

	// TokenBudget is the two checks' together, in the shape every token budget takes, on
	// top of the company's own.
	TokenBudget TokenBudget `yaml:"token_budget,omitempty" json:"token_budget,omitzero" desc:"The most tokens the two checks together may spend per calendar window on the company clock: day, week and month, each optional. Absent = no ceiling of their own; the company's own budget still applies. A ceiling at or above the company's on a window that holds it is warned of, since the company's is reached first."`

	NeverSend string `yaml:"never_send,omitempty" json:"never_send,omitempty" js:"maxlen=4000" desc:"What must never leave the company in an email, in your own words, such as prices you have not published: the check of each email that goes out reads it. At most 4000 characters. A credential is refused: the text reaches every such check's prompt."`
}

// maxNeverSend bounds `email.checks.never_send`, in characters: about 1,000 tokens, which
// the check of every email that goes out pays again.
const maxNeverSend = 4000

// What each check's model is there for, where email can't be on without it.
const (
	checkReads  = "the model that reads every email before it goes any further, a providers.llm key or fleet:<key>"
	checkAgrees = "the model that has to agree before an email is refused, a providers.llm key or fleet:<key>"
)

// ErrEmailOff is what [Company.EmailCheckModel] and [Company.EmailSecondCheckModel] answer
// for a company whose agents have no email.
var ErrEmailOff = errors.New("the company's agents have no email, so nothing checks one")

// EmailCheckModel is the one place `email.checks.model` is handed out, held to its rules
// again as [Company.AssistantModel] is: what reads every email, or why nothing does.
func (c *Company) EmailCheckModel() (string, error) {
	ref, path := c.Email.Checks.Model, field("email.checks.model")
	return c.checkHanded(ref, c.checkMissing(path, ref, checkReads), c.checkProblem(path))
}

// EmailSecondCheckModel is [Company.EmailCheckModel] for `email.checks.second_model`: what
// has to agree before an email is refused.
func (c *Company) EmailSecondCheckModel() (string, error) {
	ref, path := c.Email.Checks.SecondModel, field("email.checks.second_model")
	return c.checkHanded(ref, c.checkMissing(path, ref, checkAgrees), c.secondCheckProblem(path))
}

// checkHanded is ref, or why no check runs on it: email is off, or one of problems.
func (c *Company) checkHanded(ref string, problems ...error) (string, error) {
	if !c.EmailOn() {
		return "", ErrEmailOff
	}
	if err := errors.Join(problems...); err != nil {
		return "", err
	}
	return ref, nil
}

// checkMissing is the refusal of a check with nothing to run on, or nil: no model named, or
// a fleet with none in it. What is what the model is there for.
func (c *Company) checkMissing(path Path, ref, what string) error {
	var p problems
	if ref == "" {
		p.add(path, ErrMissing, "email can't be on without it: %s", what)
	} else if _, fleet, ok := c.fleetOfChain([]string{ref}); ok && len(c.FleetMembers(ref)) == 0 {
		p.add(path, ErrMissing, "email can't be on while the fleet %s has no model in it: this is %s. "+
			"Add a model to the fleet, or name another", fleet.Name, what)
	}
	return p.err()
}

// checkProblem is why the first check can't run on the model that is written, or nil.
func (c *Company) checkProblem(path Path) error {
	if c.Email.Checks.Model == "" {
		return nil
	}
	return c.helperModelProblem(path, c.Email.Checks.Model)
}

// secondCheckProblem is [Company.checkProblem] of the second, which has to be another model
// than the first.
func (c *Company) secondCheckProblem(path Path) error {
	first, second := c.Email.Checks.Model, c.Email.Checks.SecondModel
	if second == "" {
		return nil
	}
	var p problems
	p.wrap(c.helperModelProblem(path, second))
	firsts, both := c.FleetMembers(first), []string{second}
	if first != second {
		both = slices.DeleteFunc(c.FleetMembers(second), func(key string) bool { return !slices.Contains(firsts, key) })
	}
	if len(both) > 0 {
		p.add(path, ErrConflict, "both checks could run on %s: an email is refused only where a "+
			"second model agrees with the first, and one that agrees with itself is no second. "+
			"Name one that shares no entry with email.checks.model", words.And(both))
	}
	return p.err()
}

// validateEmailChecks holds what is written of `email.checks` to its rules.
func (c *Company) validateEmailChecks(path Path) error {
	path = at(path, "checks")
	checks := c.Email.Checks
	var p problems
	p.wrap(c.checkProblem(at(path, "model")))
	p.wrap(c.secondCheckProblem(at(path, "second_model")))
	p.wrap(checks.TokenBudget.validate(at(path, "token_budget")))
	if n := utf8.RuneCountInString(checks.NeverSend); n > maxNeverSend {
		p.add(at(path, "never_send"), ErrOutOfRange, "the text runs to %d characters; shorten it to "+
			"at most %d, since the check of every email that goes out reads all of it", n, maxNeverSend)
	}
	if redact.Contains(checks.NeverSend) {
		p.add(at(path, "never_send"), ErrConflict, "the text holds what looks like a credential; "+
			"remove it, since the text reaches a model with every email that goes out")
	}
	return p.err()
}

// emailCheckWarnings is what makes the checks weaker than they read: a second model from the
// maker of the first, and a ceiling on their tokens that another always reaches first, as
// [Company.budgetWarnings] judges a seat's.
func (c *Company) emailCheckWarnings() []Warning {
	checks, path := c.Email.Checks, field("email.checks")
	budget := at(path, "token_budget")
	out := checks.TokenBudget.warnings(budget, "email checks")
	for _, idle := range c.TokenBudget.IdleUnder(checks.TokenBudget.Ceilings()) {
		w := checksUnderCompanyAdvice.raise(at(budget, string(idle.Window)), idle.sentence(idleWords{
			key: "email.checks.token_budget", company: "token_budget", refused: "a check",
			counted: "everything the checks spend is the company's spend too", held: "the checks"}))
		w.Item = limitItem("", idle.Window, countsTokens.limit)
		out = append(out, w)
	}
	if maker := c.checksMaker(); maker != "" {
		w := oneMakerAdvice.raise(at(path, "second_model"), fmt.Sprintf(
			"email.checks.model (%s) and email.checks.second_model (%s) both run models of %q: an "+
				"email is refused only where the two agree, and what tricks one model often tricks "+
				"others from the same maker. Have the second run another maker's",
			checks.Model, checks.SecondModel, maker))
		w.Item = maker
		out = append(out, w)
	}
	return out
}

// checksMaker is the maker of every model either check can run on, or "" where they have
// more than one, or one that no setting names.
func (c *Company) checksMaker() string {
	first, second := c.FleetMembers(c.Email.Checks.Model), c.FleetMembers(c.Email.Checks.SecondModel)
	if len(first) == 0 || len(second) == 0 {
		return ""
	}
	maker := c.maker(first[0])
	for _, key := range slices.Concat(first, second) {
		if c.maker(key) != maker {
			return ""
		}
	}
	return maker
}

// maker is whose models the entry called key runs, in lower case, or "" where its settings
// don't say: its harness's own provider's, and on a harness that names a provider in the
// model that one's, or the one's that a model of three parts names behind it
// (`<provider>/<maker>/<model>`). An entry that sends its calls somewhere else, or reads
// its model from a variable, doesn't say.
func (c *Company) maker(key string) string {
	entry, ok := c.Providers.LLM[key]
	profile, err := harnessprofile.Load(entry.HarnessName(), entry.Overrides)
	if !ok || err != nil || len(profile.RouteEnv(entry.Env)) > 0 {
		return ""
	}
	harness := Harness(entry.HarnessName())
	if !harness.NamesProvider() {
		return harness.OwnProvider()
	}
	model := profile.ModelArgument(entry.Model)
	if envref.Has(model) {
		return ""
	}
	switch parts := strings.Split(strings.ToLower(model), "/"); len(parts) {
	case 2:
		return parts[0]
	case 3:
		return parts[1]
	}
	return ""
}

// The words of [Company.emailCheckWarnings].
var (
	checksUnderCompanyAdvice = says("Email check limits at or above the company's",
		"The company's limit is always reached first, so this one never holds the email checks "+
			"back. Lower it below the company's or remove it.")
	oneMakerAdvice = says("Both email checks use one provider's models",
		"What tricks one model often tricks others from the same maker. Unless these two come "+
			"from different makers, choose another maker's model for the second check.")
)
