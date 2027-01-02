package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/words"
)

// EmailChecks is `email.checks`: the models that check emails, in and out, before they go
// any further, what they may spend, and what the company never wants sent.
//
// TWO MODELS, since what turns somebody away is never to be one model's word: an email that
// comes in is refused only where the second agrees with the first. They share no entry, and
// where the settings say that both may still make the same mistake, the company is warned
// ([Company.checksShare]). WHAT LEAVES IS THE FIRST'S ALONE, so it is best the more careful
// one. Each is a helper's (helpermodel.go), so it runs with no tool of its own, and reads what
// the engine hands it and nothing else.
type EmailChecks struct {
	Model       string `yaml:"model,omitempty" json:"model,omitempty" desc:"The model that reads every email that an agent is to read or has written, before it goes any further: a providers.llm key or fleet:<key>, on a harness the engine can run with no tool of its own (Claude Code, OpenCode or pi), which turns the harness's own web tools off for the checks whatever the entry says. It alone reads what leaves, so name the more careful of your two models here."`
	SecondModel string `yaml:"second_model,omitempty" json:"second_model,omitempty" desc:"The model that has to agree before an email that comes in is refused, held to the same rule. It is asked only where the first objects, and lets in what it finds nothing wrong with. It shares no entry with model, and is best another maker's: the two refuse a good email only where both are wrong about it, and models from one maker often make the same mistake."`

	// TokenBudget is the two checks' together, in the shape every token budget takes, on
	// top of the company's own.
	TokenBudget TokenBudget `yaml:"token_budget,omitempty" json:"token_budget,omitzero" desc:"The most tokens the two checks together may spend per calendar window on the company clock: day, week and month, each optional. Absent = no ceiling of their own; the company's own budget still applies. A ceiling at or above the company's on a window that holds it is warned of, since the company's is reached first."`

	NeverSend string `yaml:"never_send,omitempty" json:"never_send,omitempty" js:"maxlen=4000" desc:"What must never leave the company in an email, in your own words, such as prices you have not published: the check of each email that goes to somebody outside the company reads it. At most 4000 characters. A credential is refused: the text reaches every such check's prompt."`
}

// maxNeverSend bounds `email.checks.never_send`, in characters: about 1,000 tokens, which
// the check of every email that goes to somebody outside pays again.
const maxNeverSend = 4000

// What each check's model is there for, where email can't be on without it.
const (
	checkReads  = "the model that reads every email before it goes any further, a providers.llm key or fleet:<key>"
	checkAgrees = "the model that has to agree before an email that comes in is refused, a providers.llm key or fleet:<key>"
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
// has to agree before an email that comes in is refused.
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
		p.add(path, ErrConflict, "both checks could run on %s: an email that comes in is refused only "+
			"where a second model agrees with the first, and one that agrees with itself is no second. "+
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
			"at most %d, since the check of every email that goes to somebody outside reads all of it", n, maxNeverSend)
	}
	p.addCredentials(at(path, "never_send"), checks.NeverSend, "the text reaches a model with every "+
		"email that goes to somebody outside")
	return p.err()
}

// emailCheckWarnings is what makes the checks weaker than they read: a second model that may
// well be wrong where the first is, and a ceiling on their tokens that another always reaches
// first, as [Company.budgetWarnings] judges a seat's.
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
	path = at(path, "second_model")
	both := fmt.Sprintf("email.checks.model (%s) and email.checks.second_model (%s)", checks.Model, checks.SecondModel)
	model, provider := c.checksShare()
	if model != "" {
		w := oneModelAdvice.raise(path, fmt.Sprintf("%s can both run the model %q: an email that comes in "+
			"is refused only where the two agree, and a model agrees with itself, also where it is wrong. "+
			"Have the second run another, best from another maker", both, model))
		w.Item = model
		out = append(out, w)
	}
	if provider != "" {
		w := oneProviderAdvice.raise(path, fmt.Sprintf("%s run models that all come from %q: an email that "+
			"comes in is refused only where the two agree, and models from one maker often make the same "+
			"mistake. Unless these come from different makers, have the second run another maker's",
			both, provider))
		w.Item = provider
		out = append(out, w)
	}
	return out
}

// checksShare is what may have both checks make the same mistake: a model that each of them
// can run, or else the one provider that every model of theirs comes from. Each is "" where
// the settings don't say so.
func (c *Company) checksShare() (model, provider string) {
	first, second := c.checkRuns(c.Email.Checks.Model), c.checkRuns(c.Email.Checks.SecondModel)
	if len(first) == 0 || len(second) == 0 {
		return "", ""
	}
	for _, run := range second {
		if run.model != "" && slices.Contains(first, run) {
			return run.model, ""
		}
	}
	for _, run := range slices.Concat(first, second) {
		if run.provider != first[0].provider {
			return "", ""
		}
	}
	return "", first[0].provider
}

// checkRun is what an entry runs, as far as its settings say: two that are equal and name a
// model run one and the same.
type checkRun struct {
	harness, model string
	// route is each variable that sends the calls somewhere else than the harness does.
	route string
	// provider is where the model comes from, in lower case: the harness's own provider, or
	// the one the model names, which may sell the models of several makers, or the maker
	// behind it that a model of three parts names (`<provider>/<maker>/<model>`). "" where a
	// route or a variable hides it.
	provider string
}

// checkRuns is what each entry behind ref runs, nothing of one whose settings don't say.
func (c *Company) checkRuns(ref string) []checkRun {
	var out []checkRun
	for _, key := range c.FleetMembers(ref) {
		entry, ok := c.Providers.LLM[key]
		harness := Harness(entry.HarnessName())
		profile, err := harnessprofile.Load(string(harness), entry.Overrides)
		if !ok || err != nil || harness == HarnessCustom {
			out = append(out, checkRun{})
			continue
		}
		run := checkRun{harness: string(harness), model: profile.ModelArgument(entry.Model)}
		for _, name := range profile.RouteEnv(entry.Env) {
			run.route += name + "=" + entry.Env[name] + "\n"
		}
		switch parts := strings.Split(strings.ToLower(run.model), "/"); {
		case run.route != "" || envref.Has(run.model):
		case profile.ProviderNamedBy != harnessprofile.ProviderNamedByModel:
			run.provider = harness.OwnProvider()
		case len(parts) == 2 || len(parts) == 3:
			run.provider = parts[len(parts)-2]
		}
		out = append(out, run)
	}
	return out
}

// The words of [Company.emailCheckWarnings].
var (
	checksUnderCompanyAdvice = says("Email check limits at or above the company's",
		"The company's limit is always reached first, so this one never holds the email checks "+
			"back. Lower it below the company's or remove it.")
	oneModelAdvice = says("Both email checks can run one model",
		"A model agrees with itself, also where it is wrong, so one mistake turns a good email "+
			"away. Choose another model for the second check, best one from another maker.")
	oneProviderAdvice = says("Both email checks use one provider's models",
		"Models from one maker often make the same mistake, which turns a good email away. Unless "+
			"these two come from different makers, choose another maker's model for the second check.")
)
